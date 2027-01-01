package jobs_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/auth"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
)

func int64Ptr(v int64) *int64 { return &v }
func strPtr(v string) *string { return &v }

func TestCreateGetListAndItems(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	svc.SetClock(func() time.Time { return t0 })

	// 1. Queued job with wait reason.
	j1, err := svc.Create(ctx, jobs.CreateRequest{
		Feature: "backups",
		Action:  "backup.run",
		Target:  jobs.JobTarget{Kind: "backup", ID: "1", Label: "Nightly"},
		Initiator: jobs.JobInitiator{
			Kind: jobs.InitiatorSchedule,
			Name: "Nightly",
		},
		State: jobs.StateQueued,
		Steps: []string{"snapshots", "copy", "cleanup"},
		Wait:  &jobs.JobWait{Code: "backup_destination_busy", Detail: "Waiting for destination Offsite"},
		Links: jobs.JobLinks{
			FeaturePath: "/backups",
			LogUnit:     "homelab-backup-1.service",
		},
	})
	if err != nil {
		t.Fatalf("create j1: %v", err)
	}
	if j1.ID <= 0 || j1.State != jobs.StateQueued || j1.Attempt != 1 || !j1.CanCancel || j1.CanRetry {
		t.Fatalf("unexpected j1: %+v", j1)
	}

	// 2. Running grouped job with measured progress (unknown total first, then known total).
	svc.SetClock(func() time.Time { return t0.Add(time.Minute) })
	j2, err := svc.Create(ctx, jobs.CreateRequest{
		Feature: "system",
		Action:  "system.boot_stacks",
		Target:  jobs.JobTarget{Kind: "host", ID: "host", Label: "Starting stacks"},
		Initiator: jobs.JobInitiator{
			Kind: jobs.InitiatorSystem,
			Name: "boot",
		},
		State:    jobs.StateRunning,
		Step:     "starting",
		Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 1, Total: nil},
		Items: []jobs.ItemSpec{
			{Key: "immich", Label: "Immich", Position: 0, State: jobs.ItemCompleted},
			{Key: "paperless", Label: "Paperless", Position: 1, State: jobs.ItemRunning, Step: "health"},
		},
		CancellableWhileRunning: false,
	})
	if err != nil {
		t.Fatalf("create j2: %v", err)
	}
	if j2.Progress == nil || j2.Progress.Total != nil || j2.ItemCount != 2 || len(j2.Items) != 2 {
		t.Fatalf("unexpected j2: %+v", j2)
	}
	if j2.CanCancel {
		t.Fatalf("j2 should not be cancellable while running")
	}

	// Update progress with known total and link a feature record.
	j2, err = svc.UpdateProgress(ctx, j2.ID, jobs.ProgressUpdate{
		Step:     strPtr("health"),
		Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 2, Total: int64Ptr(2)},
		Links: &jobs.JobLinks{
			FeatureRecordKind: "boot_group",
			FeatureRecordID:   "boot-1",
			FeaturePath:       "/stacks",
		},
	})
	if err != nil {
		t.Fatalf("update progress: %v", err)
	}
	if j2.Progress == nil || j2.Progress.Total == nil || *j2.Progress.Total != 2 {
		t.Fatalf("progress not updated: %+v", j2.Progress)
	}

	// 3. Unknown feature outcome stays honest (never flattened to completed or failed).
	svc.SetClock(func() time.Time { return t0.Add(2 * time.Minute) })
	j3, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:     "backups",
		Action:      "backup.run",
		Target:      jobs.JobTarget{Kind: "backup", ID: "2", Label: "Offsite"},
		Initiator:   jobs.JobInitiator{Kind: jobs.InitiatorOperator, Name: "ignored"},
		State:       jobs.StateUnknown,
		OutcomeCode: "unknown",
		Error:       &jobs.JobError{Code: "unknown", Message: "Runner state file missing after restart."},
		Links:       jobs.JobLinks{FeatureRecordKind: "backup_run", FeatureRecordID: "99", FeaturePath: "/backups"},
		Retryable:   true,
	})
	if err != nil {
		t.Fatalf("create j3: %v", err)
	}
	if j3.State != jobs.StateUnknown || j3.Initiator.Name != "" || !j3.CanRetry {
		t.Fatalf("unexpected j3: %+v", j3)
	}

	// Lookup by feature record.
	byRec, err := svc.ByFeatureRecord(ctx, "backup_run", "99")
	if err != nil || byRec.ID != j3.ID {
		t.Fatalf("ByFeatureRecord: got %+v, err=%v", byRec, err)
	}

	// List all + counts.
	all, err := svc.List(ctx, jobs.ListOptions{Filter: jobs.FilterAll, Limit: 2})
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if len(all.Jobs) != 2 || !all.HasMore || all.Jobs[0].ID != j3.ID || all.Jobs[1].ID != j2.ID {
		t.Fatalf("unexpected page 1: %+v", all)
	}
	if all.Counts.Running != 1 || all.Counts.Queued != 1 || all.Counts.UnreadFailed != 1 {
		t.Fatalf("unexpected counts: %+v", all.Counts)
	}

	// Page 2 with before keyset pagination.
	page2, err := svc.List(ctx, jobs.ListOptions{Filter: jobs.FilterAll, Before: all.Jobs[1].ID, Limit: 2})
	if err != nil || len(page2.Jobs) != 1 || page2.HasMore || page2.Jobs[0].ID != j1.ID {
		t.Fatalf("unexpected page 2: %+v, err=%v", page2, err)
	}

	// Active filter returns j2 and j1.
	active, err := svc.List(ctx, jobs.ListOptions{Filter: jobs.FilterActive})
	if err != nil || len(active.Jobs) != 2 {
		t.Fatalf("active filter: %+v, err=%v", active, err)
	}

	// Failed filter returns j3 (unknown counts as needing attention).
	failed, err := svc.List(ctx, jobs.ListOptions{Filter: jobs.FilterFailed})
	if err != nil || len(failed.Jobs) != 1 || failed.Jobs[0].ID != j3.ID {
		t.Fatalf("failed filter: %+v, err=%v", failed, err)
	}

	// Marking j3 read drops unread_failed count to 0.
	if err := svc.MarkRead(ctx, j3.ID); err != nil {
		t.Fatalf("mark read: %v", err)
	}
	counts, err := svc.Counts(ctx)
	if err != nil || counts.UnreadFailed != 0 {
		t.Fatalf("counts after mark read: %+v, err=%v", counts, err)
	}
}

func TestDisplayStatesMatchLanguageStandard(t *testing.T) {
	t.Parallel()
	cases := map[jobs.JobState]string{
		jobs.StateQueued:             "Queued",
		jobs.StateRunning:            "Running",
		jobs.StateCompleted:          "Completed",
		jobs.StatePartiallyCompleted: "Partially completed",
		jobs.StateRolledBack:         "Rolled back",
		jobs.StateFailed:             "Failed",
		jobs.StateCanceled:           "Canceled",
		jobs.StateInterrupted:        "Interrupted",
		jobs.StateUnknown:            "Unknown",
	}
	for st, want := range cases {
		if got := st.DisplayLabel(); got != want {
			t.Errorf("state %q display = %q, want %q", st, got, want)
		}
	}
}

func TestRetryLinking(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	a1, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.update",
		Target:    jobs.JobTarget{Kind: "stack", ID: "immich", Label: "Immich"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateFailed,
		Error:     &jobs.JobError{Code: "build_failed", Message: "Nix build failed."},
		Retryable: true,
		Payload:   map[string]any{"stack": "immich", "rev": "abc1234"},
	})
	if err != nil {
		t.Fatal(err)
	}

	a2, err := svc.CreateRetry(ctx, a1.ID, jobs.JobInitiator{Kind: jobs.InitiatorOperator})
	if err != nil {
		t.Fatal(err)
	}
	if a2.Attempt != 2 || a2.RetryOf == nil || *a2.RetryOf != a1.ID {
		t.Fatalf("a2 retry link = %+v", a2)
	}

	// Reload a1 and verify retried_by points to a2.
	a1Reload, err := svc.Get(ctx, a1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(a1Reload.RetriedBy) != 1 || a1Reload.RetriedBy[0] != a2.ID {
		t.Fatalf("a1.RetriedBy = %v, want [%d]", a1Reload.RetriedBy, a2.ID)
	}
}

func TestRetentionExpiryAndOpenProblemProtection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour

	createAt := func(at time.Time, state jobs.JobState, problemKey string) jobs.Job {
		t.Helper()
		svc.SetClock(func() time.Time { return at })
		j, err := svc.Create(ctx, jobs.CreateRequest{
			Feature:    "backups",
			Action:     "backup.run",
			Target:     jobs.JobTarget{Kind: "backup", ID: "1", Label: "Nightly"},
			Initiator:  jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "Nightly"},
			State:      state,
			ProblemKey: problemKey,
		})
		if err != nil {
			t.Fatalf("createAt(%v, %s): %v", at, state, err)
		}
		return j
	}

	// Open a problem in notification_problems.
	const openKey = "backup:open"
	if err := st.Queries().UpsertNotificationProblem(ctx, store.UpsertNotificationProblemParams{
		Key:        openKey,
		Title:      "Backup failed",
		OpenedAt:   now.Add(-120 * day).UnixMilli(),
		LastSentAt: now.Add(-1 * day).UnixMilli(),
		Count:      5,
	}); err != nil {
		t.Fatal(err)
	}

	// Completed/canceled boundary: 30 days.
	compOld := createAt(now.Add(-30*day-time.Millisecond), jobs.StateCompleted, "")
	compExact := createAt(now.Add(-30*day), jobs.StateCompleted, "")
	cancelOld := createAt(now.Add(-31*day), jobs.StateCanceled, "")

	// Failure/attention boundary: 90 days.
	failAt45 := createAt(now.Add(-45*day), jobs.StateFailed, "")
	partialAt60 := createAt(now.Add(-60*day), jobs.StatePartiallyCompleted, "")
	rollbackAt89 := createAt(now.Add(-89*day), jobs.StateRolledBack, "")
	interruptAt90 := createAt(now.Add(-90*day), jobs.StateInterrupted, "")
	unknownOld := createAt(now.Add(-90*day-time.Millisecond), jobs.StateUnknown, "")
	failOld := createAt(now.Add(-91*day), jobs.StateFailed, "")

	// Active jobs older than 1 year must NEVER be pruned.
	oldQueued := createAt(now.Add(-365*day), jobs.StateQueued, "")
	oldRunning := createAt(now.Add(-365*day), jobs.StateRunning, "")

	// Failed job older than 90 days with an open problem must be protected.
	failProtected := createAt(now.Add(-120*day), jobs.StateFailed, openKey)

	svc.SetClock(func() time.Time { return now })
	pruned, err := svc.Prune(ctx)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if pruned != 4 {
		t.Fatalf("pruned = %d, want 4 (compOld, cancelOld, unknownOld, failOld)", pruned)
	}

	expectMissing := func(id int64, name string) {
		t.Helper()
		if _, err := svc.Get(ctx, id); !errors.Is(err, jobs.ErrNotFound) {
			t.Errorf("%s (id=%d) should be pruned, err=%v", name, id, err)
		}
	}
	expectPresent := func(id int64, name string) {
		t.Helper()
		if _, err := svc.Get(ctx, id); err != nil {
			t.Errorf("%s (id=%d) should be kept, err=%v", name, id, err)
		}
	}

	expectMissing(compOld.ID, "compOld")
	expectMissing(cancelOld.ID, "cancelOld")
	expectMissing(unknownOld.ID, "unknownOld")
	expectMissing(failOld.ID, "failOld")

	expectPresent(compExact.ID, "compExact")
	expectPresent(failAt45.ID, "failAt45")
	expectPresent(partialAt60.ID, "partialAt60")
	expectPresent(rollbackAt89.ID, "rollbackAt89")
	expectPresent(interruptAt90.ID, "interruptAt90")
	expectPresent(oldQueued.ID, "oldQueued")
	expectPresent(oldRunning.ID, "oldRunning")
	expectPresent(failProtected.ID, "failProtected")

	// Resolve the open problem: the 120-day-old failure is now eligible to expire.
	if err := st.Queries().DeleteNotificationProblem(ctx, openKey); err != nil {
		t.Fatal(err)
	}
	pruned2, err := svc.Prune(ctx)
	if err != nil {
		t.Fatalf("second Prune: %v", err)
	}
	if pruned2 != 1 {
		t.Fatalf("second pruned = %d, want 1", pruned2)
	}
	expectMissing(failProtected.ID, "failProtected after problem resolved")
}

func TestRedactionAndPayloadSafety(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	// Forbidden payload keys (credentials, backup env keys, and raw request bodies) must be rejected.
	badPayloads := []map[string]any{
		{"password": "hunter2"},
		{"nested": map[string]any{"api_key": "secret-123"}},
		{"RESTIC_PASSWORD": "pw"},
		{"B2_ACCOUNT_KEY": "K001synthAccountKey"},
		{"B2_APPLICATION_KEY": "K001synthAppKey"},
		{"AWS_SECRET_ACCESS_KEY": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"},
		{"S3_SECRET_KEY": "s3synthsecret"},
		{"AZURE_ACCOUNT_KEY": "azuresynthkey"},
		{"key": "rawkey"},
		{"creds": "rawcreds"},
		{"raw_body": `{"secret":true}`},
		{"body": "raw http request"},
		{"variables": map[string]any{"DB_PASS": "xyz"}},
		{"token": "ghp_12345678901234567890"},
	}
	for _, p := range badPayloads {
		_, err := svc.Create(ctx, jobs.CreateRequest{
			Feature:   "backups",
			Action:    "backup.run",
			Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			Payload:   p,
		})
		if !errors.Is(err, jobs.ErrPayloadUnsafe) {
			t.Errorf("payload %v: err = %v, want ErrPayloadUnsafe", p, err)
		}
	}

	// Per-action allowlist rejects unexpected fields while accepting safe reference IDs.
	if _, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:            "backups",
		Action:             "backup.run",
		Initiator:          jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		AllowedPayloadKeys: []string{"backup_id", "destination_id"},
		Payload:            map[string]any{"backup_id": 1, "unexpected": "blob"},
	}); !errors.Is(err, jobs.ErrPayloadUnsafe) {
		t.Fatalf("disallowed payload key: err = %v, want ErrPayloadUnsafe", err)
	}
	if _, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:            "backups",
		Action:             "backup.run",
		Initiator:          jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		AllowedPayloadKeys: []string{"backup_id", "destination_id"},
		Payload:            map[string]any{"backup_id": 1, "destination_id": 2},
	}); err != nil {
		t.Fatalf("allowed payload keys rejected: %v", err)
	}

	// Oversized payload is rejected.
	_, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "backup.run",
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		Payload:   map[string]any{"blob": strings.Repeat("a", 20000)},
	})
	if !errors.Is(err, jobs.ErrPayloadUnsafe) {
		t.Fatalf("oversized payload: err = %v, want ErrPayloadUnsafe", err)
	}

	// Secret strings (including backup credentials, quoted passwords, JSON assignments,
	// and known unlabeled secret values) are redacted before storage and in API output.
	unlabeledSecret := "unlabeled-synth-repo-pass-98765"
	secretErr := `failed https://alice:SuperSecret99@b2.example/repo Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.secret token=ghp_abcdefghijklmnopqrstuvwxyz123456 AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQ B2_ACCOUNT_KEY=K001synthBareKey B2_APPLICATION_KEY="K001 quoted app key" password="quoted space pass" passphrase='single quoted phrase' {"B2_ACCOUNT_KEY":"K001jsonB2Key"} raw=` + unlabeledSecret
	j, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "1", Label: "Repo https://user:Pass123@host/p " + unlabeledSecret},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateFailed,
		Error:     &jobs.JobError{Code: "auth_failed", Message: secretErr},
		Secrets:   []string{unlabeledSecret},
		Links: jobs.JobLinks{
			FeaturePath: "https://evil:pw@example.com/steal", // rejected (not relative)
			LogPath:     "/settings/logs?unit=homelab-backup-1&token=leakme&B2_ACCOUNT_KEY=queryb2leak",
		},
	})
	if err != nil {
		t.Fatalf("create redacted job: %v", err)
	}

	// Check raw SQLite row AND HTTP API response for leaked secrets.
	rawRow, err := st.Queries().GetJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	opMux := http.NewServeMux()
	jobs.NewHTTP(svc).Register(httpx.APIs{Operator: httpx.NewAPI(opMux, "op", "1")})
	rec := httptest.NewRecorder()
	opMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/jobs/"+strconv.FormatInt(j.ID, 10), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs/%d = %d", j.ID, rec.Code)
	}
	apiBody := rec.Body.String()

	leaks := []string{
		"SuperSecret99", "eyJhbGciOiJIUzI1NiJ9", "ghp_abcdefghijklmnopqrstuvwxyz123456",
		"AGE-SECRET-KEY-1QQQQ", "Pass123", "leakme", "evil:pw",
		"K001synthBareKey", "K001 quoted app key", "quoted space pass",
		"single quoted phrase", "K001jsonB2Key", "queryb2leak", unlabeledSecret,
	}
	combined := rawRow.ErrorMessage + " " + rawRow.TargetLabel + " " + rawRow.FeaturePath + " " + rawRow.LogPath + " " + rawRow.PayloadJson
	for _, leak := range leaks {
		if strings.Contains(combined, leak) {
			t.Errorf("secret %q leaked into stored row: %q", leak, combined)
		}
		if strings.Contains(apiBody, leak) {
			t.Errorf("secret %q leaked into HTTP API response: %q", leak, apiBody)
		}
	}
	if rawRow.FeaturePath != "" {
		t.Errorf("external FeaturePath should be rejected, got %q", rawRow.FeaturePath)
	}
	if !strings.Contains(rawRow.LogPath, "unit=homelab-backup-1") {
		t.Errorf("safe query param stripped from LogPath: %q", rawRow.LogPath)
	}
}

func TestStableIDsAcrossDaemonRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "homelab.db")

	// First daemon lifecycle.
	st1, err := store.Open(ctx, dbPath, store.Options{Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	svc1 := jobs.New(st1, nil)
	j1, err := svc1.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.install",
		Target:    jobs.JobTarget{Kind: "stack", ID: "immich", Label: "Immich"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateFailed,
		Retryable: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	j2, err := svc1.CreateRetry(ctx, j1.ID, jobs.JobInitiator{Kind: jobs.InitiatorOperator})
	if err != nil {
		t.Fatal(err)
	}
	if err := st1.Close(); err != nil {
		t.Fatal(err)
	}

	// Second daemon lifecycle on the same database.
	st2, err := store.Open(ctx, dbPath, store.Options{Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	svc2 := jobs.New(st2, nil)

	got1, err := svc2.Get(ctx, j1.ID)
	if err != nil || got1.ID != j1.ID || len(got1.RetriedBy) != 1 || got1.RetriedBy[0] != j2.ID {
		t.Fatalf("after restart got1 = %+v, err=%v", got1, err)
	}
	got2, err := svc2.Get(ctx, j2.ID)
	if err != nil || got2.ID != j2.ID || got2.RetryOf == nil || *got2.RetryOf != j1.ID || got2.Attempt != 2 {
		t.Fatalf("after restart got2 = %+v, err=%v", got2, err)
	}

	// Creating another job after restart produces a strictly higher ID.
	j3, err := svc2.Create(ctx, jobs.CreateRequest{
		Feature:   "audit",
		Action:    "audit.run",
		Target:    jobs.JobTarget{Kind: "audit", Label: "Security audit"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	if j3.ID <= j2.ID {
		t.Fatalf("new ID %d did not advance past %d", j3.ID, j2.ID)
	}
}

func TestHTTPAPIStreamAndAccessControl(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	authSvc := auth.New(st, nil)
	if err := authSvc.SetPassword(ctx, "correct-horse-battery-staple"); err != nil {
		t.Fatal(err)
	}

	opMux := http.NewServeMux()
	stackMux := http.NewServeMux()
	apis := httpx.APIs{
		Operator: httpx.NewAPI(opMux, "op", "1"),
		Stack:    httpx.NewAPI(stackMux, "stack", "1"),
	}
	jobs.NewHTTP(svc).Register(apis)
	auth.NewHTTP(authSvc).Register(apis)

	opSrv := httptest.NewServer(opMux)
	defer opSrv.Close()
	webSrv := httptest.NewServer(auth.Gate(authSvc)(opMux))
	defer webSrv.Close()
	stackSrv := httptest.NewServer(stackMux)
	defer stackSrv.Close()

	// 1. Stack API must not expose /api/jobs (operator-only).
	resp, err := http.Get(stackSrv.URL + "/api/jobs")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("stack GET /api/jobs = %d, want 404", resp.StatusCode)
	}

	// 2. Dashboard web socket refuses unauthenticated GET /api/jobs (401).
	resp, err = http.Get(webSrv.URL + "/api/jobs")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated web GET /api/jobs = %d, want 401", resp.StatusCode)
	}

	// 3. Operator socket lists and fetches jobs.
	created, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "1", Label: "Daily"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
		Step:      "copy",
	})
	if err != nil {
		t.Fatal(err)
	}

	resp, err = http.Get(opSrv.URL + "/api/jobs?filter=active")
	if err != nil {
		t.Fatal(err)
	}
	var list jobs.JobListResponse
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(list.Jobs) != 1 || list.Jobs[0].ID != created.ID {
		t.Fatalf("GET /api/jobs = %d %+v", resp.StatusCode, list)
	}

	// 4. Signed-in web session can access GET /api/jobs/{id}.
	loginReq, _ := http.NewRequest(http.MethodPost, webSrv.URL+"/api/auth/login", strings.NewReader(`{"password":"correct-horse-battery-staple"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", webSrv.URL)
	loginResp, err := http.DefaultClient.Do(loginReq)
	if err != nil {
		t.Fatal(err)
	}
	cookies := loginResp.Cookies()
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK || len(cookies) == 0 {
		t.Fatalf("login failed: status=%d cookies=%d", loginResp.StatusCode, len(cookies))
	}
	req, _ := http.NewRequest(http.MethodGet, webSrv.URL+"/api/jobs/1", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var detail jobs.Job
	if err := json.NewDecoder(resp.Body).Decode(&detail); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || detail.ID != created.ID {
		t.Fatalf("signed-in GET /api/jobs/1 = %d %+v", resp.StatusCode, detail)
	}

	// 5. SSE follow streams initial state, live progress update, and closes on terminal state.
	streamCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	sreq, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, opSrv.URL+"/api/jobs/1/stream", nil)
	sresp, err := http.DefaultClient.Do(sreq)
	if err != nil {
		t.Fatal(err)
	}
	defer sresp.Body.Close()

	doneCh := make(chan []jobs.Job, 1)
	go func() {
		var seen []jobs.Job
		sc := bufio.NewScanner(sresp.Body)
		for sc.Scan() {
			line := sc.Text()
			if data, ok := strings.CutPrefix(line, "data:"); ok {
				var j jobs.Job
				if json.Unmarshal([]byte(strings.TrimSpace(data)), &j) == nil && j.ID > 0 {
					seen = append(seen, j)
				}
			}
		}
		doneCh <- seen
	}()

	time.Sleep(50 * time.Millisecond)
	if _, err := svc.UpdateProgress(ctx, created.ID, jobs.ProgressUpdate{Step: strPtr("cleanup")}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Finish(ctx, created.ID, jobs.FinishRequest{State: jobs.StateCompleted, OutcomeCode: "healthy"}); err != nil {
		t.Fatal(err)
	}

	seen := <-doneCh
	if len(seen) < 2 || seen[len(seen)-1].State != jobs.StateCompleted {
		t.Fatalf("stream events = %+v, want terminal completed", seen)
	}

	// 6. Unknown ID returns 404 problem+json.
	resp, err = http.Get(opSrv.URL + "/api/jobs/9999")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), `"job_not_found"`) {
		t.Fatalf("unknown job = %d %s", resp.StatusCode, body)
	}
}

func TestJobsRunShutdownClosesActiveSubscribers(t *testing.T) {
	t.Parallel()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	runCtx, runCancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Run(runCtx) }()

	_, ch, cancel, err := svc.Subscribe(context.Background())
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer cancel()

	// Cancel Run's context (simulating daemon SIGTERM): subscriber channel must close promptly.
	runCancel()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatalf("expected subscriber channel to close on shutdown")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for subscriber channel to close on shutdown")
	}
	if err := <-done; err != nil {
		t.Fatalf("Run exit: %v", err)
	}
}

func TestFinishCompletedWithUnfinishedItemsBecomesInterrupted(t *testing.T) {
	t.Parallel()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)
	ctx := context.Background()

	total := int64(3)
	created, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.bulk_update",
		Target:    jobs.JobTarget{Kind: "stacks", ID: "a,b,c", Label: "3 stacks"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
		Progress:  &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 1, Total: &total},
		Items: []jobs.ItemSpec{
			{Key: "a", Label: "a", Position: 0, State: jobs.ItemSkipped, Step: "up_to_date"},
			{Key: "b", Label: "b", Position: 1, State: jobs.ItemRunning, Step: "build"},
			{Key: "c", Label: "c", Position: 2, State: jobs.ItemQueued, Step: "queued"},
		},
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}

	finished, err := svc.Finish(ctx, created.ID, jobs.FinishRequest{
		State:       jobs.StateCompleted,
		OutcomeCode: "completed",
	})
	if err != nil {
		t.Fatalf("finish job: %v", err)
	}
	if finished.State != jobs.StateInterrupted {
		t.Fatalf("state = %s, want interrupted", finished.State)
	}
	if finished.Error == nil || finished.Error.Message != "Interrupted before completion. 2 items remaining." {
		t.Fatalf("error = %+v, want %q", finished.Error, "Interrupted before completion. 2 items remaining.")
	}
	if finished.Items[0].State != jobs.ItemSkipped {
		t.Errorf("item a = %s, want skipped", finished.Items[0].State)
	}
	if finished.Progress == nil || finished.Progress.Current != 1 || finished.Progress.Total == nil || *finished.Progress.Total != 3 {
		t.Errorf("progress = %+v, want 1/3", finished.Progress)
	}
	if finished.Items[1].State != jobs.ItemInterrupted || finished.Items[2].State != jobs.ItemInterrupted {
		t.Errorf("items b,c = %s, %s; want interrupted", finished.Items[1].State, finished.Items[2].State)
	}
}
