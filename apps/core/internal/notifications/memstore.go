package notifications

import (
	"context"
	"sort"
	"sync"
	"time"
)

const memMaxEntries = 200

// memStore is the process-local Store used when New gets a nil Store.
type memStore struct {
	mu       sync.Mutex
	problems map[string]ProblemState
	entries  []Entry // oldest first
	nextID   int64
	readUpTo int64
}

func newMemStore() *memStore {
	return &memStore{problems: map[string]ProblemState{}, nextID: 1}
}

func (m *memStore) Problems(context.Context) ([]ProblemState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ProblemState, 0, len(m.problems))
	for _, p := range m.problems {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (m *memStore) Commit(_ context.Context, c Change) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range c.Upsert {
		m.problems[p.Key] = p
	}
	for _, k := range c.Delete {
		delete(m.problems, k)
	}
	committed := make([]Entry, 0, len(c.Entries))
	for _, e := range c.Entries {
		e.ID = m.nextID
		m.nextID++
		if e.Deliveries == nil {
			e.Deliveries = []Delivery{}
		}
		m.entries = append(m.entries, e)
		committed = append(committed, e)
	}
	if len(m.entries) > memMaxEntries {
		m.entries = append([]Entry(nil), m.entries[len(m.entries)-memMaxEntries:]...)
	}
	return committed, nil
}

func (m *memStore) Log(_ context.Context, before int64, limit int) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Entry
	for i := len(m.entries) - 1; i >= 0 && len(out) < limit; i-- {
		if e := m.entries[i]; before == 0 || e.ID < before {
			out = append(out, e)
		}
	}
	return out, nil
}

func (m *memStore) ReadUpTo(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.readUpTo, nil
}

func (m *memStore) SetReadUpTo(_ context.Context, id int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id > m.readUpTo {
		m.readUpTo = id
	}
	return m.readUpTo, nil
}

func (m *memStore) CountUnread(_ context.Context, readUpTo int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, e := range m.entries {
		if e.ID <= readUpTo || e.ReadAt != nil {
			continue
		}
		if (e.Kind == KindOpened || e.Kind == KindReminded) && e.Key != "" {
			if _, isOpen := m.problems[e.Key]; isOpen {
				continue
			}
		}
		n++
	}
	return n, nil
}

func (m *memStore) LatestID(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.entries) == 0 {
		return 0, nil
	}
	return m.entries[len(m.entries)-1].ID, nil
}

func (m *memStore) ClearLog(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = nil
	return nil
}

func (m *memStore) MarkJobRead(_ context.Context, jobID int64, problemKey string, readAt time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := false
	t := readAt
	for i := range m.entries {
		e := &m.entries[i]
		if e.ReadAt != nil {
			continue
		}
		if (jobID > 0 && e.JobID != nil && *e.JobID == jobID) || (problemKey != "" && e.Key == problemKey) {
			cp := t
			e.ReadAt = &cp
			changed = true
		}
	}
	for k, p := range m.problems {
		if p.ReadAt != nil {
			continue
		}
		if (jobID > 0 && p.JobID != nil && *p.JobID == jobID) || (problemKey != "" && k == problemKey) {
			cp := t
			p.ReadAt = &cp
			m.problems[k] = p
			changed = true
		}
	}
	return changed, nil
}

func (m *memStore) MarkProblemsReadUpTo(_ context.Context, upTo int64, readAt time.Time) ([]int64, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	seenJobs := map[int64]bool{}
	seenKeys := map[string]bool{}
	var jobIDs []int64
	var problemKeys []string
	for _, e := range m.entries {
		if e.ID > upTo {
			continue
		}
		if e.JobID != nil && *e.JobID > 0 && !seenJobs[*e.JobID] {
			seenJobs[*e.JobID] = true
			jobIDs = append(jobIDs, *e.JobID)
		}
		if e.Key != "" && !seenKeys[e.Key] {
			seenKeys[e.Key] = true
			problemKeys = append(problemKeys, e.Key)
		}
	}
	t := readAt
	for k, p := range m.problems {
		if p.JobID != nil && *p.JobID > 0 && !seenJobs[*p.JobID] {
			seenJobs[*p.JobID] = true
			jobIDs = append(jobIDs, *p.JobID)
		}
		if k != "" && !seenKeys[k] {
			seenKeys[k] = true
			problemKeys = append(problemKeys, k)
		}
		if p.ReadAt == nil {
			cp := t
			p.ReadAt = &cp
			m.problems[k] = p
		}
	}
	return jobIDs, problemKeys, nil
}
