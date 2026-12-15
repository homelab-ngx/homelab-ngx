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
	"homelab-ngx.com/core/internal/source"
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
	// refreshTimeout bounds a refresh asked for by hand.
	refreshTimeout = 30 * time.Minute
)

// Files reads one file of a public git repo at its newest commit, with
// nothing in the nix store and no key or token. *GitFiles satisfies it.
type Files interface {
	// Head is the newest commit of src's branch.
	Head(ctx context.Context, src source.Source) (string, error)
	// File reads name at src's newest commit and returns that commit. A
	// missing file wraps fs.ErrNotExist; one that is not a plain file or is
	// over maxBytes wraps stacks.ErrFileInvalid.
	File(ctx context.Context, src source.Source, name string, maxBytes int64) (string, []byte, error)
}

// IconFetcher serves icons from the daemon's icon cache: a dashboard-icons
// image by slug, or an https icon. *stacks.Service satisfies it.
type IconFetcher interface {
	SlugIcon(slug string) (stacks.Icon, error)
	URLIcon(url string) (stacks.Icon, error)
}

// Service manages configured marketplaces and their cached indexes.
type Service struct {
	st    *store.Store
	files Files
	icons IconFetcher
	// installed counts the host's stacks by source; nil counts none.
	installed Installed
	log       *slog.Logger
	now       func() time.Time

	firstTick time.Duration
	tickEvery time.Duration

	mu       sync.Mutex
	locks    map[int64]*sync.Mutex
	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgClosed bool
	bgActive map[int64]bool
	bgWG     sync.WaitGroup
}

// New builds the marketplace service. log may be nil.
func New(st *store.Store, files Files, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Service{
		st:        st,
		files:     files,
		log:       log,
		now:       time.Now,
		firstTick: firstTickAfter,
		tickEvery: tickEvery,
		locks:     map[int64]*sync.Mutex{},
		bgCtx:     bgCtx,
		bgCancel:  bgCancel,
		bgActive:  map[int64]bool{},
	}
}

// Installed counts the stacks on this host by source. *stacks.Service
// satisfies it.
type Installed interface {
	SourceCounts(ctx context.Context) (source.Counts, error)
}

// SetInstalled wires what a search result's installed count comes from;
// without it every count is 0.
func (s *Service) SetInstalled(in Installed) { s.installed = in }

// SetIcons wires the shared dashboard-icons slug cache.
func (s *Service) SetIcons(icons IconFetcher) { s.icons = icons }

func (s *Service) closeBackground() {
	s.mu.Lock()
	s.bgClosed = true
	cancel := s.bgCancel
	s.mu.Unlock()
	cancel()
	s.bgWG.Wait()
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

// Add fetches, validates and stores a new marketplace. given is a source
// in any form source.Parse reads; it is stored in its stored form. A
// marketplace of the same repo and branch, in any form, is refused.
func (s *Service) Add(ctx context.Context, given string) (Marketplace, error) {
	src, err := source.Parse(given)
	if err != nil {
		return Marketplace{}, httpx.BadRequest("invalid_source", "%q is not a git repo: use %s", strings.TrimSpace(given), source.Forms)
	}
	if src.Dir() != "" {
		return Marketplace{}, httpx.BadRequest("invalid_source", "%q names directory %s of a repository: a marketplace is a whole repository, with %s at its root", strings.TrimSpace(given), src.Dir(), IndexFile)
	}
	rows, err := s.st.Queries().ListMarketplaces(ctx)
	if err != nil {
		return Marketplace{}, err
	}
	for _, r := range rows {
		if have, err := source.Parse(r.Source); err == nil && have.Equal(src) && have.Branch() == src.Branch() {
			return Marketplace{}, httpx.Conflict("marketplace_exists", "marketplace %q is already added", r.Source)
		}
	}
	return s.add(ctx, src.String())
}

func (s *Service) add(ctx context.Context, source string) (Marketplace, error) {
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

	// The index is read now so that a wrong repo is refused; its stacks
	// are read in the background.
	idx, _, _, prob := s.fetchIndex(ctx, source, cache{})
	if prob != nil {
		return Marketplace{}, prob
	}

	now := s.now()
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
			Source:  source,
			AddedAt: now.UnixMilli(),
			NextTry: now.UnixMilli(),
		})
		if isUnique(err) {
			return httpx.Conflict("marketplace_exists", "marketplace %q is already added", source)
		}
		return err
	})
	if err != nil {
		return Marketplace{}, err
	}
	s.log.Info("marketplace added", "id", row.ID, "source", source, "stacks", len(idx.Stacks))
	s.startBackgroundRefresh(row.ID)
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
	// The refresh outlives a client that gives up: what it reads is kept.
	// It stops when the daemon does.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	defer cancel()
	stop := context.AfterFunc(s.bgCtx, cancel)
	defer stop()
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

// Search scans the cached indexes across all configured marketplaces and
// returns matching apps ranked by score and label. A never-fetched
// marketplace whose next_try has passed is refreshed in the background.
func (s *Service) Search(ctx context.Context, query string) ([]MarketplaceSearchApp, error) {
	if len(query) > MaxSearchQuery {
		return nil, httpx.BadRequest("invalid_query", "query is longer than %d bytes", MaxSearchQuery)
	}
	rows, err := s.st.Queries().ListMarketplaces(ctx)
	if err != nil {
		return nil, err
	}
	counts := source.Counts{}
	if s.installed != nil {
		if counts, err = s.installed.SourceCounts(ctx); err != nil {
			return nil, err
		}
	}

	nowMS := s.now().UnixMilli()
	caches := make([]cache, 0, len(rows))
	for _, r := range rows {
		if r.FetchedAt == 0 && r.NextTry <= nowMS {
			s.startBackgroundRefresh(r.ID)
		}
		caches = append(caches, decodeCache(r.IndexJson))
	}

	return searchCaches(caches, counts, query)
}

// Icon returns an icon by the name a search result gives it: a
// dashboard-icons slug, or an https icon a listed stack names, which the
// daemon fetches so that the browser loads no third-party URL.
func (s *Service) Icon(ctx context.Context, name string) (stacks.Icon, error) {
	if s.icons == nil {
		return stacks.Icon{}, httpx.NotFound("no_icon", "icons are not configured")
	}
	if strings.HasPrefix(name, iconURLPrefix) {
		rows, err := s.st.Queries().ListMarketplaces(ctx)
		if err != nil {
			return stacks.Icon{}, err
		}
		caches := make([]cache, 0, len(rows))
		for _, r := range rows {
			caches = append(caches, decodeCache(r.IndexJson))
		}
		url, ok := iconURL(caches, name)
		if !ok {
			return stacks.Icon{}, httpx.NotFound("no_icon", "no listed stack has icon %q", name)
		}
		return s.icons.URLIcon(url)
	}
	if !stacks.ValidIconSlug(name) {
		return stacks.Icon{}, httpx.NotFound("no_icon", "%q is not an icon name", name)
	}
	return s.icons.SlugIcon(name)
}

func (s *Service) startBackgroundRefresh(id int64) {
	if s.files == nil {
		return
	}
	s.mu.Lock()
	if s.bgClosed || s.bgActive[id] {
		s.mu.Unlock()
		return
	}
	s.bgActive[id] = true
	s.bgWG.Add(1)
	ctx := s.bgCtx
	s.mu.Unlock()

	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.bgActive, id)
			s.mu.Unlock()
			s.bgWG.Done()
		}()
		if err := s.refreshUnfetchedIfDue(ctx, id); err != nil && !isNotFound(err) && ctx.Err() == nil {
			s.log.Warn("marketplace background refresh error", "id", id, "error", err)
		}
	}()
}

// Run refreshes due marketplaces on the package's schedule until ctx ends.
// The first tick runs 2 minutes after start so boot is not slowed down.
func (s *Service) Run(ctx context.Context) {
	defer s.closeBackground()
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
	return s.refreshOneLocked(ctx, row)
}

func (s *Service) refreshUnfetchedIfDue(ctx context.Context, id int64) error {
	mu := s.lockFor(id)
	mu.Lock()
	defer mu.Unlock()

	row, err := s.st.Queries().GetMarketplace(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.NotFound("unknown_marketplace", "no marketplace with id %d", id)
	}
	if err != nil {
		return err
	}
	if row.FetchedAt != 0 || row.NextTry > s.now().UnixMilli() {
		return nil
	}
	_, err = s.refreshOneLocked(ctx, row)
	return err
}

func (s *Service) refreshOneLocked(ctx context.Context, row store.Marketplace) (Marketplace, error) {
	id := row.ID
	old := decodeCache(row.IndexJson)
	idx, commit, skipped, prob := s.fetchIndex(ctx, row.Source, old)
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

	if commit == old.Commit {
		skipped = int(row.Skipped)
	}
	next := cache{Commit: commit, Rules: listingRules, Stacks: s.readStacks(ctx, idx, old)}
	if err := ctx.Err(); err != nil {
		// Stacks cut short are not cached as failed.
		return Marketplace{}, err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return Marketplace{}, err
	}
	updated, err := s.st.Queries().UpdateMarketplaceFetched(ctx, store.UpdateMarketplaceFetchedParams{
		FetchedAt: nowMS,
		IndexJson: string(raw),
		Skipped:   int64(skipped),
		NextTry:   nextFetchedTry(next, now).UnixMilli(),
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

// nextFetchedTry is when a marketplace is read again after a refresh: in a
// day, or in an hour when a stack could not be fetched. Stacks that have
// not moved are not fetched again then.
func nextFetchedTry(c cache, now time.Time) time.Time {
	for _, st := range c.Stacks {
		if st.Problem == ProblemFetchFailed {
			return now.Add(slowRetryInterval)
		}
	}
	return now.Add(refreshInterval)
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

// fetchIndex reads source's marketplace.json. When old was read at the
// commit the repo is still at, its stacks are the index, without a fetch:
// old keeps each stack's source as ParseIndex made it, a path entry's
// included.
func (s *Service) fetchIndex(ctx context.Context, given string, old cache) (Index, string, int, *httpx.Problem) {
	src, err := source.ParseStored(given)
	if err != nil {
		return Index{}, "", 0, httpx.Unprocessable("invalid_source", "%v", err)
	}
	if src.Dir() != "" {
		return Index{}, "", 0, httpx.Unprocessable("invalid_source", "%s names a directory: a marketplace is a whole repository, with %s at its root", given, IndexFile)
	}
	if !public(src) {
		return Index{}, "", 0, httpx.Unprocessable("not_public", "%s: %v", given, ErrNotPublic)
	}
	if old.Commit != "" {
		if head, err := s.files.Head(ctx, src); err == nil && head == old.Commit {
			idx := Index{Version: IndexVersion, Stacks: make([]IndexEntry, 0, len(old.Stacks))}
			for _, c := range old.Stacks {
				idx.Stacks = append(idx.Stacks, IndexEntry{Source: c.Source, Featured: c.Featured})
			}
			return idx, head, 0, nil
		}
	}
	commit, data, err := s.files.File(ctx, src, IndexFile, MaxIndexSize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Index{}, "", 0, httpx.Unprocessable("no_index", "%s has no %s", given, IndexFile)
	case errors.Is(err, stacks.ErrFileInvalid):
		return Index{}, "", 0, httpx.Unprocessable("invalid_index", "%s: %v", IndexFile, err)
	case errors.Is(err, ErrNotPublic):
		return Index{}, "", 0, httpx.Unprocessable("not_public", "%s: %v", given, err)
	case err != nil:
		return Index{}, "", 0, httpx.BadGateway("fetch_failed", "fetching %s: %v", given, err)
	}
	idx, skipped, err := ParseIndex(data, src)
	if err != nil {
		return Index{}, "", 0, httpx.Unprocessable("invalid_index", "%s: %v", IndexFile, err)
	}
	return idx, commit, skipped, nil
}

func view(r store.Marketplace) Marketplace {
	m := Marketplace{
		ID:      r.ID,
		Source:  r.Source,
		Name:    source.PartsOf(r.Source).Name,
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
	m.Stacks = len(decodeCache(r.IndexJson).Stacks)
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

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func isNotFound(err error) bool {
	var p *httpx.Problem
	return errors.As(err, &p) && p.Status == 404
}
