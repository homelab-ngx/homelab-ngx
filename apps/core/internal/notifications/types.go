package notifications

import (
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// Schema documents Severity as its enum.
func (Severity) Schema(huma.Registry) *huma.Schema {
	return enumSchema(Alert, Info)
}

// Schema documents SeverityLevel as its enum.
func (SeverityLevel) Schema(huma.Registry) *huma.Schema {
	return enumSchema(LevelInfo, LevelWarning, LevelError, LevelCritical)
}

// NotifyRequest is one notification action: the API's request body and the
// CLI's direct fallback.
type NotifyRequest struct {
	// Action `send` pushes one message; `report` opens or updates a deduplicated
	// problem (needs `key` and `title`); `resolve` closes one (needs `key`).
	Action NotifyRequestAction `json:"action" doc:"send pushes one message; report opens or updates a deduplicated problem (needs key and title); resolve closes one (needs key)."`
	Body   string              `json:"body,omitempty"`

	// Event Stable dotted event identifier, e.g. `core.update`.
	Event string `json:"event,omitempty" doc:"Stable dotted event identifier, e.g. core.update."`

	// Key Stable problem key, e.g. `audit:disk`.
	Key string `json:"key,omitempty" doc:"Stable problem key, e.g. audit:disk."`

	// Path Dashboard path to open from the notification.
	Path string `json:"path,omitempty" doc:"Dashboard path to open from the notification."`
	// Code What the notification is about, for the dashboard to word.
	Code     Code     `json:"code,omitempty" doc:"What the notification is about, for the dashboard to word."`
	Fields   Fields   `json:"fields,omitempty" doc:"The values the code's words need."`
	Severity Severity `json:"severity,omitempty"`
	Tag      string   `json:"tag,omitempty"`
	Title    string   `json:"title,omitempty"`
}

// NotifyRequestAction is what a NotifyRequest does.
type NotifyRequestAction string

const (
	Report  NotifyRequestAction = "report"
	Resolve NotifyRequestAction = "resolve"
	Send    NotifyRequestAction = "send"
)

// Schema documents NotifyRequestAction as its enum.
func (NotifyRequestAction) Schema(huma.Registry) *huma.Schema {
	return enumSchema(Send, Report, Resolve)
}

// NotifyResponse says what an action did.
type NotifyResponse struct {
	// Channel Channel that delivered a `send`.
	Channel  string   `json:"channel,omitempty" doc:"Channel that delivered a send."`
	Opened   []string `json:"opened"`
	Reminded []string `json:"reminded"`
	Resolved []string `json:"resolved"`
}

// MarkReadRequest advances the read marker to at least UpTo (0 marks up to
// the latest log entry).
type MarkReadRequest struct {
	UpTo int64 `json:"up_to,omitempty" minimum:"0" doc:"Log entry id to mark read through; 0 marks all current entries read."`
}

// MarkReadResponse returns the persisted read marker and remaining unread count.
type MarkReadResponse struct {
	ReadUpTo int64 `json:"read_up_to"`
	Unread   int   `json:"unread"`
}

// NotificationPing is sent periodically over the notification SSE stream so
// idle connections stay open through proxies.
type NotificationPing struct {
	Time time.Time `json:"time"`
}

// OpenProblem is one open problem in the snapshot.
type OpenProblem struct {
	Count    int       `json:"count"`
	OpenedAt time.Time `json:"opened_at"`
	Title    string    `json:"title"`
	// Code What the problem is, for the dashboard to word; absent on a problem opened before codes.
	Code   Code   `json:"code,omitempty" doc:"What the problem is, for the dashboard to word; absent on a problem opened before codes or by homelab notify."`
	Fields Fields `json:"fields,omitempty" doc:"The values the code's words need."`
	// Path Dashboard path to open from the problem.
	Path string `json:"path,omitempty" doc:"Dashboard path to open from the problem."`
	// Level Shared four-level severity (info, warning, error, critical).
	Level SeverityLevel `json:"level,omitempty" doc:"Shared severity level: info, warning, error, or critical."`
	// JobID Latest job attempt linked to this open problem when applicable.
	JobID *int64 `json:"job_id,omitempty" doc:"Latest durable job attempt linked to this problem when applicable."`
	// ReadAt When the failure was read in either Jobs or Notifications; null when unread.
	ReadAt *time.Time `json:"read_at,omitempty" doc:"When the failure was read in either Jobs or Notifications; absent when unread."`
}

// ChannelFailure is a channel whose latest attempts failed.
type ChannelFailure struct {
	Error string    `json:"error"`
	Since time.Time `json:"since"`
}

// NotificationHistoryEntry is one delivery attempt.
type NotificationHistoryEntry struct {
	At time.Time `json:"at"`

	// Channel is the channel's name.
	Channel  string   `json:"channel" doc:"The channel's name."`
	Error    string   `json:"error,omitempty"`
	Ok       bool     `json:"ok"`
	Severity Severity `json:"severity"`
	Title    string   `json:"title"`
}

// NotificationsSnapshot is the notification state the dashboard shows.
type NotificationsSnapshot struct {
	FailingChannels map[string]ChannelFailure  `json:"failing_channels"`
	History         []NotificationHistoryEntry `json:"history"`
	LatestID        int64                      `json:"latest_id"`
	Open            map[string]OpenProblem     `json:"open"`
	ReadUpTo        int64                      `json:"read_up_to"`
	Unread          int                        `json:"unread"`
}

// NotificationDelivery is one delivery attempt (or filter skip) of a log entry.
type NotificationDelivery struct {
	At       time.Time `json:"at"`
	Channel  string    `json:"channel"`
	Error    string    `json:"error"`
	Filtered bool      `json:"filtered,omitempty"`
	Ok       bool      `json:"ok"`
}

// NotificationLogEntry is one notification log entry with its deliveries.
type NotificationLogEntry struct {
	At         time.Time              `json:"at"`
	Body       string                 `json:"body"`
	Deliveries []NotificationDelivery `json:"deliveries"`
	Event      string                 `json:"event,omitempty"`
	Id         int64                  `json:"id"`

	// Key Problem key; null for plain sends.
	Key  *string                  `json:"key" doc:"Problem key; null for plain sends."`
	Kind NotificationLogEntryKind `json:"kind"`
	Path string                   `json:"path,omitempty"`
	// Code What the entry is about, for the dashboard to word; absent on an entry from before codes.
	Code     Code          `json:"code,omitempty" doc:"What the entry is about, for the dashboard to word; absent on an older entry or one sent by homelab notify. Title and body are the text channels were sent."`
	Fields   Fields        `json:"fields,omitempty" doc:"The values the code's words need."`
	Severity Severity      `json:"severity"`
	Level    SeverityLevel `json:"level,omitempty" doc:"Shared severity level: info, warning, error, or critical."`
	JobID    *int64        `json:"job_id,omitempty" doc:"Exact durable job attempt linked to this notification when applicable."`
	ReadAt   *time.Time    `json:"read_at,omitempty" doc:"When this notification was marked read via a linked job; absent if not individually marked."`
	Title    string        `json:"title"`
}

// NotificationLogEntryKind is what a log entry records.
type NotificationLogEntryKind string

const (
	Opened   NotificationLogEntryKind = "opened"
	Reminded NotificationLogEntryKind = "reminded"
	Resolved NotificationLogEntryKind = "resolved"
	Sent     NotificationLogEntryKind = "sent"
)

// Schema documents NotificationLogEntryKind as its enum.
func (NotificationLogEntryKind) Schema(huma.Registry) *huma.Schema {
	return enumSchema(Sent, Opened, Reminded, Resolved)
}

func enumSchema[T ~string](values ...T) *huma.Schema {
	s := &huma.Schema{Type: huma.TypeString}
	for _, v := range values {
		s.Enum = append(s.Enum, string(v))
	}
	return s
}
