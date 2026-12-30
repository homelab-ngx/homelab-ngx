package stacks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/iets"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/nixbuild"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/sysupdates"
)

// Kinds and results of a stored attempt (stack_updates).
const (
	attemptInstall  = "install"
	attemptUpdate   = "update"
	attemptRollback = "rollback"

	resultRunning     = "running"
	resultHealthy     = "healthy"
	resultRolledBack  = "rolled_back"
	resultBuildFailed = "build_failed"
	resultFailed      = "failed"
	resultInterrupted = "interrupted"
)

// attemptRecord is the kind of a job's link to the attempt it made.
const attemptRecord = "stack_update"

type BuildLog = nixbuild.BuildLog

// startAttempt stores the attempt an operation makes. A failure to store it
// is logged, not fatal: the operation is what matters.
func (s *Service) startAttempt(ctx context.Context, o *operation, name, kind, rev string, from int64) {
	id, err := s.st.Queries().InsertStackUpdate(ctx, store.InsertStackUpdateParams{
		Stack: name, Kind: kind, Rev: rev, FromGeneration: from, Now: s.now().UnixMilli(),
	})
	if err != nil {
		s.log.Warn("stack attempt not recorded", "stack", name, "error", err)
		return
	}
	s.mu.Lock()
	o.attempt = id
	onAttempt := o.onAttempt
	s.mu.Unlock()
	if onAttempt != nil {
		onAttempt(id)
	}
}

// attemptBuilt stores the generation an attempt built and the packages that
// changed from the generation before it, which the operator reads while the
// switch and health check run.
func (s *Service) attemptBuilt(ctx context.Context, o *operation, to int64, fromSystem, toSystem string) {
	s.mu.Lock()
	id := o.attempt
	s.mu.Unlock()
	if id == 0 {
		return
	}
	ctx = s.logCommandsTo(ctx, o)
	changes := []sysupdates.UpdateChange{}
	if fromSystem != "" && fromSystem != toSystem {
		c, err := s.packageChanges(ctx, fromSystem, toSystem)
		if err != nil {
			s.logf(o, "package changes unavailable: %v", err)
		} else {
			changes = c
		}
	}
	b, _ := json.Marshal(changes)
	if err := s.st.Queries().SetStackUpdateBuilt(ctx, store.SetStackUpdateBuiltParams{
		ID: id, ToGeneration: to, Changes: string(b),
	}); err != nil {
		s.log.Warn("stack attempt not updated", "attempt", id, "error", err)
	}
}

// packageChanges lists the packages whose versions differ between the
// closures of two built systems.
func (s *Service) packageChanges(ctx context.Context, fromSystem, toSystem string) ([]sysupdates.UpdateChange, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	packages, err := (iets.Client{Runner: s.r}).Diff(ctx, fromSystem, toSystem)
	if err != nil {
		return nil, err
	}
	return sysupdates.ClosureChanges(packages), nil
}

// recordAttempt stores how the attempt id ended, as part of the end of the job
// that made it.
func recordAttempt(id int64, log string) jobs.RecordFunc {
	if id == 0 {
		return nil
	}
	return func(ctx context.Context, q *store.Queries, j store.Job) error {
		result := resultFailed
		switch jobs.JobState(j.State) {
		case jobs.StateCompleted:
			result = resultHealthy
		case jobs.StateRolledBack:
			result = resultRolledBack
		case jobs.StateInterrupted:
			result = resultInterrupted
		case jobs.StateFailed:
			if j.OutcomeCode == resultBuildFailed {
				result = resultBuildFailed
			}
		}
		return q.FinishStackUpdate(ctx, store.FinishStackUpdateParams{
			ID: id, Now: j.UpdatedAt, Result: result, Reason: j.ErrorMessage, Log: log,
		})
	}
}

// endAttempt stores how the attempt of an operation without a job of its own
// ended: one of a grouped job, or of a restore. A daemon that is shutting down
// leaves it running; the next one marks it interrupted.
func (s *Service) endAttempt(ctx context.Context, o *operation, err error) {
	s.mu.Lock()
	id, result, log, ownJob := o.attempt, o.result, o.log.String(), o.ownJob
	s.mu.Unlock()
	if id == 0 || ownJob || ctx.Err() != nil {
		return
	}
	reason := ""
	if err != nil {
		reason = err.Error()
		if result == "" {
			result = resultFailed
		}
	} else if result == "" {
		result = resultHealthy
	}
	if ferr := s.st.Queries().FinishStackUpdate(ctx, store.FinishStackUpdateParams{
		ID: id, Now: s.now().UnixMilli(), Result: result, Reason: reason, Log: log,
	}); ferr != nil {
		s.log.Warn("stack attempt not finished", "attempt", id, "error", ferr)
	}
}

// setResult records an outcome that is not plain success or failure.
func (s *Service) setResult(o *operation, result string) {
	s.mu.Lock()
	o.result = result
	s.mu.Unlock()
}

// logf adds a line to the operation's attempt log.
func (s *Service) logf(o *operation, format string, a ...any) { o.log.Logf(format, a...) }

// buildLogged includes the local source copy in the build deadline.
func (s *Service) buildLogged(ctx context.Context, o *operation, sshKey, url, fragment string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, nixbuild.Timeout)
	defer cancel()
	ref, err := s.buildRef(ctx, url)
	if err != nil {
		return "", fmt.Errorf("building: %w", err)
	}
	build := &nixbuild.Build{
		Client: iets.Client{Runner: s.r, Env: s.nixEnvFor(sshKey)},
		Memory: s.mem(), Now: s.now, Log: &o.log,
		Progress: func(view *StackBuildProgress) {
			s.mu.Lock()
			onProgress := o.onProgress
			steps, step := append([]StackStep(nil), o.steps...), o.step
			s.mu.Unlock()
			if onProgress != nil {
				onProgress(steps, step, view, false)
			}
		},
	}
	s.mu.Lock()
	o.nix = build
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		o.nix = nil
		s.mu.Unlock()
	}()
	return build.Run(ctx, ref+fragment)
}

// Updates lists attempts, newest first; stack "" lists every stack's.
func (s *Service) Updates(ctx context.Context, stack string, limit int) ([]StackUpdate, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.st.Queries().ListStackUpdates(ctx, store.ListStackUpdatesParams{Stack: stack, Lim: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]StackUpdate, 0, len(rows))
	for _, r := range rows {
		out = append(out, attemptView(store.StackUpdate{
			ID: r.ID, Stack: r.Stack, Kind: r.Kind, Rev: r.Rev, FromGeneration: r.FromGeneration,
			ToGeneration: r.ToGeneration, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
			Result: r.Result, Reason: r.Reason, Changes: r.Changes,
		}))
	}
	return out, nil
}

// UpdateAttempt returns one attempt with its log.
func (s *Service) UpdateAttempt(ctx context.Context, id int64) (StackUpdate, error) {
	r, err := s.st.Queries().GetStackUpdate(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return StackUpdate{}, httpx.NotFound("unknown_update", "no stack update %d", id)
	}
	if err != nil {
		return StackUpdate{}, err
	}
	v := attemptView(r)
	// A running attempt's log is in memory until it ends.
	if r.Result == resultRunning {
		s.mu.Lock()
		if o := s.ops[r.Stack]; o != nil && o.attempt == id {
			r.Log = o.log.String()
		}
		s.mu.Unlock()
	}
	v.Log = r.Log
	return v, nil
}

func attemptView(r store.StackUpdate) StackUpdate {
	v := StackUpdate{
		Id: r.ID, Stack: r.Stack, Kind: StackUpdateKind(r.Kind), Rev: r.Rev,
		FromGeneration: int(r.FromGeneration), ToGeneration: int(r.ToGeneration),
		StartedAt: time.UnixMilli(r.StartedAt), Result: StackUpdateResult(r.Result),
		Reason: r.Reason, Changes: []sysupdates.UpdateChange{},
	}
	if r.FinishedAt != 0 {
		t := time.UnixMilli(r.FinishedAt)
		v.FinishedAt = &t
	}
	if r.Changes != "" {
		_ = json.Unmarshal([]byte(r.Changes), &v.Changes)
	}
	if v.Changes == nil {
		v.Changes = []sysupdates.UpdateChange{}
	}
	return v
}
