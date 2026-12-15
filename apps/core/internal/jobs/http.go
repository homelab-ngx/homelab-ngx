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
	svc *Service
}

// NewHTTP returns the HTTP adapter for svc.
func NewHTTP(svc *Service) *HTTP { return &HTTP{svc: svc} }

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
}

func mapError(err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		return httpx.NotFound("job_not_found", "%s", err)
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrPayloadUnsafe):
		return httpx.BadRequest("invalid_job", "%s", err)
	case errors.Is(err, ErrDuplicateActive):
		return httpx.Conflict("duplicate_job", "%s", err)
	case errors.Is(err, ErrAlreadyFinished):
		return httpx.Conflict("job_finished", "%s", err)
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

func (h *HTTP) streamJobs(ctx context.Context, _ *struct{}, send sse.Sender) {
	snap, ch, cancel, err := h.svc.Subscribe(ctx)
	if err != nil {
		return
	}
	defer cancel()
	if send.Data(snap) != nil {
		return
	}
	hb := time.NewTicker(streamHeartbeat)
	defer hb.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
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
	hb := time.NewTicker(streamHeartbeat)
	defer hb.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Job.ID != in.ID {
				continue
			}
			if send.Data(ev.Job) != nil || ev.Job.State.IsTerminal() {
				return
			}
		case now := <-hb.C:
			if send.Data(JobPing{Time: now.UTC()}) != nil {
				return
			}
		}
	}
}
