package jobs

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"

	"homelab-ngx.com/core/internal/httpx"
)

const streamHeartbeat = 25 * time.Second

// HTTP is the jobs slice of the daemon API.
type HTTP struct {
	svc       *Service
	heartbeat time.Duration
}

// NewHTTP returns the HTTP adapter for svc.
func NewHTTP(svc *Service) *HTTP { return &HTTP{svc: svc} }

func (h *HTTP) heartbeatInterval() time.Duration {
	if h.heartbeat > 0 {
		return h.heartbeat
	}
	return streamHeartbeat
}

type listJobsIn struct {
	Filter  JobFilter `query:"filter" default:"all" doc:"Preset view: all, active (queued or running), or failed (failed, partially_completed, rolled_back, interrupted, or unknown)."`
	State   JobState  `query:"state" doc:"Filter by one exact job state."`
	Feature string    `query:"feature" doc:"Filter by owning feature domain (e.g. stacks, backups, restore, updates, storage, audit)."`
	Before  int64     `query:"before" minimum:"1" doc:"Return only jobs with an id lower than this (keyset pagination)."`
	Limit   int       `query:"limit" minimum:"1" maximum:"200" default:"50"`
}

type jobIDIn struct {
	ID int64 `path:"id" minimum:"1"`
}

// Register adds the operator Jobs endpoints: list, detail, and live event streams.
func (h *HTTP) Register(a httpx.APIs) {
	tags := []string{"jobs"}
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "listJobs", Method: http.MethodGet, Path: "/jobs", Tags: tags,
		Summary:     "List durable job history (newest first) with active and unread failure counts.",
		Description: "Supports preset filters (`all`, `active`, `failed`), exact `state` or `feature` filtering, and keyset pagination with `before`.",
		Errors:      []int{http.StatusBadRequest},
	}, h.listJobs)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "getJob", Method: http.MethodGet, Path: "/jobs/{id}", Tags: tags,
		Summary: "Inspect one durable job attempt, its items, retry links, and feature/log links.",
		Errors:  []int{http.StatusNotFound},
	}, h.getJob)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "markJobRead", Method: http.MethodPost, Path: "/jobs/{id}/read", Tags: tags,
		Summary:     "Mark a failed job attempt read, sharing read status with linked notifications without resolving open problems.",
		Description: "For the signed-in user only. Leaves any open notification problem unresolved until confirmed recovery.",
		Errors:      []int{http.StatusNotFound},
	}, h.markJobRead)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "closeJobProblem", Method: http.MethodPost, Path: "/jobs/{id}/close-problem", Tags: tags,
		Summary:     "Close the open problem a failed job is part of.",
		Description: "The problem stops counting as open and its failed attempts stay in history, marked closed. Nothing is retried or sent. A later failure opens a new problem.",
		Errors:      []int{http.StatusNotFound, http.StatusConflict},
	}, h.closeJobProblem)
	httpx.RegisterSSE(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "streamJobs", Method: http.MethodGet, Path: "/jobs/stream", Tags: tags,
		Summary: "Live job events: an initial snapshot, then updated jobs and keep-alive pings.",
	}, map[string]any{
		"snapshot": JobListResponse{},
		"job":      Job{},
		"ping":     JobPing{},
	}, h.streamJobs)
	httpx.RegisterSSE(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "streamJob", Method: http.MethodGet, Path: "/jobs/{id}/stream", Tags: tags,
		Summary: "Follow one job's updates until it finishes or the client disconnects.",
	}, map[string]any{
		"job":   Job{},
		"ping":  JobPing{},
		"error": JobStreamError{},
	}, h.streamJob)

	// Cancel and retry are registered at ScopeControl so a stack with the
	// control API grant can cancel or retry control-scoped jobs without adding
	// new permissions; operator-scoped jobs are refused with 403 for stack callers.
	httpx.Register(a, httpx.ScopeControl, huma.Operation{
		OperationID: "cancelJob", Method: http.MethodPost, Path: "/jobs/{id}/cancel", Tags: tags,
		Summary:     "Cancel a queued job, or cancel a running job when the feature supports safe cancellation.",
		Description: "Uses the same authorization as the underlying action. Returns 409 if the job is already finished or cannot be safely stopped while running.",
		Errors:      []int{http.StatusForbidden, http.StatusNotFound, http.StatusConflict},
	}, h.cancelJob)
	httpx.Register(a, httpx.ScopeControl, huma.Operation{
		OperationID: "retryJob", Method: http.MethodPost, Path: "/jobs/{id}/retry", Tags: tags,
		Summary:       "Retry a finished job as a new linked attempt after rechecking authorization and prerequisites.",
		Description:   "Uses the same authorization as the underlying action and rechecks target existence, approvals, and prerequisites before queueing.",
		DefaultStatus: http.StatusCreated,
		Errors:        []int{http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}, h.retryJob)
}

func mapError(err error) error {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p
	}
	var ve *ValidationError
	if errors.As(err, &ve) {
		code := ve.Code
		if code == "" {
			code = "prerequisite_failed"
		}
		switch ve.Status {
		case http.StatusConflict:
			return httpx.Conflict(code, "%s", ve.Error())
		case http.StatusNotFound:
			return httpx.NotFound(code, "%s", ve.Error())
		case http.StatusForbidden:
			return httpx.Forbidden(code, "%s", ve.Error())
		case http.StatusBadRequest:
			return httpx.BadRequest(code, "%s", ve.Error())
		default:
			return httpx.Unprocessable(code, "%s", ve.Error())
		}
	}
	switch {
	case errors.Is(err, ErrNotFound):
		return httpx.NotFound("job_not_found", "%s", err)
	case errors.Is(err, ErrForbidden):
		return httpx.Forbidden("forbidden", "%s", err)
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrPayloadUnsafe):
		return httpx.BadRequest("invalid_job", "%s", err)
	case errors.Is(err, ErrProblemNotOpen):
		return httpx.Conflict("problem_not_open", "%s", err)
	case errors.Is(err, ErrDuplicateActive):
		return httpx.Conflict("duplicate_job", "%s", err)
	case errors.Is(err, ErrAlreadyFinished):
		return httpx.Conflict("job_finished", "%s", err)
	case errors.Is(err, ErrJobActive):
		return httpx.Conflict("job_active", "%s", err)
	case errors.Is(err, ErrNotCancellable):
		return httpx.Conflict("not_cancellable", "%s", err)
	case errors.Is(err, ErrNotRetryable), errors.Is(err, ErrUnknownAction):
		return httpx.Conflict("not_retryable", "%s", err)
	default:
		return err
	}
}

func (h *HTTP) listJobs(ctx context.Context, in *listJobsIn) (*httpx.Response[JobListResponse], error) {
	resp, err := h.svc.List(ctx, ListOptions{
		Filter:  in.Filter,
		State:   in.State,
		Feature: in.Feature,
		Before:  in.Before,
		Limit:   in.Limit,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &httpx.Response[JobListResponse]{Body: resp}, nil
}

func (h *HTTP) getJob(ctx context.Context, in *jobIDIn) (*httpx.Response[Job], error) {
	job, err := h.svc.Get(ctx, in.ID)
	if err != nil {
		return nil, mapError(err)
	}
	return &httpx.Response[Job]{Body: job}, nil
}

func (h *HTTP) markJobRead(ctx context.Context, in *jobIDIn) (*httpx.Response[Job], error) {
	job, err := h.svc.MarkReadJob(ctx, in.ID)
	if err != nil {
		return nil, mapError(err)
	}
	return &httpx.Response[Job]{Body: job}, nil
}

func (h *HTTP) closeJobProblem(ctx context.Context, in *jobIDIn) (*httpx.Response[Job], error) {
	job, err := h.svc.CloseProblem(ctx, in.ID)
	if err != nil {
		return nil, mapError(err)
	}
	return &httpx.Response[Job]{Body: job}, nil
}

func (h *HTTP) cancelJob(ctx context.Context, in *jobIDIn) (*httpx.Response[Job], error) {
	job, err := h.svc.Cancel(ctx, in.ID)
	if err != nil {
		return nil, mapError(err)
	}
	if _, isStack := httpx.CallerStack(ctx); isStack {
		job = redactJobForStack(job)
	}
	return &httpx.Response[Job]{Body: job}, nil
}

func (h *HTTP) retryJob(ctx context.Context, in *jobIDIn) (*httpx.Response[Job], error) {
	job, err := h.svc.Retry(ctx, in.ID)
	if err != nil {
		return nil, mapError(err)
	}
	if _, isStack := httpx.CallerStack(ctx); isStack {
		job = redactJobForStack(job)
	}
	return &httpx.Response[Job]{Body: job}, nil
}

// redactJobForStack limits stack control responses to permitted status fields,
// omitting operator-only details such as grouped items, log/feature links,
// blocking job IDs, wait details, problem keys, and error text.
func redactJobForStack(j Job) Job {
	var wait *JobWait
	if j.Wait != nil && j.Wait.Code != "" {
		wait = &JobWait{Code: j.Wait.Code}
	}
	var jerr *JobError
	if j.Error != nil && j.Error.Code != "" {
		jerr = &JobError{Code: j.Error.Code}
	}
	return Job{
		ID:          j.ID,
		Feature:     j.Feature,
		Action:      j.Action,
		Target:      JobTarget{Kind: j.Target.Kind, ID: j.Target.ID},
		Initiator:   j.Initiator,
		State:       j.State,
		OutcomeCode: j.OutcomeCode,
		Steps:       []string{},
		Wait:        wait,
		Error:       jerr,
		Attempt:     j.Attempt,
		RetryOf:     j.RetryOf,
		RetriedBy:   []int64{},
		CanCancel:   j.CanCancel,
		CanRetry:    j.CanRetry,
		Items:       []JobItem{},
		CreatedAt:   j.CreatedAt,
		StartedAt:   j.StartedAt,
		UpdatedAt:   j.UpdatedAt,
		FinishedAt:  j.FinishedAt,
	}
}

func drainEvents(ch <-chan Event) bool {
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return false
			}
		default:
			return true
		}
	}
}

func (h *HTTP) streamJobs(ctx context.Context, _ *struct{}, send sse.Sender) {
	snap, ch, cancel, err := h.svc.Subscribe(ctx)
	if err != nil {
		return
	}
	defer cancel()
	if send.Data(snap) != nil {
		return
	}
	hb := time.NewTicker(h.heartbeatInterval())
	defer hb.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Resync {
				if !drainEvents(ch) {
					return
				}
				fresh, err := h.svc.List(ctx, ListOptions{Filter: FilterAll, Limit: defaultListLimit})
				if err == nil {
					if send.Data(fresh) != nil {
						return
					}
					continue
				}
			}
			if send.Data(ev.Job) != nil {
				return
			}
		case now := <-hb.C:
			if send.Data(JobPing{Time: now.UTC()}) != nil {
				return
			}
		}
	}
}

func (h *HTTP) streamJob(ctx context.Context, in *jobIDIn, send sse.Sender) {
	cur, ch, cancel, err := h.svc.SubscribeJob(ctx, in.ID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			_ = send.Data(JobStreamError{Code: "job_not_found", Message: "Job not found."})
			return
		}
		_ = send.Data(JobStreamError{Code: "internal", Message: "Could not read job."})
		return
	}
	defer cancel()
	if send.Data(cur) != nil || cur.State.IsTerminal() {
		return
	}
	lastState := cur.State
	lastUpdated := cur.UpdatedAt
	hb := time.NewTicker(h.heartbeatInterval())
	defer hb.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Resync {
				if !drainEvents(ch) {
					return
				}
				latest, err := h.svc.Get(ctx, in.ID)
				if err != nil {
					if errors.Is(err, ErrNotFound) {
						_ = send.Data(JobStreamError{Code: "job_not_found", Message: "Job not found."})
						return
					}
					if ev.Job.ID != in.ID {
						continue
					}
					latest = ev.Job
				}
				if send.Data(latest) != nil || latest.State.IsTerminal() {
					return
				}
				lastState = latest.State
				lastUpdated = latest.UpdatedAt
				continue
			}
			if ev.Job.ID != in.ID {
				continue
			}
			if send.Data(ev.Job) != nil || ev.Job.State.IsTerminal() {
				return
			}
			lastState = ev.Job.State
			lastUpdated = ev.Job.UpdatedAt
		case now := <-hb.C:
			latest, err := h.svc.Get(ctx, in.ID)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					_ = send.Data(JobStreamError{Code: "job_not_found", Message: "Job not found."})
					return
				}
			} else if latest.State.IsTerminal() || latest.State != lastState || !latest.UpdatedAt.Equal(lastUpdated) {
				if send.Data(latest) != nil || latest.State.IsTerminal() {
					return
				}
				lastState = latest.State
				lastUpdated = latest.UpdatedAt
			}
			if send.Data(JobPing{Time: now.UTC()}) != nil {
				return
			}
		}
	}
}
