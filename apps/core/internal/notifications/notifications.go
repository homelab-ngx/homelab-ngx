package notifications

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	logging "homelab-ngx.com/core/internal/logging"
)

var log = logging.Logger("notifications")

// maxMessage bounds a message's text, in runes (ntfy takes 4 KiB).
const maxMessage = 2000

// ErrNoChannels reports that no notification channel is enabled.
var ErrNoChannels = errors.New("no notification channel configured")

// Severity selects how loudly the phone announces a message.
type Severity string

const (
	// Alert is something to act on: time-sensitive.
	Alert Severity = "alert"
	// Info is worth knowing: active.
	Info Severity = "info"
)

// SeverityLevel is the shared four-level severity scale used across Jobs,
// Notifications, and external messages.
type SeverityLevel string

const (
	// LevelInfo means no action is required.
	LevelInfo SeverityLevel = "info"
	// LevelWarning means a condition may require attention.
	LevelWarning SeverityLevel = "warning"
	// LevelError means an operation failed or a function is impaired.
	LevelError SeverityLevel = "error"
	// LevelCritical is reserved for immediate action to prevent serious disruption or data loss.
	LevelCritical SeverityLevel = "critical"
)

// Valid reports whether l is a defined SeverityLevel.
func (l SeverityLevel) Valid() bool {
	switch l {
	case LevelInfo, LevelWarning, LevelError, LevelCritical:
		return true
	default:
		return false
	}
}

func severityRank(l SeverityLevel) int {
	switch l {
	case LevelInfo:
		return 1
	case LevelWarning:
		return 2
	case LevelError:
		return 3
	case LevelCritical:
		return 4
	default:
		return 0
	}
}

// HighestLevel returns the more severe of a and b.
func HighestLevel(a, b SeverityLevel) SeverityLevel {
	if severityRank(b) > severityRank(a) {
		return b
	}
	return a
}

// Config configures a Notifier.
type Config struct {
	// Targets are the channels that deliver; nil or none leaves
	// external delivery off while still recording to the tray and log.
	Targets Targets
	// LinkBase is the dashboard origin that tap-through links start with.
	LinkBase string

	ReminderAfter time.Duration // default 24h
	// RepeatFlushAfter is how long identical repeat reports of an already-open
	// problem are batched in memory before flushing the accumulated count to the
	// store. Zero means 15m.
	RepeatFlushAfter time.Duration
	// RepeatFlushCount flushes a problem's batched repeat count once this many
	// identical repeats accumulate in memory. Zero means 30.
	RepeatFlushCount int
}

// Message is one rendered notification.
type Message struct {
	Severity Severity
	// Level is the optional four-level severity (info, warning, error, critical).
	Level SeverityLevel
	Title string
	Body  string
	Path  string // dashboard path, e.g. /settings/updates
	Event string // stable dotted event id, e.g. core.update
	// Key is the problem key the message is about, or a sender's stable
	// key; a channel may replace an earlier message with the same key. ""
	// for none.
	Key string
	// JobID links the message to the exact durable job attempt when applicable.
	JobID *int64
	// Code and Fields are what the dashboard words; Title and Body are
	// what a channel sends. "" for none: the dashboard shows the text.
	Code   Code
	Fields Fields
}

// Notifier sends notifications and tracks open problems.
type Notifier struct {
	cfg Config
	st  Store
	now func() time.Time

	// mu serialises the read-modify-write of problem state in reconcile so two
	// concurrent reports of the same new problem cannot both push.
	mu sync.Mutex

	subMu sync.Mutex
	subs  map[chan StreamEvent]struct{}

	hookMu     sync.RWMutex
	onMarkRead func(ctx context.Context, jobIDs []int64, problemKeys []string)

	repeatMu       sync.Mutex
	pendingRepeats map[string]pendingRepeat
}

type pendingRepeat struct {
	delta   int
	firstAt time.Time
}

// New creates a Notifier with defaults filled in. A nil st keeps state in
// memory only (the CLI's --once / no-state semantics); a nil now means
// time.Now.
func New(cfg Config, st Store, now func() time.Time) *Notifier {
	if cfg.ReminderAfter == 0 {
		cfg.ReminderAfter = 24 * time.Hour
	}
	if cfg.RepeatFlushAfter == 0 {
		cfg.RepeatFlushAfter = 15 * time.Minute
	}
	if cfg.RepeatFlushCount == 0 {
		cfg.RepeatFlushCount = 30
	}
	if now == nil {
		now = time.Now
	}
	if st == nil {
		st = newMemStore()
	}
	return &Notifier{
		cfg:            cfg,
		st:             st,
		now:            now,
		subs:           map[chan StreamEvent]struct{}{},
		pendingRepeats: map[string]pendingRepeat{},
	}
}

func (n *Notifier) pendingRepeatFor(key string) pendingRepeat {
	n.repeatMu.Lock()
	pr := n.pendingRepeats[key]
	n.repeatMu.Unlock()
	return pr
}

func (n *Notifier) pendingRepeatSnapshot() map[string]int {
	n.repeatMu.Lock()
	defer n.repeatMu.Unlock()
	if len(n.pendingRepeats) == 0 {
		return nil
	}
	out := make(map[string]int, len(n.pendingRepeats))
	for k, pr := range n.pendingRepeats {
		if pr.delta > 0 {
			out[k] = pr.delta
		}
	}
	return out
}

// FlushRepeats persists any batched problem repeat counts in one transaction.
func (n *Notifier) FlushRepeats(ctx context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()

	pending := n.pendingRepeatSnapshot()
	if len(pending) == 0 {
		return nil
	}
	rows, err := n.st.Problems(ctx)
	if err != nil {
		return err
	}
	var ch Change
	flushed := make([]string, 0, len(pending))
	for _, r := range rows {
		if d := pending[r.Key]; d > 0 {
			r.Count += d
			ch.Upsert = append(ch.Upsert, r)
			flushed = append(flushed, r.Key)
		}
	}
	if len(ch.Upsert) > 0 {
		if _, err := n.st.Commit(ctx, ch); err != nil {
			return err
		}
	}
	n.repeatMu.Lock()
	for _, k := range flushed {
		delete(n.pendingRepeats, k)
	}
	n.repeatMu.Unlock()
	return nil
}

// Enabled reports whether any channel is enabled.
func (n *Notifier) Enabled() bool {
	ts, err := n.targets(context.Background())
	return err == nil && len(ts) > 0
}

func (n *Notifier) targets(ctx context.Context) ([]Target, error) {
	if n.cfg.Targets == nil {
		return nil, nil
	}
	return n.cfg.Targets.Targets(ctx)
}

// Send delivers one message with no dedup state and records it in the log
// and live stream. A missing channel configuration still records the entry
// for the dashboard tray and returns ErrNoChannels.
func (n *Notifier) Send(ctx context.Context, m Message) (string, error) {
	channel, attempts, err := n.deliver(ctx, m, false)
	committed, cerr := n.st.Commit(ctx, Change{Entries: []Entry{n.entry(KindSent, m.Key, m, attempts)}})
	if cerr != nil {
		log.Warn("notification state unavailable", "error", cerr)
	} else {
		n.broadcast(ctx, committed)
	}
	return channel, err
}

// Emit records and delivers an internal daemon event. No configured channels
// is treated as normal; real delivery failures are logged.
func (n *Notifier) Emit(ctx context.Context, m Message) {
	if _, err := n.Send(ctx, m); err != nil && !errors.Is(err, ErrNoChannels) {
		log.Warn("event notification not delivered", "event", m.Event, "title", m.Title, "error", err)
	}
}

// SetOnMarkRead registers a callback invoked when notification entries are
// marked read so linked Jobs records can share read status.
func (n *Notifier) SetOnMarkRead(fn func(ctx context.Context, jobIDs []int64, problemKeys []string)) {
	n.hookMu.Lock()
	n.onMarkRead = fn
	n.hookMu.Unlock()
}

// CloseProblem runs record, which removes the open problem key on the user's
// word, while no report or resolve is in flight, so none can bring the old
// problem back. Nothing is sent: the condition did not clear. A later report of
// the same key opens a new problem.
func (n *Notifier) CloseProblem(ctx context.Context, key string, record func() error) error {
	n.mu.Lock()
	err := record()
	if err == nil {
		n.repeatMu.Lock()
		delete(n.pendingRepeats, key)
		n.repeatMu.Unlock()
	}
	n.mu.Unlock()
	if err != nil {
		return err
	}
	n.BroadcastSnapshot(ctx)
	return nil
}

// MarkJobRead marks notifications and open-problem read markers associated with
// a job attempt as read while keeping any open problem unresolved.
func (n *Notifier) MarkJobRead(ctx context.Context, jobID int64, problemKey string) error {
	changed, err := n.st.MarkJobRead(ctx, jobID, strings.TrimSpace(problemKey), n.now())
	if err != nil {
		return err
	}
	if changed {
		n.BroadcastSnapshot(ctx)
	}
	return nil
}

func (n *Notifier) entry(kind, key string, m Message, attempts []Delivery) Entry {
	var jobID *int64
	if m.JobID != nil {
		id := *m.JobID
		jobID = &id
	}
	return Entry{
		At: n.now(), Key: key, Kind: kind, Event: m.Event, Path: m.Path,
		Severity: m.Severity, Level: m.Level, JobID: jobID,
		Title: m.Title, Body: m.Body, Code: m.Code, Fields: m.Fields, Deliveries: attempts,
	}
}

// deliver sends m to every enabled channel whose filter permits it and
// records filtered skips. It fails with ErrNoChannels when no channel is
// enabled, or with the joined errors when every attempted channel failed;
// when all enabled channels filtered m out, it returns "", attempts, nil.
func (n *Notifier) deliver(ctx context.Context, m Message, isProblem bool) (string, []Delivery, error) {
	targets, err := n.targets(ctx)
	if err != nil {
		return "", nil, err
	}
	if len(targets) == 0 {
		return "", nil, ErrNoChannels
	}
	p := n.payload(m)
	cat := CategoryFor(m.Event, m.Key)
	var via []string
	var errs []error
	attempted := 0
	attempts := make([]Delivery, 0, len(targets))
	for _, t := range targets {
		if !t.Filter.Allows(cat, m.Severity, isProblem) {
			attempts = append(attempts, Delivery{At: n.now(), Channel: t.Name, Filtered: true})
			continue
		}
		attempted++
		err := t.Sender.Send(ctx, p)
		d := Delivery{At: n.now(), Channel: t.Name, OK: err == nil}
		if err != nil {
			d.Error = err.Error()
			errs = append(errs, errors.New(t.Name+": "+err.Error()))
		} else {
			via = append(via, t.Name)
		}
		attempts = append(attempts, d)
	}
	if attempted == 0 {
		return "", attempts, nil
	}
	if len(via) == 0 {
		return "", attempts, errors.Join(errs...)
	}
	return strings.Join(via, ", "), attempts, nil
}

// MarkRead advances the read marker to upTo (or the latest entry id when upTo
// is 0), broadcasts an updated snapshot, and returns the resulting counts.
func (n *Notifier) MarkRead(ctx context.Context, upTo int64) (MarkReadResponse, error) {
	latest, err := n.st.LatestID(ctx)
	if err != nil {
		return MarkReadResponse{}, err
	}
	target := upTo
	if target <= 0 || target > latest {
		target = latest
	}
	readUpTo, err := n.st.SetReadUpTo(ctx, target)
	if err != nil {
		return MarkReadResponse{}, err
	}
	now := n.now()
	jobIDs, problemKeys, refErr := n.st.MarkProblemsReadUpTo(ctx, readUpTo, now)
	if refErr != nil {
		log.Warn("mark problem read markers failed", "error", refErr)
	}
	n.hookMu.RLock()
	onMarkRead := n.onMarkRead
	n.hookMu.RUnlock()
	if onMarkRead != nil && (len(jobIDs) > 0 || len(problemKeys) > 0) {
		onMarkRead(ctx, jobIDs, problemKeys)
	}
	unread, err := n.st.CountUnread(ctx, readUpTo)
	if err != nil {
		return MarkReadResponse{}, err
	}
	n.BroadcastSnapshot(ctx)
	return MarkReadResponse{ReadUpTo: readUpTo, Unread: unread}, nil
}

// ClearLog removes all notification history entries while leaving open problems
// intact, and broadcasts an updated snapshot.
func (n *Notifier) ClearLog(ctx context.Context) error {
	if err := n.st.ClearLog(ctx); err != nil {
		return err
	}
	n.BroadcastSnapshot(ctx)
	return nil
}

// payload is m as a channel gets it: the dashboard link from the path.
func (n *Notifier) payload(m Message) Payload {
	var jobID *int64
	if m.JobID != nil {
		id := *m.JobID
		jobID = &id
	}
	return Payload{
		Title: truncate(m.Title, maxMessage), Message: truncate(m.Body, maxMessage),
		Severity: m.Severity, Level: m.Level, Event: m.Event, Key: m.Key, JobID: jobID,
		URL: n.link(m.Path), SentAt: n.now().Unix(),
	}
}

func (n *Notifier) link(path string) string {
	if n.cfg.LinkBase == "" {
		return ""
	}
	if path == "" {
		path = "/"
	}
	return strings.TrimRight(n.cfg.LinkBase, "/") + path
}

func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max-1]) + "…"
}
