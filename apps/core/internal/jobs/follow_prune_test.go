package jobs_test

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
)

func TestSubscribeJobFiltersBeforeBuffering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	watched, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "1", Label: "Nightly"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.update",
		Target:    jobs.JobTarget{Kind: "stack", ID: "media", Label: "media"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	cur, ch, cancel, err := svc.SubscribeJob(ctx, watched.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if cur.State != jobs.StateRunning {
		t.Fatalf("initial state = %q, want running", cur.State)
	}

	// Do not read from ch yet: finish the watched job, then emit >64 unrelated
	// progress events on another job. Pre-buffer filtering must keep the
	// watched job's terminal event intact without overflow.
	if _, err := svc.Finish(ctx, watched.ID, jobs.FinishRequest{State: jobs.StateCompleted}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 80; i++ {
		if _, err := svc.UpdateProgress(ctx, other.ID, jobs.ProgressUpdate{
			Step:     strPtr("updating"),
			Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(i)},
		}); err != nil {
			t.Fatal(err)
		}
	}

	select {
	case ev := <-ch:
		if ev.Job.ID != watched.ID {
			t.Fatalf("received event for unrelated job %d, want %d", ev.Job.ID, watched.ID)
		}
		if ev.Job.State != jobs.StateCompleted {
			t.Fatalf("event state = %q, want completed", ev.Job.State)
		}
		if ev.Resync {
			t.Fatalf("unexpected Resync=true when only unrelated jobs emitted events")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watched job completion event")
	}

	// No unrelated events should remain buffered on ch.
	select {
	case ev := <-ch:
		t.Fatalf("unexpected extra event on single-job channel: job=%d state=%s", ev.Job.ID, ev.Job.State)
	default:
	}
}

func TestStreamJobSlowReaderAndOverflowResync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	mux := http.NewServeMux()
	h := jobs.NewHTTP(svc)
	h.Register(httpx.APIs{Operator: httpx.NewAPI(mux, "op", "1")})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Case 1: slow HTTP reader with >64 unrelated events after completion.
	watched, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "1", Label: "Daily"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.update",
		Target:    jobs.JobTarget{Kind: "stack", ID: "app", Label: "app"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	streamCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, fmt.Sprintf("%s/api/jobs/%d/stream", srv.URL, watched.ID), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	// Read only the initial running event, then pause reading while watched
	// completes and other emits 80 unrelated updates.
	sc := bufio.NewScanner(resp.Body)
	first, ok := readNextSSEJob(t, sc)
	if !ok || first.ID != watched.ID || first.State != jobs.StateRunning {
		t.Fatalf("first event = %+v (ok=%v), want running job %d", first, ok, watched.ID)
	}

	if _, err := svc.Finish(ctx, watched.ID, jobs.FinishRequest{State: jobs.StateCompleted}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 80; i++ {
		if _, err := svc.UpdateProgress(ctx, other.ID, jobs.ProgressUpdate{
			Step:     strPtr("copy"),
			Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(i)},
		}); err != nil {
			t.Fatal(err)
		}
	}

	var gotTerminal bool
	for {
		j, ok := readNextSSEJob(t, sc)
		if !ok {
			break
		}
		if j.ID != watched.ID {
			t.Fatalf("stream emitted unrelated job %d", j.ID)
		}
		if j.State == jobs.StateCompleted {
			gotTerminal = true
		}
	}
	if !gotTerminal {
		t.Fatal("stream closed without delivering watched job completion")
	}

	// Case 2: watched job itself overflows its 64-event buffer before finishing.
	noisy, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "2", Label: "Large"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	req2, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, fmt.Sprintf("%s/api/jobs/%d/stream", srv.URL, noisy.ID), nil)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()

	sc2 := bufio.NewScanner(resp2.Body)
	first2, ok := readNextSSEJob(t, sc2)
	if !ok || first2.ID != noisy.ID || first2.State != jobs.StateRunning {
		t.Fatalf("first2 = %+v (ok=%v), want running job %d", first2, ok, noisy.ID)
	}

	for i := 1; i <= 80; i++ {
		if _, err := svc.UpdateProgress(ctx, noisy.ID, jobs.ProgressUpdate{
			Step:     strPtr("upload"),
			Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(i)},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Finish(ctx, noisy.ID, jobs.FinishRequest{State: jobs.StateCompleted}); err != nil {
		t.Fatal(err)
	}

	var sawCompleted bool
	for {
		j, ok := readNextSSEJob(t, sc2)
		if !ok {
			break
		}
		if j.State == jobs.StateCompleted {
			sawCompleted = true
		}
	}
	if !sawCompleted {
		t.Fatal("stream did not deliver completion after own-job buffer overflow")
	}
}

func TestStreamJobHeartbeatResyncsTerminalState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	mux := http.NewServeMux()
	h := jobs.NewHTTP(svc)
	jobs.SetTestHeartbeat(h, 20*time.Millisecond)
	h.Register(httpx.APIs{Operator: httpx.NewAPI(mux, "op", "1")})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	j, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "audit",
		Action:    "audit.run",
		Target:    jobs.JobTarget{Kind: "audit", Label: "Security audit"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	streamCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, fmt.Sprintf("%s/api/jobs/%d/stream", srv.URL, j.ID), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	sc := bufio.NewScanner(resp.Body)
	first, ok := readNextSSEJob(t, sc)
	if !ok || first.State != jobs.StateRunning {
		t.Fatalf("first event = %+v (ok=%v), want running", first, ok)
	}

	// Transition the row directly in SQLite (bypassing publish) to prove the
	// heartbeat resyncs authoritative state and closes the stream.
	nowMS := time.Now().UTC().UnixMilli()
	if _, err := st.Queries().FinishJob(ctx, store.FinishJobParams{
		State:      string(jobs.StateCompleted),
		UpdatedAt:  nowMS,
		FinishedAt: &nowMS,
		ID:         j.ID,
	}); err != nil {
		t.Fatal(err)
	}

	var sawCompleted bool
	for {
		evJob, ok := readNextSSEJob(t, sc)
		if !ok {
			break
		}
		if evJob.State == jobs.StateCompleted {
			sawCompleted = true
		}
	}
	if !sawCompleted {
		t.Fatal("heartbeat did not resync terminal job state and close stream")
	}
}

func TestStreamJobsGlobalOverflowResyncsSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	svc := jobs.New(st, nil)

	j1, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "1", Label: "Nightly"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	j2, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.update",
		Target:    jobs.JobTarget{Kind: "stack", ID: "app", Label: "app"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify Subscribe sets Resync=true when >64 events overflow the buffer.
	_, ch, cancelSub, err := svc.Subscribe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelSub()

	if _, err := svc.Finish(ctx, j1.ID, jobs.FinishRequest{State: jobs.StateCompleted}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 80; i++ {
		if _, err := svc.UpdateProgress(ctx, j2.ID, jobs.ProgressUpdate{
			Step:     strPtr("copy"),
			Progress: &jobs.JobProgress{Kind: jobs.ProgressItems, Current: int64(i)},
		}); err != nil {
			t.Fatal(err)
		}
	}

	sawResync := false
	for len(ch) > 0 {
		ev := <-ch
		if ev.Resync {
			sawResync = true
		}
	}
	if !sawResync {
		t.Fatal("expected Subscribe to mark overflowed events with Resync=true")
	}
}

func TestPruneJobsUsesWaitJobIDIndexAndVolume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, dbPath := storetest.Open(t)
	svc := jobs.New(st, nil)

	rawDB, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer rawDB.Close()

	// 1. Verify the partial index exists and both prune statements use it for
	// the wait_job_id foreign key instead of scanning jobs.
	queries := []struct {
		name string
		sql  string
	}{
		{
			name: "PruneCompletedJobs",
			sql: `EXPLAIN QUERY PLAN
DELETE FROM jobs
WHERE state IN ('completed', 'canceled')
  AND finished_at IS NOT NULL
  AND finished_at < ?1
  AND (problem_key = '' OR NOT EXISTS (SELECT 1 FROM notification_problems p WHERE p.key = jobs.problem_key))`,
		},
		{
			name: "PruneFailedJobs",
			sql: `EXPLAIN QUERY PLAN
DELETE FROM jobs
WHERE state IN ('failed', 'partially_completed', 'rolled_back', 'interrupted', 'unknown')
  AND finished_at IS NOT NULL
  AND finished_at < ?1
  AND (problem_key = '' OR NOT EXISTS (SELECT 1 FROM notification_problems p WHERE p.key = jobs.problem_key))`,
		},
	}
	for _, q := range queries {
		rows, err := rawDB.QueryContext(ctx, q.sql, time.Now().UnixMilli())
		if err != nil {
			t.Fatalf("EXPLAIN %s: %v", q.name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				_ = rows.Close()
				t.Fatalf("scan plan %s: %v", q.name, err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		joined := strings.Join(plan, "\n")
		if !strings.Contains(joined, "jobs_wait_job_id") {
			t.Fatalf("%s query plan did not use jobs_wait_job_id index:\n%s", q.name, joined)
		}
		for _, line := range plan {
			if strings.Contains(line, "SCAN jobs") {
				t.Fatalf("%s query plan contains full table scan %q:\n%s", q.name, line, joined)
			}
		}
	}

	// 2. Volume test: many repeated scheduled failures sharing one open problem
	// key alongside expired completed/failed jobs and active waiters.
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	const (
		openKey            = "backup:nightly-repeated"
		repeatedOpenFailed = 2000
		expiredCompleted   = 2000
		expiredFailed      = 500
		activeWaiters      = 10
	)
	if err := st.Queries().UpsertNotificationProblem(ctx, store.UpsertNotificationProblemParams{
		Key:        openKey,
		Title:      "Backup failed",
		OpenedAt:   now.Add(-200 * day).UnixMilli(),
		LastSentAt: now.Add(-1 * day).UnixMilli(),
		Count:      repeatedOpenFailed,
	}); err != nil {
		t.Fatal(err)
	}

	tx, err := rawDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	insertSQL := `INSERT INTO jobs (
		feature, action, target_kind, target_id, target_label,
		initiator_kind, initiator_name, state, wait_job_id, problem_key,
		created_at, updated_at, finished_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	stmt, err := tx.PrepareContext(ctx, insertSQL)
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}

	var expiredCompletedIDs []int64
	oldCompletedTS := now.Add(-45 * day).UnixMilli()
	for i := 0; i < expiredCompleted; i++ {
		res, err := stmt.ExecContext(ctx,
			"backups", "backup.run", "backup", "daily", "Daily",
			"schedule", "Daily", "completed", nil, "",
			oldCompletedTS, oldCompletedTS, oldCompletedTS,
		)
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		if i < activeWaiters {
			expiredCompletedIDs = append(expiredCompletedIDs, id)
		}
	}

	oldFailedTS := now.Add(-120 * day).UnixMilli()
	for i := 0; i < expiredFailed; i++ {
		if _, err := stmt.ExecContext(ctx,
			"backups", "backup.run", "backup", "weekly", "Weekly",
			"schedule", "Weekly", "failed", nil, "",
			oldFailedTS, oldFailedTS, oldFailedTS,
		); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}

	// Repeated scheduled failures sharing one continuously open problem key.
	for i := 0; i < repeatedOpenFailed; i++ {
		ts := now.Add(-time.Duration(95+i%60) * day).UnixMilli()
		if _, err := stmt.ExecContext(ctx,
			"backups", "backup.run", "backup", "nightly", "Nightly",
			"schedule", "Nightly", "failed", nil, openKey,
			ts, ts, ts,
		); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}

	// Active jobs referencing soon-to-be-pruned parents via wait_job_id.
	var waiterIDs []int64
	activeTS := now.Add(-1 * time.Hour).UnixMilli()
	for i := 0; i < activeWaiters; i++ {
		res, err := stmt.ExecContext(ctx,
			"backups", "backup.run", "backup", fmt.Sprintf("wait-%d", i), "Waiter",
			"operator", "", "queued", expiredCompletedIDs[i], "",
			activeTS, activeTS, nil,
		)
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		waiterIDs = append(waiterIDs, id)
	}

	if err := stmt.Close(); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	svc.SetClock(func() time.Time { return now })
	start := time.Now()
	pruned, err := svc.Prune(ctx)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	wantPruned := int64(expiredCompleted + expiredFailed)
	if pruned != wantPruned {
		t.Fatalf("pruned = %d, want %d", pruned, wantPruned)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("Prune took %s on %d rows (want < 5s)", elapsed, repeatedOpenFailed+expiredCompleted+expiredFailed+activeWaiters)
	}

	// Repeated scheduled failures with the open problem key and active waiters remain.
	var remaining int
	if err := rawDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	wantRemaining := repeatedOpenFailed + activeWaiters
	if remaining != wantRemaining {
		t.Fatalf("remaining jobs = %d, want %d", remaining, wantRemaining)
	}

	// Foreign key ON DELETE SET NULL cleared wait_job_id on surviving waiters.
	for _, id := range waiterIDs {
		got, err := svc.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get waiter %d: %v", id, err)
		}
		if got.Wait != nil && got.Wait.BlockingJobID != nil {
			t.Fatalf("waiter %d still references pruned wait_job_id=%d", id, *got.Wait.BlockingJobID)
		}
	}

	// Second prune with all repeated open-problem failures still present is a fast no-op.
	pruned2, err := svc.Prune(ctx)
	if err != nil {
		t.Fatalf("second Prune: %v", err)
	}
	if pruned2 != 0 {
		t.Fatalf("second Prune = %d, want 0", pruned2)
	}
}

func readNextSSEJob(t *testing.T, sc *bufio.Scanner) (jobs.Job, bool) {
	t.Helper()
	var eventName string
	var dataLines []string
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if len(dataLines) > 0 && (eventName == "job" || eventName == "") {
				var j jobs.Job
				if err := json.Unmarshal([]byte(strings.Join(dataLines, "\n")), &j); err == nil && j.ID > 0 {
					return j, true
				}
			}
			eventName = ""
			dataLines = nil
			continue
		}
		if v, ok := strings.CutPrefix(line, "event:"); ok {
			eventName = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimSpace(v))
		}
	}
	return jobs.Job{}, false
}
