package drafts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/stacks"
)

// JobActionBuild is the Jobs action registered for draft builds.
const JobActionBuild = "draft.build"

// UseJobs connects draft builds to the durable Jobs queue and registers the
// draft.build handler. Check, save, fork, and assistant calls stay out of Jobs.
func (s *Service) UseJobs(j *jobs.Service) {
	s.mu.Lock()
	s.jobs = j
	s.mu.Unlock()
	if j == nil {
		return
	}
	s.registerJobHandlers(j)
}

func (s *Service) jobsService() *jobs.Service {
	s.mu.Lock()
	j := s.jobs
	s.mu.Unlock()
	return j
}

func (s *Service) registerJobHandlers(j *jobs.Service) {
	j.RegisterAction(JobActionBuild, jobs.ActionHandler{
		Feature:                 "drafts",
		RequiredScope:           httpx.ScopeOperator,
		ReconcilePolicy:         jobs.ReconcileInterrupt,
		CancellableWhileRunning: true,
		Retryable:               true,
		DefaultSteps:            []string{"prepare", "build"},
		AllowedPayloadKeys:      []string{"draft"},
		Validate: func(ctx context.Context, req jobs.EnqueueRequest) error {
			name := draftPayloadName(req.Payload, req.Target.ID)
			if name == "" {
				return &jobs.ValidationError{Code: "invalid_draft", Message: "draft name is required", Status: 400}
			}
			if _, err := s.row(ctx, name); err != nil {
				return err
			}
			_, _, err := s.head(ctx, name)
			return err
		},
		Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			name := draftPayloadName(req.Payload, req.Target.ID)
			return []jobs.Lock{{
				Key:        "draft:" + name,
				WaitCode:   "draft_busy",
				WaitDetail: fmt.Sprintf("Waiting for another build of draft %s.", name),
			}}, nil
		},
		Run: func(ctx context.Context, rc *jobs.RunContext) jobs.RunResult {
			name := draftPayloadName(rc.Payload, rc.Job.Target.ID)
			return s.runBuildJob(ctx, rc, name)
		},
		Reconcile: func(ctx context.Context, job jobs.Job, payload map[string]any, rebooted bool) jobs.ReconcileDecision {
			name := draftPayloadName(payload, job.Target.ID)
			return s.reconcileBuildJob(ctx, job, name, rebooted)
		},
	})
}

func (s *Service) enqueueBuildJob(ctx context.Context, name string) (Draft, error) {
	j := s.jobsService()
	job, err := j.Enqueue(ctx, jobs.EnqueueRequest{
		Feature: "drafts",
		Action:  JobActionBuild,
		Target:  jobs.JobTarget{Kind: "draft", ID: name, Label: name},
		Links: jobs.JobLinks{
			FeaturePath: "/drafts/" + name,
		},
		DedupeKey: "draft.build:" + name,
		Payload:   map[string]any{"draft": name},
	})
	if err != nil {
		if errors.Is(err, jobs.ErrDuplicateActive) {
			return Draft{}, httpx.Conflict("build_running", "a build of %q is already running", name)
		}
		return Draft{}, err
	}
	s.waitBuildActiveOrQueued(ctx, j, job.ID, name)
	return s.Get(ctx, name)
}

func (s *Service) waitBuildActiveOrQueued(ctx context.Context, j *jobs.Service, jobID int64, name string) {
	hasRunning := func() bool {
		s.mu.Lock()
		b := s.builds[name]
		s.mu.Unlock()
		return b != nil && b.jobID == jobID
	}
	if hasRunning() {
		return
	}
	cur, ch, cancel, err := j.SubscribeJob(ctx, jobID)
	if err != nil {
		return
	}
	defer cancel()
	done := func(jb jobs.Job) bool {
		if hasRunning() || jb.State.IsTerminal() {
			return true
		}
		return jb.State == jobs.StateQueued && jb.Wait != nil && jb.Wait.Code != ""
	}
	if done(cur) {
		return
	}
	deadline := time.NewTimer(250 * time.Millisecond)
	defer deadline.Stop()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-poll.C:
			if hasRunning() {
				return
			}
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Job.ID == jobID && done(ev.Job) {
				return
			}
		}
	}
}

func (s *Service) runBuildJob(ctx context.Context, rc *jobs.RunContext, name string) jobs.RunResult {
	rev, _, err := s.head(ctx, name)
	if err != nil {
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: "failed",
			ErrorCode:   "failed",
			Error:       err.Error(),
		}
	}
	jobID := rc.Job.ID
	b := &running{
		jobID: jobID,
		view:  DraftBuild{Rev: rev, StartedAt: s.now().UTC(), Result: BuildRunning, JobId: &jobID},
	}
	s.mu.Lock()
	if s.builds[name] != nil {
		s.mu.Unlock()
		return jobs.RunResult{
			State:       jobs.StateFailed,
			OutcomeCode: "build_running",
			ErrorCode:   "build_running",
			Error:       fmt.Sprintf("a build of %q is already running", name),
		}
	}
	s.builds[name] = b
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		if s.builds[name] == b {
			delete(s.builds, name)
		}
		s.mu.Unlock()
	}()

	recID := name + ":" + rev
	prepareStep := "prepare"
	totalSteps := int64(2)
	_ = rc.UpdateProgress(context.Background(), jobs.ProgressUpdate{
		Links:    &jobs.JobLinks{FeatureRecordKind: "draft_build", FeatureRecordID: recID},
		Step:     &prepareStep,
		Progress: &jobs.JobProgress{Kind: jobs.ProgressSteps, Current: 1, Total: &totalSteps},
	})

	s.storeBuild(context.Background(), name, b.view)

	line := func(l string) {
		s.mu.Lock()
		b.log.Line(l)
		s.mu.Unlock()
	}
	line(fmt.Sprintf("%s Building commit %s of %s", time.Now().Format("15:04:05"), short(rev), name))

	system, buildErr := s.build(ctx, stacks.FileBuild{
		Runner: s.r, Name: name, GPU: s.gpu, TimeZone: stacks.HostTimeZone(),
		Domain: s.stacksDomain(), Gate: s.stacksGate(),
		Ref:    s.source(name) + "?ref=" + branch + "&rev=" + rev,
		OnLine: line,
		OnStart: func(_, spec, nixpkgs string) {
			line(fmt.Sprintf("%s With nixpkgs %s (%s)", time.Now().Format("15:04:05"), spec, short(nixpkgs)))
			buildStep := "build"
			rc.ReportProgress(jobs.ProgressUpdate{
				Step:     &buildStep,
				Progress: &jobs.JobProgress{Kind: jobs.ProgressSteps, Current: 2, Total: &totalSteps},
			})
		},
	})

	s.mu.Lock()
	v := b.view
	now := s.now().UTC()
	v.FinishedAt = &now
	switch {
	case buildErr == nil:
		v.Result, v.System = BuildBuilt, system
		b.log.Line(fmt.Sprintf("%s Built %s", time.Now().Format("15:04:05"), system))
	case rc.CancelRequested():
		v.Result, v.Error = BuildInterrupted, "Build canceled."
		b.log.Line(fmt.Sprintf("%s Canceled", time.Now().Format("15:04:05")))
	case ctx.Err() != nil:
		// Daemon shutdown: keep draft build row as BuildRunning so next startup
		// reconciles it cleanly as interrupted.
		s.mu.Unlock()
		return jobs.RunResult{}
	default:
		v.Result, v.Error = BuildFailed, nixError(b.log.String(), buildErr)
		b.log.Line(fmt.Sprintf("%s Failed: %v", time.Now().Format("15:04:05"), buildErr))
	}
	v.Log = b.log.String()
	s.mu.Unlock()

	s.storeBuild(context.Background(), name, v)
	s.log.Info("draft built", "draft", name, "rev", rev, "result", v.Result)

	step := "build"
	links := &jobs.JobLinks{
		FeatureRecordKind: "draft_build",
		FeatureRecordID:   recID,
		FeaturePath:       "/drafts/" + name,
	}
	prog := &jobs.JobProgress{Kind: jobs.ProgressSteps, Current: 2, Total: &totalSteps}

	if buildErr == nil {
		return jobs.RunResult{
			State:       jobs.StateCompleted,
			OutcomeCode: string(BuildBuilt),
			Step:        &step,
			Progress:    prog,
			Links:       links,
		}
	}
	if ctx.Err() != nil {
		return jobs.RunResult{
			State:       jobs.StateCanceled,
			OutcomeCode: "canceled",
			Step:        &step,
			Progress:    prog,
			ErrorCode:   "canceled",
			Error:       "Canceled by request.",
			Links:       links,
		}
	}
	return jobs.RunResult{
		State:       jobs.StateFailed,
		OutcomeCode: string(BuildFailed),
		Step:        &step,
		Progress:    prog,
		ErrorCode:   string(BuildFailed),
		Error:       v.Error,
		Links:       links,
	}
}

func (s *Service) reconcileBuildJob(ctx context.Context, job jobs.Job, name string, rebooted bool) jobs.ReconcileDecision {
	msg := "Interrupted by daemon restart."
	if rebooted {
		msg = "Interrupted by host reboot."
	}
	if r, err := s.row(ctx, name); err == nil && r.BuildResult != "" {
		var b DraftBuild
		if json.Unmarshal([]byte(r.BuildResult), &b) == nil {
			matches := b.JobId != nil && *b.JobId == job.ID
			if !matches && job.Links.FeatureRecordID == name+":"+b.Rev {
				matches = true
			}
			if matches {
				switch b.Result {
				case BuildBuilt:
					return jobs.ReconcileDecision{
						Action: jobs.ReconcileActionFinish,
						Result: jobs.RunResult{State: jobs.StateCompleted, OutcomeCode: string(BuildBuilt)},
					}
				case BuildFailed:
					return jobs.ReconcileDecision{
						Action: jobs.ReconcileActionFinish,
						Result: jobs.RunResult{State: jobs.StateFailed, OutcomeCode: string(BuildFailed), ErrorCode: string(BuildFailed), Error: b.Error},
					}
				case BuildRunning:
					now := s.now().UTC()
					b.Result = BuildInterrupted
					b.Error = msg
					b.FinishedAt = &now
					s.storeBuild(ctx, name, b)
				}
			}
		}
	}
	return jobs.ReconcileDecision{
		Action:    jobs.ReconcileActionInterrupt,
		ErrorCode: "interrupted",
		Error:     msg,
	}
}

func draftPayloadName(p map[string]any, fallback string) string {
	if p != nil {
		if v, ok := p["draft"].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return strings.TrimSpace(fallback)
}
