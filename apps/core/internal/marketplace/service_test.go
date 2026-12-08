package marketplace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
)

type fakeResult struct {
	data []byte
	err  error
}

type fakeFetcher struct {
	mu      sync.Mutex
	results map[string]fakeResult
	calls   []string
}

func newFakeFetcher() *fakeFetcher {
	return &fakeFetcher{results: map[string]fakeResult{}}
}

func (f *fakeFetcher) set(source string, data []byte, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.results[source] = fakeResult{data: data, err: err}
}

func (f *fakeFetcher) callCount(source string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.calls {
		if s == source {
			n++
		}
	}
	return n
}

func (f *fakeFetcher) FetchFile(_ context.Context, source, name string, maxBytes int64) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, source)
	res, ok := f.results[source]
	f.mu.Unlock()
	if name != IndexFile {
		return nil, fmt.Errorf("unexpected file %q", name)
	}
	if maxBytes != MaxIndexSize {
		return nil, fmt.Errorf("unexpected maxBytes %d", maxBytes)
	}
	if !ok {
		return nil, errors.New("connection refused")
	}
	return res.data, res.err
}

const sampleIndex = `{
  "version": "1.0",
  "stacks": [
    {
      "source": "github:homelab-ngx/stack-arr",
      "name": "arr",
      "version": "1.1",
      "description": "The arr apps.",
      "icon": "sonarr",
      "services": [
        {
          "unit": "sonarr.service",
          "label": "Sonarr",
          "description": "Smart PVR.",
          "upstream": "https://sonarr.tv",
          "icon": "sonarr"
        }
      ]
    },
    {
      "source": "github:homelab-ngx/stack-immich",
      "name": "immich",
      "version": "1.1",
      "icon": "immich"
    }
  ]
}`

const indexWithSkipped = `{
  "version": "1.0",
  "stacks": [
    {
      "source": "github:homelab-ngx/stack-arr",
      "name": "arr",
      "version": "1.1"
    },
    {
      "source": "git+file:///tmp/evil",
      "name": "evil",
      "version": "1.0"
    },
    {
      "source": "github:example/stack-bad-icon",
      "name": "badicon",
      "version": "1.0",
      "icon": "https://example.com/icon.png"
    }
  ]
}`

func newTestService(t *testing.T) (*Service, *fakeFetcher, *store.Store, *time.Time) {
	t.Helper()
	st, _ := storetest.Open(t)
	ff := newFakeFetcher()
	svc := New(st, ff, nil)
	t.Cleanup(svc.closeBackground)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	return svc, ff, st, &now
}

func wantProblem(t *testing.T, err error, status int, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("err = nil, want %d %s", status, code)
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("err = %T (%v), want *httpx.Problem %d %s", err, err, status, code)
	}
	if p.Status != status || p.Code != code {
		t.Fatalf("problem = %d %s (%s), want %d %s", p.Status, p.Code, p.Detail, status, code)
	}
}

func TestSourceName(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"github:homelab-ngx/marketplace":                      "homelab-ngx/marketplace",
		"github:homelab-ngx/marketplace/main":                 "homelab-ngx/marketplace",
		"github:kim/homelab-marketplace/refs/heads/v2":        "kim/homelab-marketplace",
		"git+https://codeberg.org/kim/marketplace.git":        "codeberg.org/kim/marketplace",
		"git+https://codeberg.org/kim/marketplace?ref=main":   "codeberg.org/kim/marketplace",
		"git+ssh://git@git.example.com/kim/market.git?ref=v1": "git.example.com/kim/market",
		"git+file:///tmp/my-market":                           "/tmp/my-market",
	}
	for in, want := range cases {
		if got := SourceName(in); got != want {
			t.Errorf("SourceName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSeededDefault(t *testing.T) {
	t.Parallel()
	svc, ff, _, _ := newTestService(t)
	ctx := context.Background()

	list, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("len(list) = %d, want 1", len(list))
	}
	def := list[0]
	if def.Source != DefaultSource || def.Name != "homelab-ngx/marketplace" {
		t.Errorf("default = %+v", def)
	}
	if def.State != StatePending || def.FetchedAt != nil || def.Stacks != 0 || def.Skipped != 0 || def.Error != "" {
		t.Errorf("seeded state = %+v, want pending unfetched", def)
	}

	// Default is an ordinary row: can be removed and added back.
	if err := svc.Remove(ctx, def.ID); err != nil {
		t.Fatalf("remove default: %v", err)
	}
	list, err = svc.List(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("after remove: %+v, %v", list, err)
	}
	ff.set(DefaultSource, []byte(sampleIndex), nil)
	readded, err := svc.Add(ctx, DefaultSource)
	if err != nil {
		t.Fatalf("re-add default: %v", err)
	}
	if readded.State != StateFetched || readded.Stacks != 2 {
		t.Errorf("re-added = %+v", readded)
	}
}

func TestAddCasesAndLimit(t *testing.T) {
	t.Parallel()
	svc, ff, _, _ := newTestService(t)
	ctx := context.Background()

	// Invalid source.
	_, err := svc.Add(ctx, "https://github.com/kim/marketplace")
	wantProblem(t, err, http.StatusBadRequest, "invalid_source")
	_, err = svc.Add(ctx, "")
	wantProblem(t, err, http.StatusBadRequest, "invalid_source")

	// Missing index -> no_index.
	ff.set("github:kim/no-index", nil, fs.ErrNotExist)
	_, err = svc.Add(ctx, "github:kim/no-index")
	wantProblem(t, err, http.StatusUnprocessableEntity, "no_index")

	// Invalid JSON / structural fault -> invalid_index.
	ff.set("github:kim/bad-json", []byte("not json"), nil)
	_, err = svc.Add(ctx, "github:kim/bad-json")
	wantProblem(t, err, http.StatusUnprocessableEntity, "invalid_index")

	// Symlink or oversized file refused by NixSource -> invalid_index.
	ff.set("github:kim/symlink", nil, fmt.Errorf("%w: homelab-marketplace.json is not a regular file", stacks.ErrFileInvalid))
	_, err = svc.Add(ctx, "github:kim/symlink")
	wantProblem(t, err, http.StatusUnprocessableEntity, "invalid_index")

	ff.set("github:kim/oversized", nil, fmt.Errorf("%w: homelab-marketplace.json is larger than 2097152 bytes", stacks.ErrFileInvalid))
	_, err = svc.Add(ctx, "github:kim/oversized")
	wantProblem(t, err, http.StatusUnprocessableEntity, "invalid_index")

	// Network / prefetch failure -> fetch_failed.
	ff.set("github:kim/offline", nil, errors.New("could not resolve host"))
	_, err = svc.Add(ctx, "github:kim/offline")
	wantProblem(t, err, http.StatusBadGateway, "fetch_failed")

	// Good add with dropped entries counted.
	ff.set("github:kim/mixed", []byte(indexWithSkipped), nil)
	m, err := svc.Add(ctx, "github:kim/mixed")
	if err != nil {
		t.Fatalf("add mixed: %v", err)
	}
	if m.Name != "kim/mixed" || m.State != StateFetched || m.Stacks != 1 || m.Skipped != 2 || m.FetchedAt == nil {
		t.Errorf("mixed = %+v", m)
	}

	// Duplicate source (both the newly added one and the seeded default).
	_, err = svc.Add(ctx, "github:kim/mixed")
	wantProblem(t, err, http.StatusConflict, "marketplace_exists")
	_, err = svc.Add(ctx, DefaultSource)
	wantProblem(t, err, http.StatusConflict, "marketplace_exists")

	// Fill up to MaxMarketplaces (already have seeded default + kim/mixed = 2).
	for i := 2; i < MaxMarketplaces; i++ {
		src := fmt.Sprintf("github:kim/m-%d", i)
		ff.set(src, []byte(sampleIndex), nil)
		if _, err := svc.Add(ctx, src); err != nil {
			t.Fatalf("add %s: %v", src, err)
		}
	}
	ff.set("github:kim/over-limit", []byte(sampleIndex), nil)
	_, err = svc.Add(ctx, "github:kim/over-limit")
	wantProblem(t, err, http.StatusConflict, "too_many_marketplaces")
}

func TestFailedRefreshKeepsOldIndex(t *testing.T) {
	t.Parallel()
	svc, ff, st, now := newTestService(t)
	ctx := context.Background()

	src := "github:kim/marketplace"
	ff.set(src, []byte(sampleIndex), nil)
	added, err := svc.Add(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	firstFetchedAt := *added.FetchedAt

	// Advance time and fail the refresh with invalid index.
	*now = now.Add(2 * time.Hour)
	ff.set(src, []byte(`{"version":"2.0","stacks":[]}`), nil)
	refreshed, err := svc.Refresh(ctx, added.ID)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if refreshed.State != StateFailed || refreshed.Error != "invalid_index" {
		t.Errorf("refreshed = %+v, want state=failed error=invalid_index", refreshed)
	}
	if refreshed.Stacks != 2 || refreshed.FetchedAt == nil || !refreshed.FetchedAt.Equal(firstFetchedAt) {
		t.Errorf("old index was not preserved: %+v", refreshed)
	}
	if refreshed.ErrorAt == nil || !refreshed.ErrorAt.Equal(*now) {
		t.Errorf("error_at = %v, want %v", refreshed.ErrorAt, *now)
	}

	// Verify the cached index JSON in SQLite is still intact.
	row, err := st.Queries().GetMarketplace(ctx, added.ID)
	if err != nil {
		t.Fatal(err)
	}
	idx, ok := decodeIndex(row.IndexJson)
	if !ok || len(idx.Stacks) != 2 || idx.Stacks[0].Name != "arr" {
		t.Errorf("stored index = %+v (ok=%v)", idx, ok)
	}

	// Subsequent successful refresh clears the error and updates the index.
	*now = now.Add(time.Hour)
	ff.set(src, []byte(indexWithSkipped), nil)
	recovered, err := svc.Refresh(ctx, added.ID)
	if err != nil {
		t.Fatalf("recovered refresh: %v", err)
	}
	if recovered.State != StateFetched || recovered.Error != "" || recovered.ErrorAt != nil || recovered.Stacks != 1 || recovered.Skipped != 2 {
		t.Errorf("recovered = %+v", recovered)
	}
	if recovered.FetchedAt == nil || !recovered.FetchedAt.Equal(*now) {
		t.Errorf("fetched_at = %v, want %v", recovered.FetchedAt, *now)
	}
}

func TestNeverFetchedBackoff(t *testing.T) {
	t.Parallel()
	svc, ff, st, now := newTestService(t)
	ctx := context.Background()

	// Align fake clock with the seeded row's added_at, 2 minutes after start.
	row, err := st.Queries().GetMarketplaceBySource(ctx, DefaultSource)
	if err != nil {
		t.Fatal(err)
	}
	addedAt := time.UnixMilli(row.AddedAt)
	*now = addedAt.Add(2 * time.Minute)
	ff.set(DefaultSource, nil, errors.New("offline"))

	// First try at +2m fails -> next try in 5m (+7m).
	if err := svc.RefreshDue(ctx); err != nil {
		t.Fatal(err)
	}
	if ff.callCount(DefaultSource) != 1 {
		t.Fatalf("calls = %d, want 1", ff.callCount(DefaultSource))
	}
	row, _ = st.Queries().GetMarketplace(ctx, row.ID)
	wantNext := now.Add(5 * time.Minute).UnixMilli()
	if row.NextTry != wantNext || row.Error != "fetch_failed" || row.FetchedAt != 0 {
		t.Fatalf("after 1st fail: next_try=%d (want %d) error=%q fetched_at=%d", row.NextTry, wantNext, row.Error, row.FetchedAt)
	}

	// At +6m (4m later): not due yet.
	*now = addedAt.Add(6 * time.Minute)
	if err := svc.RefreshDue(ctx); err != nil {
		t.Fatal(err)
	}
	if ff.callCount(DefaultSource) != 1 {
		t.Fatalf("called early at +6m: calls = %d", ff.callCount(DefaultSource))
	}

	// At +7m: due, fails again -> still within 1h of added_at -> next try in 5m (+12m).
	*now = addedAt.Add(7 * time.Minute)
	if err := svc.RefreshDue(ctx); err != nil {
		t.Fatal(err)
	}
	if ff.callCount(DefaultSource) != 2 {
		t.Fatalf("calls at +7m = %d, want 2", ff.callCount(DefaultSource))
	}
	row, _ = st.Queries().GetMarketplace(ctx, row.ID)
	if row.NextTry != now.Add(5*time.Minute).UnixMilli() {
		t.Fatalf("next_try at +7m = %d, want +5m", row.NextTry)
	}

	// Past the first hour (+61m): due, fails -> next try is 1 hour later (+121m).
	*now = addedAt.Add(61 * time.Minute)
	if err := svc.RefreshDue(ctx); err != nil {
		t.Fatal(err)
	}
	if ff.callCount(DefaultSource) != 3 {
		t.Fatalf("calls at +61m = %d, want 3", ff.callCount(DefaultSource))
	}
	row, _ = st.Queries().GetMarketplace(ctx, row.ID)
	if row.NextTry != now.Add(time.Hour).UnixMilli() {
		t.Fatalf("next_try at +61m = %d, want +1h (%d)", row.NextTry, now.Add(time.Hour).UnixMilli())
	}

	// At +90m: not due yet.
	*now = addedAt.Add(90 * time.Minute)
	if err := svc.RefreshDue(ctx); err != nil {
		t.Fatal(err)
	}
	if ff.callCount(DefaultSource) != 3 {
		t.Fatalf("called early at +90m: calls = %d", ff.callCount(DefaultSource))
	}

	// At +121m: succeeds -> next try is 24 hours later.
	*now = addedAt.Add(121 * time.Minute)
	ff.set(DefaultSource, []byte(sampleIndex), nil)
	if err := svc.RefreshDue(ctx); err != nil {
		t.Fatal(err)
	}
	if ff.callCount(DefaultSource) != 4 {
		t.Fatalf("calls at +121m = %d, want 4", ff.callCount(DefaultSource))
	}
	row, _ = st.Queries().GetMarketplace(ctx, row.ID)
	if row.Error != "" || row.FetchedAt != now.UnixMilli() || row.NextTry != now.Add(24*time.Hour).UnixMilli() {
		t.Fatalf("after success: error=%q fetched_at=%d next_try=%d", row.Error, row.FetchedAt, row.NextTry)
	}

	// 23 hours later: not due.
	*now = now.Add(23 * time.Hour)
	if err := svc.RefreshDue(ctx); err != nil {
		t.Fatal(err)
	}
	if ff.callCount(DefaultSource) != 4 {
		t.Fatalf("called before 24h: calls = %d", ff.callCount(DefaultSource))
	}

	// 24 hours later: due again.
	*now = now.Add(time.Hour)
	if err := svc.RefreshDue(ctx); err != nil {
		t.Fatal(err)
	}
	if ff.callCount(DefaultSource) != 5 {
		t.Fatalf("not called at 24h: calls = %d", ff.callCount(DefaultSource))
	}
}

func TestRunTicker(t *testing.T) {
	t.Parallel()
	svc, ff, _, _ := newTestService(t)
	svc.firstTick = 5 * time.Millisecond
	svc.tickEvery = 5 * time.Millisecond
	ff.set(DefaultSource, []byte(sampleIndex), nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Run(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ff.callCount(DefaultSource) >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	if ff.callCount(DefaultSource) < 1 {
		t.Fatal("Run did not trigger initial refresh")
	}
	list, err := svc.List(context.Background())
	if err != nil || len(list) != 1 || list[0].State != StateFetched {
		t.Fatalf("after Run: %+v, %v", list, err)
	}
}

func TestRemoveAndRefreshNotFound(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newTestService(t)
	ctx := context.Background()

	wantProblem(t, svc.Remove(ctx, 999), http.StatusNotFound, "unknown_marketplace")
	_, err := svc.Refresh(ctx, 999)
	wantProblem(t, err, http.StatusNotFound, "unknown_marketplace")
}

func TestHTTPScopesAndEndpoints(t *testing.T) {
	t.Parallel()
	svc, ff, _, _ := newTestService(t)

	opMux, stackMux := http.NewServeMux(), http.NewServeMux()
	apis := httpx.APIs{
		Operator: httpx.NewAPI(opMux, "op", "1"),
		Stack:    httpx.NewAPI(stackMux, "stack", "1"),
	}
	NewHTTP(svc).Register(apis)

	// GET /marketplaces is on both operator and stack (ScopeRead) APIs.
	for name, h := range map[string]http.Handler{"operator": opMux, "stack": stackMux} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/marketplaces", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s GET /marketplaces = %d, want 200", name, rec.Code)
		}
		var list []Marketplace
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 {
			t.Fatalf("%s body = %s, err = %v", name, rec.Body.String(), err)
		}
	}

	// POST /marketplaces is operator-only (not registered on stack API).
	rec := httptest.NewRecorder()
	stackMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/marketplaces", bytes.NewBufferString(`{"source":"github:kim/m"}`)))
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("stack POST /marketplaces = %d, want 404/405", rec.Code)
	}

	// POST /marketplaces creates (201) on operator API.
	ff.set("github:kim/m", []byte(sampleIndex), nil)
	req := httptest.NewRequest(http.MethodPost, "/api/marketplaces", bytes.NewBufferString(`{"source":"github:kim/m"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	opMux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /marketplaces = %d: %s", rec.Code, rec.Body.String())
	}
	var added Marketplace
	if err := json.Unmarshal(rec.Body.Bytes(), &added); err != nil {
		t.Fatal(err)
	}
	if added.Source != "github:kim/m" || added.Stacks != 2 || added.State != StateFetched {
		t.Fatalf("added = %+v", added)
	}

	// POST /marketplaces/{id}/refresh returns 200.
	rec = httptest.NewRecorder()
	opMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/marketplaces/%d/refresh", added.ID), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST refresh = %d: %s", rec.Code, rec.Body.String())
	}

	// DELETE /marketplaces/{id} returns 204.
	rec = httptest.NewRecorder()
	opMux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/marketplaces/%d", added.ID), nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d: %s", rec.Code, rec.Body.String())
	}
}
