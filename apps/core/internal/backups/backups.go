package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/storage"
	"homelab-ngx.com/core/internal/store"
)

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// pathDenied are host directories a custom source may not be or sit under:
// kernel and runtime filesystems, and the nix store.
var pathDenied = []string{"/proc", "/sys", "/dev", "/run", "/nix", "/tmp"}

// recentWindow is how far back a backup's recent_runs go: the strip's 14 local
// days, plus one so the oldest day is whole in any time zone.
const recentWindow = 15 * 24 * time.Hour

// foldersTTL is how long the stacks' recommended folders are reused; reading
// them asks systemd about every stack.
const foldersTTL = 10 * time.Second

type folderCache struct {
	at   time.Time
	list []StackFolders
}

// stackFolders returns every stack's recommended folders, a few seconds old
// at most.
func (s *Service) stackFolders(ctx context.Context) []StackFolders {
	if s.stacks == nil {
		return nil
	}
	s.mu.Lock()
	c := s.folders
	s.mu.Unlock()
	if c != nil && s.now().Sub(c.at) < foldersTTL {
		return c.list
	}
	list, err := s.stacks.BackupFolders(ctx)
	if err != nil {
		s.log.Warn("read the stacks' recommended folders", "error", err)
		if c != nil {
			return c.list
		}
		return nil
	}
	s.mu.Lock()
	s.folders = &folderCache{at: s.now(), list: list}
	s.mu.Unlock()
	return list
}

func findStack(all []StackFolders, stack string) (StackFolders, bool) {
	for _, sf := range all {
		if sf.Stack == stack {
			return sf, true
		}
	}
	return StackFolders{}, false
}

func cleanSkipFolders(in []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		k := strings.TrimSpace(raw)
		if k == "" || hasControl(k) {
			return nil, invalid("invalid_source", "skip_folders entries must be non-empty directory keys")
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out, nil
}

func cleanExcludes(in []Exclude) ([]Exclude, error) {
	out := make([]Exclude, 0, len(in))
	for _, e := range in {
		p := strings.TrimSpace(e.Pattern)
		if err := stacks.ValidBackupPattern(p); err != nil {
			return nil, invalid("invalid_pattern", "skip pattern %q: %s", e.Pattern, err)
		}
		reason := strings.TrimSpace(e.Reason)
		if len(reason) > 300 || hasControl(reason) {
			return nil, invalid("invalid_pattern", "the reason for %q is one line of at most 300 characters", p)
		}
		out = append(out, Exclude{Pattern: p, Reason: reason})
	}
	return out, nil
}

// cleanSources validates a backup's sources and returns them as rows.
func cleanSources(in []SourceInput) ([]store.InsertBackupSourceParams, error) {
	return cleanSourcesOn(in, true)
}

// cleanSourcesOn checks in; statPaths also requires a custom path to be a
// folder on this host now, which a restore leaves out (its folder can come
// back with an array or a later restore).
func cleanSourcesOn(in []SourceInput, statPaths bool) ([]store.InsertBackupSourceParams, error) {
	seen := map[string]bool{}
	out := make([]store.InsertBackupSourceParams, 0, len(in))
	for i, src := range in {
		row := store.InsertBackupSourceParams{
			Kind: string(src.Kind), SkipFolders: "[]", Excludes: "[]", Position: int64(i),
		}
		switch src.Kind {
		case SourceStack:
			st := strings.TrimSpace(src.Stack)
			if st == "" || hasControl(st) {
				return nil, invalid("invalid_source", "a stack source names the stack")
			}
			skips, err := cleanSkipFolders(src.SkipFolders)
			if err != nil {
				return nil, err
			}
			b, _ := json.Marshal(skips)
			row.Stack, row.SkipFolders, row.SizeOnly = st, string(b), src.SizeOnly
		case SourcePath:
			p := storage.Canonical(filepath.Clean(strings.TrimSpace(src.Path)))
			if !filepath.IsAbs(p) || p == "/" || hasControl(p) {
				return nil, invalid("invalid_path", "%q is not an absolute directory path", src.Path)
			}
			for _, d := range pathDenied {
				if p == d || strings.HasPrefix(p, d+"/") {
					return nil, invalid("invalid_path", "%s cannot be backed up: it is under %s", p, d)
				}
			}
			if fi, err := os.Stat(p); statPaths && (err != nil || !fi.IsDir()) {
				return nil, invalid("invalid_path", "%s is not a directory on this host", p)
			}
			row.Path, row.SizeOnly = p, src.SizeOnly
			if src.RemotePath != nil {
				rp := strings.Trim(strings.TrimSpace(*src.RemotePath), "/")
				if hasControl(rp) || strings.Contains("/"+rp+"/", "/../") {
					return nil, invalid("invalid_remote_path", "%q is not a directory at the destination", *src.RemotePath)
				}
				row.RemotePath = &rp
			}
		case SourceServer:
		default:
			return nil, invalid("invalid_source", "a source's kind is stack, path or server")
		}
		key := row.Kind + "\x00" + row.Stack + "\x00" + row.Path
		if seen[key] {
			return nil, invalid("invalid_source", "the same source is listed twice")
		}
		seen[key] = true
		if src.Kind != SourceServer {
			ex, err := cleanExcludes(src.Excludes)
			if err != nil {
				return nil, err
			}
			b, _ := json.Marshal(ex)
			row.Excludes = string(b)
		}
		out = append(out, row)
	}
	return out, nil
}

func cleanSchedule(spec string) (string, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", nil
	}
	if len(strings.Fields(spec)) != 5 {
		return "", invalid("invalid_schedule", "the schedule is a 5-field cron expression, e.g. 0 4 * * *")
	}
	if _, err := cron.ParseStandard(spec); err != nil {
		return "", invalid("invalid_schedule", "invalid cron %q: %s", spec, err)
	}
	return spec, nil
}

func cleanBwlimit(v string) (string, error) {
	v = strings.ToUpper(strings.TrimSpace(v))
	if v != "" && !bwlimitRE.MatchString(v) {
		return "", invalid("invalid_bwlimit", "the upload limit is a number with an optional K, M or G, e.g. 4M")
	}
	return v, nil
}

// cleanHealthcheck accepts a ping URL, or a bare Healthchecks.io check id.
func cleanHealthcheck(v string) (string, error) {
	v = strings.TrimSuffix(strings.TrimSpace(v), "/")
	if v == "" {
		return "", nil
	}
	if uuidRE.MatchString(v) {
		return "https://hc-ping.com/" + strings.ToLower(v), nil
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", invalid("invalid_healthcheck", "the healthcheck is a ping URL or a Healthchecks.io check id")
	}
	return v, nil
}

func (s *Service) backupRow(ctx context.Context, id int64) (store.Backup, error) {
	row, err := s.q.GetBackup(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return row, fmt.Errorf("%w: %d", ErrUnknownBackup, id)
	}
	return row, err
}

// checkDestinations confirms every id names a destination, once.
func (s *Service) checkDestinations(ctx context.Context, ids []int64) error {
	seen := map[int64]bool{}
	for _, id := range ids {
		if seen[id] {
			return invalid("invalid_destination", "the same destination is listed twice")
		}
		seen[id] = true
		if _, err := s.destination(ctx, id); err != nil {
			if errors.Is(err, ErrUnknownDestination) {
				return invalid("invalid_destination", "there is no destination %d", id)
			}
			return err
		}
	}
	return nil
}

func replaceSources(ctx context.Context, q *store.Queries, id int64, rows []store.InsertBackupSourceParams) error {
	if err := q.DeleteBackupSources(ctx, id); err != nil {
		return err
	}
	for _, r := range rows {
		r.BackupID = id
		if err := q.InsertBackupSource(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

func replaceTargets(ctx context.Context, q *store.Queries, id int64, dests []int64) error {
	if err := q.DeleteBackupTargets(ctx, id); err != nil {
		return err
	}
	for i, d := range dests {
		if err := q.InsertBackupTarget(ctx, store.InsertBackupTargetParams{BackupID: id, DestinationID: d, Position: int64(i)}); err != nil {
			return err
		}
	}
	return nil
}

// Create stores a new backup.
func (s *Service) Create(ctx context.Context, in BackupInput) (Backup, error) {
	name, err := cleanName(in.Name)
	if err != nil {
		return Backup{}, err
	}
	schedule, err := cleanSchedule(in.Schedule)
	if err != nil {
		return Backup{}, err
	}
	bw, err := cleanBwlimit(in.Bwlimit)
	if err != nil {
		return Backup{}, err
	}
	hc, err := cleanHealthcheck(in.HealthcheckUrl)
	if err != nil {
		return Backup{}, err
	}
	sources, err := cleanSources(in.Sources)
	if err != nil {
		return Backup{}, err
	}
	if err := s.checkDestinations(ctx, in.DestinationIds); err != nil {
		return Backup{}, err
	}
	now := s.now().UnixMilli()
	var id int64
	err = s.st.Tx(ctx, func(q *store.Queries) error {
		var err error
		id, err = q.InsertBackup(ctx, store.InsertBackupParams{
			Name: name, Enabled: in.Enabled == nil || *in.Enabled, Schedule: schedule, Bwlimit: bw,
			Transfers: int64(in.Transfers), HealthcheckUrl: hc, CreatedAt: now, UpdatedAt: now,
		})
		if err != nil {
			return err
		}
		if err := replaceSources(ctx, q, id, sources); err != nil {
			return err
		}
		return replaceTargets(ctx, q, id, in.DestinationIds)
	})
	if isUnique(err) {
		return Backup{}, fmt.Errorf("%w: %q", ErrNameTaken, name)
	}
	if err != nil {
		return Backup{}, err
	}
	s.log.Info("backup created", "backup", name)
	s.reschedule(ctx)
	return s.Get(ctx, id)
}

// Update changes a backup; absent members stay as they are.
func (s *Service) Update(ctx context.Context, id int64, p BackupPatch) (Backup, error) {
	row, err := s.backupRow(ctx, id)
	if err != nil {
		return Backup{}, err
	}
	if p.Name != nil {
		if row.Name, err = cleanName(*p.Name); err != nil {
			return Backup{}, err
		}
	}
	if p.Enabled != nil {
		row.Enabled = *p.Enabled
	}
	if p.Schedule != nil {
		if row.Schedule, err = cleanSchedule(*p.Schedule); err != nil {
			return Backup{}, err
		}
	}
	if p.Bwlimit != nil {
		if row.Bwlimit, err = cleanBwlimit(*p.Bwlimit); err != nil {
			return Backup{}, err
		}
	}
	if p.Transfers != nil {
		row.Transfers = int64(*p.Transfers)
	}
	if p.HealthcheckUrl != nil {
		if row.HealthcheckUrl, err = cleanHealthcheck(*p.HealthcheckUrl); err != nil {
			return Backup{}, err
		}
	}
	var sources []store.InsertBackupSourceParams
	if p.Sources != nil {
		if sources, err = cleanSources(*p.Sources); err != nil {
			return Backup{}, err
		}
	}
	if p.DestinationIds != nil {
		if err := s.checkDestinations(ctx, *p.DestinationIds); err != nil {
			return Backup{}, err
		}
	}
	err = s.st.Tx(ctx, func(q *store.Queries) error {
		if err := q.UpdateBackup(ctx, store.UpdateBackupParams{
			Name: row.Name, Enabled: row.Enabled, Schedule: row.Schedule, Bwlimit: row.Bwlimit,
			Transfers: row.Transfers, HealthcheckUrl: row.HealthcheckUrl, UpdatedAt: s.now().UnixMilli(), ID: id,
		}); err != nil {
			return err
		}
		if p.Sources != nil {
			if err := replaceSources(ctx, q, id, sources); err != nil {
				return err
			}
		}
		if p.DestinationIds != nil {
			return replaceTargets(ctx, q, id, *p.DestinationIds)
		}
		return nil
	})
	if isUnique(err) {
		return Backup{}, fmt.Errorf("%w: %q", ErrNameTaken, row.Name)
	}
	if err != nil {
		return Backup{}, err
	}
	s.reschedule(ctx)
	if !row.Enabled || row.Schedule == "" {
		// Nothing checks an unscheduled backup for staleness again.
		s.resolve(ctx, staleKey(id))
	}
	return s.Get(ctx, id)
}

// Delete removes a backup. Its runs stay in the history under its name.
func (s *Service) Delete(ctx context.Context, id int64) error {
	row, err := s.backupRow(ctx, id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	_, busy := s.running[id]
	s.mu.Unlock()
	if busy {
		return fmt.Errorf("%w: %s", ErrAlreadyRunning, row.Name)
	}
	if err := s.q.DeleteBackup(ctx, id); err != nil {
		return err
	}
	s.log.Info("backup deleted", "backup", row.Name)
	s.reschedule(ctx)
	s.resolve(ctx, problemKey(id))
	s.resolve(ctx, staleKey(id))
	return nil
}

func (s *Service) resolve(ctx context.Context, key string) {
	if s.notify == nil {
		return
	}
	if _, err := s.notify.Resolve(ctx, key); err != nil {
		s.log.Warn("failed to resolve a backup problem", "key", key, "error", err)
	}
}

func parseExcludes(raw string) []Exclude {
	out := []Exclude{}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func parseSkipFolders(raw string) []string {
	out := []string{}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

// serverLabel names the built-in server source.
const serverLabel = "Server"

// sourceView resolves a stored source against the stacks as they are now.
func (s *Service) sourceView(row store.BackupSource, stacks []StackFolders) Source {
	src := Source{
		Kind: SourceKind(row.Kind), Stack: row.Stack, SkipFolders: parseSkipFolders(row.SkipFolders),
		Path: row.Path, RemotePath: row.RemotePath, Excludes: parseExcludes(row.Excludes),
		SizeOnly: row.SizeOnly, Folders: []SourceFolder{},
	}
	switch src.Kind {
	case SourceServer:
		src.Label = serverLabel
	case SourcePath:
		src.Label, src.HostPath = row.Path, row.Path
		if fi, err := os.Stat(row.Path); err != nil || !fi.IsDir() {
			src.Problem = "this directory does not exist on the host"
		}
	case SourceStack:
		src.Label = row.Stack
		sf, ok := findStack(stacks, row.Stack)
		if !ok {
			src.Problem = "the stack " + row.Stack + " is not installed"
			break
		}
		for _, f := range sf.Folders {
			ex := f.Excludes
			if ex == nil {
				ex = []Exclude{}
			}
			src.Folders = append(src.Folders, SourceFolder{
				Key:      f.Key,
				Label:    f.Label,
				HostPath: f.HostPath,
				Skipped:  slices.Contains(src.SkipFolders, f.Key),
				Excludes: ex,
				Problem:  f.Problem,
			})
		}
	}
	return src
}

func runView(r store.BackupRun) BackupRun {
	return BackupRun{
		Id: r.ID, BackupId: r.BackupID, BackupName: r.BackupName, Trigger: BackupRunTrigger(r.Trigger),
		StartedAt: ms(r.StartedAt), FinishedAt: msPtr(r.FinishedAt), Result: BackupRunResult(r.Result),
		Error: r.Error, Files: r.Files, Bytes: r.Bytes,
	}
}

// List returns every backup with its sources, destinations and latest run.
func (s *Service) List(ctx context.Context) ([]Backup, error) {
	rows, err := s.q.ListBackups(ctx)
	if err != nil {
		return nil, err
	}
	sources, err := s.q.ListBackupSources(ctx)
	if err != nil {
		return nil, err
	}
	targets, err := s.q.ListBackupTargets(ctx)
	if err != nil {
		return nil, err
	}
	dests, err := s.q.ListBackupDestinations(ctx)
	if err != nil {
		return nil, err
	}
	destByID := make(map[int64]store.BackupDestination, len(dests))
	for _, d := range dests {
		destByID[d.ID] = d
	}
	last, err := s.q.LastBackupRuns(ctx)
	if err != nil {
		return nil, err
	}
	lastRun := map[int64]store.BackupRun{}
	for _, r := range last {
		if r.BackupID != nil {
			lastRun[*r.BackupID] = r
		}
	}
	succ, err := s.q.LastSuccessfulBackupRuns(ctx)
	if err != nil {
		return nil, err
	}
	lastOK := map[int64]*int64{}
	for _, r := range succ {
		if r.BackupID != nil {
			lastOK[*r.BackupID] = r.FinishedAt
		}
	}
	recent, err := s.q.RecentBackupRuns(ctx, s.now().Add(-recentWindow).UnixMilli())
	if err != nil {
		return nil, err
	}
	recentRuns := map[int64][]BackupRun{}
	for _, r := range recent {
		recentRuns[*r.BackupID] = append(recentRuns[*r.BackupID], runView(r))
	}
	stale, _ := s.staleness(ctx, rows)
	overdue := map[int64]bool{}
	for _, b := range stale {
		overdue[b.ID] = true
	}
	folders := s.stackFolders(ctx)
	now := s.now()
	s.mu.Lock()
	previewing := maps.Clone(s.previewing)
	s.mu.Unlock()
	previewIDs, err := s.q.ListBackupPreviewIDs(ctx)
	if err != nil {
		return nil, err
	}
	hasPreview := map[int64]bool{}
	for _, id := range previewIDs {
		hasPreview[id] = true
	}
	out := make([]Backup, 0, len(rows))
	for _, row := range rows {
		b := Backup{
			Id: row.ID, Name: row.Name, Enabled: row.Enabled, Schedule: row.Schedule, Bwlimit: row.Bwlimit,
			Transfers: int(row.Transfers), HealthcheckUrl: row.HealthcheckUrl,
			Sources: []Source{}, Destinations: []DestinationRef{}, RecentRuns: recentRuns[row.ID],
			LastSuccess: msPtr(lastOK[row.ID]), Overdue: overdue[row.ID],
			CreatedAt: ms(row.CreatedAt), UpdatedAt: ms(row.UpdatedAt),
		}
		if b.RecentRuns == nil {
			b.RecentRuns = []BackupRun{}
		}
		for _, src := range sources {
			if src.BackupID == row.ID {
				b.Sources = append(b.Sources, s.sourceView(src, folders))
			}
		}
		for _, t := range targets {
			if d, ok := destByID[t.DestinationID]; ok && t.BackupID == row.ID {
				b.Destinations = append(b.Destinations, DestinationRef{
					Id: d.ID, Name: d.Name, Kind: DestinationKind(d.Kind), Ready: destinationReady(d),
				})
			}
		}
		if r, ok := lastRun[row.ID]; ok {
			v := runView(r)
			b.LastRun, b.Running = &v, r.Result == ResultRunning
		}
		b.Previewing, b.HasPreview = previewing[row.ID], hasPreview[row.ID]
		if row.Enabled && row.Schedule != "" {
			if sched, err := cron.ParseStandard(row.Schedule); err == nil {
				n := sched.Next(now)
				b.NextRun = &n
			}
		}
		out = append(out, b)
	}
	return out, nil
}

// Get returns one backup.
func (s *Service) Get(ctx context.Context, id int64) (Backup, error) {
	all, err := s.List(ctx)
	if err != nil {
		return Backup{}, err
	}
	for _, b := range all {
		if b.Id == id {
			return b, nil
		}
	}
	return Backup{}, fmt.Errorf("%w: %d", ErrUnknownBackup, id)
}

// Runs returns the run history of one backup, newest first.
func (s *Service) Runs(ctx context.Context, id int64, limit int) ([]BackupRun, error) {
	if _, err := s.backupRow(ctx, id); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.q.ListBackupRuns(ctx, store.ListBackupRunsParams{BackupID: &id, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]BackupRun, 0, len(rows))
	for _, r := range rows {
		out = append(out, runView(r))
	}
	return out, nil
}

// Logs returns the last journal lines of the backup's unit.
func (s *Service) Logs(ctx context.Context, id int64) (string, error) {
	if _, err := s.backupRow(ctx, id); err != nil {
		return "", err
	}
	return s.sd.JournalTail(ctx, unitName(id), 200), nil
}

// Coverage lists every installed stack and its recommended folders with the
// enabled backups that include them and have somewhere to copy to. A stack is
// covered when a stack source for it exists, even if individual folders are
// skipped.
func (s *Service) Coverage(ctx context.Context) (Coverage, error) {
	stackCov, folderCov, err := s.coverageMaps(ctx)
	if err != nil {
		return Coverage{}, err
	}
	ignored, err := s.ignoredSet(ctx)
	if err != nil {
		return Coverage{}, err
	}
	out := Coverage{Stacks: []StackCoverage{}, Warn: s.settingsOrDefault(ctx).WarnUncovered}
	for _, sf := range s.stackFolders(ctx) {
		sc := StackCoverage{
			Stack: sf.Stack, Running: sf.Running, Prepare: sf.Prepare,
			CoveredBy: stackCov[sf.Stack], Ignored: ignored[sf.Stack], Folders: []FolderCoverage{},
		}
		if sc.CoveredBy == nil {
			sc.CoveredBy = []string{}
		}
		for _, f := range sf.Folders {
			fc := FolderCoverage{
				Key: f.Key, Label: f.Label, HostPath: f.HostPath, Excludes: f.Excludes, Problem: f.Problem,
				CoveredBy: folderCov[sf.Stack+"\x00"+f.Key],
			}
			if fc.Excludes == nil {
				fc.Excludes = []Exclude{}
			}
			if fc.CoveredBy == nil {
				fc.CoveredBy = []string{}
			}
			sc.Folders = append(sc.Folders, fc)
		}
		if sf.Running && !sc.Ignored && len(sc.CoveredBy) == 0 {
			out.Uncovered++
		}
		out.Stacks = append(out.Stacks, sc)
	}
	return out, nil
}

func (s *Service) ignoredSet(ctx context.Context) (map[string]bool, error) {
	rows, err := s.q.ListIgnoredBackupStacks(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(rows))
	for _, r := range rows {
		out[r.Stack] = true
	}
	return out, nil
}

// IgnoreStack permanently suppresses "Not backed up" warnings and
// notifications for one stack.
func (s *Service) IgnoreStack(ctx context.Context, stack string) error {
	stack = strings.TrimSpace(stack)
	if stack == "" {
		return invalid("invalid_stack", "stack is required")
	}
	return s.q.InsertIgnoredBackupStack(ctx, store.InsertIgnoredBackupStackParams{
		Stack: stack, IgnoredAt: s.now().UnixMilli(),
	})
}

// UnignoreStack restores "Not backed up" warnings for a previously ignored
// stack.
func (s *Service) UnignoreStack(ctx context.Context, stack string) error {
	stack = strings.TrimSpace(stack)
	if stack == "" {
		return invalid("invalid_stack", "stack is required")
	}
	return s.q.DeleteIgnoredBackupStack(ctx, stack)
}

// coverageMaps returns:
//   - byStack: stack -> names of enabled backups with a destination that have a stack source for it;
//   - byFolder: "stack\x00folder" -> names of those backups that do not skip that folder.
func (s *Service) coverageMaps(ctx context.Context) (byStack, byFolder map[string][]string, err error) {
	rows, err := s.q.ListBackups(ctx)
	if err != nil {
		return nil, nil, err
	}
	targets, err := s.q.ListBackupTargets(ctx)
	if err != nil {
		return nil, nil, err
	}
	hasTarget := map[int64]bool{}
	for _, t := range targets {
		hasTarget[t.BackupID] = true
	}
	names := map[int64]string{}
	for _, b := range rows {
		if b.Enabled && hasTarget[b.ID] {
			names[b.ID] = b.Name
		}
	}
	sources, err := s.q.ListBackupSources(ctx)
	if err != nil {
		return nil, nil, err
	}
	allStacks := s.stackFolders(ctx)
	byStack = map[string][]string{}
	byFolder = map[string][]string{}
	for _, src := range sources {
		name, ok := names[src.BackupID]
		if !ok || src.Kind != string(SourceStack) {
			continue
		}
		byStack[src.Stack] = append(byStack[src.Stack], name)
		skips := parseSkipFolders(src.SkipFolders)
		if sf, found := findStack(allStacks, src.Stack); found {
			for _, f := range sf.Folders {
				if slices.Contains(skips, f.Key) {
					continue
				}
				k := src.Stack + "\x00" + f.Key
				byFolder[k] = append(byFolder[k], name)
			}
		}
	}
	return byStack, byFolder, nil
}

// FoldersAdded tells the operator, once, that a running stack now recommends
// folders and is not included in any enabled backup. The stacks service calls
// it after an install or update.
func (s *Service) FoldersAdded(ctx context.Context, stack string, keys []string) {
	s.mu.Lock()
	s.folders = nil
	s.mu.Unlock()
	if len(keys) == 0 || s.notify == nil || !s.settingsOrDefault(ctx).WarnUncovered {
		return
	}
	if s.stacks != nil {
		for _, sf := range s.stackFolders(ctx) {
			if sf.Stack == stack && !sf.Running {
				return
			}
		}
	}
	covered, _, err := s.coverageMaps(ctx)
	if err != nil {
		s.log.Warn("read backup coverage", "error", err)
		return
	}
	if len(covered[stack]) > 0 {
		return
	}
	ignored, err := s.ignoredSet(ctx)
	if err != nil {
		s.log.Warn("read ignored backup stacks", "error", err)
		return
	}
	if ignored[stack] {
		return
	}
	n := len(keys)
	body := fmt.Sprintf("%s recommends %d directories that no backup includes yet.", stack, n)
	if n == 1 {
		body = stack + " recommends a directory that no backup includes yet."
	}
	if _, err := s.notify.Send(ctx, notificationFor(stack, body, n)); err != nil && !errors.Is(err, notifications.ErrNoChannels) {
		s.log.Warn("failed to send the not-backed-up notification", "stack", stack, "error", err)
	}
}

// LogUnit is the unit a backup's runs are logged under.
type LogUnit struct{ Name, Unit string }

// LogUnits lists every backup's unit, for the log viewer.
func (s *Service) LogUnits(ctx context.Context) []LogUnit {
	rows, err := s.q.ListBackups(ctx)
	if err != nil {
		return nil
	}
	out := make([]LogUnit, 0, len(rows))
	for _, b := range rows {
		out = append(out, LogUnit{Name: b.Name, Unit: unitName(b.ID)})
	}
	return out
}

// CheckSubvolumeDelete reads current sources, including disabled backups.
// Never use the dashboard's cached or best-effort stack folder list here.
func (s *Service) CheckSubvolumeDelete(ctx context.Context, target string) error {
	active, err := s.q.ListActiveJobs(ctx)
	if err != nil {
		return fmt.Errorf("check running jobs: %w", err)
	}
	for _, job := range active {
		if job.State != "running" {
			continue
		}
		switch job.Action {
		case JobActionRun, JobActionPreview, JobActionRestoreSettings, JobActionRestoreStacks:
			return fmt.Errorf("wait for job %d (%s) to finish", job.ID, job.TargetLabel)
		}
	}
	runs, err := s.q.RunningBackupRuns(ctx)
	if err != nil {
		return fmt.Errorf("check running backups: %w", err)
	}
	if len(runs) > 0 {
		return fmt.Errorf("wait for backup %s to finish", runs[0].BackupName)
	}
	s.mu.Lock()
	running, restoring := len(s.running) > 0, s.activeRestore != 0 || s.settingsRestoreDest != 0
	s.mu.Unlock()
	if restoring {
		return errors.New("wait for the restore to finish")
	}
	if running {
		return errors.New("wait for the backup to finish")
	}
	sources, err := s.q.ListBackupSources(ctx)
	if err != nil {
		return fmt.Errorf("list backup sources: %w", err)
	}
	var stacks []StackFolders
	for _, row := range sources {
		if SourceKind(row.Kind) == SourceServer {
			continue
		}
		backup, err := s.q.GetBackup(ctx, row.BackupID)
		if err != nil {
			return fmt.Errorf("read backup %d: %w", row.BackupID, err)
		}
		var paths []string
		switch SourceKind(row.Kind) {
		case SourcePath:
			paths = []string{row.Path}
		case SourceStack:
			if stacks == nil {
				if s.stacks == nil {
					return errors.New("cannot check stack backup directories")
				}
				stacks, err = s.stacks.BackupFolders(ctx)
				if err != nil {
					return fmt.Errorf("check stack backup directories: %w", err)
				}
			}
			src := s.sourceView(row, stacks)
			if src.Problem != "" {
				return fmt.Errorf("check backup %s: %s", backup.Name, src.Problem)
			}
			for _, f := range src.Folders {
				if f.Skipped {
					continue
				}
				if f.Problem != "" {
					return fmt.Errorf("check backup %s: %s", backup.Name, f.Problem)
				}
				paths = append(paths, f.HostPath)
			}
		default:
			return fmt.Errorf("check the sources in backup %s", backup.Name)
		}
		for _, p := range paths {
			used, err := storage.OverlapsSubvolume(target, p)
			if err != nil {
				return fmt.Errorf("check backup %s: %w", backup.Name, err)
			}
			if used {
				return fmt.Errorf("remove %s from backup %s first", p, backup.Name)
			}
		}
	}
	return nil
}
