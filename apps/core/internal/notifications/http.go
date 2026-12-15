package notifications

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"
	"homelab-ngx.com/core/internal/httpx"
)

const streamHeartbeat = 25 * time.Second

// HTTP is the notifications slice of the API.
type HTTP struct {
	n  *Notifier
	ch *Channels
}

// NewHTTP returns the HTTP adapter for n and its channels ch.
func NewHTTP(n *Notifier, ch *Channels) *HTTP { return &HTTP{n: n, ch: ch} }

type applyIn struct{ Body NotifyRequest }
type markReadIn struct{ Body MarkReadRequest }
type logIn struct {
	Before int64 `query:"before" minimum:"1" doc:"Return only entries with an id lower than this (keyset pagination)."`
	Limit  int   `query:"limit" minimum:"1" maximum:"500" default:"50"`
}
type channelIn struct{ Body ChannelInput }
type channelIDIn struct {
	ID int64 `path:"id"`
}
type channelUpdateIn struct {
	ID   int64 `path:"id"`
	Body ChannelInput
}

// Register adds the notifications operations: the reads are read, sending
// and read-state writes are operator.
func (h *HTTP) Register(a httpx.APIs) {
	tags := []string{"notifications"}
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "getNotifications", Method: http.MethodGet, Path: "/notifications", Tags: tags,
		Summary: "Open problems, failing channels, unread count and recent deliveries.",
	}, h.getNotifications)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "applyNotification", Method: http.MethodPost, Path: "/notifications", Tags: tags,
		Summary: "Send a notification, or report/resolve a deduplicated problem.",
		Description: "Single write entry point for scripts and units (`homelab notify`). " +
			"`502` when every attempted channel failed to deliver.",
		Errors: []int{http.StatusBadRequest, http.StatusBadGateway},
	}, h.applyNotification)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "markNotificationsRead", Method: http.MethodPost, Path: "/notifications/read", Tags: tags,
		Summary: "Mark notification history read through an entry id.",
	}, h.markNotificationsRead)
	httpx.RegisterSSE(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "streamNotifications", Method: http.MethodGet, Path: "/notifications/stream", Tags: tags,
		Summary: "Live notification events: an initial snapshot, then new entries and updated snapshots.",
	}, map[string]any{
		"snapshot": NotificationsSnapshot{},
		"entry":    NotificationLogEntry{},
		"ping":     NotificationPing{},
	}, h.streamNotifications)
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "listNotificationLog", Method: http.MethodGet, Path: "/notifications/log", Tags: tags,
		Summary: "Notification history with delivery attempts (newest first).",
	}, h.listNotificationLog)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "clearNotificationLog", Method: http.MethodDelete, Path: "/notifications/log", Tags: tags,
		Summary: "Clear notification history; open problems stay.", DefaultStatus: http.StatusNoContent,
	}, h.clearNotificationLog)

	chTags := []string{"notifications"}
	httpx.Register(a, httpx.ScopeRead, huma.Operation{
		OperationID: "listNotificationChannels", Method: http.MethodGet, Path: "/notification-channels", Tags: chTags,
		Summary: "The channels notifications go to; no tokens.",
	}, h.listChannels)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "createNotificationChannel", Method: http.MethodPost, Path: "/notification-channels", Tags: chTags,
		Summary: "Add a channel: ntfy or a webhook.", DefaultStatus: http.StatusCreated,
		Errors: []int{http.StatusBadRequest, http.StatusConflict},
	}, h.createChannel)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "updateNotificationChannel", Method: http.MethodPut, Path: "/notification-channels/{id}", Tags: chTags,
		Summary: "Change a channel; an empty token keeps the stored one.",
		Errors:  []int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict},
	}, h.updateChannel)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "deleteNotificationChannel", Method: http.MethodDelete, Path: "/notification-channels/{id}", Tags: chTags,
		Summary: "Remove a channel.", DefaultStatus: http.StatusNoContent, Errors: []int{http.StatusNotFound},
	}, h.deleteChannel)
	httpx.Register(a, httpx.ScopeOperator, huma.Operation{
		OperationID: "testNotificationChannel", Method: http.MethodPost, Path: "/notification-channels/{id}/test", Tags: chTags,
		Summary:     "Send a test notification through one channel.",
		Description: "`200` with `ok: false` and the reason when the channel refused or could not be reached.",
		Errors:      []int{http.StatusNotFound},
	}, h.testChannel)
}

// channelError maps the channel errors onto problems.
func channelError(err error) error {
	switch {
	case errors.Is(err, ErrInvalid):
		return httpx.BadRequest("invalid_channel", "%s", strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
	case errors.Is(err, ErrChannelNotFound):
		return httpx.NotFound("channel_not_found", "%s", err)
	case errors.Is(err, ErrChannelExists):
		return httpx.Conflict("channel_exists", "%s", err)
	}
	return err
}

func channelReply[T any](body T, err error) (*httpx.Response[T], error) {
	if err != nil {
		return nil, channelError(err)
	}
	return httpx.Reply(body, nil)
}

func (h *HTTP) listChannels(ctx context.Context, _ *struct{}) (*httpx.Response[[]Channel], error) {
	return httpx.Reply(h.ch.List(ctx))
}

func (h *HTTP) createChannel(ctx context.Context, in *channelIn) (*httpx.Response[Channel], error) {
	return channelReply(h.ch.Create(ctx, in.Body))
}

func (h *HTTP) updateChannel(ctx context.Context, in *channelUpdateIn) (*httpx.Response[Channel], error) {
	return channelReply(h.ch.Update(ctx, in.ID, in.Body))
}

func (h *HTTP) deleteChannel(ctx context.Context, in *channelIDIn) (*struct{}, error) {
	if err := h.ch.Delete(ctx, in.ID); err != nil {
		return nil, channelError(err)
	}
	return nil, nil
}

func (h *HTTP) testChannel(ctx context.Context, in *channelIDIn) (*httpx.Response[ChannelTest], error) {
	return channelReply(h.ch.Test(ctx, in.ID, h.n.cfg.LinkBase))
}

func (h *HTTP) getNotifications(ctx context.Context, _ *struct{}) (*httpx.Response[NotificationsSnapshot], error) {
	snap, err := h.n.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if _, isStack := httpx.CallerStack(ctx); isStack {
		snap = redactSnapshotForStack(snap)
	}
	return &httpx.Response[NotificationsSnapshot]{Body: snap}, nil
}

// applyNotification sends, reports or resolves: 400 for a malformed request,
// 502 when every channel failed to deliver.
func (h *HTTP) applyNotification(ctx context.Context, in *applyIn) (*httpx.Response[NotifyResponse], error) {
	resp, err := h.n.Apply(ctx, in.Body)
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			return nil, httpx.BadRequest("invalid_notification", "%s", err)
		}
		return nil, httpx.BadGateway("delivery_failed", "%s", err)
	}
	return &httpx.Response[NotifyResponse]{Body: resp}, nil
}

func (h *HTTP) markNotificationsRead(ctx context.Context, in *markReadIn) (*httpx.Response[MarkReadResponse], error) {
	return httpx.Reply(h.n.MarkRead(ctx, in.Body.UpTo))
}

func (h *HTTP) streamNotifications(ctx context.Context, _ *struct{}, send sse.Sender) {
	snap, ch, cancel, err := h.n.Subscribe(ctx)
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
			if ev.Entry != nil && send.Data(*ev.Entry) != nil {
				return
			}
			if ev.Snapshot != nil && send.Data(*ev.Snapshot) != nil {
				return
			}
		case now := <-hb.C:
			if send.Data(NotificationPing{Time: now}) != nil {
				return
			}
		}
	}
}

func (h *HTTP) listNotificationLog(ctx context.Context, in *logIn) (*httpx.Response[[]NotificationLogEntry], error) {
	entries, err := h.n.Log(ctx, in.Before, in.Limit)
	if err != nil {
		return nil, err
	}
	_, isStack := httpx.CallerStack(ctx)
	out := make([]NotificationLogEntry, 0, len(entries))
	for _, e := range entries {
		le := logEntryOf(e)
		if isStack {
			le = redactLogEntryForStack(le)
		}
		out = append(out, le)
	}
	return &httpx.Response[[]NotificationLogEntry]{Body: out}, nil
}

// redactSnapshotForStack removes operator-only job links and read status when
// a stack caller reads /notifications via the stack listener.
func redactSnapshotForStack(snap NotificationsSnapshot) NotificationsSnapshot {
	if len(snap.Open) == 0 {
		return snap
	}
	open := make(map[string]OpenProblem, len(snap.Open))
	for k, p := range snap.Open {
		p.JobID = nil
		p.ReadAt = nil
		if strings.HasPrefix(p.Path, "/jobs") {
			p.Path = ""
		}
		if p.Fields != nil {
			f := make(Fields, len(p.Fields))
			for fk, fv := range p.Fields {
				if fk == "job_id" {
					continue
				}
				f[fk] = fv
			}
			p.Fields = f
		}
		open[k] = p
	}
	snap.Open = open
	return snap
}

// redactLogEntryForStack removes operator-only job links and read status when
// a stack caller reads /notifications/log via the stack listener.
func redactLogEntryForStack(le NotificationLogEntry) NotificationLogEntry {
	le.JobID = nil
	le.ReadAt = nil
	if strings.HasPrefix(le.Path, "/jobs") {
		le.Path = ""
	}
	if le.Fields != nil {
		f := make(Fields, len(le.Fields))
		for fk, fv := range le.Fields {
			if fk == "job_id" {
				continue
			}
			f[fk] = fv
		}
		le.Fields = f
	}
	return le
}

func (h *HTTP) clearNotificationLog(ctx context.Context, _ *struct{}) (*struct{}, error) {
	return nil, h.n.ClearLog(ctx)
}
