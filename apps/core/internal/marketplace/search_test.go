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
		name        string
		query       string
		wantOrder   []string
		wantMatched map[string][]string // stack name -> matched service units
	}{
		{
			name:  "sonarr ranks tier 3 (label/name) before tier 2 (unit) before tier 1 (description)",
			query: "sonarr",
			// arr (label Sonarr = 3), sonarr-helper (stack name = 3, tie by name after arr),
			// media-tools (unit sonarr-exporter = 2), arr-notes (stack desc = 1).
			wantOrder: []string{"arr", "sonarr-helper", "media-tools", "arr-notes"},
			wantMatched: map[string][]string{
				"arr":           {"sonarr.service"},
				"sonarr-helper": {"sonarr-cleaner.service"},
				"media-tools":   {"sonarr-exporter.service"},
				"arr-notes":     {}, // matched only by stack description
			},
		},
		{
			name:  "torrent ranks stack name before description matches, ties by name",
			query: "torrent",
			// torrent (stack name = 3), arr (prowlarr desc = 1), rtorrent (desc = 1).
			wantOrder: []string{"torrent", "arr", "rtorrent"},
			wantMatched: map[string][]string{
				"torrent":  {}, // stack name matched; services say BitTorrent (not prefix "torrent")
				"arr":      {"prowlarr.service"},
				"rtorrent": {"rtorrent.service"},
			},
		},
		{
			name:  "photos strips trailing s so photos matches photo across tiers",
			query: "photos",
			// photos-lite (stack name "photos"->photo = 3), immich (desc "photo" = 1).
			wantOrder: []string{"photos-lite", "immich"},
			wantMatched: map[string][]string{
				"photos-lite": {"photo-viewer.service"},
				"immich":      {"immich-server.service"},
			},
		},
		{
			name:      "qbit prefix matches qBittorrent label and marks only qbittorrent service",
			query:     "qbit",
			wantOrder: []string{"torrent"},
			wantMatched: map[string][]string{
				"torrent": {"qbittorrent.service"},
			},
		},
		{
			name:      "AND across tokens requires every token to match the same stack",
			query:     "usenet indexer",
			wantOrder: []string{"arr"},
			wantMatched: map[string][]string{
				"arr": {"radarr.service", "prowlarr.service"},
			},
		},
		{
			name:      "AND across tokens with no stack matching both returns empty",
			query:     "sonarr photos",
			wantOrder: []string{},
		},
		{
			name:      "trailing s is kept for words shorter than 4 letters",
			query:     "rss",
			wantOrder: []string{"freshrss"},
			wantMatched: map[string][]string{
				"freshrss": {"freshrss.service"},
			},
		},
		{
			name:      "service suffix is stripped from unit names",
			query:     "service",
			wantOrder: []string{},
		},
		{
			name:      "ASCII folding matches accented letters in NFC and NFD",
			query:     "CAFE\u0301",
			wantOrder: []string{"freshrss"},
			wantMatched: map[string][]string{
				"freshrss": {},
			},
		},
		{
			name:  "empty query returns every unique stack sorted by name",
			query: "",
			wantOrder: []string{
				"actual", "arr", "arr-notes", "freshrss", "immich",
				"media-tools", "photos-lite", "rtorrent", "sonarr-helper", "torrent",
			},
		},
		{
			name:  "whitespace-only query acts as empty query",
			query: "   \t  ",
			wantOrder: []string{
				"actual", "arr", "arr-notes", "freshrss", "immich",
				"media-tools", "photos-lite", "rtorrent", "sonarr-helper", "torrent",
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
			gotNames := make([]string, len(got))
			for i, st := range got {
				gotNames[i] = st.Name
			}
			if !slices.Equal(gotNames, tc.wantOrder) {
				t.Fatalf("order for %q = %v, want %v", tc.query, gotNames, tc.wantOrder)
			}
			for _, st := range got {
				if tc.query == "" || strings.TrimSpace(tc.query) == "" {
					for _, svc := range st.Services {
						if svc.Matched {
							t.Errorf("empty query marked %s/%s as matched", st.Name, svc.Unit)
						}
					}
					continue
				}
				wantUnits, ok := tc.wantMatched[st.Name]
				if !ok {
					continue
				}
				gotUnits := make([]string, 0)
				for _, svc := range st.Services {
					if svc.Matched {
						gotUnits = append(gotUnits, svc.Unit)
					}
				}
				if !slices.Equal(gotUnits, wantUnits) {
					t.Errorf("%s matched services = %v, want %v", st.Name, gotUnits, wantUnits)
				}
			}
		})
	}
}

func TestSearchDeduplicatesWithinSameMarketplace(t *testing.T) {
	t.Parallel()
	dup := `{
	  "version": "1.0",
	  "stacks": [
	    {"source": "github:homelab-ngx/stack-arr", "name": "arr", "version": "1.1"},
	    {"source": "github:Homelab-NGX/stack-arr/main", "name": "arr-copy", "version": "1.1"}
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
	if len(got) != 1 || got[0].Name != "arr" {
		t.Fatalf("got %+v, want single entry named arr", got)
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

	byName := make(map[string]MarketplaceSearchStack, len(results))
	for _, r := range results {
		byName[r.Name] = r
	}

	// Duplicate sources from extra marketplace must not appear.
	if _, dup := byName["arr-duplicate"]; dup {
		t.Errorf("arr-duplicate appeared despite same source as arr")
	}
	if _, dup := byName["torrent-duplicate"]; dup {
		t.Errorf("torrent-duplicate appeared despite same source as torrent")
	}

	// Check installed / added matching across source forms.
	wantInstalled := map[string]*MarketplaceInstalledStack{
		"arr":         {Name: "my-arr", Approved: true},
		"immich":      {Name: "immich", Approved: false},
		"torrent":     {Name: "dl", Approved: true},
		"actual":      {Name: "budget", Approved: true},
		"freshrss":    nil,
		"rtorrent":    nil,
		"photos-lite": nil,
	}
	for name, want := range wantInstalled {
		got, ok := byName[name]
		if !ok {
			t.Fatalf("missing stack %q in results", name)
		}
		if want == nil {
			if got.Installed != nil {
				t.Errorf("%s: Installed = %+v, want nil", name, got.Installed)
			}
		} else if got.Installed == nil || *got.Installed != *want {
			t.Errorf("%s: Installed = %+v, want %+v", name, got.Installed, want)
		}
	}

	// Check owner derivation.
	if byName["arr"].Owner != "homelab-ngx" {
		t.Errorf("arr owner = %q, want homelab-ngx", byName["arr"].Owner)
	}
	if byName["rtorrent"].Owner != "kim" {
		t.Errorf("rtorrent owner = %q, want kim", byName["rtorrent"].Owner)
	}
	if byName["freshrss"].Owner != "codeberg.org" {
		t.Errorf("freshrss owner = %q, want codeberg.org", byName["freshrss"].Owner)
	}

	// Check manifest version and readability: 1.0, 1.1, 1.9 readable; 2.0 not readable.
	for _, tc := range []struct {
		name     string
		version  string
		readable bool
	}{
		{"freshrss", "1.0", true},
		{"arr", "1.1", true},
		{"photos-lite", "1.9", true},
		{"rtorrent", "2.0", false},
	} {
		got := byName[tc.name]
		if got.Version != tc.version || got.Readable != tc.readable {
			t.Errorf("%s: version=%q readable=%v, want %q %v", tc.name, got.Version, got.Readable, tc.version, tc.readable)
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
	if len(res) != 1 || res[0].Name != "arr" {
		t.Fatalf("second Search = %+v, want arr", res)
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
		var out []MarketplaceSearchStack
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s decode: %v", name, err)
		}
		if len(out) != 1 || out[0].Name != "arr" || len(out[0].Services) != 1 || !out[0].Services[0].Matched {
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
