package jobs_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/notifications"
)

func TestCloseProblem(t *testing.T) {
	ctx := context.Background()
	sender := &captureSender{}
	svc, notifier, _, now := newJobsWithNotifier(t, "https://homelab.example", staticTargets{
		targets: []notifications.Target{{Name: "hook", Sender: sender}},
	})
	finish := func(state jobs.JobState) jobs.Job {
		t.Helper()
		*now = now.Add(time.Minute)
		j, err := svc.Create(ctx, jobs.CreateRequest{
			Feature: "stacks", Action: "stack.update",
			Target:     jobs.JobTarget{Kind: "stack", ID: "media", Label: "Media"},
			Initiator:  jobs.JobInitiator{Kind: jobs.InitiatorOperator},
			State:      jobs.StateRunning,
			ProblemKey: "stack:media",
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		j, err = svc.Finish(ctx, j.ID, jobs.FinishRequest{State: state})
		if err != nil {
			t.Fatalf("finish: %v", err)
		}
		return j
	}

	recovered := finish(jobs.StateFailed)
	// A check can resolve a problem with no completed job.
	if _, err := notifier.Resolve(ctx, "stack:media"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	ok := finish(jobs.StateCompleted)
	first := finish(jobs.StateFailed)
	second := finish(jobs.StateFailed)
	sent := len(sender.list())

	if j, err := svc.Get(ctx, recovered.ID); err != nil || j.ProblemOpen {
		t.Fatalf("earlier occurrence shows open: %v", err)
	}
	if _, err := svc.CloseProblem(ctx, recovered.ID); !errors.Is(err, jobs.ErrProblemNotOpen) {
		t.Fatalf("close an earlier occurrence: %v", err)
	}

	got, err := svc.CloseProblem(ctx, first.ID)
	if err != nil {
		t.Fatalf("close: %v", err)
	}
	if got.ProblemOpen || got.ProblemClosedAt == nil || got.ReadAt == nil {
		t.Fatalf("closed job: open=%v closed=%v read=%v", got.ProblemOpen, got.ProblemClosedAt, got.ReadAt)
	}
	for id, wantClosed := range map[int64]bool{recovered.ID: false, ok.ID: false, second.ID: true} {
		j, err := svc.Get(ctx, id)
		if err != nil {
			t.Fatalf("get %d: %v", id, err)
		}
		if (j.ProblemClosedAt != nil) != wantClosed {
			t.Fatalf("job %d closed = %v, want %v", id, j.ProblemClosedAt != nil, wantClosed)
		}
	}
	snap, err := notifier.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	// The job before the success was never read, so it stays unread.
	counts, err := svc.Counts(ctx)
	if err != nil {
		t.Fatalf("counts: %v", err)
	}
	if len(snap.Open) != 0 || snap.Unread != 0 || counts.UnreadFailed != 1 {
		t.Fatalf("open=%v unread=%d failed=%d", snap.Open, snap.Unread, counts.UnreadFailed)
	}
	if len(sender.list()) != sent {
		t.Fatalf("closing sent a message")
	}
	if again, err := svc.CloseProblem(ctx, first.ID); err != nil || again.ProblemClosedAt == nil {
		t.Fatalf("close again: %v", err)
	}
	if _, err := svc.CloseProblem(ctx, ok.ID); !errors.Is(err, jobs.ErrProblemNotOpen) {
		t.Fatalf("close a completed job: %v", err)
	}

	// A later failure is a new problem; the closed attempts stay closed.
	third := finish(jobs.StateFailed)
	if !third.ProblemOpen || third.ProblemClosedAt != nil {
		t.Fatalf("new attempt: open=%v closed=%v", third.ProblemOpen, third.ProblemClosedAt)
	}
	old, err := svc.Get(ctx, first.ID)
	if err != nil {
		t.Fatalf("get first: %v", err)
	}
	if old.ProblemOpen || old.ProblemClosedAt == nil {
		t.Fatalf("closed attempt reopened: %+v", old)
	}
}
