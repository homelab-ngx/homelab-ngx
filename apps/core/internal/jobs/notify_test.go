package jobs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
)

type captureSender struct {
	mu       sync.Mutex
	payloads []notifications.Payload
}

func (c *captureSender) Send(_ context.Context, p notifications.Payload) error {
	c.mu.Lock()
	c.payloads = append(c.payloads, p)
	c.mu.Unlock()
	return nil
}

func (c *captureSender) list() []notifications.Payload {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]notifications.Payload, len(c.payloads))
	copy(out, c.payloads)
	return out
}

type staticTargets struct {
	targets []notifications.Target
}

func (s staticTargets) Targets(context.Context) ([]notifications.Target, error) {
	return s.targets, nil
}

func newJobsWithNotifier(t *testing.T, linkBase string, targets notifications.Targets) (*jobs.Service, *notifications.Notifier, *store.Store, *time.Time) {
	t.Helper()
	st, _ := storetest.Open(t)

	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	notifier := notifications.New(notifications.Config{
		Targets:  targets,
		LinkBase: linkBase,
	}, notifications.NewDBStore(st), clock)

	svc := jobs.New(st, nil)
	svc.SetClock(clock)
	svc.UseNotifier(notifier)
	return svc, notifier, st, &now
}

func TestJobsNotifyQuietOnSuccessAndCancel(t *testing.T) {
	ctx := context.Background()
	sender := &captureSender{}
	svc, notifier, _, _ := newJobsWithNotifier(t, "https://homelab.example", staticTargets{
		targets: []notifications.Target{{Name: "hook", Sender: sender}},
	})

	j1, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "stacks",
		Action:    "stack.update",
		Target:    jobs.JobTarget{Kind: "stack", ID: "media", Label: "Media"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatalf("create j1: %v", err)
	}
	if _, err := svc.Finish(ctx, j1.ID, jobs.FinishRequest{State: jobs.StateCompleted, OutcomeCode: "healthy"}); err != nil {
		t.Fatalf("finish j1: %v", err)
	}

	j2, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "backups",
		Action:    "backup.run",
		Target:    jobs.JobTarget{Kind: "backup", ID: "1", Label: "Nightly"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatalf("create j2: %v", err)
	}
	if _, err := svc.Finish(ctx, j2.ID, jobs.FinishRequest{State: jobs.StateCanceled, OutcomeCode: "canceled"}); err != nil {
		t.Fatalf("finish j2: %v", err)
	}

	snap, err := notifier.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(snap.Open) != 0 {
		t.Fatalf("expected no open problems, got %v", snap.Open)
	}
	logEntries, err := notifier.Log(ctx, 0, 20)
	if err != nil {
		t.Fatalf("log: %v", err)
	}
	if len(logEntries) != 0 {
		t.Fatalf("expected quiet success/cancel with 0 log entries, got %d", len(logEntries))
	}
	if len(sender.list()) != 0 {
		t.Fatalf("expected 0 external deliveries, got %d", len(sender.list()))
	}
}

func TestJobsNotifyBidirectionalReadSyncAndOpenProblemPreserved(t *testing.T) {
	ctx := context.Background()
	svc, notifier, _, _ := newJobsWithNotifier(t, "https://homelab.example", nil)

	// Direction 1: Reading a failed job in Jobs clears notification read status,
	// decrements unread_failed, and leaves the underlying problem open.
	j1, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:    "backups",
		Action:     "backup.run",
		Target:     jobs.JobTarget{Kind: "backup", ID: "4", Label: "Nightly"},
		Initiator:  jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "Nightly"},
		State:      jobs.StateRunning,
		ProblemKey: "backup:4",
	})
	if err != nil {
		t.Fatalf("create j1: %v", err)
	}
	j1, err = svc.Finish(ctx, j1.ID, jobs.FinishRequest{
		State: jobs.StateFailed,
		Error: &jobs.JobError{Code: "failure", Message: "destination offline"},
	})
	if err != nil {
		t.Fatalf("finish j1: %v", err)
	}
	if j1.NotificationID == nil || *j1.NotificationID <= 0 {
		t.Fatalf("expected job to link to notification_id, got %v", j1.NotificationID)
	}
	if !j1.ProblemOpen {
		t.Fatalf("expected job.ProblemOpen to be true")
	}
	if j1.Severity != jobs.SeverityError {
		t.Fatalf("expected error severity, got %q", j1.Severity)
	}

	counts, err := svc.Counts(ctx)
	if err != nil {
		t.Fatalf("counts: %v", err)
	}
	if counts.UnreadFailed != 1 {
		t.Fatalf("expected 1 unread failed job, got %d", counts.UnreadFailed)
	}

	// Mark read from Jobs side.
	j1Read, err := svc.MarkReadJob(ctx, j1.ID)
	if err != nil {
		t.Fatalf("mark read job: %v", err)
	}
	if j1Read.ReadAt == nil {
		t.Fatalf("expected job.ReadAt to be set")
	}
	if !j1Read.ProblemOpen {
		t.Fatalf("reading a failure must leave the underlying problem open")
	}
	counts, _ = svc.Counts(ctx)
	if counts.UnreadFailed != 0 {
		t.Fatalf("expected 0 unread failed jobs after reading, got %d", counts.UnreadFailed)
	}
	snap, err := notifier.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	prob, ok := snap.Open["backup:4"]
	if !ok {
		t.Fatalf("expected backup:4 problem to remain open after reading")
	}
	if prob.ReadAt == nil {
		t.Fatalf("expected open problem read_at to be synced from Jobs")
	}
	if prob.JobID == nil || *prob.JobID != j1.ID {
		t.Fatalf("expected open problem job_id=%d, got %v", j1.ID, prob.JobID)
	}
	entries, _ := notifier.Log(ctx, 0, 10)
	if len(entries) != 1 || entries[0].ReadAt == nil {
		t.Fatalf("expected linked notification entry to be marked read, got %+v", entries)
	}

	// Direction 2: Reading in Notifications clears Jobs unread_failed and sets read_at
	// while keeping the underlying problem open.
	j2, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:    "stacks",
		Action:     "stack.update",
		Target:     jobs.JobTarget{Kind: "stack", ID: "photos", Label: "Photos"},
		Initiator:  jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:      jobs.StateRunning,
		ProblemKey: "stack:photos",
	})
	if err != nil {
		t.Fatalf("create j2: %v", err)
	}
	if _, err := svc.Finish(ctx, j2.ID, jobs.FinishRequest{
		State: jobs.StateInterrupted,
		Error: &jobs.JobError{Code: "interrupted", Message: "daemon restarted"},
	}); err != nil {
		t.Fatalf("finish j2: %v", err)
	}

	counts, _ = svc.Counts(ctx)
	if counts.UnreadFailed != 1 {
		t.Fatalf("expected 1 unread failed job (j2), got %d", counts.UnreadFailed)
	}
	if _, err := notifier.MarkRead(ctx, 0); err != nil {
		t.Fatalf("notifier mark read: %v", err)
	}
	counts, _ = svc.Counts(ctx)
	if counts.UnreadFailed != 0 {
		t.Fatalf("expected 0 unread failed jobs after Notifications mark-read, got %d", counts.UnreadFailed)
	}
	j2After, err := svc.Get(ctx, j2.ID)
	if err != nil {
		t.Fatalf("get j2: %v", err)
	}
	if j2After.ReadAt == nil {
		t.Fatalf("expected j2.ReadAt to be set by Notifications mark-read")
	}
	if !j2After.ProblemOpen {
		t.Fatalf("expected j2 problem to remain open after Notifications mark-read")
	}
	if j2After.Severity != jobs.SeverityWarning {
		t.Fatalf("expected interrupted job severity warning, got %q", j2After.Severity)
	}
}

func TestJobsRepeatedBackupFailuresAndSuccessfulRetryRecovery(t *testing.T) {
	ctx := context.Background()
	sender := &captureSender{}
	svc, notifier, _, now := newJobsWithNotifier(t, "https://homelab.example", staticTargets{
		targets: []notifications.Target{{Name: "hook", Sender: sender}},
	})

	// First scheduled backup failure.
	a1, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:    "backups",
		Action:     "backup.run",
		Target:     jobs.JobTarget{Kind: "backup", ID: "7", Label: "Offsite"},
		Initiator:  jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "Offsite"},
		State:      jobs.StateRunning,
		ProblemKey: "backup:7",
		Retryable:  true,
	})
	if err != nil {
		t.Fatalf("create a1: %v", err)
	}
	a1, err = svc.Finish(ctx, a1.ID, jobs.FinishRequest{
		State: jobs.StateFailed,
		Error: &jobs.JobError{Code: "failure", Message: "connection refused"},
	})
	if err != nil {
		t.Fatalf("finish a1: %v", err)
	}

	// Second scheduled failure 1 hour later (before 24h reminder).
	*now = now.Add(time.Hour)
	a2, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:    "backups",
		Action:     "backup.run",
		Target:     jobs.JobTarget{Kind: "backup", ID: "7", Label: "Offsite"},
		Initiator:  jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "Offsite"},
		State:      jobs.StateRunning,
		ProblemKey: "backup:7",
		Retryable:  true,
	})
	if err != nil {
		t.Fatalf("create a2: %v", err)
	}
	a2, err = svc.Finish(ctx, a2.ID, jobs.FinishRequest{
		State: jobs.StateFailed,
		Error: &jobs.JobError{Code: "failure", Message: "bucket quota exceeded"},
	})
	if err != nil {
		t.Fatalf("finish a2: %v", err)
	}

	// Only 1 external delivery (no duplicate spam before reminder), 1 open problem
	// updated to point to the latest attempt a2, and a1 preserved in history.
	if got := len(sender.list()); got != 1 {
		t.Fatalf("expected 1 external delivery for repeated failure, got %d", got)
	}
	if sender.list()[0].URL != "https://homelab.example/jobs?job=1" {
		t.Fatalf("unexpected external URL: %q", sender.list()[0].URL)
	}
	snap, _ := notifier.Snapshot(ctx)
	if len(snap.Open) != 1 {
		t.Fatalf("expected 1 open problem, got %d", len(snap.Open))
	}
	prob := snap.Open["backup:7"]
	if prob.Count != 2 {
		t.Fatalf("expected problem count=2, got %d", prob.Count)
	}
	if prob.JobID == nil || *prob.JobID != a2.ID {
		t.Fatalf("expected problem to link to latest attempt %d, got %v", a2.ID, prob.JobID)
	}
	if prob.Path != "/jobs?job=2" {
		t.Fatalf("expected problem path /jobs?job=2, got %q", prob.Path)
	}

	// Successful retry resolves the problem and preserves earlier failed attempts.
	*now = now.Add(10 * time.Minute)
	retryJob, err := svc.CreateRetry(ctx, a2.ID, jobs.JobInitiator{Kind: jobs.InitiatorOperator})
	if err != nil {
		t.Fatalf("create retry: %v", err)
	}
	if _, err := svc.Finish(ctx, retryJob.ID, jobs.FinishRequest{State: jobs.StateCompleted, OutcomeCode: "success"}); err != nil {
		t.Fatalf("finish retry: %v", err)
	}

	snap, _ = notifier.Snapshot(ctx)
	if len(snap.Open) != 0 {
		t.Fatalf("expected problem resolved after successful retry, got %v", snap.Open)
	}
	// Earlier failed attempts remain preserved.
	if got1, err := svc.Get(ctx, a1.ID); err != nil || got1.State != jobs.StateFailed {
		t.Fatalf("expected earlier attempt a1 preserved, got %+v err=%v", got1, err)
	}
	if got2, err := svc.Get(ctx, a2.ID); err != nil || got2.State != jobs.StateFailed || got2.ProblemOpen {
		t.Fatalf("expected earlier attempt a2 preserved with problem_open=false, got %+v err=%v", got2, err)
	}
	// Resolved notification links to the recovery attempt.
	logEntries, _ := notifier.Log(ctx, 0, 10)
	if len(logEntries) < 2 || logEntries[0].Kind != notifications.KindResolved {
		t.Fatalf("expected resolved log entry, got %+v", logEntries)
	}
	if logEntries[0].JobID == nil || *logEntries[0].JobID != retryJob.ID {
		t.Fatalf("expected resolved entry linked to recovery job %d, got %v", retryJob.ID, logEntries[0].JobID)
	}
}

func TestJobsGroupedFailureSingleNotificationAndHighestSeverity(t *testing.T) {
	ctx := context.Background()
	sender := &captureSender{}
	svc, notifier, _, _ := newJobsWithNotifier(t, "https://homelab.example", staticTargets{
		targets: []notifications.Target{{Name: "hook", Sender: sender}},
	})

	j, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "system",
		Action:    "system.boot_stacks",
		Target:    jobs.JobTarget{Kind: "stacks", ID: "boot", Label: "Autostart stacks"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorSystem, Name: "boot"},
		State:     jobs.StateRunning,
		Items: []jobs.ItemSpec{
			{Key: "photos", Label: "Photos", State: jobs.ItemCompleted},
			{Key: "media", Label: "Media", State: jobs.ItemFailed, Error: &jobs.JobError{Message: "health check failed"}},
			{Key: "vault", Label: "Vault", State: jobs.ItemFailed, Severity: jobs.SeverityCritical, Error: &jobs.JobError{Message: "storage corrupted"}},
		},
	})
	if err != nil {
		t.Fatalf("create grouped job: %v", err)
	}
	finished, err := svc.Finish(ctx, j.ID, jobs.FinishRequest{
		State:       jobs.StatePartiallyCompleted,
		OutcomeCode: "partial",
	})
	if err != nil {
		t.Fatalf("finish grouped job: %v", err)
	}
	// Group outcome is partially_completed, but highest severity among items is critical!
	if finished.State != jobs.StatePartiallyCompleted {
		t.Fatalf("expected state partially_completed, got %q", finished.State)
	}
	if finished.Severity != jobs.SeverityCritical {
		t.Fatalf("expected highest item severity critical, got %q", finished.Severity)
	}

	// Exactly ONE notification listing the affected items with Critical level.
	entries, _ := notifier.Log(ctx, 0, 10)
	if len(entries) != 1 {
		t.Fatalf("expected 1 grouped notification, got %d", len(entries))
	}
	if entries[0].Level != notifications.LevelCritical {
		t.Fatalf("expected notification level critical, got %q", entries[0].Level)
	}
	if !strings.Contains(entries[0].Body, "Media") || !strings.Contains(entries[0].Body, "Vault") {
		t.Fatalf("expected affected items in notification body, got %q", entries[0].Body)
	}
	if strings.Contains(entries[0].Body, "Photos") {
		t.Fatalf("did not expect unaffected item Photos in failure body, got %q", entries[0].Body)
	}
	payloads := sender.list()
	if len(payloads) != 1 || payloads[0].Level != notifications.LevelCritical {
		t.Fatalf("expected 1 external critical payload, got %+v", payloads)
	}
	if payloads[0].JobID == nil || *payloads[0].JobID != j.ID {
		t.Fatalf("expected payload job_id=%d, got %v", j.ID, payloads[0].JobID)
	}
}

func TestJobsExpiredHistoryRespectsOpenProblemsAndPreservesUnrelatedNotifications(t *testing.T) {
	ctx := context.Background()
	svc, notifier, _, now := newJobsWithNotifier(t, "https://homelab.example", nil)

	// Unrelated notification stays preserved.
	if _, err := notifier.Report(ctx, notifications.Problem{
		Key:      "unit:caddy.service",
		Title:    "caddy failed",
		Severity: notifications.Alert,
		Level:    notifications.LevelError,
	}); err != nil {
		t.Fatalf("report unrelated: %v", err)
	}

	// Failed job with open problem.
	j, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:    "backups",
		Action:     "backup.run",
		Target:     jobs.JobTarget{Kind: "backup", ID: "9", Label: "Archive"},
		Initiator:  jobs.JobInitiator{Kind: jobs.InitiatorSchedule, Name: "Archive"},
		State:      jobs.StateRunning,
		ProblemKey: "backup:9",
	})
	if err != nil {
		t.Fatalf("create j: %v", err)
	}
	if _, err := svc.Finish(ctx, j.ID, jobs.FinishRequest{
		State: jobs.StateFailed,
		Error: &jobs.JobError{Message: "disk full"},
	}); err != nil {
		t.Fatalf("finish j: %v", err)
	}

	// Advance 120 days (> 90-day failure retention): open problem prevents pruning!
	*now = now.Add(120 * 24 * time.Hour)
	if pruned, err := svc.Prune(ctx); err != nil || pruned != 0 {
		t.Fatalf("expected 0 pruned while problem open, got pruned=%d err=%v", pruned, err)
	}
	if _, err := svc.Get(ctx, j.ID); err != nil {
		t.Fatalf("expected job preserved while problem open, got %v", err)
	}

	// Resolve the problem -> now pruning removes the expired job, while unrelated
	// notification problem stays open.
	if _, err := notifier.Resolve(ctx, "backup:9"); err != nil {
		t.Fatalf("resolve backup:9: %v", err)
	}
	if pruned, err := svc.Prune(ctx); err != nil || pruned != 1 {
		t.Fatalf("expected 1 pruned after resolution, got pruned=%d err=%v", pruned, err)
	}
	snap, _ := notifier.Snapshot(ctx)
	if _, ok := snap.Open["unit:caddy.service"]; !ok {
		t.Fatalf("expected unrelated notification problem preserved")
	}
}

func TestNotificationsAndJobsRedactForStackCallers(t *testing.T) {
	ctx := context.Background()
	svc, notifier, st, _ := newJobsWithNotifier(t, "https://homelab.example", nil)

	j, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:    "backups",
		Action:     "backup.run",
		Target:     jobs.JobTarget{Kind: "backup", ID: "3", Label: "SecretBackup"},
		Initiator:  jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:      jobs.StateRunning,
		ProblemKey: "backup:3",
	})
	if err != nil {
		t.Fatalf("create j: %v", err)
	}
	if _, err := svc.Finish(ctx, j.ID, jobs.FinishRequest{
		State: jobs.StateFailed,
		Error: &jobs.JobError{Message: "failed"},
	}); err != nil {
		t.Fatalf("finish j: %v", err)
	}
	if _, err := svc.MarkReadJob(ctx, j.ID); err != nil {
		t.Fatalf("mark read: %v", err)
	}

	opMux := http.NewServeMux()
	stackMux := http.NewServeMux()
	apis := httpx.APIs{
		Operator: httpx.NewAPI(opMux, "t", "1"),
		Stack:    httpx.NewAPI(stackMux, "t", "1"),
	}
	jobs.NewHTTP(svc).Register(apis)
	notifications.NewHTTP(notifier, notifications.NewChannels(st, "")).Register(apis)

	// Stack caller with read grant hits /notifications and /notifications/log on stack router.
	stackReq := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req = req.WithContext(httpx.WithCallerStack(req.Context(), "homepage"))
		rec := httptest.NewRecorder()
		stackMux.ServeHTTP(rec, req)
		return rec
	}

	rec := stackReq(http.MethodGet, "/api/notifications")
	if rec.Code != http.StatusOK {
		t.Fatalf("stack GET /api/notifications: %d %s", rec.Code, rec.Body.String())
	}
	var snap notifications.NotificationsSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	p := snap.Open["backup:3"]
	if p.JobID != nil || p.ReadAt != nil || strings.HasPrefix(p.Path, "/jobs") {
		t.Fatalf("stack snapshot leaked job details: %+v", p)
	}
	if _, leaked := p.Fields["job_id"]; leaked {
		t.Fatalf("stack snapshot leaked fields.job_id: %+v", p.Fields)
	}

	recLog := stackReq(http.MethodGet, "/api/notifications/log")
	if recLog.Code != http.StatusOK {
		t.Fatalf("stack GET /api/notifications/log: %d %s", recLog.Code, recLog.Body.String())
	}
	var logEntries []notifications.NotificationLogEntry
	if err := json.Unmarshal(recLog.Body.Bytes(), &logEntries); err != nil {
		t.Fatalf("decode log: %v", err)
	}
	for _, e := range logEntries {
		if e.JobID != nil || e.ReadAt != nil || strings.HasPrefix(e.Path, "/jobs") {
			t.Fatalf("stack log leaked job details: %+v", e)
		}
	}

	// Stack caller cannot call POST /api/jobs/{id}/read (operator-only).
	readReq := httptest.NewRequest(http.MethodPost, "/api/jobs/1/read", nil)
	readReq = readReq.WithContext(httpx.WithCallerStack(readReq.Context(), "homepage"))
	readRec := httptest.NewRecorder()
	stackMux.ServeHTTP(readRec, readReq)
	if readRec.Code == http.StatusOK {
		t.Fatalf("stack caller should not be allowed to POST /api/jobs/{id}/read")
	}
}

func TestJobsNotifyHostInstallFailureUsesHostUpdateCodeAndTitle(t *testing.T) {
	ctx := context.Background()
	svc, notifier, _, _ := newJobsWithNotifier(t, "https://homelab.example", nil)

	j, err := svc.Create(ctx, jobs.CreateRequest{
		Feature:   "updates",
		Action:    "update.install",
		Target:    jobs.JobTarget{Kind: "host", ID: "release", Label: "Host Release"},
		Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:     jobs.StateRunning,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := svc.Finish(ctx, j.ID, jobs.FinishRequest{
		State: jobs.StateFailed,
		Error: &jobs.JobError{Code: "failed", Message: "checksum mismatch"},
	}); err != nil {
		t.Fatalf("finish: %v", err)
	}
	entries, err := notifier.Log(ctx, 0, 10)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 notification entry, got %+v (err=%v)", entries, err)
	}
	if entries[0].Code != notifications.CodeHostUpdateFailed || entries[0].Title != "Host update failed" {
		t.Fatalf("got code=%q title=%q, want host_update_failed / Host update failed", entries[0].Code, entries[0].Title)
	}
}

func TestMarkReadBatchesLinkedJobsInOneTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, notifier, st, _ := newJobsWithNotifier(t, "https://homelab.example", nil)

	const numJobs = 100
	jobIDs := make([]int64, 0, numJobs)
	for i := range numJobs {
		j, err := svc.Create(ctx, jobs.CreateRequest{
			Feature:   "stacks",
			Action:    "stack.update",
			Target:    jobs.JobTarget{Kind: "stack", ID: fmt.Sprintf("app-%03d", i), Label: fmt.Sprintf("App %03d", i)},
			Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:     jobs.StateRunning,
		})
		if err != nil {
			t.Fatalf("create job %d: %v", i, err)
		}
		if _, err := svc.Finish(ctx, j.ID, jobs.FinishRequest{
			State: jobs.StateFailed,
			Error: &jobs.JobError{Code: "failed", Message: "boom"},
		}); err != nil {
			t.Fatalf("finish job %d: %v", i, err)
		}
		jobIDs = append(jobIDs, j.ID)
	}

	_, ch, cancel, err := svc.Subscribe(ctx)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	var evMu sync.Mutex
	seenEvents := make(map[int64]bool, numJobs)
	doneDrain := make(chan struct{})
	go func() {
		defer close(doneDrain)
		for ev := range ch {
			if ev.Job.ReadAt != nil {
				evMu.Lock()
				seenEvents[ev.Job.ID] = true
				evMu.Unlock()
			}
		}
	}()

	commitsBefore := st.WriteCommits()
	txBefore := st.TxCommits()
	if _, err := notifier.MarkRead(ctx, 0); err != nil {
		cancel()
		<-doneDrain
		t.Fatalf("MarkRead: %v", err)
	}
	commits := st.WriteCommits() - commitsBefore
	txCommits := st.TxCommits() - txBefore
	cancel()
	<-doneDrain

	// SetReadUpTo (1) + MarkProblemsReadUpTo (1) + markReadFromNotifications (1) = 3 commits.
	// Previously this performed ~102 commits (100 separate MarkJobRead autocommits).
	if commits > 3 {
		t.Fatalf("MarkRead with %d unread failed jobs performed %d write commits (tx=%d), want <= 3", numJobs, commits, txCommits)
	}
	t.Logf("MarkRead with %d unread failed jobs: %d write commits (%d tx)", numJobs, commits, txCommits)

	for _, id := range jobIDs {
		got, err := svc.Get(ctx, id)
		if err != nil {
			t.Fatalf("get job %d: %v", id, err)
		}
		if got.ReadAt == nil {
			t.Fatalf("job %d was not marked read", id)
		}
	}
	evMu.Lock()
	eventCount := len(seenEvents)
	evMu.Unlock()
	if eventCount != numJobs {
		t.Fatalf("received read events for %d/%d jobs", eventCount, numJobs)
	}
}
