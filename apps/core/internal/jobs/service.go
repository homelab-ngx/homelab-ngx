package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/logging"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
)

const (
	defaultListLimit = 50
	maxListLimit     = 200
	subBufferSize    = 64
)

// Event is pushed to live stream subscribers whenever a job changes.
// When Resync is true, earlier buffered events were dropped for a slow
// subscriber and the consumer should reload authoritative state.
type Event struct {
	Job    Job
	Resync bool
}

type subscriber struct {
	ch    chan Event
	jobID int64 // 0 for all jobs; >0 for one job
}

// Service owns durable job records, grouped items, retention pruning, live
// change subscriptions, and the persistent queue/reconciliation runtime.
type Service struct {
	st     *store.Store
	log    *slog.Logger
	now    func() time.Time
	bootID string

	notifyMu sync.RWMutex
	notify   *notifications.Notifier

	subMu sync.Mutex
	subs  map[*subscriber]struct{}

	progMu           sync.Mutex
	progress         map[int64]*progressCoalescer
	progressInterval time.Duration

	qMu               sync.Mutex
	handlers          map[string]ActionHandler
	activeRuns        map[int64]*activeRun
	pendingFinishes   map[int64]FinishRequest
	pendingReconcile  map[int64]bool
	featureGates      map[string]bool // feature -> ready; absent means no gate
	startupReconcile  bool
	dispatchCh        chan struct{}
	retryCh           chan struct{}
	retryBase         time.Duration
	retryMax          time.Duration
	retryFailures     int
	onPersistFailure  func(op string, jobID int64, err error)
	stackScopeCheck   func(ctx context.Context, stack string, scope httpx.Scope) (bool, error)
	testFault         func(op string) error
	afterCreateCommit func(jobID int64)
	bgCtx             context.Context
	started           bool
	holdSched         *JobWait
	autoHolds         []scheduledHold
	runWG             sync.WaitGroup
}

// New constructs a Jobs service backed by st.
func New(st *store.Store, log *slog.Logger) *Service {
	if log == nil {
		log = logging.Logger("jobs")
	}
	return &Service{
		st:               st,
		log:              log,
		now:              time.Now,
		bootID:           readBootID(),
		subs:             make(map[*subscriber]struct{}),
		progress:         make(map[int64]*progressCoalescer),
		progressInterval: defaultProgressInterval,
		handlers:         make(map[string]ActionHandler),
		activeRuns:       make(map[int64]*activeRun),
		pendingFinishes:  make(map[int64]FinishRequest),
		pendingReconcile: make(map[int64]bool),
		featureGates:     make(map[string]bool),
		dispatchCh:       make(chan struct{}, 1),
		retryCh:          make(chan struct{}, 1),
		retryBase:        250 * time.Millisecond,
		retryMax:         5 * time.Second,
	}
}

// SetPersistFailureHandler registers an optional callback invoked when queue
// database operations fail repeatedly and need operator attention.
func (s *Service) SetPersistFailureHandler(fn func(op string, jobID int64, err error)) {
	s.qMu.Lock()
	s.onPersistFailure = fn
	s.qMu.Unlock()
}

// SetStackScopeChecker registers the live grant checker used to verify that a
// stack caller still holds an approved API scope at enqueue, dispatch, cancel,
// and retry.
func (s *Service) SetStackScopeChecker(fn func(ctx context.Context, stack string, scope httpx.Scope) (bool, error)) {
	s.qMu.Lock()
	s.stackScopeCheck = fn
	s.qMu.Unlock()
}

// SetClock overrides the clock used for timestamps and retention pruning (for tests).
func (s *Service) SetClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// SetBootID overrides the detected host boot ID (for tests).
func (s *Service) SetBootID(id string) {
	s.bootID = strings.TrimSpace(id)
}

// BootID returns the current host boot ID known to this service.
func (s *Service) BootID() string { return s.bootID }

func readBootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Create validates, sanitizes, and persists a new job attempt (and optional
// grouped items) in one transaction.
func (s *Service) Create(ctx context.Context, req CreateRequest) (Job, error) {
	if strings.TrimSpace(req.Feature) == "" {
		return Job{}, fmt.Errorf("%w: feature is required", ErrInvalid)
	}
	if strings.TrimSpace(req.Action) == "" {
		return Job{}, fmt.Errorf("%w: action is required", ErrInvalid)
	}
	if !req.Initiator.Kind.Valid() {
		return Job{}, fmt.Errorf("%w: invalid initiator kind %q", ErrInvalid, req.Initiator.Kind)
	}
	initName := strings.TrimSpace(req.Initiator.Name)
	switch req.Initiator.Kind {
	case InitiatorOperator:
		// The host has one operator identity, no usernames.
		initName = ""
	case InitiatorStack:
		if initName == "" {
			return Job{}, fmt.Errorf("%w: stack initiator requires the stack name", ErrInvalid)
		}
	}

	state := req.State
	if state == "" {
		state = StateQueued
	}
	if !state.Valid() {
		return Job{}, fmt.Errorf("%w: invalid state %q", ErrInvalid, state)
	}
	severity := req.Severity
	if severity != "" && !severity.Valid() {
		return Job{}, fmt.Errorf("%w: invalid severity %q", ErrInvalid, severity)
	}
	scope := req.RequiredScope
	if scope == "" {
		scope = httpx.ScopeOperator
	}
	if scope != httpx.ScopeOperator && scope != httpx.ScopeRead && scope != httpx.ScopeControl {
		return Job{}, fmt.Errorf("%w: invalid required scope %q", ErrInvalid, scope)
	}
	policy := req.ReconcilePolicy
	if policy == "" {
		policy = ReconcileInterrupt
	}
	if !policy.Valid() {
		return Job{}, fmt.Errorf("%w: invalid reconcile policy %q", ErrInvalid, policy)
	}

	var progKind string
	var progCur int64
	var progTotal *int64
	if req.Progress != nil {
		if !req.Progress.Kind.Valid() {
			return Job{}, fmt.Errorf("%w: invalid progress kind %q", ErrInvalid, req.Progress.Kind)
		}
		if req.Progress.Current < 0 {
			return Job{}, fmt.Errorf("%w: progress current must be non-negative", ErrInvalid)
		}
		if req.Progress.Total != nil && *req.Progress.Total < 0 {
			return Job{}, fmt.Errorf("%w: progress total must be non-negative", ErrInvalid)
		}
		progKind = string(req.Progress.Kind)
		progCur = req.Progress.Current
		if req.Progress.Total != nil {
			t := *req.Progress.Total
			progTotal = &t
		}
	}

	payloadJSON, err := SanitizePayloadAllowed(req.Payload, req.AllowedPayloadKeys, req.Secrets...)
	if err != nil {
		return Job{}, err
	}
	stepsJSON, err := encodeStrings(req.Steps)
	if err != nil {
		return Job{}, err
	}
	locksJSON, err := encodeLocks(req.Locks)
	if err != nil {
		return Job{}, err
	}

	var waitCode, waitDetail string
	var waitJobID *int64
	if req.Wait != nil {
		waitCode = strings.TrimSpace(req.Wait.Code)
		waitDetail = truncate(RedactKnown(strings.TrimSpace(req.Wait.Detail), req.Secrets...), maxDetailBytes)
		waitJobID = req.Wait.BlockingJobID
	}
	var errCode, errMsg string
	if req.Error != nil {
		errCode = strings.TrimSpace(req.Error.Code)
		errMsg = truncate(RedactKnown(strings.TrimSpace(req.Error.Message), req.Secrets...), maxErrorBytes)
	}

	nowMS := s.now().UnixMilli()
	var startedAt, finishedAt *int64
	if state == StateRunning {
		t := nowMS
		startedAt = &t
	} else if state.IsTerminal() {
		t := nowMS
		startedAt = &t
		finishedAt = &t
	}

	var row store.Job
	err = s.st.Tx(ctx, func(q *store.Queries) error {
		attempt := req.Attempt
		if req.RetryOf != nil {
			prev, err := q.GetJob(ctx, *req.RetryOf)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: retry_of job %d does not exist", ErrNotFound, *req.RetryOf)
			}
			if err != nil {
				return err
			}
			if attempt <= int(prev.Attempt) {
				attempt = int(prev.Attempt) + 1
			}
		}
		if attempt < 1 {
			attempt = 1
		}

		if req.RetryOf != nil && state.IsActive() {
			if _, err := q.GetActiveRetryOf(ctx, req.RetryOf); err == nil {
				return ErrDuplicateActive
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}

		if req.DedupeKey != "" && state.IsActive() {
			if _, err := q.GetActiveJobByDedupeKey(ctx, req.DedupeKey); err == nil {
				return ErrDuplicateActive
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}

		inserted, err := q.InsertJob(ctx, store.InsertJobParams{
			RetryOf:                 req.RetryOf,
			Attempt:                 int64(attempt),
			DedupeKey:               strings.TrimSpace(req.DedupeKey),
			Feature:                 strings.TrimSpace(req.Feature),
			Action:                  strings.TrimSpace(req.Action),
			TargetKind:              strings.TrimSpace(req.Target.Kind),
			TargetID:                strings.TrimSpace(req.Target.ID),
			TargetLabel:             truncate(RedactKnown(strings.TrimSpace(req.Target.Label), req.Secrets...), maxDetailBytes),
			InitiatorKind:           string(req.Initiator.Kind),
			InitiatorName:           initName,
			RequiredScope:           string(scope),
			State:                   string(state),
			Severity:                string(severity),
			OutcomeCode:             strings.TrimSpace(req.OutcomeCode),
			WaitCode:                waitCode,
			WaitDetail:              waitDetail,
			WaitJobID:               waitJobID,
			StepsJson:               stepsJSON,
			Step:                    strings.TrimSpace(req.Step),
			ProgressKind:            progKind,
			ProgressCurrent:         progCur,
			ProgressTotal:           progTotal,
			ErrorCode:               errCode,
			ErrorMessage:            errMsg,
			FeatureRecordKind:       strings.TrimSpace(req.Links.FeatureRecordKind),
			FeatureRecordID:         strings.TrimSpace(req.Links.FeatureRecordID),
			FeaturePath:             SanitizePath(req.Links.FeaturePath),
			LogUnit:                 strings.TrimSpace(req.Links.LogUnit),
			LogPath:                 SanitizePath(req.Links.LogPath),
			ProblemKey:              strings.TrimSpace(req.ProblemKey),
			ReadAt:                  nil,
			CancellableWhileRunning: req.CancellableWhileRunning,
			Retryable:               req.Retryable,
			ReconcilePolicy:         string(policy),
			LocksJson:               locksJSON,
			PayloadJson:             payloadJSON,
			BootID:                  s.bootID,
			CreatedAt:               nowMS,
			StartedAt:               startedAt,
			UpdatedAt:               nowMS,
			FinishedAt:              finishedAt,
		})
		if err != nil {
			if isUniqueConstraint(err) && (req.DedupeKey != "" || req.RetryOf != nil) {
				return ErrDuplicateActive
			}
			return err
		}
		for i, item := range req.Items {
			if err := upsertItemTx(ctx, q, inserted.ID, i, item, req.Secrets...); err != nil {
				return err
			}
		}
		row = inserted
		return nil
	})
	if err != nil {
		return Job{}, err
	}

	// Acceptance is durably committed. Wake the queue immediately so a client
	// disconnect during response assembly can never strand queued work.
	if state == StateQueued {
		s.notifyDispatch()
	}
	s.qMu.Lock()
	afterCommit := s.afterCreateCommit
	s.qMu.Unlock()
	if afterCommit != nil {
		afterCommit(row.ID)
	}

	// Publish the accepted job independently of the caller's request context.
	var accepted Job
	if len(req.Items) == 0 {
		accepted = jobFromStore(row, nil, nil)
	} else if hydrated, herr := s.hydrateOne(context.WithoutCancel(ctx), row); herr == nil {
		accepted = hydrated
	} else {
		accepted = jobFromStore(row, nil, nil)
	}
	s.publish(accepted)

	// Response assembly honors caller cancellation separately from acceptance.
	if err := ctx.Err(); err != nil {
		return Job{}, err
	}
	if len(req.Items) > 0 {
		return s.hydrateOne(ctx, row)
	}
	return accepted, nil
}

// CreateRetry records a new attempt linked to prevID, copying the previous
// attempt's feature, action, target, dedupe key, grouped items, links defaults,
// capabilities, locks, and sanitized payload.
func (s *Service) CreateRetry(ctx context.Context, prevID int64, initiator JobInitiator) (Job, error) {
	prev, err := s.st.Queries().GetJob(ctx, prevID)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	orig, err := s.hydrateOne(ctx, prev)
	if err != nil {
		return Job{}, err
	}
	payload, err := decodePayload(prev.PayloadJson)
	if err != nil {
		return Job{}, err
	}
	locks, err := decodeLocks(prev.LocksJson)
	if err != nil {
		return Job{}, err
	}
	steps := decodeStrings(prev.StepsJson)
	id := prev.ID
	return s.Create(ctx, CreateRequest{
		Feature: prev.Feature,
		Action:  prev.Action,
		Target: JobTarget{
			Kind:  prev.TargetKind,
			ID:    prev.TargetID,
			Label: prev.TargetLabel,
		},
		Initiator:               initiator,
		RequiredScope:           httpx.Scope(prev.RequiredScope),
		State:                   StateQueued,
		Steps:                   steps,
		Links:                   JobLinks{FeaturePath: prev.FeaturePath, LogUnit: prev.LogUnit},
		RetryOf:                 &id,
		Attempt:                 int(prev.Attempt) + 1,
		DedupeKey:               prev.DedupeKey,
		ProblemKey:              prev.ProblemKey,
		CancellableWhileRunning: prev.CancellableWhileRunning,
		Retryable:               prev.Retryable,
		ReconcilePolicy:         ReconcilePolicy(prev.ReconcilePolicy),
		Locks:                   locks,
		Payload:                 payload,
		Items:                   itemSpecsForRetry(orig.Items),
	})
}

// Get returns one job with its items and retry links.
func (s *Service) Get(ctx context.Context, id int64) (Job, error) {
	row, err := s.st.Queries().GetJob(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	return s.hydrateOne(ctx, row)
}

// ByFeatureRecord finds the newest job linked to a feature record.
func (s *Service) ByFeatureRecord(ctx context.Context, kind, id string) (Job, error) {
	row, err := s.st.Queries().GetJobByFeatureRecord(ctx, store.GetJobByFeatureRecordParams{
		FeatureRecordKind: strings.TrimSpace(kind),
		FeatureRecordID:   strings.TrimSpace(id),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	return s.hydrateOne(ctx, row)
}

// ByDedupeKey finds the newest job stored under dedupeKey.
func (s *Service) ByDedupeKey(ctx context.Context, dedupeKey string) (Job, error) {
	row, err := s.st.Queries().GetJobByDedupeKey(ctx, strings.TrimSpace(dedupeKey))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	return s.hydrateOne(ctx, row)
}

// List returns jobs newest-first matching opts, along with active/unread counts.
func (s *Service) List(ctx context.Context, opts ListOptions) (JobListResponse, error) {
	if !opts.Filter.Valid() {
		return JobListResponse{}, fmt.Errorf("%w: unknown filter %q", ErrInvalid, opts.Filter)
	}
	if opts.State != "" && !opts.State.Valid() {
		return JobListResponse{}, fmt.Errorf("%w: unknown state %q", ErrInvalid, opts.State)
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	filter := opts.Filter
	if filter == "" {
		filter = FilterAll
	}
	rows, err := s.st.Queries().ListJobs(ctx, store.ListJobsParams{
		BeforeID:      opts.Before,
		FeatureFilter: strings.TrimSpace(opts.Feature),
		StateFilter:   string(opts.State),
		ViewFilter:    string(filter),
		Lim:           int64(limit + 1),
	})
	if err != nil {
		return JobListResponse{}, err
	}
	hasMore := false
	if len(rows) > limit {
		hasMore = true
		rows = rows[:limit]
	}
	list, err := s.hydrateMany(ctx, rows)
	if err != nil {
		return JobListResponse{}, err
	}
	counts, err := s.Counts(ctx)
	if err != nil {
		return JobListResponse{}, err
	}
	return JobListResponse{
		Jobs:    list,
		Counts:  counts,
		HasMore: hasMore,
	}, nil
}

// Counts returns running, queued, and unread failure counts.
func (s *Service) Counts(ctx context.Context) (JobCounts, error) {
	c, err := s.st.Queries().CountJobsSummary(ctx)
	if err != nil {
		return JobCounts{}, err
	}
	return JobCounts{
		Running:      int(c.RunningCount),
		Queued:       int(c.QueuedCount),
		UnreadFailed: int(c.UnreadFailedCount),
	}, nil
}

// UpdateProgress durably updates step, progress, links, cancellability, and/or
// grouped items on a job in one transaction. When no persisted field changed,
// it skips the write transaction and returns the current job.
func (s *Service) UpdateProgress(ctx context.Context, id int64, upd ProgressUpdate) (Job, error) {
	directItems := resolveItemSpecs(upd.Items)

	s.progMu.Lock()
	pc := s.progress[id]
	s.progMu.Unlock()

	if pc == nil {
		job, _, _, err := s.updateProgressSync(ctx, id, upd, directItems, false)
		return job, err
	}

	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()

	merged := upd
	mergedItems := directItems
	pc.mu.Lock()
	if !pc.closed && pc.hasPending {
		merged, mergedItems = mergePendingWithDirect(pc.pending, upd, directItems)
		pc.pending = pendingProgress{}
		pc.hasPending = false
		pc.immediate = false
	}
	pc.mu.Unlock()

	job, snap, _, err := s.updateProgressSync(ctx, id, merged, mergedItems, false)
	if err == nil {
		pc.mu.Lock()
		pc.lastFlushed.mergeFrom(snap)
		pc.lastFlushReal = time.Now()
		pc.mu.Unlock()
	}
	return job, err
}

// UpdateWait sets or clears the wait reason of a queued job.
func (s *Service) UpdateWait(ctx context.Context, id int64, wait *JobWait) (Job, error) {
	var code, detail string
	var blocking *int64
	if wait != nil {
		code = strings.TrimSpace(wait.Code)
		detail = truncate(RedactText(strings.TrimSpace(wait.Detail)), maxDetailBytes)
		blocking = wait.BlockingJobID
	}
	row, err := s.st.Queries().UpdateJobWait(ctx, store.UpdateJobWaitParams{
		WaitCode:   code,
		WaitDetail: detail,
		WaitJobID:  blocking,
		UpdatedAt:  s.now().UnixMilli(),
		ID:         id,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	job, err := s.hydrateOne(ctx, row)
	if err != nil {
		return Job{}, err
	}
	s.publish(job)
	return job, nil
}

type waitUpdate struct {
	id   int64
	wait *JobWait
}

// updateWaitsBatch persists multiple queued wait-reason updates in a single
// transaction and publishes each updated job after commit.
func (s *Service) updateWaitsBatch(ctx context.Context, updates []waitUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	nowMS := s.now().UnixMilli()
	updatedRows := make([]store.Job, 0, len(updates))
	err := s.st.Tx(ctx, func(q *store.Queries) error {
		for _, u := range updates {
			var code, detail string
			var blocking *int64
			if u.wait != nil {
				code = strings.TrimSpace(u.wait.Code)
				detail = truncate(RedactText(strings.TrimSpace(u.wait.Detail)), maxDetailBytes)
				blocking = u.wait.BlockingJobID
			}
			row, err := q.UpdateJobWait(ctx, store.UpdateJobWaitParams{
				WaitCode:   code,
				WaitDetail: detail,
				WaitJobID:  blocking,
				UpdatedAt:  nowMS,
				ID:         u.id,
			})
			if errors.Is(err, sql.ErrNoRows) {
				// Job was deleted or already transitioned out of queued; skip it.
				continue
			}
			if err != nil {
				return err
			}
			updatedRows = append(updatedRows, row)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, row := range updatedRows {
		job, err := s.hydrateOne(ctx, row)
		if err != nil {
			s.log.Warn("failed to hydrate job after wait update", "job_id", row.ID, "error", err)
			continue
		}
		s.publish(job)
	}
	return nil
}

// UpsertItems inserts or updates per-item states for a grouped job.
func (s *Service) UpsertItems(ctx context.Context, id int64, items []ItemSpec) (Job, error) {
	return s.UpdateProgress(ctx, id, ProgressUpdate{Items: items})
}

// Finish transitions an active job into a terminal state.
func (s *Service) Finish(ctx context.Context, id int64, req FinishRequest) (Job, error) {
	if !req.State.IsTerminal() {
		return Job{}, fmt.Errorf("%w: finish requires a terminal state, got %q", ErrInvalid, req.State)
	}
	if req.Severity != "" && !req.Severity.Valid() {
		return Job{}, fmt.Errorf("%w: invalid severity %q", ErrInvalid, req.Severity)
	}
	pendingItems := s.stopProgressForFinish(id)
	wantPendingItems, _ := validateAndPrepareItems(id, pendingItems)
	var row store.Job
	err := s.st.Tx(ctx, func(q *store.Queries) error {
		cur, err := q.GetJob(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !JobState(cur.State).IsActive() {
			return ErrAlreadyFinished
		}
		step := cur.Step
		if req.Step != nil {
			step = strings.TrimSpace(*req.Step)
		}
		progKind, progCur, progTotal := cur.ProgressKind, cur.ProgressCurrent, cur.ProgressTotal
		if req.Progress != nil {
			if !req.Progress.Kind.Valid() {
				return fmt.Errorf("%w: invalid progress kind %q", ErrInvalid, req.Progress.Kind)
			}
			if req.Progress.Current < 0 {
				return fmt.Errorf("%w: progress current must be non-negative", ErrInvalid)
			}
			if req.Progress.Total != nil && *req.Progress.Total < 0 {
				return fmt.Errorf("%w: progress total must be non-negative", ErrInvalid)
			}
			progKind = string(req.Progress.Kind)
			progCur = req.Progress.Current
			if req.Progress.Total != nil {
				t := *req.Progress.Total
				progTotal = &t
			} else {
				progTotal = nil
			}
		}
		var errCode, errMsg string
		if req.Error != nil {
			errCode = strings.TrimSpace(req.Error.Code)
			errMsg = truncate(RedactText(strings.TrimSpace(req.Error.Message)), maxErrorBytes)
		}
		recKind, recID, featPath, logUnit, logPath := cur.FeatureRecordKind, cur.FeatureRecordID, cur.FeaturePath, cur.LogUnit, cur.LogPath
		if req.Links != nil {
			if req.Links.FeatureRecordKind != "" {
				recKind = strings.TrimSpace(req.Links.FeatureRecordKind)
			}
			if req.Links.FeatureRecordID != "" {
				recID = strings.TrimSpace(req.Links.FeatureRecordID)
			}
			if req.Links.FeaturePath != "" {
				featPath = SanitizePath(req.Links.FeaturePath)
			}
			if req.Links.LogUnit != "" {
				logUnit = strings.TrimSpace(req.Links.LogUnit)
			}
			if req.Links.LogPath != "" {
				logPath = SanitizePath(req.Links.LogPath)
			}
		}
		state := req.State
		outcomeCode := strings.TrimSpace(req.OutcomeCode)
		nowMS := s.now().UnixMilli()
		fin := nowMS

		if len(wantPendingItems) > 0 {
			existingItems, err := q.ListJobItems(ctx, []int64{id})
			if err != nil {
				return err
			}
			for _, ci := range filterChangedItems(existingItems, wantPendingItems) {
				if err := q.UpsertJobItem(ctx, ci); err != nil {
					return err
				}
			}
		}

		// A grouped job with unfinished items cannot end as Completed.
		if state == StateCompleted {
			items, err := q.ListJobItems(ctx, []int64{id})
			if err != nil {
				return err
			}
			var unfinished []store.JobItem
			var completedCount int64
			remainingCount := 0
			for _, it := range items {
				switch JobItemState(it.State) {
				case ItemCompleted, ItemSkipped:
					completedCount++
				case ItemQueued, ItemRunning:
					unfinished = append(unfinished, it)
					remainingCount++
				case ItemInterrupted:
					remainingCount++
				}
			}
			if remainingCount > 0 {
				const itemMsg = "Interrupted before completion."
				for _, it := range unfinished {
					if err := q.UpsertJobItem(ctx, store.UpsertJobItemParams{
						JobID:             id,
						ItemKey:           it.ItemKey,
						ItemLabel:         it.ItemLabel,
						Position:          it.Position,
						State:             string(ItemInterrupted),
						Severity:          string(DefaultSeverityForItemState(ItemInterrupted)),
						Step:              it.Step,
						WaitCode:          "",
						WaitDetail:        "",
						ErrorCode:         "interrupted",
						ErrorMessage:      itemMsg,
						FeatureRecordKind: it.FeatureRecordKind,
						FeatureRecordID:   it.FeatureRecordID,
						StartedAt:         it.StartedAt,
						FinishedAt:        &fin,
					}); err != nil {
						return err
					}
				}
				state = StateInterrupted
				outcomeCode = "interrupted"
				errCode = "interrupted"
				if remainingCount == 1 {
					errMsg = itemMsg + " 1 item remaining."
				} else {
					errMsg = fmt.Sprintf("%s %d items remaining.", itemMsg, remainingCount)
				}
				if progKind == string(ProgressItems) {
					progCur = completedCount
					t := int64(len(items))
					progTotal = &t
				}
			}
		}

		problemKey := cur.ProblemKey
		if req.ProblemKey != nil {
			problemKey = strings.TrimSpace(*req.ProblemKey)
		}
		if problemKey == "" && state.IsFailure() {
			problemKey = defaultProblemKey(cur)
		}
		severity := cur.Severity
		if req.Severity != "" {
			severity = string(req.Severity)
		}
		finished, err := q.FinishJob(ctx, store.FinishJobParams{
			State:             string(state),
			Severity:          severity,
			OutcomeCode:       outcomeCode,
			Step:              step,
			ProgressKind:      progKind,
			ProgressCurrent:   progCur,
			ProgressTotal:     progTotal,
			ErrorCode:         errCode,
			ErrorMessage:      errMsg,
			FeatureRecordKind: recKind,
			FeatureRecordID:   recID,
			FeaturePath:       featPath,
			LogUnit:           logUnit,
			LogPath:           logPath,
			ProblemKey:        problemKey,
			UpdatedAt:         nowMS,
			FinishedAt:        &fin,
			ID:                id,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAlreadyFinished
		}
		if err != nil {
			return err
		}
		row = finished
		if req.Record != nil {
			return req.Record(ctx, q, finished)
		}
		return nil
	})
	if err != nil {
		return Job{}, err
	}
	job, err := s.hydrateOne(ctx, row)
	if err != nil {
		return Job{}, err
	}
	s.notifyFinished(ctx, job)
	// Re-hydrate after notification so NotificationID and ProblemOpen are up to date.
	if refreshed, herr := s.hydrateOne(ctx, row); herr == nil {
		job = refreshed
	}
	s.publish(job)
	return job, nil
}

// MarkRead marks a job's failure as read at the current time and syncs the
// read marker to any linked notification without resolving open problems.
func (s *Service) MarkRead(ctx context.Context, id int64) error {
	_, err := s.MarkReadJob(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// MarkReadJob marks job id read, syncs read status to linked notifications
// while keeping open problems unresolved, and returns the updated Job.
func (s *Service) MarkReadJob(ctx context.Context, id int64) (Job, error) {
	cur, err := s.st.Queries().GetJob(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	nowMS := s.now().UnixMilli()
	n, err := s.st.Queries().MarkJobRead(ctx, store.MarkJobReadParams{
		ReadAt:    &nowMS,
		UpdatedAt: nowMS,
		ID:        id,
	})
	if err != nil {
		return Job{}, err
	}
	if notifier := s.notifier(); notifier != nil {
		if nerr := notifier.MarkJobRead(ctx, id, cur.ProblemKey); nerr != nil {
			s.log.Warn("failed to sync job read state to notifications", "job", id, "error", nerr)
		}
	}
	job, err := s.Get(ctx, id)
	if err != nil {
		return Job{}, err
	}
	if n > 0 {
		s.publish(job)
	}
	return job, nil
}

// CloseProblem closes the open problem a failed job is part of, on the user's
// word: the problem stops counting everywhere and its failed attempts are kept,
// read and marked closed. Nothing is retried or sent, and a later failure opens
// a new problem. Closing an already closed attempt changes nothing.
func (s *Service) CloseProblem(ctx context.Context, id int64) (Job, error) {
	cur, err := s.st.Queries().GetJob(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	if cur.ProblemClosedAt != nil {
		return s.Get(ctx, id)
	}
	if !JobState(cur.State).IsFailure() || cur.ProblemKey == "" {
		return Job{}, ErrProblemNotOpen
	}

	var closed []int64
	record := func() error {
		nowMS := s.now().UnixMilli()
		return s.st.Tx(ctx, func(q *store.Queries) error {
			p, err := q.GetNotificationProblem(ctx, cur.ProblemKey)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrProblemNotOpen
			}
			if err != nil {
				return err
			}
			if !partOfProblem(cur.ID, p.FirstJobID, p.JobID) {
				return ErrProblemNotOpen
			}
			if closed, err = q.CloseJobProblem(ctx, store.CloseJobProblemParams{
				ClosedAt: &nowMS, UpdatedAt: nowMS, ProblemKey: cur.ProblemKey, FirstID: *p.FirstJobID, LastID: *p.JobID,
			}); err != nil {
				return err
			}
			key := cur.ProblemKey
			if _, err := q.MarkNotificationsReadByKey(ctx, store.MarkNotificationsReadByKeyParams{ReadAt: &nowMS, Key: &key}); err != nil {
				return err
			}
			return q.DeleteNotificationProblem(ctx, key)
		})
	}
	if notifier := s.notifier(); notifier != nil {
		err = notifier.CloseProblem(ctx, cur.ProblemKey, record)
	} else {
		err = record()
	}
	if err != nil {
		return Job{}, err
	}
	for _, cid := range closed {
		if job, err := s.Get(ctx, cid); err == nil {
			s.publish(job)
		}
	}
	return s.Get(ctx, id)
}

func partOfProblem(id int64, first, last *int64) bool {
	return first != nil && last != nil && id >= *first && id <= *last
}

// MarkProblemRead marks all unread jobs linked to problemKey as read.
func (s *Service) MarkProblemRead(ctx context.Context, problemKey string) error {
	if strings.TrimSpace(problemKey) == "" {
		return nil
	}
	nowMS := s.now().UnixMilli()
	_, err := s.st.Queries().MarkJobsReadByProblemKey(ctx, store.MarkJobsReadByProblemKeyParams{
		ReadAt:     &nowMS,
		UpdatedAt:  nowMS,
		ProblemKey: strings.TrimSpace(problemKey),
	})
	return err
}

// Prune removes expired terminal jobs according to the retention policy
// (30 days for completed/canceled, 90 days for failures/partial/rolled_back/
// interrupted/unknown), preserving active jobs and jobs with open problems.
func (s *Service) Prune(ctx context.Context) (int64, error) {
	return s.st.PruneJobs(ctx, s.now())
}

// Subscribe returns an initial job list snapshot and a channel receiving live
// job updates until cancel is called.
func (s *Service) Subscribe(ctx context.Context) (JobListResponse, <-chan Event, func(), error) {
	ch, cancel := s.addSubscriber(0)

	snap, err := s.List(ctx, ListOptions{Filter: FilterAll, Limit: defaultListLimit})
	if err != nil {
		cancel()
		return JobListResponse{}, nil, nil, err
	}
	return snap, ch, cancel, nil
}

// SubscribeJob returns the current state of job id and a channel that receives
// updates for that job until cancel is called.
func (s *Service) SubscribeJob(ctx context.Context, id int64) (Job, <-chan Event, func(), error) {
	ch, cancel := s.addSubscriber(id)

	job, err := s.Get(ctx, id)
	if err != nil {
		cancel()
		return Job{}, nil, nil, err
	}
	return job, ch, cancel, nil
}

func (s *Service) addSubscriber(jobID int64) (<-chan Event, func()) {
	sub := &subscriber{
		ch:    make(chan Event, subBufferSize),
		jobID: jobID,
	}
	s.subMu.Lock()
	s.subs[sub] = struct{}{}
	s.subMu.Unlock()

	cancel := func() {
		s.subMu.Lock()
		if _, ok := s.subs[sub]; ok {
			delete(s.subs, sub)
			close(sub.ch)
		}
		s.subMu.Unlock()
	}
	return sub.ch, cancel
}

func (s *Service) closeSubscribers() {
	s.subMu.Lock()
	for sub := range s.subs {
		delete(s.subs, sub)
		close(sub.ch)
	}
	s.subMu.Unlock()
}

func (s *Service) publish(job Job) {
	ev := Event{Job: job}
	s.subMu.Lock()
	defer s.subMu.Unlock()
	for sub := range s.subs {
		if sub.jobID != 0 && sub.jobID != job.ID {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			// Slow listener: drop the oldest queued event and mark the
			// replacement with Resync so the consumer reloads current state.
			select {
			case <-sub.ch:
			default:
			}
			overflowEv := Event{Job: job, Resync: true}
			select {
			case sub.ch <- overflowEv:
			default:
			}
		}
	}
}

func (s *Service) hydrateOne(ctx context.Context, row store.Job) (Job, error) {
	list, err := s.hydrateMany(ctx, []store.Job{row})
	if err != nil {
		return Job{}, err
	}
	return list[0], nil
}

func (s *Service) hydrateMany(ctx context.Context, rows []store.Job) ([]Job, error) {
	if len(rows) == 0 {
		return []Job{}, nil
	}
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	itemRows, err := s.st.Queries().ListJobItems(ctx, ids)
	if err != nil {
		return nil, err
	}
	itemsByJob := make(map[int64][]JobItem, len(rows))
	for _, ir := range itemRows {
		itemsByJob[ir.JobID] = append(itemsByJob[ir.JobID], jobItemFromStore(ir))
	}
	ptrIDs := make([]*int64, len(ids))
	for i := range ids {
		ptrIDs[i] = &ids[i]
	}
	retryRows, err := s.st.Queries().ListJobRetryChildren(ctx, ptrIDs)
	if err != nil {
		return nil, err
	}
	retriesByJob := make(map[int64][]int64, len(rows))
	for _, rr := range retryRows {
		if rr.RetryOf != nil {
			retriesByJob[*rr.RetryOf] = append(retriesByJob[*rr.RetryOf], rr.ID)
		}
	}
	notifByJob := make(map[int64]int64, len(rows))
	if notifRows, nerr := s.st.Queries().ListLatestNotificationIDsByJobIDs(ctx, ptrIDs); nerr == nil {
		for _, nr := range notifRows {
			if nr.JobID != nil {
				notifByJob[*nr.JobID] = nr.NotificationID
			}
		}
	}
	var problemKeys []string
	seenPK := make(map[string]bool)
	for _, r := range rows {
		if r.ProblemKey != "" && !seenPK[r.ProblemKey] {
			seenPK[r.ProblemKey] = true
			problemKeys = append(problemKeys, r.ProblemKey)
		}
	}
	openProblems := make(map[string]store.ListOpenNotificationProblemKeysRow, len(problemKeys))
	if len(problemKeys) > 0 {
		if openRows, oerr := s.st.Queries().ListOpenNotificationProblemKeys(ctx, problemKeys); oerr == nil {
			for _, p := range openRows {
				openProblems[p.Key] = p
			}
		}
	}

	out := make([]Job, len(rows))
	for i, r := range rows {
		j := jobFromStore(r, itemsByJob[r.ID], retriesByJob[r.ID])
		if nid, ok := notifByJob[r.ID]; ok {
			v := nid
			j.NotificationID = &v
		}
		// A failed attempt is part of the open problem only within its bounds;
		// an earlier occurrence of the same key is over.
		if p, ok := openProblems[r.ProblemKey]; ok && r.ProblemKey != "" && r.ProblemClosedAt == nil &&
			(!JobState(r.State).IsFailure() || partOfProblem(r.ID, p.FirstJobID, p.JobID)) {
			j.ProblemOpen = true
		}
		if h, ok := s.handlerFor(r.Action); ok && !h.Retryable {
			j.CanRetry = false
		}
		out[i] = j
	}
	return out, nil
}

func jobFromStore(r store.Job, items []JobItem, retries []int64) Job {
	if items == nil {
		items = []JobItem{}
	}
	if retries == nil {
		retries = []int64{}
	}
	steps := decodeStrings(r.StepsJson)
	state := JobState(r.State)

	var prog *JobProgress
	if r.ProgressKind != "" {
		prog = &JobProgress{
			Kind:    JobProgressKind(r.ProgressKind),
			Current: r.ProgressCurrent,
			Total:   r.ProgressTotal,
		}
	}
	var wait *JobWait
	if r.WaitCode != "" || r.WaitDetail != "" || r.WaitJobID != nil {
		wait = &JobWait{
			Code:          r.WaitCode,
			Detail:        r.WaitDetail,
			BlockingJobID: r.WaitJobID,
		}
	}
	var jobErr *JobError
	if r.ErrorCode != "" || r.ErrorMessage != "" {
		jobErr = &JobError{
			Code:    r.ErrorCode,
			Message: r.ErrorMessage,
		}
	}

	canCancel := state == StateQueued || (state == StateRunning && r.CancellableWhileRunning)
	canRetry := state.IsTerminal() && r.Retryable
	sev := effectiveJobSeverity(state, JobSeverity(r.Severity), items)

	return Job{
		ID:      r.ID,
		Feature: r.Feature,
		Action:  r.Action,
		Target: JobTarget{
			Kind:  r.TargetKind,
			ID:    r.TargetID,
			Label: r.TargetLabel,
		},
		Initiator: JobInitiator{
			Kind: JobInitiatorKind(r.InitiatorKind),
			Name: r.InitiatorName,
		},
		State:       state,
		Severity:    sev,
		OutcomeCode: r.OutcomeCode,
		Step:        r.Step,
		Steps:       steps,
		Progress:    prog,
		Wait:        wait,
		Error:       jobErr,
		Links: JobLinks{
			FeatureRecordKind: r.FeatureRecordKind,
			FeatureRecordID:   r.FeatureRecordID,
			FeaturePath:       r.FeaturePath,
			LogUnit:           r.LogUnit,
			LogPath:           r.LogPath,
		},
		Attempt:         int(r.Attempt),
		RetryOf:         r.RetryOf,
		RetriedBy:       retries,
		ProblemKey:      r.ProblemKey,
		ProblemClosedAt: unixMillisPtr(r.ProblemClosedAt),
		ReadAt:          unixMillisPtr(r.ReadAt),
		CanCancel:       canCancel,
		CanRetry:        canRetry,
		ItemCount:       len(items),
		Items:           items,
		CreatedAt:       time.UnixMilli(r.CreatedAt).UTC(),
		StartedAt:       unixMillisPtr(r.StartedAt),
		UpdatedAt:       time.UnixMilli(r.UpdatedAt).UTC(),
		FinishedAt:      unixMillisPtr(r.FinishedAt),
	}
}

func jobItemFromStore(r store.JobItem) JobItem {
	var wait *JobWait
	if r.WaitCode != "" || r.WaitDetail != "" {
		wait = &JobWait{Code: r.WaitCode, Detail: r.WaitDetail}
	}
	var itemErr *JobError
	if r.ErrorCode != "" || r.ErrorMessage != "" {
		itemErr = &JobError{Code: r.ErrorCode, Message: r.ErrorMessage}
	}
	itemState := JobItemState(r.State)
	itemSev := JobSeverity(r.Severity)
	if !itemSev.Valid() {
		itemSev = DefaultSeverityForItemState(itemState)
	}
	return JobItem{
		Key:               r.ItemKey,
		Label:             r.ItemLabel,
		State:             itemState,
		Severity:          itemSev,
		Step:              r.Step,
		Wait:              wait,
		Error:             itemErr,
		FeatureRecordKind: r.FeatureRecordKind,
		FeatureRecordID:   r.FeatureRecordID,
		StartedAt:         unixMillisPtr(r.StartedAt),
		FinishedAt:        unixMillisPtr(r.FinishedAt),
	}
}

func upsertItemTx(ctx context.Context, q *store.Queries, jobID int64, defaultPos int, item ItemSpec, secrets ...string) error {
	if strings.TrimSpace(item.Key) == "" {
		return fmt.Errorf("%w: item key is required", ErrInvalid)
	}
	state := item.State
	if state == "" {
		state = ItemQueued
	}
	if !state.Valid() {
		return fmt.Errorf("%w: invalid item state %q", ErrInvalid, state)
	}
	pos := item.Position
	if pos == 0 {
		pos = defaultPos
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
		return fmt.Errorf("%w: invalid item severity %q", ErrInvalid, itemSev)
	}
	return q.UpsertJobItem(ctx, store.UpsertJobItemParams{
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
	})
}

func unixMillisPtr(ms *int64) *time.Time {
	if ms == nil {
		return nil
	}
	t := time.UnixMilli(*ms).UTC()
	return &t
}

func timePtrMillis(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	ms := t.UnixMilli()
	return &ms
}

func encodeStrings(in []string) (string, error) {
	if len(in) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func decodeStrings(raw string) []string {
	if raw == "" || raw == "[]" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []string{}
	}
	return out
}

func encodeLocks(in []Lock) (string, error) {
	if len(in) == 0 {
		return "[]", nil
	}
	cleaned := make([]Lock, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, l := range in {
		k := strings.TrimSpace(l.Key)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		cleaned = append(cleaned, Lock{
			Key:        k,
			WaitCode:   strings.TrimSpace(l.WaitCode),
			WaitDetail: truncate(RedactText(strings.TrimSpace(l.WaitDetail)), maxDetailBytes),
		})
	}
	if len(cleaned) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(cleaned)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func decodeLocks(raw string) ([]Lock, error) {
	if raw == "" || raw == "[]" {
		return []Lock{}, nil
	}
	var out []Lock
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("%w: malformed locks_json: %v", ErrInvalid, err)
	}
	if out == nil {
		return nil, fmt.Errorf("%w: malformed locks_json: null", ErrInvalid)
	}
	return out, nil
}

func isUniqueConstraint(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}
