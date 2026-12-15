package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"homelab-ngx.com/core/internal/store"
)

const defaultProgressInterval = time.Second

var (
	errNoChange    = errors.New("jobs: no change")
	errJobInactive = errors.New("jobs: job is no longer active")
)

type resolvedItem struct {
	spec ItemSpec
	pos  int
}

type progressSnapshot struct {
	initialized bool
	step        string
	stepsJSON   string
	progKind    string
	progCur     int64
	progTotal   *int64
	links       JobLinks
	problemKey  string
	cancellable bool
	items       map[string]store.UpsertJobItemParams
}

func (ps *progressSnapshot) mergeFrom(other progressSnapshot) {
	if !other.initialized {
		return
	}
	ps.initialized = true
	ps.step = other.step
	ps.stepsJSON = other.stepsJSON
	ps.progKind = other.progKind
	ps.progCur = other.progCur
	ps.progTotal = cloneInt64Ptr(other.progTotal)
	ps.links = other.links
	ps.problemKey = other.problemKey
	ps.cancellable = other.cancellable
	if len(other.items) > 0 {
		if ps.items == nil {
			ps.items = make(map[string]store.UpsertJobItemParams, len(other.items))
		}
		for k, v := range other.items {
			ps.items[k] = v
		}
	}
}

type pendingProgress struct {
	step                    *string
	steps                   []string
	hasSteps                bool
	progress                *JobProgress
	clearProgress           bool
	links                   *JobLinks
	problemKey              *string
	cancellableWhileRunning *bool
	itemOrder               []string
	items                   map[string]resolvedItem
}

func (p *pendingProgress) toUpdate() (ProgressUpdate, []resolvedItem) {
	upd := ProgressUpdate{
		Step:                    cloneStrPtr(p.step),
		ClearProgress:           p.clearProgress,
		Progress:                cloneProgress(p.progress),
		Links:                   cloneLinks(p.links),
		ProblemKey:              cloneStrPtr(p.problemKey),
		CancellableWhileRunning: cloneBoolPtr(p.cancellableWhileRunning),
	}
	if p.hasSteps {
		upd.Steps = slices.Clone(p.steps)
	}
	var items []resolvedItem
	if len(p.itemOrder) > 0 {
		items = make([]resolvedItem, 0, len(p.itemOrder))
		for _, k := range p.itemOrder {
			if it, ok := p.items[k]; ok {
				items = append(items, it)
			}
		}
	}
	return upd, items
}

func (p *pendingProgress) pendingResolvedItems() []resolvedItem {
	if len(p.itemOrder) == 0 {
		return nil
	}
	items := make([]resolvedItem, 0, len(p.itemOrder))
	for _, k := range p.itemOrder {
		if it, ok := p.items[k]; ok {
			items = append(items, it)
		}
	}
	return items
}

type progressCoalescer struct {
	mu            sync.Mutex // protects all fields below; never held during SQLite I/O
	closed        bool
	running       bool
	hasPending    bool
	immediate     bool
	pending       pendingProgress
	lastFlushed   progressSnapshot
	lastFlushReal time.Time

	writeMu sync.Mutex // serializes SQLite writes for this job; lock order: progMu -> writeMu -> mu
	wake    chan struct{}
	wg      sync.WaitGroup
}

// SetProgressInterval overrides how often coalesced progress updates flush to
// SQLite for a single job. Non-positive values restore the 1-second default.
func (s *Service) SetProgressInterval(d time.Duration) {
	if d <= 0 {
		d = defaultProgressInterval
	}
	s.progMu.Lock()
	s.progressInterval = d
	s.progMu.Unlock()
}

func (s *Service) getProgressInterval() time.Duration {
	s.progMu.Lock()
	d := s.progressInterval
	s.progMu.Unlock()
	if d <= 0 {
		return defaultProgressInterval
	}
	return d
}

// ReportProgress queues a lazy, coalesced progress update for job id without
// blocking the caller on SQLite. Unchanged updates are ignored; phase, step,
// and item transitions flush promptly in the background, while repeated
// numeric progress updates coalesce to at most once per progress interval.
func (s *Service) ReportProgress(id int64, upd ProgressUpdate) {
	if id <= 0 {
		return
	}
	resolved := resolveItemSpecs(upd.Items)
	nowReal := time.Now()
	interval := s.getProgressInterval()

	s.progMu.Lock()
	pc := s.progress[id]
	if pc == nil {
		pc = &progressCoalescer{wake: make(chan struct{}, 1)}
		s.progress[id] = pc
	}
	s.progMu.Unlock()

	pc.mu.Lock()
	if pc.closed {
		pc.mu.Unlock()
		return
	}
	changed, immediate := pc.mergeLocked(id, upd, resolved, nowReal, interval)
	if !changed {
		pc.mu.Unlock()
		return
	}
	pc.hasPending = true
	if immediate {
		pc.immediate = true
	}
	if !pc.running {
		pc.running = true
		pc.wg.Add(1)
		go s.runProgressFlusher(id, pc)
	}
	select {
	case pc.wake <- struct{}{}:
	default:
	}
	pc.mu.Unlock()
}

func (pc *progressCoalescer) mergeLocked(jobID int64, upd ProgressUpdate, items []resolvedItem, nowReal time.Time, interval time.Duration) (changed bool, immediate bool) {
	if upd.Step != nil {
		step := strings.TrimSpace(*upd.Step)
		same := false
		if pc.pending.step != nil {
			same = *pc.pending.step == step
		} else if pc.lastFlushed.initialized {
			same = pc.lastFlushed.step == step
		}
		if !same {
			pc.pending.step = &step
			changed = true
			immediate = true
		}
	}

	if upd.Steps != nil {
		encoded, err := encodeStrings(upd.Steps)
		if err == nil {
			same := false
			if pc.pending.hasSteps {
				if prev, perr := encodeStrings(pc.pending.steps); perr == nil {
					same = prev == encoded
				}
			} else if pc.lastFlushed.initialized {
				same = pc.lastFlushed.stepsJSON == encoded
			}
			if !same {
				pc.pending.steps = slices.Clone(upd.Steps)
				pc.pending.hasSteps = true
				changed = true
				immediate = true
			}
		}
	}

	if upd.ClearProgress {
		same := false
		if pc.pending.clearProgress {
			same = true
		} else if pc.pending.progress == nil && pc.lastFlushed.initialized {
			same = pc.lastFlushed.progKind == "" && pc.lastFlushed.progCur == 0 && pc.lastFlushed.progTotal == nil
		}
		if !same {
			pc.pending.clearProgress = true
			pc.pending.progress = nil
			changed = true
		}
	} else if upd.Progress != nil {
		p := cloneProgress(upd.Progress)
		same := false
		if pc.pending.progress != nil {
			same = progressEqual(pc.pending.progress, p)
		} else if !pc.pending.clearProgress && pc.lastFlushed.initialized {
			same = pc.lastFlushed.progKind == string(p.Kind) &&
				pc.lastFlushed.progCur == p.Current &&
				int64PtrEqual(pc.lastFlushed.progTotal, p.Total)
		}
		if !same {
			pc.pending.clearProgress = false
			pc.pending.progress = p
			changed = true
		}
	}

	if upd.Links != nil {
		eff := pc.lastFlushed.links
		if pc.pending.links != nil {
			eff = applyLinks(eff, *pc.pending.links)
		}
		next := applyLinks(eff, *upd.Links)
		if !pc.lastFlushed.initialized || next != eff {
			if pc.pending.links == nil {
				cp := *upd.Links
				pc.pending.links = &cp
			} else {
				merged := applyLinks(*pc.pending.links, *upd.Links)
				pc.pending.links = &merged
			}
			changed = true
			immediate = true
		}
	}

	if upd.ProblemKey != nil {
		pk := strings.TrimSpace(*upd.ProblemKey)
		same := false
		if pc.pending.problemKey != nil {
			same = *pc.pending.problemKey == pk
		} else if pc.lastFlushed.initialized {
			same = pc.lastFlushed.problemKey == pk
		}
		if !same {
			pc.pending.problemKey = &pk
			changed = true
			immediate = true
		}
	}

	if upd.CancellableWhileRunning != nil {
		v := *upd.CancellableWhileRunning
		same := false
		if pc.pending.cancellableWhileRunning != nil {
			same = *pc.pending.cancellableWhileRunning == v
		} else if pc.lastFlushed.initialized {
			same = pc.lastFlushed.cancellable == v
		}
		if !same {
			pc.pending.cancellableWhileRunning = &v
			changed = true
			immediate = true
		}
	}

	for _, ri := range items {
		params, err := itemSpecToParams(jobID, ri.pos, ri.spec)
		if err != nil {
			continue
		}
		key := params.ItemKey
		same := false
		if prevPending, ok := pc.pending.items[key]; ok {
			if prevParams, perr := itemSpecToParams(jobID, prevPending.pos, prevPending.spec); perr == nil {
				same = itemParamsEqual(prevParams, params)
			}
		} else if pc.lastFlushed.items != nil {
			if prevFlushed, ok := pc.lastFlushed.items[key]; ok {
				same = itemParamsEqual(prevFlushed, params)
			}
		}
		if !same {
			if pc.pending.items == nil {
				pc.pending.items = make(map[string]resolvedItem)
			}
			if _, exists := pc.pending.items[key]; !exists {
				pc.pending.itemOrder = append(pc.pending.itemOrder, key)
			}
			pc.pending.items[key] = resolvedItem{spec: cloneItemSpec(ri.spec), pos: ri.pos}
			changed = true
			immediate = true
		}
	}

	if changed && !immediate {
		if pc.lastFlushReal.IsZero() || nowReal.Sub(pc.lastFlushReal) >= interval {
			immediate = true
		}
	}
	return changed, immediate
}

func (s *Service) runProgressFlusher(id int64, pc *progressCoalescer) {
	defer pc.wg.Done()
	for {
		var bgDone <-chan struct{}
		s.qMu.Lock()
		if s.bgCtx != nil {
			bgDone = s.bgCtx.Done()
		}
		s.qMu.Unlock()

		pc.mu.Lock()
		if pc.closed || !pc.hasPending {
			pc.running = false
			pc.mu.Unlock()
			return
		}
		if bgDone != nil {
			select {
			case <-bgDone:
				pc.running = false
				pc.mu.Unlock()
				return
			default:
			}
		}
		interval := s.getProgressInterval()
		if !pc.immediate && !pc.lastFlushReal.IsZero() {
			if wait := interval - time.Since(pc.lastFlushReal); wait > 0 {
				pc.mu.Unlock()
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
				case <-pc.wake:
				case <-bgDone:
					timer.Stop()
					pc.mu.Lock()
					pc.running = false
					pc.mu.Unlock()
					return
				}
				timer.Stop()
				continue
			}
		}
		pc.mu.Unlock()

		pc.writeMu.Lock()
		pc.mu.Lock()
		if pc.closed || !pc.hasPending {
			pc.mu.Unlock()
			pc.writeMu.Unlock()
			continue
		}
		upd, items := pc.pending.toUpdate()
		pc.pending = pendingProgress{}
		pc.hasPending = false
		pc.immediate = false
		pc.mu.Unlock()

		_, snap, _, err := s.updateProgressSync(context.Background(), id, upd, items, true)

		pc.mu.Lock()
		switch {
		case errors.Is(err, errJobInactive), errors.Is(err, ErrNotFound), errors.Is(err, sql.ErrConnDone):
			pc.closed = true
			pc.mu.Unlock()
			pc.writeMu.Unlock()
			s.progMu.Lock()
			if s.progress[id] == pc {
				delete(s.progress, id)
			}
			s.progMu.Unlock()
			continue
		case err == nil:
			pc.lastFlushed.mergeFrom(snap)
			pc.lastFlushReal = time.Now()
		default:
			if strings.Contains(err.Error(), "database is closed") {
				pc.closed = true
				pc.mu.Unlock()
				pc.writeMu.Unlock()
				s.progMu.Lock()
				if s.progress[id] == pc {
					delete(s.progress, id)
				}
				s.progMu.Unlock()
				continue
			}
			s.log.Warn("failed to persist coalesced job progress", "job_id", id, "error", err)
			pc.lastFlushReal = time.Now()
		}
		pc.mu.Unlock()
		pc.writeMu.Unlock()
	}
}

func (s *Service) stopProgressForFinish(id int64) []resolvedItem {
	s.progMu.Lock()
	pc := s.progress[id]
	delete(s.progress, id)
	s.progMu.Unlock()
	if pc == nil {
		return nil
	}
	pc.mu.Lock()
	pc.closed = true
	select {
	case pc.wake <- struct{}{}:
	default:
	}
	pc.mu.Unlock()
	pc.wg.Wait()
	return pc.pending.pendingResolvedItems()
}

func (s *Service) closeProgress(id int64) {
	_ = s.stopProgressForFinish(id)
}

func (s *Service) closeAllProgress() {
	s.progMu.Lock()
	all := make([]*progressCoalescer, 0, len(s.progress))
	for id, pc := range s.progress {
		all = append(all, pc)
		delete(s.progress, id)
	}
	s.progMu.Unlock()
	for _, pc := range all {
		pc.mu.Lock()
		pc.closed = true
		select {
		case pc.wake <- struct{}{}:
		default:
		}
		pc.mu.Unlock()
	}
	for _, pc := range all {
		pc.wg.Wait()
	}
}

func mergePendingWithDirect(p pendingProgress, direct ProgressUpdate, directItems []resolvedItem) (ProgressUpdate, []resolvedItem) {
	merged, mergedItems := p.toUpdate()
	if direct.Step != nil {
		merged.Step = direct.Step
	}
	if direct.Steps != nil {
		merged.Steps = direct.Steps
	}
	if direct.ClearProgress {
		merged.ClearProgress = true
		merged.Progress = nil
	} else if direct.Progress != nil {
		merged.ClearProgress = false
		merged.Progress = direct.Progress
	}
	if direct.Links != nil {
		if merged.Links == nil {
			cp := *direct.Links
			merged.Links = &cp
		} else {
			l := applyLinks(*merged.Links, *direct.Links)
			merged.Links = &l
		}
	}
	if direct.ProblemKey != nil {
		merged.ProblemKey = direct.ProblemKey
	}
	if direct.CancellableWhileRunning != nil {
		merged.CancellableWhileRunning = direct.CancellableWhileRunning
	}
	if len(directItems) > 0 {
		byKey := make(map[string]resolvedItem, len(mergedItems)+len(directItems))
		order := make([]string, 0, len(mergedItems)+len(directItems))
		add := func(ri resolvedItem) {
			k := strings.TrimSpace(ri.spec.Key)
			if _, ok := byKey[k]; !ok {
				order = append(order, k)
			}
			byKey[k] = ri
		}
		for _, ri := range mergedItems {
			add(ri)
		}
		for _, ri := range directItems {
			add(ri)
		}
		mergedItems = make([]resolvedItem, 0, len(order))
		for _, k := range order {
			mergedItems = append(mergedItems, byKey[k])
		}
	}
	return merged, mergedItems
}

func (s *Service) updateProgressSync(ctx context.Context, id int64, upd ProgressUpdate, items []resolvedItem, activeOnly bool) (Job, progressSnapshot, bool, error) {
	if items == nil && len(upd.Items) > 0 {
		items = resolveItemSpecs(upd.Items)
	}
	if !upd.ClearProgress && upd.Progress != nil {
		if err := validateJobProgress(upd.Progress); err != nil {
			return Job{}, progressSnapshot{}, false, err
		}
	}
	wantItems, err := validateAndPrepareItems(id, items)
	if err != nil {
		return Job{}, progressSnapshot{}, false, err
	}

	// Fast read-only check before opening a BEGIN IMMEDIATE write transaction.
	cur, err := s.st.Queries().GetJob(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, progressSnapshot{}, false, ErrNotFound
	}
	if err != nil {
		return Job{}, progressSnapshot{}, false, err
	}
	if activeOnly && !JobState(cur.State).IsActive() {
		return Job{}, progressSnapshot{}, false, errJobInactive
	}
	_, jobChanged, err := computeJobProgressDiff(cur, upd)
	if err != nil {
		return Job{}, progressSnapshot{}, false, err
	}
	var existingItems []store.JobItem
	var changedItems []store.UpsertJobItemParams
	if len(wantItems) > 0 {
		existingItems, err = s.st.Queries().ListJobItems(ctx, []int64{id})
		if err != nil {
			return Job{}, progressSnapshot{}, false, err
		}
		changedItems = filterChangedItems(existingItems, wantItems)
	}
	if !jobChanged && len(changedItems) == 0 {
		snap := snapshotFromStore(cur, existingItems)
		if activeOnly {
			return Job{}, snap, false, nil
		}
		job, herr := s.hydrateOne(ctx, cur)
		if herr != nil {
			return Job{}, progressSnapshot{}, false, herr
		}
		return job, snap, false, nil
	}

	var finalRow store.Job
	var finalItems map[string]store.UpsertJobItemParams
	err = s.st.Tx(ctx, func(q *store.Queries) error {
		cur, err := q.GetJob(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if activeOnly && !JobState(cur.State).IsActive() {
			return errJobInactive
		}
		params, jChanged, err := computeJobProgressDiff(cur, upd)
		if err != nil {
			return err
		}
		var txExisting []store.JobItem
		var txChanged []store.UpsertJobItemParams
		if len(wantItems) > 0 {
			txExisting, err = q.ListJobItems(ctx, []int64{id})
			if err != nil {
				return err
			}
			txChanged = filterChangedItems(txExisting, wantItems)
		}
		if !jChanged && len(txChanged) == 0 {
			finalRow = cur
			if len(wantItems) > 0 {
				finalItems = itemMapFromStore(txExisting)
			}
			return errNoChange
		}
		row := cur
		if jChanged {
			params.UpdatedAt = s.now().UnixMilli()
			updated, err := q.UpdateJobProgress(ctx, params)
			if err != nil {
				return err
			}
			row = updated
		}
		for _, ci := range txChanged {
			if err := q.UpsertJobItem(ctx, ci); err != nil {
				return err
			}
		}
		finalRow = row
		if len(wantItems) > 0 {
			finalItems = itemMapFromStore(txExisting)
			if finalItems == nil {
				finalItems = make(map[string]store.UpsertJobItemParams, len(txChanged))
			}
			for _, ci := range txChanged {
				finalItems[ci.ItemKey] = ci
			}
		}
		return nil
	})
	if errors.Is(err, errNoChange) {
		snap := snapshotFromStoreMap(finalRow, finalItems)
		if activeOnly {
			return Job{}, snap, false, nil
		}
		job, herr := s.hydrateOne(ctx, finalRow)
		if herr != nil {
			return Job{}, progressSnapshot{}, false, herr
		}
		return job, snap, false, nil
	}
	if err != nil {
		return Job{}, progressSnapshot{}, false, err
	}

	snap := snapshotFromStoreMap(finalRow, finalItems)
	job, err := s.hydrateOne(ctx, finalRow)
	if err != nil {
		return Job{}, snap, true, err
	}
	s.publish(job)
	return job, snap, true, nil
}

func validateJobProgress(p *JobProgress) error {
	if !p.Kind.Valid() {
		return fmt.Errorf("%w: invalid progress kind %q", ErrInvalid, p.Kind)
	}
	if p.Current < 0 {
		return fmt.Errorf("%w: progress current must be non-negative", ErrInvalid)
	}
	if p.Total != nil && *p.Total < 0 {
		return fmt.Errorf("%w: progress total must be non-negative", ErrInvalid)
	}
	return nil
}

func computeJobProgressDiff(cur store.Job, upd ProgressUpdate) (store.UpdateJobProgressParams, bool, error) {
	step := cur.Step
	if upd.Step != nil {
		step = strings.TrimSpace(*upd.Step)
	}
	stepsJSON := cur.StepsJson
	if upd.Steps != nil {
		encoded, err := encodeStrings(upd.Steps)
		if err != nil {
			return store.UpdateJobProgressParams{}, false, err
		}
		stepsJSON = encoded
	}
	progKind := cur.ProgressKind
	progCur := cur.ProgressCurrent
	progTotal := cur.ProgressTotal
	if upd.ClearProgress {
		progKind, progCur, progTotal = "", 0, nil
	} else if upd.Progress != nil {
		if err := validateJobProgress(upd.Progress); err != nil {
			return store.UpdateJobProgressParams{}, false, err
		}
		progKind = string(upd.Progress.Kind)
		progCur = upd.Progress.Current
		progTotal = cloneInt64Ptr(upd.Progress.Total)
	}
	links := JobLinks{
		FeatureRecordKind: cur.FeatureRecordKind,
		FeatureRecordID:   cur.FeatureRecordID,
		FeaturePath:       cur.FeaturePath,
		LogUnit:           cur.LogUnit,
		LogPath:           cur.LogPath,
	}
	if upd.Links != nil {
		links = applyLinks(links, *upd.Links)
	}
	problemKey := cur.ProblemKey
	if upd.ProblemKey != nil {
		problemKey = strings.TrimSpace(*upd.ProblemKey)
	}
	cancellable := cur.CancellableWhileRunning
	if upd.CancellableWhileRunning != nil {
		cancellable = *upd.CancellableWhileRunning
	}

	changed := step != cur.Step ||
		stepsJSON != cur.StepsJson ||
		progKind != cur.ProgressKind ||
		progCur != cur.ProgressCurrent ||
		!int64PtrEqual(progTotal, cur.ProgressTotal) ||
		links.FeatureRecordKind != cur.FeatureRecordKind ||
		links.FeatureRecordID != cur.FeatureRecordID ||
		links.FeaturePath != cur.FeaturePath ||
		links.LogUnit != cur.LogUnit ||
		links.LogPath != cur.LogPath ||
		problemKey != cur.ProblemKey ||
		cancellable != cur.CancellableWhileRunning

	return store.UpdateJobProgressParams{
		Step:                    step,
		StepsJson:               stepsJSON,
		ProgressKind:            progKind,
		ProgressCurrent:         progCur,
		ProgressTotal:           progTotal,
		FeatureRecordKind:       links.FeatureRecordKind,
		FeatureRecordID:         links.FeatureRecordID,
		FeaturePath:             links.FeaturePath,
		LogUnit:                 links.LogUnit,
		LogPath:                 links.LogPath,
		ProblemKey:              problemKey,
		CancellableWhileRunning: cancellable,
		ID:                      cur.ID,
	}, changed, nil
}

func resolveItemSpecs(items []ItemSpec) []resolvedItem {
	if len(items) == 0 {
		return nil
	}
	out := make([]resolvedItem, len(items))
	for i, it := range items {
		pos := it.Position
		if pos == 0 {
			pos = i
		}
		out[i] = resolvedItem{spec: it, pos: pos}
	}
	return out
}

func itemSpecToParams(jobID int64, pos int, item ItemSpec, secrets ...string) (store.UpsertJobItemParams, error) {
	if strings.TrimSpace(item.Key) == "" {
		return store.UpsertJobItemParams{}, fmt.Errorf("%w: item key is required", ErrInvalid)
	}
	state := item.State
	if state == "" {
		state = ItemQueued
	}
	if !state.Valid() {
		return store.UpsertJobItemParams{}, fmt.Errorf("%w: invalid item state %q", ErrInvalid, state)
	}
	var waitCode, waitDetail string
	if item.Wait != nil {
		waitCode = strings.TrimSpace(item.Wait.Code)
		waitDetail = truncate(RedactKnown(strings.TrimSpace(item.Wait.Detail), secrets...), maxDetailBytes)
	}
	var errCode, errMsg string
	if item.Error != nil {
		errCode = strings.TrimSpace(item.Error.Code)
		errMsg = truncate(RedactKnown(strings.TrimSpace(item.Error.Message), secrets...), maxErrorBytes)
	}
	itemSev := item.Severity
	if itemSev != "" && !itemSev.Valid() {
		return store.UpsertJobItemParams{}, fmt.Errorf("%w: invalid item severity %q", ErrInvalid, itemSev)
	}
	return store.UpsertJobItemParams{
		JobID:             jobID,
		ItemKey:           strings.TrimSpace(item.Key),
		ItemLabel:         truncate(RedactKnown(strings.TrimSpace(item.Label), secrets...), maxDetailBytes),
		Position:          int64(pos),
		State:             string(state),
		Severity:          string(itemSev),
		Step:              strings.TrimSpace(item.Step),
		WaitCode:          waitCode,
		WaitDetail:        waitDetail,
		ErrorCode:         errCode,
		ErrorMessage:      errMsg,
		FeatureRecordKind: strings.TrimSpace(item.FeatureRecordKind),
		FeatureRecordID:   strings.TrimSpace(item.FeatureRecordID),
		StartedAt:         timePtrMillis(item.StartedAt),
		FinishedAt:        timePtrMillis(item.FinishedAt),
	}, nil
}

func validateAndPrepareItems(jobID int64, items []resolvedItem, secrets ...string) ([]store.UpsertJobItemParams, error) {
	if len(items) == 0 {
		return nil, nil
	}
	byKey := make(map[string]store.UpsertJobItemParams, len(items))
	order := make([]string, 0, len(items))
	for _, ri := range items {
		p, err := itemSpecToParams(jobID, ri.pos, ri.spec, secrets...)
		if err != nil {
			return nil, err
		}
		if _, ok := byKey[p.ItemKey]; !ok {
			order = append(order, p.ItemKey)
		}
		byKey[p.ItemKey] = p
	}
	out := make([]store.UpsertJobItemParams, 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k])
	}
	return out, nil
}

func itemMapFromStore(rows []store.JobItem) map[string]store.UpsertJobItemParams {
	if len(rows) == 0 {
		return nil
	}
	m := make(map[string]store.UpsertJobItemParams, len(rows))
	for _, r := range rows {
		m[r.ItemKey] = store.UpsertJobItemParams{
			JobID:             r.JobID,
			ItemKey:           r.ItemKey,
			ItemLabel:         r.ItemLabel,
			Position:          r.Position,
			State:             r.State,
			Severity:          r.Severity,
			Step:              r.Step,
			WaitCode:          r.WaitCode,
			WaitDetail:        r.WaitDetail,
			ErrorCode:         r.ErrorCode,
			ErrorMessage:      r.ErrorMessage,
			FeatureRecordKind: r.FeatureRecordKind,
			FeatureRecordID:   r.FeatureRecordID,
			StartedAt:         cloneInt64Ptr(r.StartedAt),
			FinishedAt:        cloneInt64Ptr(r.FinishedAt),
		}
	}
	return m
}

func filterChangedItems(existing []store.JobItem, want []store.UpsertJobItemParams) []store.UpsertJobItemParams {
	byKey := make(map[string]store.JobItem, len(existing))
	for _, r := range existing {
		byKey[r.ItemKey] = r
	}
	var changed []store.UpsertJobItemParams
	for _, w := range want {
		cur, ok := byKey[w.ItemKey]
		if !ok || itemRowChanged(cur, w) {
			changed = append(changed, w)
		}
	}
	return changed
}

func itemRowChanged(cur store.JobItem, w store.UpsertJobItemParams) bool {
	return cur.ItemLabel != w.ItemLabel ||
		cur.Position != w.Position ||
		cur.State != w.State ||
		cur.Severity != w.Severity ||
		cur.Step != w.Step ||
		cur.WaitCode != w.WaitCode ||
		cur.WaitDetail != w.WaitDetail ||
		cur.ErrorCode != w.ErrorCode ||
		cur.ErrorMessage != w.ErrorMessage ||
		cur.FeatureRecordKind != w.FeatureRecordKind ||
		cur.FeatureRecordID != w.FeatureRecordID ||
		!int64PtrEqual(cur.StartedAt, w.StartedAt) ||
		!int64PtrEqual(cur.FinishedAt, w.FinishedAt)
}

func itemParamsEqual(a, b store.UpsertJobItemParams) bool {
	return a.ItemKey == b.ItemKey &&
		a.ItemLabel == b.ItemLabel &&
		a.Position == b.Position &&
		a.State == b.State &&
		a.Severity == b.Severity &&
		a.Step == b.Step &&
		a.WaitCode == b.WaitCode &&
		a.WaitDetail == b.WaitDetail &&
		a.ErrorCode == b.ErrorCode &&
		a.ErrorMessage == b.ErrorMessage &&
		a.FeatureRecordKind == b.FeatureRecordKind &&
		a.FeatureRecordID == b.FeatureRecordID &&
		int64PtrEqual(a.StartedAt, b.StartedAt) &&
		int64PtrEqual(a.FinishedAt, b.FinishedAt)
}

func snapshotFromStore(row store.Job, itemRows []store.JobItem) progressSnapshot {
	return snapshotFromStoreMap(row, itemMapFromStore(itemRows))
}

func snapshotFromStoreMap(row store.Job, items map[string]store.UpsertJobItemParams) progressSnapshot {
	return progressSnapshot{
		initialized: true,
		step:        row.Step,
		stepsJSON:   row.StepsJson,
		progKind:    row.ProgressKind,
		progCur:     row.ProgressCurrent,
		progTotal:   cloneInt64Ptr(row.ProgressTotal),
		links: JobLinks{
			FeatureRecordKind: row.FeatureRecordKind,
			FeatureRecordID:   row.FeatureRecordID,
			FeaturePath:       row.FeaturePath,
			LogUnit:           row.LogUnit,
			LogPath:           row.LogPath,
		},
		problemKey:  row.ProblemKey,
		cancellable: row.CancellableWhileRunning,
		items:       items,
	}
}

func applyLinks(base, patch JobLinks) JobLinks {
	if patch.FeatureRecordKind != "" {
		base.FeatureRecordKind = strings.TrimSpace(patch.FeatureRecordKind)
	}
	if patch.FeatureRecordID != "" {
		base.FeatureRecordID = strings.TrimSpace(patch.FeatureRecordID)
	}
	if patch.FeaturePath != "" {
		base.FeaturePath = SanitizePath(patch.FeaturePath)
	}
	if patch.LogUnit != "" {
		base.LogUnit = strings.TrimSpace(patch.LogUnit)
	}
	if patch.LogPath != "" {
		base.LogPath = SanitizePath(patch.LogPath)
	}
	return base
}

func progressEqual(a, b *JobProgress) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Kind == b.Kind && a.Current == b.Current && int64PtrEqual(a.Total, b.Total)
}

func int64PtrEqual(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneStrPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneProgress(p *JobProgress) *JobProgress {
	if p == nil {
		return nil
	}
	return &JobProgress{
		Kind:    p.Kind,
		Current: p.Current,
		Total:   cloneInt64Ptr(p.Total),
	}
}

func cloneLinks(l *JobLinks) *JobLinks {
	if l == nil {
		return nil
	}
	cp := *l
	return &cp
}

func cloneItemSpec(it ItemSpec) ItemSpec {
	if it.Wait != nil {
		w := *it.Wait
		w.BlockingJobID = cloneInt64Ptr(w.BlockingJobID)
		it.Wait = &w
	}
	if it.Error != nil {
		e := *it.Error
		it.Error = &e
	}
	if it.StartedAt != nil {
		t := *it.StartedAt
		it.StartedAt = &t
	}
	if it.FinishedAt != nil {
		t := *it.FinishedAt
		it.FinishedAt = &t
	}
	return it
}
