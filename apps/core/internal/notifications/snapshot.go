package notifications

import (
	"context"
	"sort"
)

// historyDepth is how many log entries feed the Snapshot's history and the
// failing-channel derivation.
const historyDepth = 200

// Snapshot is the read-only view served to the dashboard. History lists
// delivery attempts oldest first. failing_channels is derived: a channel fails
// when its latest attempted delivery failed, since the first failure of that streak.
func (n *Notifier) Snapshot(ctx context.Context) (NotificationsSnapshot, error) {
	out := NotificationsSnapshot{
		Open:            map[string]OpenProblem{},
		FailingChannels: map[string]ChannelFailure{},
		History:         []NotificationHistoryEntry{},
	}
	problems, err := n.st.Problems(ctx)
	if err != nil {
		return out, err
	}
	pending := n.pendingRepeatSnapshot()
	for _, p := range problems {
		out.Open[p.Key] = OpenProblem{
			Title: p.Title, OpenedAt: p.OpenedAt, Count: p.Count + pending[p.Key],
			Code: p.Code, Fields: p.Fields, Path: p.Path,
			Level: p.Level, JobID: copyInt64Ptr(p.JobID), ReadAt: p.ReadAt,
		}
	}
	entries, err := n.st.Log(ctx, 0, historyDepth)
	if err != nil {
		return out, err
	}
	for i := len(entries) - 1; i >= 0; i-- { // oldest first
		e := entries[i]
		for _, d := range e.Deliveries {
			if d.Filtered {
				continue
			}
			out.History = append(out.History, NotificationHistoryEntry{
				At: d.At, Channel: d.Channel, Severity: e.Severity, Title: e.Title, Ok: d.OK, Error: d.Error,
			})
		}
	}
	sort.SliceStable(out.History, func(i, j int) bool { return out.History[i].At.Before(out.History[j].At) })
	for _, h := range out.History {
		if h.Ok {
			delete(out.FailingChannels, h.Channel)
		} else if _, failing := out.FailingChannels[h.Channel]; !failing {
			out.FailingChannels[h.Channel] = ChannelFailure{Since: h.At, Error: h.Error}
		}
	}
	if out.ReadUpTo, err = n.st.ReadUpTo(ctx); err != nil {
		return out, err
	}
	if out.LatestID, err = n.st.LatestID(ctx); err != nil {
		return out, err
	}
	if out.Unread, err = n.st.CountUnread(ctx, out.ReadUpTo); err != nil {
		return out, err
	}
	return out, nil
}

// Log returns notification log entries, newest first (keyset by ID).
func (n *Notifier) Log(ctx context.Context, before int64, limit int) ([]Entry, error) {
	return n.st.Log(ctx, before, limit)
}

// OpenProblems returns every currently open (deduplicated) problem.
func (n *Notifier) OpenProblems(ctx context.Context) ([]ProblemState, error) {
	problems, err := n.st.Problems(ctx)
	if err != nil {
		return nil, err
	}
	if pending := n.pendingRepeatSnapshot(); len(pending) > 0 {
		for i := range problems {
			problems[i].Count += pending[problems[i].Key]
		}
	}
	return problems, nil
}
