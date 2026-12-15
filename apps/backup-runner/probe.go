package main

import (
	"context"
	"fmt"

	"homelab-ngx.com/core/backup-runner/runfile"
)

func (t *resticTool) probe(ctx context.Context, ps runfile.ProbeSpec) runfile.ProbeResult {
	switch ps.Mode {
	case runfile.ProbeNew, runfile.ProbeExisting, runfile.ProbeSummary:
	case runfile.ProbeAddKey:
		if ps.NewPassword == "" {
			return runfile.ProbeResult{Status: runfile.StatusUnreachable, Error: "no new password to add"}
		}
	default:
		return runfile.ProbeResult{
			Status: runfile.StatusUnreachable,
			Error:  fmt.Sprintf("unknown probe mode %q", ps.Mode),
		}
	}
	if err := t.setup(); err != nil {
		return runfile.ProbeResult{Status: runfile.StatusUnreachable, Error: err.Error()}
	}

	if ps.Mode == runfile.ProbeNew {
		return t.probeNew(ctx, ps.Init)
	}

	if ps.Mode == runfile.ProbeAddKey {
		if _, rerr := t.catConfig(ctx, false); rerr != nil {
			return runfile.ProbeResult{Status: rerr.status, Error: rerr.msg}
		}
		keyID, rerr := t.addKey(ctx, ps)
		if rerr != nil {
			return runfile.ProbeResult{Status: rerr.status, KeyID: keyID, Error: rerr.msg}
		}
		return runfile.ProbeResult{Status: runfile.StatusOK, KeyID: keyID}
	}

	cfg, rerr := t.requireFormat2(ctx)
	if rerr != nil {
		return runfile.ProbeResult{
			Status:      rerr.status,
			RepoVersion: cfg.Version,
			Error:       rerr.msg,
		}
	}

	servers, err := t.readSummary(ctx)
	if err != nil {
		status := runfile.StatusUnreachable
		if re, ok := err.(*resticErr); ok {
			status = re.status
		}
		return runfile.ProbeResult{
			Status:      status,
			RepoVersion: cfg.Version,
			Error:       err.Error(),
		}
	}
	if ps.Mode == runfile.ProbeExisting && len(servers) == 0 {
		return runfile.ProbeResult{
			Status:      runfile.StatusNoSnapshots,
			RepoVersion: cfg.Version,
			Error:       errNoSnapshots,
		}
	}
	return runfile.ProbeResult{
		Status:      runfile.StatusOK,
		RepoVersion: cfg.Version,
		Servers:     servers,
	}
}

func (t *resticTool) probeNew(ctx context.Context, doInit bool) runfile.ProbeResult {
	cfg, rerr := t.catConfig(ctx, false)
	if rerr == nil {
		return runfile.ProbeResult{
			Status:      runfile.StatusAlreadyExists,
			RepoVersion: cfg.Version,
			Error:       errAlreadyExists,
		}
	}
	switch rerr.status {
	case runfile.StatusWrongPassword:
		return runfile.ProbeResult{
			Status: runfile.StatusAlreadyExists,
			Error:  errAlreadyExists,
		}
	case runfile.StatusRepoNotFound:
		if !doInit {
			return runfile.ProbeResult{Status: runfile.StatusOK}
		}
		t.r.log.printf("restic: initializing format 2 repository")
		if ierr := t.initRepo(ctx); ierr != nil {
			return runfile.ProbeResult{Status: ierr.status, Error: ierr.msg}
		}
		return runfile.ProbeResult{
			Status:      runfile.StatusOK,
			RepoVersion: 2,
			Initialized: true,
		}
	default:
		return runfile.ProbeResult{Status: rerr.status, Error: rerr.msg}
	}
}
