package backups

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

func probeStateOf(res runfile.ProbeResult) func(*runfile.Spec) *runfile.State {
	return func(spec *runfile.Spec) *runfile.State {
		now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		result := runfile.ResultSuccess
		if res.Status != runfile.StatusOK {
			result = runfile.ResultFailure
		}
		r := res
		return &runfile.State{
			Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now,
			Result: result, Error: res.Error, Probe: &r,
		}
	}
}

func TestProbeDestinationStates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)

	if _, err := h.svc.ProbeDestination(ctx, DestinationProbeInput{Kind: KindS3}); invalidCode(err) != "invalid_destination" {
		t.Fatalf("probe s3 = %v, want invalid_destination", err)
	}

	// New location empty -> ok, does not init.
	h.setProbeState(probeStateOf(runfile.ProbeResult{Status: runfile.StatusOK}))
	got, err := h.svc.ProbeDestination(ctx, DestinationProbeInput{
		Kind: KindRestic, Restic: &ResticInput{Intent: IntentNew, Repository: "/mnt/disk/new"},
	})
	if err != nil || !got.Ok || got.Status != ProbeOK || got.Summary != nil {
		t.Fatalf("probe new empty = %+v %v", got, err)
	}
	ps := h.lastProbeSpec()
	if ps.Probe == nil || ps.Probe.Mode != runfile.ProbeNew || ps.Probe.Init {
		t.Errorf("probe spec = %+v, want mode=new init=false", ps.Probe)
	}

	// New location already holds a repo.
	h.setProbeState(probeStateOf(runfile.ProbeResult{
		Status: runfile.StatusAlreadyExists,
		Error:  "This location already holds a backup. Add it as an existing backup.",
	}))
	got, err = h.svc.ProbeDestination(ctx, DestinationProbeInput{
		Kind: KindRestic, Restic: &ResticInput{Intent: IntentNew, Repository: "/mnt/disk/used"},
	})
	if err != nil || got.Ok || got.Status != ProbeAlreadyExists || !strings.Contains(got.Detail, "already holds a backup") {
		t.Fatalf("probe new existing = %+v %v", got, err)
	}

	// Existing location returns per-server summary.
	t1 := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	h.setProbeState(probeStateOf(runfile.ProbeResult{
		Status: runfile.StatusOK, RepoVersion: 2,
		Servers: []runfile.ServerSummary{{
			ServerID: "srv-1", ServerName: "homelab", Stacks: 28, LastBackup: t1, CoreVersion: "0.7.3",
		}},
	}))
	got, err = h.svc.ProbeDestination(ctx, DestinationProbeInput{
		Kind: KindRestic, Restic: &ResticInput{Intent: IntentExisting, Repository: "b2:bucket:repo", Password: resticPass},
	})
	if err != nil || !got.Ok || got.Status != ProbeOK || got.RepoVersion != 2 || got.Summary == nil || len(got.Summary.Servers) != 1 {
		t.Fatalf("probe existing = %+v %v", got, err)
	}
	srv := got.Summary.Servers[0]
	if srv.ServerName != "homelab" || srv.Stacks != 28 || srv.CoreVersion != "0.7.3" || !srv.LastBackup.Equal(t1) {
		t.Errorf("summary server = %+v", srv)
	}

	// Format 1 refusal names restic migrate upgrade_repo_v2.
	h.setProbeState(probeStateOf(runfile.ProbeResult{
		Status: runfile.StatusOldFormat, RepoVersion: 1,
		Error: `This repository uses restic format 1. Upgrade it with "restic migrate upgrade_repo_v2" before adding it.`,
	}))
	got, err = h.svc.ProbeDestination(ctx, DestinationProbeInput{
		Kind: KindRestic, Restic: &ResticInput{Intent: IntentExisting, Repository: "/mnt/v1", Password: resticPass},
	})
	if err != nil || got.Ok || got.Status != ProbeOldFormat || !strings.Contains(got.Detail, "restic migrate upgrade_repo_v2") {
		t.Fatalf("probe format 1 = %+v %v", got, err)
	}
}

func TestCreateDestinationProbeFailuresAndDuplicateName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)

	// Existing repo on new -> ErrRepositoryExists, nothing stored.
	h.setProbeState(probeStateOf(runfile.ProbeResult{
		Status: runfile.StatusAlreadyExists,
		Error:  "This location already holds a backup. Add it as an existing backup.",
	}))
	if _, err := h.svc.CreateDestination(ctx, resticInput("NewRepo", "/mnt/used", "")); !errors.Is(err, ErrRepositoryExists) {
		t.Fatalf("new on existing = %v, want ErrRepositoryExists", err)
	}

	cases := []struct {
		status string
		code   string
		detail string
	}{
		{runfile.StatusRepoNotFound, "repository_not_found", "No backup repository was found at this location."},
		{runfile.StatusWrongPassword, "wrong_password", "Wrong password for this repository."},
		{runfile.StatusOldFormat, "unsupported_repository_format", `This repository uses restic format 1. Upgrade it with "restic migrate upgrade_repo_v2" before adding it.`},
		{runfile.StatusNoSnapshots, "no_homelab_snapshots", "This repository holds no homelab-ngx backups."},
		{runfile.StatusUnreachable, "destination_unreachable", "AccessDenied: Access Denied"},
	}
	for _, tc := range cases {
		h.setProbeState(probeStateOf(runfile.ProbeResult{Status: tc.status, Error: tc.detail}))
		if _, err := h.svc.CreateDestination(ctx, resticInput("Ex", "/mnt/ex", resticPass)); invalidCode(err) != tc.code {
			t.Errorf("status %s -> err %v, want code %s", tc.status, err, tc.code)
		}
	}
	if list, _ := h.svc.Destinations(ctx); len(list) != 0 {
		t.Fatalf("failed creates stored destinations: %+v", list)
	}

	// Duplicate name is rejected before probing/initializing.
	h.setProbeState(nil)
	h.dest(resticInput("Taken", "/mnt/ok", ""))
	before := h.probeCount()
	if _, err := h.svc.CreateDestination(ctx, resticInput("Taken", "/mnt/other", "")); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate name = %v, want ErrNameTaken", err)
	}
	if h.probeCount() != before {
		t.Errorf("duplicate name launched a probe (%d -> %d)", before, h.probeCount())
	}
}

func TestSummaryStoredRefreshedAndUpdatedAfterRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)

	t1 := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	h.setProbeState(probeStateOf(runfile.ProbeResult{
		Status: runfile.StatusOK, RepoVersion: 2,
		Servers: []runfile.ServerSummary{{
			ServerID: "srv-1", ServerName: "homelab", Stacks: 3, LastBackup: t1, CoreVersion: "0.7.3",
		}},
	}))
	created, err := h.svc.CreateDestination(ctx, resticInput("Offsite", "b2:bucket:repo", resticPass))
	if err != nil {
		t.Fatal(err)
	}
	if created.Destination.Summary == nil || len(created.Destination.Summary.Servers) != 1 || created.Destination.Summary.Servers[0].Stacks != 3 {
		t.Fatalf("initial summary = %+v", created.Destination.Summary)
	}

	// On-demand refresh updates the cached summary.
	h.setProbeState(probeStateOf(runfile.ProbeResult{
		Status: runfile.StatusOK, RepoVersion: 2,
		Servers: []runfile.ServerSummary{{
			ServerID: "srv-1", ServerName: "homelab", Stacks: 5, LastBackup: t2, CoreVersion: "0.7.10",
		}},
	}))
	refreshed, err := h.svc.RefreshDestinationSummary(ctx, created.Destination.Id)
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Summary == nil || len(refreshed.Summary.Servers) != 1 || refreshed.Summary.Servers[0].Stacks != 5 || refreshed.Summary.Servers[0].CoreVersion != "0.7.10" {
		t.Fatalf("refreshed summary = %+v", refreshed.Summary)
	}

	// A backup run returning Item.Summary updates the cached summary too.
	b, err := h.svc.Create(ctx, BackupInput{
		Name: "Daily", DestinationIds: []int64{created.Destination.Id},
		Sources: []SourceInput{{Kind: SourcePath, Path: h.data}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t3 := time.Date(2026, 12, 11, 4, 0, 0, 0, time.UTC)
	h.setState(func(spec *runfile.Spec) *runfile.State {
		if !spec.ReadSummary {
			t.Error("backup spec did not set ReadSummary")
		}
		st := succeed(spec)
		sum := []runfile.ServerSummary{{
			ServerID: "srv-1", ServerName: "homelab", Stacks: 6, LastBackup: t3, CoreVersion: "0.7.11",
		}}
		st.Items[0].Summary = &sum
		return st
	})
	if r := h.run(b.Id); r.Result != ResultSuccess {
		t.Fatalf("run = %+v", r)
	}
	after, err := h.svc.destinationByID(ctx, created.Destination.Id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Summary == nil || len(after.Summary.Servers) != 1 || after.Summary.Servers[0].Stacks != 6 || !after.Summary.Servers[0].LastBackup.Equal(t3) {
		t.Fatalf("summary after run = %+v", after.Summary)
	}

	// Changing the repository URL drops the stale summary.
	upd := resticInput("Offsite", "b2:bucket:other", "")
	upd.Restic.Intent = ""
	updated, err := h.svc.UpdateDestination(ctx, created.Destination.Id, upd)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Summary != nil {
		t.Errorf("summary survived repo URL change: %+v", updated.Summary)
	}
}

func TestProbeAndRefreshHTTP(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	// Probe existing via HTTP returns summary.
	h.setProbeState(probeStateOf(runfile.ProbeResult{
		Status: runfile.StatusOK, RepoVersion: 2,
		Servers: []runfile.ServerSummary{{
			ServerID: "srv-a", ServerName: "alpha", Stacks: 4,
			LastBackup: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), CoreVersion: "0.7.9",
		}},
	}))
	var pr DestinationProbe
	probeBody, _ := json.Marshal(DestinationProbeInput{
		Kind: KindRestic, Restic: &ResticInput{Intent: IntentExisting, Repository: "/mnt/ex", Password: resticPass},
	})
	if code, m := call(t, h, "POST", "/api/backup-destinations/probe", string(probeBody), &pr); code != 200 || !pr.Ok || pr.Summary == nil || len(pr.Summary.Servers) != 1 {
		t.Fatalf("POST /probe = %d %v %+v", code, m, pr)
	}

	// Create new on an already-existing repo returns 409 repository_exists.
	h.setProbeState(probeStateOf(runfile.ProbeResult{
		Status: runfile.StatusAlreadyExists,
		Error:  "This location already holds a backup. Add it as an existing backup.",
	}))
	createBody, _ := json.Marshal(resticInput("Repo", "/mnt/used", ""))
	if code, m := call(t, h, "POST", "/api/backup-destinations", string(createBody), nil); code != 409 || m["code"] != "repository_exists" {
		t.Fatalf("POST already exists = %d %v", code, m)
	}

	// Create existing + refresh via HTTP.
	h.setProbeState(probeStateOf(runfile.ProbeResult{
		Status: runfile.StatusOK, RepoVersion: 2,
		Servers: []runfile.ServerSummary{{
			ServerID: "srv-a", ServerName: "alpha", Stacks: 4,
			LastBackup: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), CoreVersion: "0.7.9",
		}},
	}))
	var created DestinationCreated
	exBody, _ := json.Marshal(resticInput("Repo", "/mnt/ex", resticPass))
	if code, m := call(t, h, "POST", "/api/backup-destinations", string(exBody), &created); code != 201 {
		t.Fatalf("POST existing = %d %v", code, m)
	}
	var refreshed Destination
	if code, m := call(t, h, "POST", "/api/backup-destinations/1/refresh", "", &refreshed); code != 200 || refreshed.Summary == nil {
		t.Fatalf("POST /refresh = %d %v", code, m)
	}
}

func TestUnifiedResticStatusErrorAndPlanRestoreMapping(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)

	// Probe empty location returns HTTP status "repository_not_found".
	h.setProbeState(probeStateOf(runfile.ProbeResult{
		Status: runfile.StatusRepoNotFound,
		Error:  "No backup repository was found at this location.",
	}))
	var pr DestinationProbe
	probeBody, _ := json.Marshal(DestinationProbeInput{
		Kind: KindRestic, Restic: &ResticInput{Intent: IntentExisting, Repository: "/mnt/empty", Password: resticPass},
	})
	if code, m := call(t, h, "POST", "/api/backup-destinations/probe", string(probeBody), &pr); code != 200 || pr.Ok || pr.Status != ProbeRepoNotFound {
		t.Fatalf("POST /probe empty = %d %v %+v, want status=%s", code, m, pr, ProbeRepoNotFound)
	}

	// PlanRestore preserves repository-level status codes instead of flattening to invalid_restore.
	h.setProbeState(nil)
	d := h.dest(resticInput("Offsite", "/mnt/usb/repo", resticPass))
	for _, tc := range []struct {
		status   string
		wantCode string
	}{
		{runfile.StatusRepoNotFound, "repository_not_found"},
		{runfile.StatusWrongPassword, "wrong_password"},
		{runfile.StatusOldFormat, "unsupported_repository_format"},
		{runfile.StatusNoSnapshots, "no_homelab_snapshots"},
		{runfile.StatusUnreachable, "destination_unreachable"},
		{runfile.StatusError, "invalid_restore"},
	} {
		h.setState(func(_ *runfile.Spec) *runfile.State {
			return &runfile.State{
				Version:     runfile.Version,
				Result:      runfile.ResultFailure,
				Error:       "boom",
				RestorePlan: &runfile.RestorePlanResult{Status: tc.status, Error: "boom", Stacks: []runfile.RestorePlanStack{}},
				Items:       []runfile.Item{},
			}
		})
		if _, err := h.svc.PlanRestore(ctx, d.Id, RestorePlanInput{AllStacks: true}); invalidCode(err) != tc.wantCode {
			t.Errorf("PlanRestore status %s -> err %v, want code %s", tc.status, err, tc.wantCode)
		}
	}
}
