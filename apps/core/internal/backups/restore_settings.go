package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/stackbackup"
	"homelab-ngx.com/core/internal/store"
)

// serverSectionOrder is the order a settings restore writes the sections in:
// arrays first, so the paths the other sections name are there, and the
// backup jobs last.
var serverSectionOrder = []BrowseServerSectionKind{
	BrowseSectionArrays, BrowseSectionSSHKeys, BrowseSectionHostSettings,
	BrowseSectionNotifications, BrowseSectionBackups,
}

// SettingsTargets write the sections of a server snapshot that other
// services own (D15). A section whose member is nil cannot be restored on
// this server.
type SettingsTargets struct {
	// Arrays relabels or imports the snapshot's arrays.
	Arrays func(ctx context.Context, in []ServerSnapshotArray) []ServerSettingsArray
	// HostSettings replaces the host settings sections it can and returns
	// them, and the sections it left as they are.
	HostSettings func(ctx context.Context, in []ServerSnapshotHostSetting) (restored, kept []string, err error)
	// Notifications replaces every notification channel.
	Notifications func(ctx context.Context, in []ServerSnapshotChannel) error
	// SSHKeys writes the stack deploy keys and known_hosts.
	SSHKeys func(ctx context.Context, in stackbackup.SSHKeys) error
}

// SetSettingsTargets wires the services a settings restore writes to. Call
// during construction.
func (s *Service) SetSettingsTargets(t SettingsTargets) {
	s.mu.Lock()
	s.settingsTargets = t
	s.mu.Unlock()
}

// ServerSettingsRestoreRequest picks a server snapshot and the sections to
// restore from it.
type ServerSettingsRestoreRequest struct {
	Snapshot string                    `json:"snapshot" minLength:"6" maxLength:"64" doc:"A server snapshot's id or short id."`
	Sections []BrowseServerSectionKind `json:"sections" minItems:"1" doc:"The sections to restore; each one replaces what is on this server."`
}

// ServerSettingsResult is how a settings restore, or one section of it, ended.
type ServerSettingsResult string

const (
	SettingsRestored ServerSettingsResult = "restored"
	SettingsPartial  ServerSettingsResult = "partial"
	SettingsMissing  ServerSettingsResult = "missing"
	SettingsFailed   ServerSettingsResult = "failed"
)

// Schema documents ServerSettingsResult as its enum.
func (ServerSettingsResult) Schema(huma.Registry) *huma.Schema {
	return enumSchema(SettingsRestored, SettingsPartial, SettingsMissing, SettingsFailed)
}

// ServerSettingsArrayOutcome is what a settings restore did with one array.
type ServerSettingsArrayOutcome string

const (
	ArrayRelabelled ServerSettingsArrayOutcome = "relabelled"
	ArrayImported   ServerSettingsArrayOutcome = "imported"
	ArrayNotFound   ServerSettingsArrayOutcome = "not_found"
	ArrayFailed     ServerSettingsArrayOutcome = "failed"
)

// Schema documents ServerSettingsArrayOutcome as its enum.
func (ServerSettingsArrayOutcome) Schema(huma.Registry) *huma.Schema {
	return enumSchema(ArrayRelabelled, ArrayImported, ArrayNotFound, ArrayFailed)
}

// ServerSettingsArray is one array a settings restore relabelled, imported
// or did not find.
type ServerSettingsArray struct {
	Uuid    string                     `json:"uuid"`
	Label   string                     `json:"label"`
	Outcome ServerSettingsArrayOutcome `json:"outcome"`
	Error   string                     `json:"error"`
}

// ServerSettingsSection is the outcome of one restored section.
type ServerSettingsSection struct {
	Kind   BrowseServerSectionKind `json:"kind"`
	Result ServerSettingsResult    `json:"result" doc:"missing: the snapshot has no such section, and this server's stays as it is."`
	Error  string                  `json:"error"`
	Count  int                     `json:"count" doc:"Items written: arrays, keys, host settings sections, channels or backup jobs."`
	Kept   []string                `json:"kept" doc:"host_settings: the sections left as they are (network, and any this Live Extension does not restore)."`
	Arrays []ServerSettingsArray   `json:"arrays" doc:"arrays: what happened to each."`
}

// ServerSettingsRestore is the outcome of a settings restore (D15).
type ServerSettingsRestore struct {
	DestinationId int64                   `json:"destination_id"`
	SnapshotId    string                  `json:"snapshot_id"`
	ServerId      string                  `json:"server_id"`
	ServerName    string                  `json:"server_name"`
	CoreVersion   string                  `json:"core_version"`
	TakenAt       time.Time               `json:"taken_at"`
	Result        ServerSettingsResult    `json:"result" doc:"restored, partial (some sections failed) or failed."`
	Sections      []ServerSettingsSection `json:"sections"`
}

func validServerSection(k BrowseServerSectionKind) bool {
	return slices.Contains(serverSectionOrder, k)
}

// RestoreServerSettings reads a server snapshot's server.json through the
// runner's sandbox and replaces each picked section on this server (D15). A
// format from an older core is migrated forward; a newer one is refused with
// the update message (D17). One section failing does not stop the others.
func (s *Service) RestoreServerSettings(ctx context.Context, destID int64, req ServerSettingsRestoreRequest) (ServerSettingsRestore, error) {
	snapshotID := strings.TrimSpace(req.Snapshot)
	if !runfile.ValidSnapshotID(snapshotID) {
		return ServerSettingsRestore{}, invalid("invalid_snapshot", "snapshot id must be 6 to 64 hexadecimal characters")
	}
	picked := map[BrowseServerSectionKind]bool{}
	for _, k := range req.Sections {
		if !validServerSection(k) {
			return ServerSettingsRestore{}, invalid("invalid_section", "%q is not a server settings section", k)
		}
		picked[k] = true
	}
	if len(picked) == 0 {
		return ServerSettingsRestore{}, invalid("invalid_section", "pick at least one section")
	}
	row, err := s.destination(ctx, destID)
	if err != nil {
		return ServerSettingsRestore{}, err
	}
	if row.Kind != string(KindRestic) {
		return ServerSettingsRestore{}, invalid("invalid_destination", "only a restic destination can be restored")
	}
	if s.jobsService() != nil {
		return s.enqueueRestoreSettingsJob(ctx, destID, row, req)
	}
	return s.restoreServerSettingsDirect(ctx, destID, req)
}

func (s *Service) restoreServerSettingsDirect(ctx context.Context, destID int64, req ServerSettingsRestoreRequest) (ServerSettingsRestore, error) {
	snapshotID := strings.TrimSpace(req.Snapshot)
	if !runfile.ValidSnapshotID(snapshotID) {
		return ServerSettingsRestore{}, invalid("invalid_snapshot", "snapshot id must be 6 to 64 hexadecimal characters")
	}
	picked := map[BrowseServerSectionKind]bool{}
	for _, k := range req.Sections {
		if !validServerSection(k) {
			return ServerSettingsRestore{}, invalid("invalid_section", "%q is not a server settings section", k)
		}
		picked[k] = true
	}
	if len(picked) == 0 {
		return ServerSettingsRestore{}, invalid("invalid_section", "pick at least one section")
	}
	row, err := s.destination(ctx, destID)
	if err != nil {
		return ServerSettingsRestore{}, err
	}
	if row.Kind != string(KindRestic) {
		return ServerSettingsRestore{}, invalid("invalid_destination", "only a restic destination can be restored")
	}
	destSpec, _, err := s.destinationSpec(row)
	if err != nil {
		return ServerSettingsRestore{}, &BrowseUnreachableError{Msg: err.Error()}
	}
	s.mu.Lock()
	if s.goingDown {
		s.mu.Unlock()
		return ServerSettingsRestore{}, ErrShuttingDown
	}
	if s.activeRestore != 0 || s.settingsRestoreDest != 0 {
		s.mu.Unlock()
		return ServerSettingsRestore{}, fmt.Errorf("%w: a restore", ErrAlreadyRunning)
	}
	s.settingsRestoreDest = destID
	s.settingsRestoreName = row.Name
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.settingsRestoreDest = 0
		s.settingsRestoreName = ""
		s.mu.Unlock()
	}()

	unlock, lerr := s.lockDestinations(ctx, []int64{destID})
	if lerr != nil {
		return ServerSettingsRestore{}, lerr
	}
	defer unlock()

	raw, err := s.readSnapshotMetaFile(ctx, row, destSpec, snapshotID, runfile.MetaServerFile)
	if err != nil {
		return ServerSettingsRestore{}, err
	}
	snap, present, err := decodeServerSnapshot(raw)
	if err != nil {
		var nf *NewerFormatError
		if errors.As(err, &nf) {
			return ServerSettingsRestore{}, invalid("unsupported_snapshot_format", "%s", nf.Error())
		}
		return ServerSettingsRestore{}, invalid("invalid_snapshot", "%v", err)
	}
	out := s.restoreServerSections(ctx, snap, present, picked)
	out.DestinationId, out.SnapshotId = destID, snapshotID
	s.log.Info("server settings restored", "destination", row.Name, "snapshot", snapshotID,
		"server", snap.ServerName, "result", out.Result)
	return out, nil
}

// restoreServerSections writes each picked section of snap, in
// serverSectionOrder.
func (s *Service) restoreServerSections(ctx context.Context, snap ServerSnapshot, present, picked map[BrowseServerSectionKind]bool) ServerSettingsRestore {
	s.mu.Lock()
	t := s.settingsTargets
	s.mu.Unlock()
	out := ServerSettingsRestore{
		ServerId: snap.ServerID, ServerName: snap.ServerName, CoreVersion: snap.CoreVersion,
		TakenAt: snap.TakenAt.UTC(), Sections: []ServerSettingsSection{},
	}
	failed := 0
	for _, kind := range serverSectionOrder {
		if !picked[kind] {
			continue
		}
		sec := ServerSettingsSection{Kind: kind, Result: SettingsRestored, Kept: []string{}, Arrays: []ServerSettingsArray{}}
		if !present[kind] {
			sec.Result = SettingsMissing
			out.Sections = append(out.Sections, sec)
			continue
		}
		var err error
		unavailable := errors.New("this server cannot restore this section")
		switch kind {
		case BrowseSectionArrays:
			if t.Arrays == nil {
				err = unavailable
				break
			}
			sec.Arrays = t.Arrays(ctx, snap.Arrays)
			for _, a := range sec.Arrays {
				switch a.Outcome {
				case ArrayRelabelled, ArrayImported:
					sec.Count++
				case ArrayFailed:
					sec.Result = SettingsPartial
				}
			}
		case BrowseSectionSSHKeys:
			if t.SSHKeys == nil {
				err = unavailable
				break
			}
			if err = t.SSHKeys(ctx, snap.SSHKeys); err == nil {
				sec.Count = len(snap.SSHKeys.Keys)
			}
		case BrowseSectionHostSettings:
			if t.HostSettings == nil {
				err = unavailable
				break
			}
			var restored, kept []string
			if restored, kept, err = t.HostSettings(ctx, snap.HostSettings); err == nil {
				sec.Count = len(restored)
				if kept != nil {
					sec.Kept = kept
				}
			}
		case BrowseSectionNotifications:
			if t.Notifications == nil {
				err = unavailable
				break
			}
			if err = t.Notifications(ctx, snap.Notifications); err == nil {
				sec.Count = len(snap.Notifications)
			}
		case BrowseSectionBackups:
			if err = s.restoreBackupsSection(ctx, snap.Backups); err == nil {
				sec.Count = len(snap.Backups.Jobs)
			}
		}
		if err != nil {
			sec.Result, sec.Error = SettingsFailed, err.Error()
			s.log.Warn("server settings section not restored", "section", kind, "error", err)
		}
		if sec.Result != SettingsRestored && sec.Result != SettingsMissing {
			failed++
		}
		out.Sections = append(out.Sections, sec)
	}
	switch {
	case failed == 0:
		out.Result = SettingsRestored
	case failed == len(out.Sections):
		out.Result = SettingsFailed
	default:
		out.Result = SettingsPartial
	}
	return out
}

// destLocation is what makes two destinations the same place: a restic
// repository, or an s3 bucket and prefix at an endpoint.
func destLocation(kind DestinationKind, cfg destConfig) string {
	switch {
	case kind == KindRestic && cfg.Restic != nil:
		return "restic\x00" + cfg.Restic.Repository
	case kind == KindS3 && cfg.S3 != nil:
		return "s3\x00" + strings.TrimRight(cfg.S3.Endpoint, "/") + "\x00" + cfg.S3.Bucket + "\x00" + cfg.S3.Prefix
	}
	return ""
}

// restoreBackupsSection replaces the backup jobs, the ignored stacks and the
// backup settings with the snapshot's. Its destinations are written so the
// jobs can name them: one at the same location as a destination here
// updates that destination in place (it keeps its id, so a restore reading
// from it goes on); any other is added, under its name or, when a
// destination elsewhere has that name, "<name>-restored". Destinations here
// that the snapshot does not name stay. A destination's recovery kit stays
// confirmed when it was on the old server (D15).
func (s *Service) restoreBackupsSection(ctx context.Context, b ServerSnapshotBackups) error {
	s.mu.Lock()
	busy := len(s.running) > 0
	s.mu.Unlock()
	if busy {
		return fmt.Errorf("%w: a backup is running; restore the backups section when it ends", ErrAlreadyRunning)
	}

	type plannedDest struct {
		snapName  string
		name      string
		kind      DestinationKind
		cfg       string
		sealed    []byte
		keep      Keep
		delRem    bool
		confirmed bool
		id        int64 // 0: insert
	}
	existing, err := s.q.ListBackupDestinations(ctx)
	if err != nil {
		return err
	}
	byLocation := map[string]store.BackupDestination{}
	taken := map[string]int64{}
	for _, r := range existing {
		byLocation[destLocation(DestinationKind(r.Kind), parseDestConfig(r))] = r
		taken[r.Name] = r.ID
	}
	var plan []plannedDest
	seenSnap := map[string]bool{}
	for _, sd := range b.Destinations {
		if seenSnap[sd.Name] {
			return invalid("invalid_snapshot", "destination %q is listed twice", sd.Name)
		}
		seenSnap[sd.Name] = true
		name, err := cleanName(sd.Name)
		if err != nil {
			return err
		}
		in := DestinationInput{Name: name, Kind: sd.Kind, DeleteRemoved: sd.DeleteRemoved, Keep: sd.Keep}
		switch sd.Kind {
		case KindS3:
			if sd.S3 == nil {
				return invalid("invalid_snapshot", "destination %q has no s3 settings", sd.Name)
			}
			in.S3 = &S3Input{Endpoint: sd.S3.Endpoint, Region: sd.S3.Region, Bucket: sd.S3.Bucket, Prefix: sd.S3.Prefix,
				AccessKeyId: sd.S3.AccessKeyID, SecretAccessKey: sd.S3.SecretAccessKey}
		case KindRestic:
			if sd.Restic == nil {
				return invalid("invalid_snapshot", "destination %q has no restic settings", sd.Name)
			}
			env := sd.Restic.Env
			if env == nil {
				env = map[string]string{}
			}
			in.Restic = &ResticInput{Intent: IntentExisting, Repository: sd.Restic.Repository,
				Password: sd.Restic.Password, Env: &env}
		default:
			return invalid("invalid_snapshot", "destination %q is a %s destination, which this Live Extension no longer supports", sd.Name, sd.Kind)
		}
		cfg, sec, err := buildDestination(in, nil)
		if err != nil {
			return fmt.Errorf("destination %q: %w", sd.Name, err)
		}
		if cfg.Restic != nil {
			cfg.Restic.Init = sd.Restic.Init
		}
		sealed, err := s.seal(sec)
		if err != nil {
			return fmt.Errorf("encrypt the secrets of destination %q: %w", sd.Name, err)
		}
		cfgJSON, _ := json.Marshal(cfg)
		p := plannedDest{snapName: sd.Name, name: name, kind: sd.Kind, cfg: string(cfgJSON), sealed: sealed,
			keep: sd.Keep, delRem: sd.DeleteRemoved && sd.Kind != KindRestic, confirmed: sd.PasswordConfirmed}
		if match, ok := byLocation[destLocation(sd.Kind, cfg)]; ok {
			p.id = match.ID
			p.confirmed = p.confirmed || match.PasswordConfirmedAt != nil
			if other, ok := taken[name]; ok && other != match.ID {
				p.name = match.Name
			}
			delete(taken, match.Name)
			taken[p.name] = match.ID
		} else {
			if _, ok := taken[name]; ok {
				p.name = name + "-restored"
				for n := 2; taken[p.name] != 0; n++ {
					p.name = fmt.Sprintf("%s-restored%d", name, n)
				}
			}
			taken[p.name] = -1
		}
		plan = append(plan, p)
	}

	type plannedJob struct {
		in      ServerSnapshotJob
		name    string
		sched   string
		bw      string
		hc      string
		sources []store.InsertBackupSourceParams
	}
	jobs := make([]plannedJob, 0, len(b.Jobs))
	for _, j := range b.Jobs {
		name, err := cleanName(j.Name)
		if err != nil {
			return err
		}
		sched, err := cleanSchedule(j.Schedule)
		if err != nil {
			return fmt.Errorf("backup %q: %w", j.Name, err)
		}
		bw, err := cleanBwlimit(j.Bwlimit)
		if err != nil {
			return fmt.Errorf("backup %q: %w", j.Name, err)
		}
		hc, err := cleanHealthcheck(j.HealthcheckURL)
		if err != nil {
			return fmt.Errorf("backup %q: %w", j.Name, err)
		}
		sources, err := cleanSourcesOn(j.Sources, false)
		if err != nil {
			return fmt.Errorf("backup %q: %w", j.Name, err)
		}
		for _, d := range j.Destinations {
			if !seenSnap[d] {
				return invalid("invalid_snapshot", "backup %q copies to %q, which the snapshot does not hold", j.Name, d)
			}
		}
		jobs = append(jobs, plannedJob{in: j, name: name, sched: sched, bw: bw, hc: hc, sources: sources})
	}
	if err := checkSettings(b.Settings); err != nil {
		return err
	}

	oldJobs, err := s.q.ListBackups(ctx)
	if err != nil {
		return err
	}
	now := s.now().UnixMilli()
	err = s.st.Tx(ctx, func(q *store.Queries) error {
		for _, j := range oldJobs {
			if err := q.DeleteBackup(ctx, j.ID); err != nil {
				return err
			}
		}
		ids := map[string]int64{}
		for _, p := range plan {
			var confirmedAt *int64
			if p.confirmed && p.kind == KindRestic {
				confirmedAt = &now
			}
			if p.id == 0 {
				id, err := q.InsertBackupDestination(ctx, store.InsertBackupDestinationParams{
					Name: p.name, Kind: string(p.kind), Config: p.cfg, DeleteRemoved: p.delRem,
					KeepDaily: int64(p.keep.Daily), KeepWeekly: int64(p.keep.Weekly),
					KeepMonthly: int64(p.keep.Monthly), KeepYearly: int64(p.keep.Yearly),
					Secret: p.sealed, PasswordConfirmedAt: confirmedAt, CreatedAt: now, UpdatedAt: now,
				})
				if err != nil {
					return fmt.Errorf("add destination %q: %w", p.name, err)
				}
				ids[p.snapName] = id
				continue
			}
			if err := q.UpdateBackupDestination(ctx, store.UpdateBackupDestinationParams{
				Name: p.name, Config: p.cfg, DeleteRemoved: p.delRem,
				KeepDaily: int64(p.keep.Daily), KeepWeekly: int64(p.keep.Weekly),
				KeepMonthly: int64(p.keep.Monthly), KeepYearly: int64(p.keep.Yearly),
				Secret: p.sealed, UpdatedAt: now, ID: p.id,
			}); err != nil {
				return fmt.Errorf("update destination %q: %w", p.name, err)
			}
			if confirmedAt != nil {
				if err := q.ConfirmBackupDestinationPassword(ctx, store.ConfirmBackupDestinationPasswordParams{
					PasswordConfirmedAt: confirmedAt, UpdatedAt: now, ID: p.id,
				}); err != nil {
					return err
				}
			}
			ids[p.snapName] = p.id
		}
		for _, j := range jobs {
			id, err := q.InsertBackup(ctx, store.InsertBackupParams{
				Name: j.name, Enabled: j.in.Enabled, Schedule: j.sched, Bwlimit: j.bw,
				Transfers: int64(j.in.Transfers), HealthcheckUrl: j.hc, CreatedAt: now, UpdatedAt: now,
			})
			if err != nil {
				return fmt.Errorf("add backup %q: %w", j.name, err)
			}
			if err := replaceSources(ctx, q, id, j.sources); err != nil {
				return err
			}
			dests := make([]int64, 0, len(j.in.Destinations))
			for _, d := range j.in.Destinations {
				dests = append(dests, ids[d])
			}
			if err := replaceTargets(ctx, q, id, dests); err != nil {
				return err
			}
		}
		ignored, err := q.ListIgnoredBackupStacks(ctx)
		if err != nil {
			return err
		}
		for _, r := range ignored {
			if err := q.DeleteIgnoredBackupStack(ctx, r.Stack); err != nil {
				return err
			}
		}
		for _, st := range b.IgnoredStacks {
			if err := q.InsertIgnoredBackupStack(ctx, store.InsertIgnoredBackupStackParams{Stack: st, IgnoredAt: now}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if _, err := s.SetSettings(ctx, b.Settings); err != nil {
		return err
	}
	for _, j := range oldJobs {
		s.resolve(ctx, problemKey(j.ID))
		s.resolve(ctx, staleKey(j.ID))
	}
	s.reschedule(ctx)
	return nil
}

type settingsRestoreIn struct {
	Id   int64 `path:"id"`
	Body ServerSettingsRestoreRequest
}

type settingsRestoreOut struct{ Body ServerSettingsRestore }

func (h *HTTP) registerSettingsRestore(a httpx.APIs, tags []string) {
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "restoreServerSettings", Method: http.MethodPost,
		Path: "/backup-destinations/{id}/restore-settings", Tags: tags,
		Summary: "Restore picked sections of a server snapshot onto this server.",
		Description: "Reads the snapshot's server.json through the runner's sandbox; each picked section replaces what is on this server, in the order arrays, ssh_keys, host_settings, notifications, backups. " +
			"Restored destinations keep their recovery kit confirmed. A section that fails does not stop the others. " +
			"Errors: `400 invalid_snapshot`, `400 invalid_section`, `400 unsupported_snapshot_format`, `404 unknown_destination`, `404 unknown_snapshot`, `409 already_running`, `502 destination_unreachable`.",
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusBadGateway},
	}, h.restoreServerSettings)
}

func (h *HTTP) restoreServerSettings(ctx context.Context, in *settingsRestoreIn) (*settingsRestoreOut, error) {
	v, err := h.svc.RestoreServerSettings(ctx, in.Id, in.Body)
	if err != nil {
		return nil, problem(err)
	}
	return &settingsRestoreOut{Body: v}, nil
}

const restoreMetaTimeout = 2 * time.Minute

// readSnapshotMetaFile reads one metadata file (runfile.MetaStackFile or
// runfile.MetaServerFile) of a snapshot inside the runner's sandbox.
func (s *Service) readSnapshotMetaFile(ctx context.Context, row store.BackupDestination, d runfile.Destination, snapshotID, file string) ([]byte, error) {
	out, err := s.runShort(ctx, shortRun{
		kind: "restore-meta", desc: "Homelab backup restore metadata: " + row.Name, dest: d,
		spec:    runfile.Spec{Mode: runfile.ModeRestoreMeta, Restore: &runfile.RestoreSpec{Snapshot: snapshotID, MetaFile: file}},
		timeout: restoreMetaTimeout, stopOnCancel: true,
	})
	if err != nil {
		return nil, err
	}
	if out.readErr != nil {
		msg := "reading snapshot metadata left no result"
		if out.runErr != nil {
			msg = "reading snapshot metadata failed: " + out.runErr.Error()
		}
		return nil, &BrowseUnreachableError{Msg: msg}
	}
	st := out.state
	if st.Restore == nil {
		msg := st.Error
		if msg == "" {
			msg = "reading snapshot metadata left no result"
		}
		return nil, &BrowseUnreachableError{Msg: msg}
	}
	if st.Restore.Status != runfile.StatusOK {
		return nil, resticStatusError(st.Restore.Status, st.Restore.Error, resticErrOpts{
			fallback:     "could not restore from the backup repository",
			notFoundCode: "unknown_snapshot",
		})
	}
	if out.metaErr != nil {
		return nil, fmt.Errorf("read restored %s: %w", path.Base(file), out.metaErr)
	}
	return out.meta, nil
}
