package notifications

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"homelab-ngx.com/core/internal/store"
)

const metaReadUpTo = "notifications.read_up_to"

type dbStore struct{ s *store.Store }

// NewDBStore backs a Store with the SQLite runtime store
// (notification_problems, notifications, notification_deliveries and meta).
func NewDBStore(s *store.Store) Store { return dbStore{s} }

func (d dbStore) Problems(ctx context.Context) ([]ProblemState, error) {
	rows, err := d.s.Queries().ListNotificationProblems(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProblemState, 0, len(rows))
	for _, r := range rows {
		out = append(out, ProblemState{
			Key: r.Key, Title: r.Title, Count: int(r.Count),
			OpenedAt: time.UnixMilli(r.OpenedAt), LastSentAt: time.UnixMilli(r.LastSentAt),
			Code: Code(r.Code), Fields: decodeFields(r.Fields), Path: r.Path,
			JobID: copyInt64Ptr(r.JobID), FirstJobID: copyInt64Ptr(r.FirstJobID), Level: SeverityLevel(r.Level), ReadAt: timePtrFromMs(r.ReadAt),
		})
	}
	return out, nil
}

func (d dbStore) Commit(ctx context.Context, c Change) ([]Entry, error) {
	var committed []Entry
	err := d.s.Tx(ctx, func(q *store.Queries) error {
		committed = make([]Entry, 0, len(c.Entries))
		for _, p := range c.Upsert {
			if err := q.UpsertNotificationProblem(ctx, store.UpsertNotificationProblemParams{
				Key: p.Key, Title: p.Title, OpenedAt: p.OpenedAt.UnixMilli(),
				LastSentAt: p.LastSentAt.UnixMilli(), Count: int64(p.Count),
				Code: string(p.Code), Fields: encodeFields(p.Fields), Path: p.Path,
				JobID: copyInt64Ptr(p.JobID), Level: string(p.Level), ReadAt: msPtrFromTime(p.ReadAt),
				FirstJobID: copyInt64Ptr(p.FirstJobID),
			}); err != nil {
				return err
			}
		}
		for _, k := range c.Delete {
			if err := q.DeleteNotificationProblem(ctx, k); err != nil {
				return err
			}
		}
		for _, e := range c.Entries {
			var key *string
			if e.Key != "" {
				k := e.Key
				key = &k
			}
			id, err := q.InsertNotification(ctx, store.InsertNotificationParams{
				At: e.At.UnixMilli(), Key: key, Kind: e.Kind, Event: e.Event, Path: e.Path,
				Severity: string(e.Severity), Title: e.Title, Body: e.Body,
				Code: string(e.Code), Fields: encodeFields(e.Fields),
				JobID: copyInt64Ptr(e.JobID), Level: string(e.Level), ReadAt: msPtrFromTime(e.ReadAt),
			})
			if err != nil {
				return err
			}
			e.ID = id
			if e.Deliveries == nil {
				e.Deliveries = []Delivery{}
			}
			for _, dl := range e.Deliveries {
				if err := q.InsertNotificationDelivery(ctx, store.InsertNotificationDeliveryParams{
					NotificationID: id, At: dl.At.UnixMilli(), Channel: dl.Channel,
					Ok: dl.OK, Filtered: dl.Filtered, Error: dl.Error,
				}); err != nil {
					return err
				}
			}
			committed = append(committed, e)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return committed, nil
}

func (d dbStore) Log(ctx context.Context, before int64, limit int) ([]Entry, error) {
	q := d.s.Queries()
	if before <= 0 {
		before = 1<<63 - 1
	}
	rows, err := q.ListNotificationsBefore(ctx, store.ListNotificationsBeforeParams{ID: before, Limit: int64(limit)})
	if err != nil {
		return nil, err
	}
	out := make([]Entry, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	byID := make(map[int64]*Entry, len(rows))
	ids := make([]int64, len(rows))
	for i, r := range rows {
		out[i] = Entry{
			ID: r.ID, At: time.UnixMilli(r.At), Kind: r.Kind, Event: r.Event, Path: r.Path,
			Severity: Severity(r.Severity), Level: SeverityLevel(r.Level),
			JobID: copyInt64Ptr(r.JobID), ReadAt: timePtrFromMs(r.ReadAt),
			Title: r.Title, Body: r.Body, Deliveries: []Delivery{},
			Code: Code(r.Code), Fields: decodeFields(r.Fields),
		}
		if r.Key != nil {
			out[i].Key = *r.Key
		}
		byID[r.ID] = &out[i]
		ids[i] = r.ID
	}
	dls, err := q.ListNotificationDeliveries(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, dl := range dls {
		e := byID[dl.NotificationID]
		e.Deliveries = append(e.Deliveries, Delivery{
			At: time.UnixMilli(dl.At), Channel: dl.Channel, OK: dl.Ok, Filtered: dl.Filtered, Error: dl.Error,
		})
	}
	return out, nil
}

func (d dbStore) ReadUpTo(ctx context.Context) (int64, error) {
	v, ok, err := d.s.Meta(ctx, metaReadUpTo)
	if err != nil || !ok || v == "" {
		return 0, err
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, nil
	}
	return n, nil
}

func (d dbStore) SetReadUpTo(ctx context.Context, id int64) (int64, error) {
	if cur, err := d.ReadUpTo(ctx); err == nil && id <= cur {
		return cur, nil
	}
	var cur int64
	err := d.s.Tx(ctx, func(q *store.Queries) error {
		raw, err := q.GetMeta(ctx, metaReadUpTo)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && raw != "" {
			if n, perr := strconv.ParseInt(raw, 10, 64); perr == nil {
				cur = n
			}
		}
		if id > cur {
			cur = id
			return q.SetMeta(ctx, store.SetMetaParams{Key: metaReadUpTo, Value: strconv.FormatInt(cur, 10)})
		}
		return nil
	})
	return cur, err
}

func (d dbStore) CountUnread(ctx context.Context, readUpTo int64) (int, error) {
	n, err := d.s.Queries().CountUnreadNotifications(ctx, readUpTo)
	return int(n), err
}

func (d dbStore) LatestID(ctx context.Context) (int64, error) {
	return d.s.Queries().LatestNotificationID(ctx)
}

func (d dbStore) ClearLog(ctx context.Context) error {
	return d.s.Queries().ClearNotifications(ctx)
}

func (d dbStore) MarkJobRead(ctx context.Context, jobID int64, problemKey string, readAt time.Time) (bool, error) {
	ms := readAt.UnixMilli()
	var total int64
	err := d.s.Tx(ctx, func(q *store.Queries) error {
		if jobID > 0 {
			n, err := q.MarkNotificationsReadByJobID(ctx, store.MarkNotificationsReadByJobIDParams{ReadAt: &ms, JobID: &jobID})
			if err != nil {
				return err
			}
			total += n
			pn, err := q.MarkNotificationProblemsReadByJobID(ctx, store.MarkNotificationProblemsReadByJobIDParams{ReadAt: &ms, JobID: &jobID})
			if err != nil {
				return err
			}
			total += pn
		}
		if problemKey != "" {
			k := problemKey
			n, err := q.MarkNotificationsReadByKey(ctx, store.MarkNotificationsReadByKeyParams{ReadAt: &ms, Key: &k})
			if err != nil {
				return err
			}
			total += n
			pn, err := q.MarkNotificationProblemRead(ctx, store.MarkNotificationProblemReadParams{ReadAt: &ms, Key: problemKey})
			if err != nil {
				return err
			}
			total += pn
		}
		return nil
	})
	return total > 0, err
}

func (d dbStore) MarkProblemsReadUpTo(ctx context.Context, upTo int64, readAt time.Time) ([]int64, []string, error) {
	ms := readAt.UnixMilli()
	var jobIDs []int64
	var problemKeys []string
	err := d.s.Tx(ctx, func(q *store.Queries) error {
		rows, err := q.ListNotificationJobRefsUpTo(ctx, upTo)
		if err != nil {
			return err
		}
		seenJobs := map[int64]bool{}
		seenKeys := map[string]bool{}
		for _, r := range rows {
			if r.JobID != nil && *r.JobID > 0 && !seenJobs[*r.JobID] {
				seenJobs[*r.JobID] = true
				jobIDs = append(jobIDs, *r.JobID)
			}
			if r.Key != nil && *r.Key != "" && !seenKeys[*r.Key] {
				seenKeys[*r.Key] = true
				problemKeys = append(problemKeys, *r.Key)
			}
		}
		// Also include open problems linked to jobs so opening the tray syncs
		// their read markers even if notification history was cleared.
		probs, err := q.ListNotificationProblems(ctx)
		if err != nil {
			return err
		}
		for _, p := range probs {
			if p.JobID != nil && *p.JobID > 0 && !seenJobs[*p.JobID] {
				seenJobs[*p.JobID] = true
				jobIDs = append(jobIDs, *p.JobID)
			}
			if p.Key != "" && !seenKeys[p.Key] {
				seenKeys[p.Key] = true
				problemKeys = append(problemKeys, p.Key)
			}
		}
		if _, err := q.MarkAllNotificationProblemsRead(ctx, &ms); err != nil {
			return err
		}
		return nil
	})
	return jobIDs, problemKeys, err
}

func copyInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func timePtrFromMs(v *int64) *time.Time {
	if v == nil {
		return nil
	}
	t := time.UnixMilli(*v)
	return &t
}

func msPtrFromTime(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	ms := t.UnixMilli()
	return &ms
}
