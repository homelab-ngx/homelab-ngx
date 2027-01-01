package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/urfave/cli/v2"

	"homelab-ngx.com/core/internal/jobs"
)

func captureJobsStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return buf.String(), runErr
}

func TestJobsListAndShowCLI(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	fin := now.Add(15 * time.Second)
	prevID := int64(1)
	total := int64(4)
	sample := jobs.Job{
		ID:          2,
		Feature:     "stacks",
		Action:      "stack.bulk_update",
		Target:      jobs.JobTarget{Kind: "stacks", Label: "4 stacks"},
		Initiator:   jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		State:       jobs.StatePartiallyCompleted,
		OutcomeCode: "partial",
		Step:        "health",
		Steps:       []string{"build", "switch", "health"},
		Progress:    &jobs.JobProgress{Kind: jobs.ProgressItems, Current: 2, Total: &total},
		Error:       &jobs.JobError{Code: "partial", Message: "1 stack failed health checks."},
		Links:       jobs.JobLinks{FeaturePath: "/stacks", LogUnit: "homelab-daemon.service"},
		Attempt:     2,
		RetryOf:     &prevID,
		RetriedBy:   []int64{},
		ItemCount:   4,
		Items: []jobs.JobItem{
			{Key: "immich", Label: "Immich", State: jobs.ItemCompleted, Step: "health"},
			{Key: "photos", Label: "Photos", State: jobs.ItemSkipped, Step: "up_to_date"},
			{Key: "notes", Label: "Notes", State: jobs.ItemQueued, Step: "queued"},
			{Key: "paperless", Label: "Paperless", State: jobs.ItemFailed, Step: "health", Error: &jobs.JobError{Message: "Unit inactive"}},
		},
		CreatedAt:  now,
		StartedAt:  &now,
		UpdatedAt:  fin,
		FinishedAt: &fin,
	}

	var lastQuery string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/jobs", func(w http.ResponseWriter, r *http.Request) {
		lastQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jobs.JobListResponse{
			Jobs:    []jobs.Job{sample},
			Counts:  jobs.JobCounts{UnreadFailed: 1},
			HasMore: false,
		})
	})
	mux.HandleFunc("GET /api/jobs/2", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(sample)
	})
	serve(t, mux)

	out, err := captureJobsStdout(t, func() error { return runApp(t, "jobs", "list", "--failed") })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastQuery, "filter=failed") {
		t.Fatalf("query = %q, want filter=failed", lastQuery)
	}
	if !strings.Contains(out, "Partially completed") || !strings.Contains(out, "stack.bulk_update") {
		t.Fatalf("list output:\n%s", out)
	}

	jsonOut, err := captureJobsStdout(t, func() error { return runApp(t, "--json", "jobs", "list") })
	if err != nil {
		t.Fatal(err)
	}
	var decoded jobs.JobListResponse
	if err := json.Unmarshal([]byte(jsonOut), &decoded); err != nil {
		t.Fatalf("invalid json output: %v\n%s", err, jsonOut)
	}
	if len(decoded.Jobs) != 1 || decoded.Jobs[0].ID != 2 {
		t.Fatalf("decoded = %+v", decoded)
	}

	showOut, err := captureJobsStdout(t, func() error { return runApp(t, "jobs", "show", "2") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ID:        2", "State:     Partially completed", "Initiator: User", "Attempt:   2 (retry of 1)", "2 / 4 items (50%)", "Immich", "Paperless", "Skipped", "Approved commit already applied"} {
		if !strings.Contains(showOut, want) {
			t.Errorf("show output missing %q:\n%s", want, showOut)
		}
	}

	// Unknown total omits percentage.
	noTotal := sample
	noTotal.Progress = &jobs.JobProgress{Kind: jobs.ProgressFiles, Current: 12, Total: nil}
	if got := jobProgressText(*noTotal.Progress); got != "12 files" || strings.Contains(got, "%") {
		t.Fatalf("progress without total = %q, want '12 files'", got)
	}
}

func TestJobsFollowReconnectAndExitCode(t *testing.T) {
	oldPoll := jobFollowPoll
	jobFollowPoll = 5 * time.Millisecond
	t.Cleanup(func() { jobFollowPoll = oldPoll })

	var exitCode int
	oldExiter := cli.OsExiter
	cli.OsExiter = func(code int) { exitCode = code }
	t.Cleanup(func() { cli.OsExiter = oldExiter })

	now := time.Now().UTC()
	var getCalls atomic.Int32
	var streamCalls atomic.Int32

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/jobs/7", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		n := getCalls.Add(1)
		j := jobs.Job{
			ID:        7,
			Feature:   "updates",
			Action:    "update.extension",
			Target:    jobs.JobTarget{Kind: "host", Label: "Live Extension"},
			Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:     jobs.StateRunning,
			Step:      "restart",
			CreatedAt: now,
			StartedAt: &now,
			UpdatedAt: now,
		}
		if n >= 2 {
			fin := now.Add(2 * time.Second)
			j.State = jobs.StateCompleted
			j.OutcomeCode = "healthy"
			j.FinishedAt = &fin
		}
		_ = json.NewEncoder(w).Encode(j)
	})
	mux.HandleFunc("GET /api/jobs/7/stream", func(w http.ResponseWriter, _ *http.Request) {
		streamCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		// Simulate an abrupt EOF as if the daemon restarted mid-stream.
		fmt.Fprint(w, "event: job\ndata: {\"id\":7,\"feature\":\"updates\",\"action\":\"update.extension\",\"target\":{\"kind\":\"host\"},\"initiator\":{\"kind\":\"operator\"},\"state\":\"running\",\"step\":\"restart\",\"steps\":[],\"links\":{},\"attempt\":1,\"retried_by\":[],\"items\":[],\"created_at\":\"2026-12-15T10:00:00Z\",\"updated_at\":\"2026-12-15T10:00:00Z\"}\n\n")
	})
	mux.HandleFunc("GET /api/jobs/8", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fin := now.Add(time.Second)
		_ = json.NewEncoder(w).Encode(jobs.Job{
			ID:         8,
			Feature:    "restore",
			Action:     "restore.stacks",
			Target:     jobs.JobTarget{Kind: "stacks", Label: "immich"},
			Initiator:  jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:      jobs.StateInterrupted,
			Error:      &jobs.JobError{Code: "interrupted", Message: "Interrupted by daemon restart."},
			CreatedAt:  now,
			StartedAt:  &now,
			UpdatedAt:  fin,
			FinishedAt: &fin,
		})
	})
	serve(t, mux)

	out, err := captureJobsStdout(t, func() error { return runApp(t, "--json", "jobs", "follow", "7") })
	if err != nil {
		t.Fatalf("follow 7 failed: %v", err)
	}
	var finished jobs.Job
	if err := json.Unmarshal([]byte(out), &finished); err != nil {
		t.Fatalf("follow json invalid: %v\n%s", err, out)
	}
	if finished.ID != 7 || finished.State != jobs.StateCompleted || streamCalls.Load() < 1 {
		t.Fatalf("unexpected follow result: %+v (streams=%d)", finished, streamCalls.Load())
	}

	// Non-completed terminal job prints JSON and exits with status 1.
	exitCode = 0
	outFail, err := captureJobsStdout(t, func() error { return runApp(t, "--json", "jobs", "follow", "8") })
	var exitErr cli.ExitCoder
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || exitCode != 1 {
		t.Fatalf("follow 8 err = %v exitCode=%d, want exit code 1", err, exitCode)
	}
	var failedJob jobs.Job
	if err := json.Unmarshal([]byte(outFail), &failedJob); err != nil || failedJob.State != jobs.StateInterrupted {
		t.Fatalf("follow 8 json = %q err=%v", outFail, err)
	}
}

func TestJobsCancelAndRetryCLI(t *testing.T) {
	now := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)
	prevID := int64(5)
	var canceledID, retriedID int64

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/jobs/5/cancel", func(w http.ResponseWriter, _ *http.Request) {
		canceledID = 5
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jobs.Job{
			ID:         5,
			Feature:    "backups",
			Action:     "backup.run",
			Target:     jobs.JobTarget{Kind: "backup", ID: "1", Label: "Nightly"},
			Initiator:  jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:      jobs.StateCanceled,
			Attempt:    1,
			CreatedAt:  now,
			UpdatedAt:  now,
			FinishedAt: &now,
		})
	})
	mux.HandleFunc("POST /api/jobs/5/retry", func(w http.ResponseWriter, _ *http.Request) {
		retriedID = 5
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(jobs.Job{
			ID:        6,
			Feature:   "backups",
			Action:    "backup.run",
			Target:    jobs.JobTarget{Kind: "backup", ID: "1", Label: "Nightly"},
			Initiator: jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:     jobs.StateQueued,
			Attempt:   2,
			RetryOf:   &prevID,
			CreatedAt: now,
			UpdatedAt: now,
		})
	})
	mux.HandleFunc("GET /api/jobs/6", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jobs.Job{
			ID:         6,
			Feature:    "backups",
			Action:     "backup.run",
			Target:     jobs.JobTarget{Kind: "backup", ID: "1", Label: "Nightly"},
			Initiator:  jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:      jobs.StateCompleted,
			Attempt:    2,
			RetryOf:    &prevID,
			CreatedAt:  now,
			StartedAt:  &now,
			UpdatedAt:  now,
			FinishedAt: &now,
		})
	})
	serve(t, mux)

	cancelOut, err := captureJobsStdout(t, func() error { return runApp(t, "jobs", "cancel", "5") })
	if err != nil {
		t.Fatalf("jobs cancel 5: %v", err)
	}
	if canceledID != 5 || !strings.Contains(cancelOut, "Job 5: Canceled") {
		t.Fatalf("cancel output = %q (id=%d)", cancelOut, canceledID)
	}

	retryOut, err := captureJobsStdout(t, func() error { return runApp(t, "jobs", "retry", "5") })
	if err != nil {
		t.Fatalf("jobs retry 5: %v", err)
	}
	if retriedID != 5 || !strings.Contains(retryOut, "Job 6 queued (attempt 2, retry of 5)") || !strings.Contains(retryOut, "homelab jobs follow 6") {
		t.Fatalf("retry output = %q", retryOut)
	}

	retryFollowJSON, err := captureJobsStdout(t, func() error { return runApp(t, "--json", "jobs", "retry", "5", "--follow") })
	if err != nil {
		t.Fatalf("jobs retry --follow: %v", err)
	}
	var finished jobs.Job
	if err := json.Unmarshal([]byte(retryFollowJSON), &finished); err != nil || finished.ID != 6 || finished.State != jobs.StateCompleted {
		t.Fatalf("retry --follow json = %q err=%v", retryFollowJSON, err)
	}
}
