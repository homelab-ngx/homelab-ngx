package marketplace

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"strings"
	"sync"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/store"
)

const (
	// DefaultSource is the default marketplace seeded by the migration.
	DefaultSource = "github:homelab-ngx/marketplace"

	// MaxMarketplaces bounds how many marketplaces a host may configure.
	MaxMarketplaces = 20

	firstTickAfter    = 2 * time.Minute
	tickEvery         = time.Minute
	fastRetryWindow   = time.Hour
	fastRetryInterval = 5 * time.Minute
	slowRetryInterval = time.Hour
	refreshInterval   = 24 * time.Hour
)

// Fetcher reads one named file from a git repository reference without
// evaluating anything from it. *stacks.NixSource satisfies it.
type Fetcher interface {
	FetchFile(ctx context.Context, source, name string, maxBytes int64) ([]byte, error)
}

// Service manages configured marketplaces and their cached indexes.
type Service struct {
	st      *store.Store
	fetcher Fetcher
	log     *slog.Logger
	now     func() time.Time

	firstTick time.Duration
	tickEvery time.Duration

	mu    sync.Mutex
	locks map[int64]*sync.Mutex
}

// New builds the marketplace service. log may be nil.
func New(st *store.Store, fetcher Fetcher, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		st:        st,
		fetcher:   fetcher,
		log:       log,
		now:       time.Now,
		firstTick: firstTickAfter,
		tickEvery: tickEvery,
		locks:     map[int64]*sync.Mutex{},
	}
}

func (s *Service) lockFor(id int64) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.locks[id]
	if m == nil {
		m = &sync.Mutex{}
		s.locks[id] = m
	}
	return m
}

// List returns every configured marketplace in insertion order.
func (s *Service) List(ctx context.Context) ([]Marketplace, error) {
	rows, err := s.st.Queries().ListMarketplaces(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Marketplace, 0, len(rows))
	for _, r := range rows {
		out = append(out, view(r))
	}
	return out, nil
}

// Add fetches, validates and stores a new marketplace.
func (s *Service) Add(ctx context.Context, source string) (Marketplace, error) {
	source = strings.TrimSpace(source)
	if !stacks.ValidSource(source) {
		return Marketplace{}, httpx.BadRequest("invalid_source",
			"%q is not a git flake reference (github:owner/repo, git+ssh://, git+https:// or git+file://)", source)
	}
	if _, err := s.st.Queries().GetMarketplaceBySource(ctx, source); err == nil {
		return Marketplace{}, httpx.Conflict("marketplace_exists", "marketplace %q is already added", source)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Marketplace{}, err
	}
	count, err := s.st.Queries().CountMarketplaces(ctx)
	if err != nil {
		return Marketplace{}, err
	}
	if count >= MaxMarketplaces {
		return Marketplace{}, httpx.Conflict("too_many_marketplaces", "a host can have at most %d marketplaces", MaxMarketplaces)
	}

	idx, skipped, prob := s.fetchIndex(ctx, source)
	if prob != nil {
		return Marketplace{}, prob
	}
	raw, err := json.Marshal(idx)
	if err != nil {
		return Marketplace{}, err
	}

	now := s.now()
	nowMS := now.UnixMilli()
	var row store.Marketplace
	err = s.st.Tx(ctx, func(q *store.Queries) error {
		n, err := q.CountMarketplaces(ctx)
		if err != nil {
			return err
		}
		if n >= MaxMarketplaces {
			return httpx.Conflict("too_many_marketplaces", "a host can have at most %d marketplaces", MaxMarketplaces)
		}
		row, err = q.InsertMarketplace(ctx, store.InsertMarketplaceParams{
			Source:    source,
			AddedAt:   nowMS,
			FetchedAt: nowMS,
			IndexJson: string(raw),
			Skipped:   int64(skipped),
			Error:     "",
			ErrorAt:   0,
			NextTry:   now.Add(refreshInterval).UnixMilli(),
		})
		if isUnique(err) {
			return httpx.Conflict("marketplace_exists", "marketplace %q is already added", source)
		}
		return err
	})
	if err != nil {
		return Marketplace{}, err
	}
	s.log.Info("marketplace added", "id", row.ID, "source", source, "stacks", len(idx.Stacks), "skipped", skipped)
	return view(row), nil
}

// Remove deletes a marketplace by id. Installed stacks are untouched.
func (s *Service) Remove(ctx context.Context, id int64) error {
	n, err := s.st.Queries().DeleteMarketplace(ctx, id)
	if err != nil {
		return err
	}
	if n == 0 {
		return httpx.NotFound("unknown_marketplace", "no marketplace with id %d", id)
	}
	s.log.Info("marketplace removed", "id", id)
	return nil
}

// Refresh fetches one marketplace now. A failed fetch keeps the last good
// cached index, records the error code and returns the updated marketplace.
func (s *Service) Refresh(ctx context.Context, id int64) (Marketplace, error) {
	if _, err := s.st.Queries().GetMarketplace(ctx, id); errors.Is(err, sql.ErrNoRows) {
		return Marketplace{}, httpx.NotFound("unknown_marketplace", "no marketplace with id %d", id)
	} else if err != nil {
		return Marketplace{}, err
	}
	return s.refreshOne(ctx, id)
}

// RefreshDue refreshes every marketplace whose next_try has passed.
func (s *Service) RefreshDue(ctx context.Context) error {
	rows, err := s.st.Queries().ListMarketplaces(ctx)
	if err != nil {
		return err
	}
	nowMS := s.now().UnixMilli()
	for _, r := range rows {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if r.NextTry > nowMS {
			continue
		}
		if _, err := s.refreshOne(ctx, r.ID); err != nil && !isNotFound(err) && ctx.Err() == nil {
			s.log.Warn("marketplace scheduled refresh error", "id", r.ID, "source", r.Source, "error", err)
		}
	}
	return nil
}

// Run refreshes due marketplaces on the package's schedule until ctx ends.
// The first tick runs 2 minutes after start so boot is not slowed down.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTimer(s.firstTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.RefreshDue(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("marketplace refresh tick failed", "error", err)
			}
			t.Reset(s.tickEvery)
		}
	}
}

func (s *Service) refreshOne(ctx context.Context, id int64) (Marketplace, error) {
	mu := s.lockFor(id)
	mu.Lock()
	defer mu.Unlock()

	row, err := s.st.Queries().GetMarketplace(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Marketplace{}, httpx.NotFound("unknown_marketplace", "no marketplace with id %d", id)
	}
	if err != nil {
		return Marketplace{}, err
	}

	idx, skipped, prob := s.fetchIndex(ctx, row.Source)
	now := s.now()
	nowMS := now.UnixMilli()

	if prob != nil {
		updated, err := s.st.Queries().UpdateMarketplaceError(ctx, store.UpdateMarketplaceErrorParams{
			Error:   prob.Code,
			ErrorAt: nowMS,
			NextTry: nextFailureTry(row, now).UnixMilli(),
			ID:      row.ID,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return Marketplace{}, httpx.NotFound("unknown_marketplace", "no marketplace with id %d", id)
		}
		if err != nil {
			return Marketplace{}, err
		}
		s.log.Warn("marketplace refresh failed", "id", row.ID, "source", row.Source, "code", prob.Code, "detail", prob.Detail)
		return view(updated), nil
	}

	raw, err := json.Marshal(idx)
	if err != nil {
		return Marketplace{}, err
	}
	updated, err := s.st.Queries().UpdateMarketplaceFetched(ctx, store.UpdateMarketplaceFetchedParams{
		FetchedAt: nowMS,
		IndexJson: string(raw),
		Skipped:   int64(skipped),
		NextTry:   now.Add(refreshInterval).UnixMilli(),
		ID:        row.ID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Marketplace{}, httpx.NotFound("unknown_marketplace", "no marketplace with id %d", id)
	}
	if err != nil {
		return Marketplace{}, err
	}
	s.log.Info("marketplace refreshed", "id", row.ID, "source", row.Source, "stacks", len(idx.Stacks), "skipped", skipped)
	return view(updated), nil
}

// nextFailureTry computes when a marketplace should be retried after a failed
// fetch: every 5 minutes for the first hour when never fetched, then hourly;
// every 24 hours once it already has a cached index.
func nextFailureTry(r store.Marketplace, now time.Time) time.Time {
	if r.FetchedAt != 0 {
		return now.Add(refreshInterval)
	}
	addedAt := time.UnixMilli(r.AddedAt)
	if now.Sub(addedAt) < fastRetryWindow {
		return now.Add(fastRetryInterval)
	}
	return now.Add(slowRetryInterval)
}

func (s *Service) fetchIndex(ctx context.Context, source string) (Index, int, *httpx.Problem) {
	data, err := s.fetcher.FetchFile(ctx, source, IndexFile, MaxIndexSize)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return Index{}, 0, httpx.Unprocessable("no_index", "%s has no %s", source, IndexFile)
		case errors.Is(err, stacks.ErrFileInvalid):
			return Index{}, 0, httpx.Unprocessable("invalid_index", "%s: %v", IndexFile, err)
		default:
			return Index{}, 0, httpx.BadGateway("fetch_failed", "fetching %s: %v", source, err)
		}
	}
	idx, skipped, err := ParseIndex(data)
	if err != nil {
		return Index{}, 0, httpx.Unprocessable("invalid_index", "%s: %v", IndexFile, err)
	}
	return idx, skipped, nil
}

func view(r store.Marketplace) Marketplace {
	m := Marketplace{
		ID:      r.ID,
		Source:  r.Source,
		Name:    SourceName(r.Source),
		Skipped: int(r.Skipped),
		Error:   r.Error,
	}
	if r.FetchedAt != 0 {
		t := time.UnixMilli(r.FetchedAt)
		m.FetchedAt = &t
	}
	if r.ErrorAt != 0 {
		t := time.UnixMilli(r.ErrorAt)
		m.ErrorAt = &t
	}
	if r.IndexJson != "" {
		if idx, ok := decodeIndex(r.IndexJson); ok {
			m.Stacks = len(idx.Stacks)
		}
	}
	switch {
	case r.Error != "":
		m.State = StateFailed
	case r.FetchedAt != 0:
		m.State = StateFetched
	default:
		m.State = StatePending
	}
	return m
}

func decodeIndex(raw string) (Index, bool) {
	var idx Index
	if err := json.Unmarshal([]byte(raw), &idx); err != nil {
		return Index{}, false
	}
	return idx, true
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func isNotFound(err error) bool {
	var p *httpx.Problem
	return errors.As(err, &p) && p.Status == 404
}
