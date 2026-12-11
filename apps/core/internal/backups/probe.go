package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/store"
)

// probeTimeout bounds a destination probe, init, or summary refresh. It is
// longer than the runner's own limit for each restic call (two minutes), so
// the runner reports a slow repository in its state and the daemon's limit
// is only a backstop for a runner that hangs.
const probeTimeout = 6 * time.Minute

var probeSeq atomic.Int64

// FormatRecoveryKit formats the text recovery kit for a restic destination:
// location, password, backend credentials, and a warning line (D3).
func FormatRecoveryKit(name, repository, password string, env map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# homelab-ngx backup recovery kit: %s\n", name)
	b.WriteString("# Without this repository location, credentials and password, the backup cannot be read.\n")
	fmt.Fprintf(&b, "RESTIC_REPOSITORY=%s\n", repository)
	fmt.Fprintf(&b, "RESTIC_PASSWORD=%s\n", password)
	if len(env) > 0 {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s=%s\n", k, env[k])
		}
	}
	return b.String()
}

func serversFromRunfile(in []runfile.ServerSummary) []DestinationServerSummary {
	out := make([]DestinationServerSummary, 0, len(in))
	for _, s := range in {
		out = append(out, DestinationServerSummary{
			ServerId:    s.ServerID,
			ServerName:  s.ServerName,
			Stacks:      s.Stacks,
			LastBackup:  s.LastBackup.UTC(),
			CoreVersion: s.CoreVersion,
		})
	}
	return out
}

func summaryView(row *store.BackupDestinationSummary) *DestinationSummary {
	if row == nil {
		return nil
	}
	var servers []DestinationServerSummary
	if err := json.Unmarshal([]byte(row.Servers), &servers); err != nil {
		servers = []DestinationServerSummary{}
	}
	if servers == nil {
		servers = []DestinationServerSummary{}
	}
	return &DestinationSummary{
		UpdatedAt: ms(row.UpdatedAt),
		Servers:   servers,
	}
}

func (s *Service) saveDestinationSummary(ctx context.Context, destID int64, servers []DestinationServerSummary) error {
	if servers == nil {
		servers = []DestinationServerSummary{}
	}
	b, err := json.Marshal(servers)
	if err != nil {
		return err
	}
	return s.q.UpsertBackupDestinationSummary(ctx, store.UpsertBackupDestinationSummaryParams{
		DestinationID: destID,
		UpdatedAt:     s.now().UnixMilli(),
		Servers:       string(b),
	})
}

func localWritePaths(repo string, allowParent bool) []string {
	p := strings.TrimPrefix(repo, "local:")
	if !filepath.IsAbs(p) {
		return nil
	}
	clean := filepath.Clean(p)
	write := []string{clean}
	if allowParent {
		if _, err := os.Stat(clean); errors.Is(err, os.ErrNotExist) {
			parent := filepath.Dir(clean)
			if parent != "/" && parent != "." {
				if fi, err := os.Stat(parent); err == nil && fi.IsDir() {
					write = append(write, parent)
				}
			}
		}
	}
	return write
}

func (s *Service) runProbe(ctx context.Context, name, repo, password string, env map[string]string, ps runfile.ProbeSpec) (DestinationProbe, error) {
	mode, doInit := ps.Mode, ps.Init
	seq := probeSeq.Add(1)
	dir := filepath.Join(s.cfg.RunDir, fmt.Sprintf("probe-%d-%d", s.now().UnixNano(), seq))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return DestinationProbe{}, err
	}
	defer os.RemoveAll(dir)

	dest := runfile.Destination{
		ID:         seq,
		Name:       name,
		Kind:       runfile.KindRestic,
		Repository: repo,
		Password:   password,
		Env:        env,
	}
	spec := &runfile.Spec{
		Version:      runfile.Version,
		Backup:       "probe",
		WorkDir:      dir,
		CacheDir:     s.cfg.CacheDir,
		Probe:        &ps,
		Destinations: []runfile.Destination{dest},
	}
	specPath, statePath := filepath.Join(dir, "spec.json"), filepath.Join(dir, "state.json")
	if err := runfile.WriteSpec(specPath, spec); err != nil {
		return DestinationProbe{}, err
	}

	write := localWritePaths(repo, doInit)
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	unit := fmt.Sprintf("homelab-backup-probe-%d", seq)
	_, runErr := s.launch(pctx, unit, "Homelab backup destination probe: "+name, specPath, statePath, write, nil, true, "--probe")
	if pctx.Err() != nil {
		// The unit outlives systemd-run --wait; stop it before its folder goes.
		if err := s.stopUnit(context.WithoutCancel(ctx), unit+".service"); err != nil {
			s.log.Warn("stop the destination probe", "unit", unit, "error", err)
		}
	}
	st, err := runfile.ReadState(statePath)
	if err != nil {
		detail := "the probe left no result"
		switch {
		case errors.Is(pctx.Err(), context.DeadlineExceeded):
			detail = fmt.Sprintf("no answer from the repository within %d minutes", int(probeTimeout.Minutes()))
		case runErr != nil:
			detail = "the probe could not run: " + runErr.Error()
		}
		return DestinationProbe{Ok: false, Status: ProbeUnreachable, Detail: detail}, nil
	}
	if st.Probe == nil {
		detail := st.Error
		if detail == "" {
			detail = "the probe left no result"
		}
		return DestinationProbe{Ok: false, Status: ProbeUnreachable, Detail: detail}, nil
	}
	res := DestinationProbe{
		Ok:          st.Probe.Status == runfile.ProbeStatusOK,
		Status:      ProbeStatus(st.Probe.Status),
		Detail:      st.Probe.Error,
		RepoVersion: st.Probe.RepoVersion,
		keyID:       st.Probe.KeyID,
	}
	if res.Ok {
		switch mode {
		case runfile.ProbeNew:
			if st.Probe.Initialized {
				res.Detail = "Created a new restic repository."
			} else {
				res.Detail = "This location is empty and ready for a new repository."
			}
		case runfile.ProbeExisting, runfile.ProbeSummary:
			res.Summary = &DestinationSummary{
				UpdatedAt: s.now().UTC(),
				Servers:   serversFromRunfile(st.Probe.Servers),
			}
		}
	}
	return res, nil
}

func probeError(p DestinationProbe) error {
	msg := p.Detail
	if msg == "" {
		msg = "the destination probe failed"
	}
	switch p.Status {
	case ProbeAlreadyExists:
		return ErrRepositoryExists
	case ProbeNotFound:
		return invalid("repository_not_found", "%s", msg)
	case ProbeWrongPassword:
		return invalid("wrong_password", "%s", msg)
	case ProbeOldFormat:
		return invalid("unsupported_repository_format", "%s", msg)
	case ProbeNoSnapshots:
		return invalid("no_homelab_snapshots", "%s", msg)
	default:
		return invalid("destination_unreachable", "%s", msg)
	}
}

// ProbeDestination checks a restic repository location as new or existing
// without saving or initializing it. For an existing backup it returns the
// per-server snapshot summary.
func (s *Service) ProbeDestination(ctx context.Context, in DestinationProbeInput) (DestinationProbe, error) {
	if in.Kind != KindRestic {
		return DestinationProbe{}, invalid("invalid_destination", "only a restic destination can be probed")
	}
	cfg, sec, err := buildDestination(DestinationInput{Name: "probe", Kind: KindRestic, Restic: in.Restic}, nil)
	if err != nil {
		return DestinationProbe{}, err
	}
	mode := runfile.ProbeExisting
	pw := sec.Password
	if in.Restic.Intent == IntentNew {
		mode = runfile.ProbeNew
		// A random probe password never matches an existing repo (cat config
		// exits 12 -> already_exists) and never writes anything.
		if pw, err = newPassword(); err != nil {
			return DestinationProbe{}, err
		}
	}
	return s.runProbe(ctx, "probe", cfg.Restic.Repository, pw, sec.Env, runfile.ProbeSpec{Mode: mode})
}

// RefreshDestinationSummary reads `restic snapshots --json --tag homelab-ngx`
// on a saved restic destination and updates its cached per-server summary.
func (s *Service) RefreshDestinationSummary(ctx context.Context, id int64) (Destination, error) {
	row, err := s.destination(ctx, id)
	if err != nil {
		return Destination{}, err
	}
	if row.Kind != string(KindRestic) {
		return Destination{}, invalid("invalid_destination", "only a restic destination has a snapshot summary")
	}
	unlock, err := s.lockDestinations(ctx, []int64{id})
	if err != nil {
		return Destination{}, err
	}
	defer unlock()

	// Re-read after taking the lock in case settings changed while waiting.
	row, err = s.destination(ctx, id)
	if err != nil {
		return Destination{}, err
	}
	cfg := parseDestConfig(row)
	if cfg.Restic == nil {
		return Destination{}, invalid("invalid_destination", "destination %q has no restic settings", row.Name)
	}
	sec, err := s.open(row)
	if err != nil {
		return Destination{}, err
	}
	res, err := s.runProbe(ctx, row.Name, cfg.Restic.Repository, sec.Password, sec.Env, runfile.ProbeSpec{Mode: runfile.ProbeSummary})
	if err != nil {
		return Destination{}, err
	}
	if !res.Ok {
		return Destination{}, probeError(res)
	}
	var servers []DestinationServerSummary
	if res.Summary != nil {
		servers = res.Summary.Servers
	}
	if err := s.saveDestinationSummary(ctx, id, servers); err != nil {
		return Destination{}, err
	}
	return s.destinationByID(ctx, id)
}
