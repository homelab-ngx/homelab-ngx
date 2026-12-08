package marketplace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/store"
)

const fixtureIndexMain = `{
  "version": "1.0",
  "stacks": [
    {
      "source": "github:homelab-ngx/stack-actual",
      "name": "actual",
      "version": "1.1",
      "description": "Actual Budget, a local-first personal finance app.",
      "icon": "actual-budget",
      "services": [
        {
          "unit": "actual.service",
          "label": "Actual Budget",
          "description": "A local-first personal finance app.",
          "upstream": "https://actualbudget.org",
          "icon": "actual-budget"
        }
      ]
    },
    {
      "source": "github:homelab-ngx/stack-arr",
      "name": "arr",
      "version": "1.1",
      "description": "The arr apps for TV, films and music, with Usenet and indexers.",
      "icon": "sonarr",
      "services": [
        {
          "unit": "sonarr.service",
          "label": "Sonarr",
          "description": "Smart PVR for newsgroup and bittorrent users.",
          "upstream": "https://sonarr.tv",
          "icon": "sonarr"
        },
        {
          "unit": "radarr.service",
          "label": "Radarr",
          "description": "Movie organizer and manager for Usenet and BitTorrent users.",
          "upstream": "https://radarr.video",
          "icon": "radarr"
        },
        {
          "unit": "prowlarr.service",
          "label": "Prowlarr",
          "description": "Indexer manager and proxy for torrent trackers and Usenet.",
          "upstream": "https://prowlarr.com",
          "icon": "prowlarr"
        },
        {
          "unit": "postgresql.service",
          "label": "PostgreSQL",
          "upstream": "https://www.postgresql.org",
          "icon": "postgresql"
        }
      ]
    },
    {
      "source": "github:homelab-ngx/stack-immich",
      "name": "immich",
      "version": "1.1",
      "description": "Immich, the self-hosted photo and video library.",
      "icon": "immich",
      "services": [
        {
          "unit": "immich-server.service",
          "label": "Immich",
          "description": "High performance self-hosted photo and video management solution.",
          "upstream": "https://immich.app",
          "icon": "immich"
        },
        {
          "unit": "immich-machine-learning.service",
          "label": "Immich Machine Learning",
          "upstream": "https://immich.app",
          "icon": "immich"
        }
      ]
    },
    {
      "source": "github:homelab-ngx/stack-torrent",
      "name": "torrent",
      "version": "1.1",
      "description": "qBittorrent, Transmission and Deluge behind one WireGuard tunnel.",
      "icon": "qbittorrent",
      "services": [
        {
          "unit": "qbittorrent.service",
          "label": "qBittorrent",
          "description": "Free and reliable P2P BitTorrent client.",
          "upstream": "https://www.qbittorrent.org",
          "icon": "qbittorrent"
        },
        {
          "unit": "transmission.service",
          "label": "Transmission",
          "description": "Fast, easy and free BitTorrent client.",
          "upstream": "https://transmissionbt.com",
          "icon": "transmission"
        },
        {
          "unit": "deluge.service",
          "label": "Deluge",
          "description": "Lightweight, cross-platform BitTorrent client.",
          "upstream": "https://deluge-torrent.org",
          "icon": "deluge"
        }
      ]
    },
    {
      "source": "github:kim/stack-sonarr-helper",
      "name": "sonarr-helper",
      "version": "1.1",
      "description": "Companion tool for Sonarr and Radarr.",
      "icon": "sonarr",
      "services": [
        {
          "unit": "sonarr-cleaner.service",
          "label": "Cleaner",
          "description": "Cleans up finished imports from Sonarr.",
          "upstream": "https://example.org/cleaner"
        }
      ]
    },
    {
      "source": "github:kim/stack-rtorrent",
      "name": "rtorrent",
      "version": "2.0",
      "description": "rTorrent client for torrent downloads.",
      "icon": "rtorrent",
      "services": [
        {
          "unit": "rtorrent.service",
          "label": "rTorrent",
          "description": "Text-based ncurses torrent client.",
          "upstream": "https://rakshasa.github.io/rtorrent/"
        }
      ]
    },
    {
      "source": "git+https://codeberg.org/kim/stack-rss.git",
      "name": "freshrss",
      "version": "1.0",
      "description": "Self-hosted RSS feed aggregator and café reader.",
      "icon": "freshrss",
      "services": [
        {
          "unit": "freshrss.service",
          "label": "FreshRSS",
          "description": "Free, self-hostable RSS aggregator.",
          "upstream": "https://freshrss.org"
        }
      ]
    },
    {
      "source": "github:kim/stack-photo-gallery",
      "name": "photos-lite",
      "version": "1.9",
      "description": "Minimal photo viewer.",
      "icon": "photoprism",
      "services": [
        {
          "unit": "photo-viewer.service",
          "label": "Gallery",
          "description": "Browse family albums.",
          "upstream": "https://example.org/gallery"
        }
      ]
    }
  ]
}`

const fixtureIndexExtra = `{
  "version": "1.0",
  "stacks": [
    {
      "source": "git+https://github.com/Homelab-NGX/Stack-Arr.git?ref=main",
      "name": "arr-duplicate",
      "version": "1.1",
      "description": "Duplicate of stack-arr in another marketplace."
    },
    {
      "source": "github:homelab-ngx/stack-torrent/dev",
      "name": "torrent-duplicate",
      "version": "1.1",
      "description": "Duplicate of stack-torrent with a ref."
    },
    {
      "source": "github:kim/stack-sonarr-unit",
      "name": "media-tools",
      "version": "1.1",
      "description": "Auxiliary media tools.",
      "services": [
        {
          "unit": "sonarr-exporter.service",
          "label": "Metrics Exporter",
          "description": "Exports library metrics."
        }
      ]
    },
    {
      "source": "github:kim/stack-sonarr-desc",
      "name": "arr-notes",
      "version": "1.1",
      "description": "Tracks release calendars for Sonarr.",
      "services": [
        {
          "unit": "calendar.service",
          "label": "Calendar",
          "description": "Shows upcoming episodes."
        }
      ]
    }
  ]
}`

func TestSearchRankingAndFeatures(t *testing.T) {
	t.Parallel()

	idx1, skipped1, err := ParseIndex([]byte(fixtureIndexMain))
	if err != nil || skipped1 != 0 {
		t.Fatalf("ParseIndex(main) = skipped=%d err=%v", skipped1, err)
	}
	idx2, skipped2, err := ParseIndex([]byte(fixtureIndexExtra))
	if err != nil || skipped2 != 0 {
		t.Fatalf("ParseIndex(extra) = skipped=%d err=%v", skipped2, err)
	}
	indexes := []Index{idx1, idx2}

	tests := []struct {
		name      string
		query     string
		wantOrder []string // app labels in order
	}{
		{
			name:  "sonarr ranks tier 4 (label) before tier 3 (unit) before tier 1 (description)",
			query: "sonarr",
			// Sonarr (label = 4), Cleaner (unit sonarr-cleaner = 3),
			// Metrics Exporter (unit sonarr-exporter = 3, tie by label after Cleaner),
			// Calendar (single-app stack desc = 1).
			// Radarr and Prowlarr from stack-arr do not match.
			wantOrder: []string{"Sonarr", "Cleaner", "Metrics Exporter", "Calendar"},
		},
		{
			name:  "arr matches stack name so all apps in stack-arr appear",
			query: "arr",
			// arr stack has Prowlarr, Radarr, Sonarr (PostgreSQL has no description -> excluded),
			// plus Calendar in arr-notes (stack name "arr").
			wantOrder: []string{"Calendar", "Prowlarr", "Radarr", "Sonarr"},
		},
		{
			name:  "torrent ranks stack name before description matches, ties by label",
			query: "torrent",
			// torrent stack (stack name = 2): Deluge, qBittorrent, Transmission.
			// Description matches (tier 1): Prowlarr, rTorrent.
			wantOrder: []string{"Deluge", "qBittorrent", "Transmission", "Prowlarr", "rTorrent"},
		},
		{
			name:  "photos strips trailing s so photos matches photo across tiers",
			query: "photos",
			// Gallery (unit photo-viewer = 3), Immich (desc "photo" = 1).
			// Immich Machine Learning has no description and is excluded.
			wantOrder: []string{"Gallery", "Immich"},
		},
		{
			name:      "qbit prefix matches only qBittorrent",
			query:     "qbit",
			wantOrder: []string{"qBittorrent"},
		},
		{
			name:      "AND across tokens requires every token to match the same app",
			query:     "usenet indexer",
			wantOrder: []string{"Prowlarr"},
		},
		{
			name:      "AND across stack name and app description narrows to one app",
			query:     "arr movie",
			wantOrder: []string{"Radarr"},
		},
		{
			name:      "multi-app stack description does not leak to unrelated apps in the stack",
			query:     "music",
			wantOrder: []string{},
		},
		{
			name:      "AND across tokens with no app matching both returns empty",
			query:     "sonarr photos",
			wantOrder: []string{},
		},
		{
			name:      "support services with no description never match",
			query:     "postgresql",
			wantOrder: []string{},
		},
		{
			name:      "trailing s is kept for words shorter than 4 letters",
			query:     "rss",
			wantOrder: []string{"FreshRSS"},
		},
		{
			name:      "service suffix is stripped from unit names",
			query:     "service",
			wantOrder: []string{},
		},
		{
			name:      "ASCII folding matches accented letters in NFC and NFD on single-app stack",
			query:     "CAFE\u0301",
			wantOrder: []string{"FreshRSS"},
		},
		{
			name:  "empty query returns every unique app sorted alphabetically (case-insensitive)",
			query: "",
			wantOrder: []string{
				"Actual Budget", "Calendar", "Cleaner", "Deluge", "FreshRSS",
				"Gallery", "Immich", "Metrics Exporter", "Prowlarr", "qBittorrent",
				"Radarr", "rTorrent", "Sonarr", "Transmission",
			},
		},
		{
			name:  "whitespace-only query acts as empty query",
			query: "   \t  ",
			wantOrder: []string{
				"Actual Budget", "Calendar", "Cleaner", "Deluge", "FreshRSS",
				"Gallery", "Immich", "Metrics Exporter", "Prowlarr", "qBittorrent",
				"Radarr", "rTorrent", "Sonarr", "Transmission",
			},
		},
		{
			name:      "punctuation-only query returns no results",
			query:     "---!!!",
			wantOrder: []string{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := searchIndexes(indexes, nil, tc.query)
			if err != nil {
				t.Fatalf("searchIndexes(%q): %v", tc.query, err)
			}
			gotLabels := make([]string, len(got))
			for i, app := range got {
				gotLabels[i] = app.Label
			}
			if !slices.Equal(gotLabels, tc.wantOrder) {
				t.Fatalf("order for %q = %v, want %v", tc.query, gotLabels, tc.wantOrder)
			}
		})
	}
}

func TestSearchDeduplicatesWithinSameMarketplace(t *testing.T) {
	t.Parallel()
	dup := `{
	  "version": "1.0",
	  "stacks": [
	    {
	      "source": "github:homelab-ngx/stack-arr",
	      "name": "arr",
	      "version": "1.1",
	      "services": [
	        {"unit": "sonarr.service", "label": "Sonarr", "description": "Smart PVR."}
	      ]
	    },
	    {
	      "source": "github:Homelab-NGX/stack-arr/main",
	      "name": "arr-copy",
	      "version": "1.1",
	      "services": [
	        {"unit": "sonarr.service", "label": "Sonarr Copy", "description": "Duplicate."}
	      ]
	    }
	  ]
	}`
	idx, skipped, err := ParseIndex([]byte(dup))
	if err != nil || skipped != 0 {
		t.Fatalf("ParseIndex: skipped=%d err=%v", skipped, err)
	}
	got, err := searchIndexes([]Index{idx}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Label != "Sonarr" || got[0].Stack != "arr" {
		t.Fatalf("got %+v, want single entry Sonarr from arr", got)
	}
}

func TestSearchInstalledSourceNormalizationAndReadability(t *testing.T) {
	t.Parallel()
	svc, ff, st, _ := newTestService(t)
	ctx := context.Background()

	// Refresh default marketplace with fixtureIndexMain.
	ff.set(DefaultSource, []byte(fixtureIndexMain), nil)
	if _, err := svc.Refresh(ctx, 1); err != nil {
		t.Fatalf("refresh default: %v", err)
	}
	// Add a second marketplace that duplicates arr and torrent in other source forms.
	extraSrc := "github:kim/extra-marketplace"
	ff.set(extraSrc, []byte(fixtureIndexExtra), nil)
	if _, err := svc.Add(ctx, extraSrc); err != nil {
		t.Fatalf("add extra: %v", err)
	}

	insertStack := func(name, source string, approved bool) {
		t.Helper()
		err := st.Queries().InsertStack(ctx, store.InsertStackParams{
			Name:     name,
			Source:   source,
			Now:      1000,
			Rev:      "aaaa1111",
			Url:      source,
			Manifest: `{"version":"1.0","name":"` + name + `","nixpkgs":"nixos-unstable"}`,
		})
		if err != nil {
			t.Fatalf("insert stack %s: %v", name, err)
		}
		if approved {
			if _, err := st.Queries().ApproveStackFetched(ctx, store.ApproveStackFetchedParams{
				Now:  2000,
				Name: name,
				Rev:  "aaaa1111",
			}); err != nil {
				t.Fatalf("approve stack %s: %v", name, err)
			}
		}
	}

	// 1. Approved stack with github: ref stripped and mixed case.
	insertStack("my-arr", "github:Homelab-NGX/Stack-Arr/main", true)
	// 2. Unapproved ("added") stack with git+https://github.com/o/r.git.
	insertStack("immich", "git+https://github.com/homelab-ngx/stack-immich.git", false)
	// 3. Approved stack with git+https://github.com/o/r?ref=v1 (no .git) and uppercase host.
	insertStack("dl", "git+https://GITHUB.COM/Homelab-NGX/stack-torrent?ref=v1", true)
	// 4. Approved stack with case-only difference on github:.
	insertStack("budget", "github:HOMELAB-NGX/STACK-ACTUAL", true)

	results, err := svc.Search(ctx, "")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	byLabel := make(map[string]MarketplaceSearchApp, len(results))
	for _, r := range results {
		byLabel[r.Label] = r
	}

	// Support services without descriptions must never appear.
	for _, excluded := range []string{"PostgreSQL", "Immich Machine Learning"} {
		if _, found := byLabel[excluded]; found {
			t.Errorf("support service %q appeared as an app", excluded)
		}
	}

	// Duplicate stacks from extra marketplace must not appear.
	for _, r := range results {
		if r.Stack == "arr-duplicate" || r.Stack == "torrent-duplicate" {
			t.Errorf("duplicate stack %q appeared in results", r.Stack)
		}
	}

	// Check installed / added matching across source forms, propagated to each app in the stack.
	wantInstalled := map[string]*MarketplaceInstalledStack{
		"Sonarr":        {Name: "my-arr", Approved: true},
		"Radarr":        {Name: "my-arr", Approved: true},
		"Prowlarr":      {Name: "my-arr", Approved: true},
		"Immich":        {Name: "immich", Approved: false},
		"qBittorrent":   {Name: "dl", Approved: true},
		"Transmission":  {Name: "dl", Approved: true},
		"Deluge":        {Name: "dl", Approved: true},
		"Actual Budget": {Name: "budget", Approved: true},
		"FreshRSS":      nil,
		"rTorrent":      nil,
		"Gallery":       nil,
	}
	for label, want := range wantInstalled {
		got, ok := byLabel[label]
		if !ok {
			t.Fatalf("missing app %q in results", label)
		}
		if want == nil {
			if got.Installed != nil {
				t.Errorf("%s: Installed = %+v, want nil", label, got.Installed)
			}
		} else if got.Installed == nil || *got.Installed != *want {
			t.Errorf("%s: Installed = %+v, want %+v", label, got.Installed, want)
		}
	}

	// Check stack_apps counts (excluding undescribed support services).
	if byLabel["Sonarr"].StackApps != 3 || byLabel["Sonarr"].Stack != "arr" {
		t.Errorf("Sonarr stack = %q stack_apps = %d, want arr 3", byLabel["Sonarr"].Stack, byLabel["Sonarr"].StackApps)
	}
	if byLabel["Immich"].StackApps != 1 || byLabel["Actual Budget"].StackApps != 1 {
		t.Errorf("single-app stack_apps: Immich=%d Actual=%d, want 1 1", byLabel["Immich"].StackApps, byLabel["Actual Budget"].StackApps)
	}

	// Check owner derivation.
	if byLabel["Sonarr"].Owner != "homelab-ngx" {
		t.Errorf("Sonarr owner = %q, want homelab-ngx", byLabel["Sonarr"].Owner)
	}
	if byLabel["rTorrent"].Owner != "kim" {
		t.Errorf("rTorrent owner = %q, want kim", byLabel["rTorrent"].Owner)
	}
	if byLabel["FreshRSS"].Owner != "codeberg.org" {
		t.Errorf("FreshRSS owner = %q, want codeberg.org", byLabel["FreshRSS"].Owner)
	}

	// Check manifest version and readability: 1.0, 1.1, 1.9 readable; 2.0 not readable.
	for _, tc := range []struct {
		label    string
		version  string
		readable bool
	}{
		{"FreshRSS", "1.0", true},
		{"Sonarr", "1.1", true},
		{"Gallery", "1.9", true},
		{"rTorrent", "2.0", false},
	} {
		got := byLabel[tc.label]
		if got.Version != tc.version || got.Readable != tc.readable {
			t.Errorf("%s: version=%q readable=%v, want %q %v", tc.label, got.Version, got.Readable, tc.version, tc.readable)
		}
	}
}

func TestSearchRejectsOverlongQuery(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newTestService(t)
	_, err := svc.Search(context.Background(), strings.Repeat("a", MaxSearchQuery+1))
	wantProblem(t, err, http.StatusBadRequest, "invalid_query")
}

func TestSearchStartsBackgroundRefreshForDueNeverFetchedMarketplace(t *testing.T) {
	t.Parallel()
	svc, ff, _, now := newTestService(t)
	ctx := context.Background()

	// Seeded default has fetched_at=0 and next_try=0 (due now).
	ff.set(DefaultSource, []byte(sampleIndex), nil)

	res, err := svc.Search(ctx, "")
	if err != nil {
		t.Fatalf("first Search: %v", err)
	}
	// First search returns cached results immediately (empty) while background
	// refresh runs.
	if len(res) != 0 {
		t.Fatalf("first Search len = %d, want 0 before refresh completes", len(res))
	}

	// Wait for the background refresh to finish.
	svc.bgWG.Wait()

	if ff.callCount(DefaultSource) != 1 {
		t.Fatalf("fetch calls = %d, want 1", ff.callCount(DefaultSource))
	}
	res, err = svc.Search(ctx, "sonarr")
	if err != nil {
		t.Fatalf("second Search: %v", err)
	}
	if len(res) != 1 || res[0].Label != "Sonarr" || res[0].Stack != "arr" {
		t.Fatalf("second Search = %+v, want Sonarr from arr", res)
	}

	// Even after refreshInterval passes, a search does NOT background-refresh an
	// already-fetched marketplace (the ticker handles periodic refreshes).
	*now = now.Add(refreshInterval + time.Minute)
	if _, err := svc.Search(ctx, ""); err != nil {
		t.Fatalf("third Search: %v", err)
	}
	svc.bgWG.Wait()
	if ff.callCount(DefaultSource) != 1 {
		t.Fatalf("fetch calls after already fetched = %d, want 1", ff.callCount(DefaultSource))
	}
}

func TestSearchSkipsBackgroundRefreshWhenNextTryInFuture(t *testing.T) {
	t.Parallel()
	svc, ff, _, now := newTestService(t)
	ctx := context.Background()

	// Align fake clock with the migration's added_at so the first failure enters
	// the 5-minute fast-retry window.
	*now = time.Now().UTC()

	// First attempt fails -> sets next_try = now + 5m, fetched_at stays 0.
	if _, err := svc.Refresh(ctx, 1); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if ff.callCount(DefaultSource) != 1 {
		t.Fatalf("calls = %d, want 1", ff.callCount(DefaultSource))
	}

	// Searching before next_try does NOT trigger a refresh.
	*now = now.Add(2 * time.Minute)
	ff.set(DefaultSource, []byte(sampleIndex), nil)
	if _, err := svc.Search(ctx, ""); err != nil {
		t.Fatalf("Search before next_try: %v", err)
	}
	svc.bgWG.Wait()
	if ff.callCount(DefaultSource) != 1 {
		t.Fatalf("calls before next_try = %d, want 1", ff.callCount(DefaultSource))
	}

	// Once next_try passes, Search triggers the background refresh.
	*now = now.Add(4 * time.Minute)
	if _, err := svc.Search(ctx, ""); err != nil {
		t.Fatalf("Search after next_try: %v", err)
	}
	svc.bgWG.Wait()
	if ff.callCount(DefaultSource) != 2 {
		t.Fatalf("calls after next_try = %d, want 2", ff.callCount(DefaultSource))
	}
}

type fakeIcons struct {
	mu    sync.Mutex
	icons map[string]stacks.Icon
	err   map[string]error
}

func (f *fakeIcons) SlugIcon(slug string) (stacks.Icon, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err, ok := f.err[slug]; ok {
		return stacks.Icon{}, err
	}
	if ic, ok := f.icons[slug]; ok {
		return ic, nil
	}
	return stacks.Icon{}, httpx.NotFound("no_icon", "%q is not in the dashboard-icons set", slug)
}

func TestHTTPMarketplacesSearchAndIcon(t *testing.T) {
	t.Parallel()
	svc, ff, _, _ := newTestService(t)
	ff.set(DefaultSource, []byte(sampleIndex), nil)
	if _, err := svc.Refresh(context.Background(), 1); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	const testSVG = `<svg xmlns="http://www.w3.org/2000/svg"/>`
	const testPNG = "\x89PNG\r\n\x1a\n"
	svc.SetIcons(&fakeIcons{
		icons: map[string]stacks.Icon{
			"sonarr": {Type: "image/svg+xml", Data: []byte(testSVG)},
			"immich": {Type: "image/png", Data: []byte(testPNG)},
		},
		err: map[string]error{
			"broken": httpx.BadGateway("icon_fetch_failed", "upstream 500"),
		},
	})

	opMux, stackMux := http.NewServeMux(), http.NewServeMux()
	apis := httpx.APIs{
		Operator: httpx.NewAPI(opMux, "test", "1"),
		Stack:    httpx.NewAPI(stackMux, "test-stack", "1"),
	}
	NewHTTP(svc).Register(apis)

	// Search works on both operator and stack (ScopeRead) APIs.
	for name, h := range map[string]http.Handler{"operator": opMux, "stack": stackMux} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/marketplaces-search?q=sonarr", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s GET /marketplaces-search: %d %s", name, w.Code, w.Body.String())
		}
		var out []MarketplaceSearchApp
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s decode: %v", name, err)
		}
		if len(out) != 1 || out[0].Label != "Sonarr" || out[0].Unit != "sonarr.service" || out[0].Stack != "arr" {
			t.Fatalf("%s search = %+v", name, out)
		}
	}

	// Overlong query returns 400 invalid_query.
	w := httptest.NewRecorder()
	opMux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/marketplaces-search?q="+strings.Repeat("x", MaxSearchQuery+1), nil))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"invalid_query"`) {
		t.Fatalf("overlong query = %d %s", w.Code, w.Body.String())
	}

	// SVG icon carries Content-Security-Policy and cache headers, and is on ScopeRead.
	for name, h := range map[string]http.Handler{"operator": opMux, "stack": stackMux} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/marketplaces-icon/sonarr", nil))
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/svg+xml" || w.Body.String() != testSVG {
			t.Fatalf("%s svg icon = %d %q %q", name, w.Code, w.Header().Get("Content-Type"), w.Body.String())
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "private, max-age=86400" || w.Header().Get("Content-Security-Policy") != svgCSP {
			t.Fatalf("%s svg headers = %v", name, w.Header())
		}
	}

	// PNG icon has no CSP.
	w = httptest.NewRecorder()
	opMux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/marketplaces-icon/immich", nil))
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || w.Body.String() != testPNG || w.Header().Get("Content-Security-Policy") != "" {
		t.Fatalf("png icon = %d %v %q", w.Code, w.Header(), w.Body.String())
	}

	// Missing slug and invalid slug both answer 404 no_icon.
	for _, slug := range []string{"missing", "Not_A_Slug"} {
		w := httptest.NewRecorder()
		opMux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/marketplaces-icon/"+slug, nil))
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":"no_icon"`) {
			t.Fatalf("slug %q = %d %s, want 404 no_icon", slug, w.Code, w.Body.String())
		}
	}

	// Upstream icon failure propagates 502 icon_fetch_failed.
	w = httptest.NewRecorder()
	opMux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/marketplaces-icon/broken", nil))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"code":"icon_fetch_failed"`) {
		t.Fatalf("broken slug = %d %s, want 502 icon_fetch_failed", w.Code, w.Body.String())
	}
}
