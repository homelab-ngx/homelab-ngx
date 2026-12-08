package marketplace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/source"
	"homelab-ngx.com/core/internal/stacks"
)

// listed is one stack of a test marketplace: its repo, and the manifest
// the repo holds or the problem reading it gave.
type listed struct {
	src      string
	featured bool
	manifest string       // "" no listing
	problem  StackProblem // "" none
}

// cacheOf is the cache a refresh would make of entries.
func cacheOf(t *testing.T, entries ...listed) cache {
	t.Helper()
	c := cache{Commit: "m1", Rules: listingRules}
	for _, e := range entries {
		s := cachedStack{Source: stored(e.src), Featured: e.featured, Commit: "c1", Problem: e.problem}
		if e.problem != "" {
			s.ProblemDetail = "detail of " + string(e.problem)
		}
		if e.manifest != "" {
			s.Listing = mustListing(t, e.manifest)
		}
		c.Stacks = append(c.Stacks, s)
	}
	return c
}

// serve makes ff hold the marketplace index of entries at src, and each
// entry's manifest.
func serve(ff *fakeFiles, src string, entries ...listed) {
	raw := make([]string, len(entries))
	for i, e := range entries {
		raw[i] = fmt.Sprintf(`{"source":%q,"featured":%v}`, e.src, e.featured)
		ff.put(e.src, "c1", stacks.ManifestFile, e.manifest)
	}
	ff.put(src, "m1", IndexFile, indexOf(raw...))
}

// manifestOf is a 1.1 manifest named name with the raw services.
func manifestOf(name, description, services string) string {
	return fmt.Sprintf(`{"version":"1.1","name":%q,"description":%q,"nixpkgs":"nixos-unstable","services":[%s]}`, name, description, services)
}

var fixtureMain = []listed{
	{src: "github:homelab-ngx/stack-actual", manifest: manifestOf("actual", "Actual Budget, a local-first personal finance app.",
		`{"unit":"actual.service","label":"Actual Budget","description":"A local-first personal finance app.","upstream":"https://actualbudget.org","icon":"actual-budget"}`)},
	{src: "github:homelab-ngx/stack-arr", manifest: manifestOf("arr", "The arr apps for TV, films and music, with Usenet and indexers.", `
		{"unit":"sonarr.service","label":"Sonarr","description":"Smart PVR for newsgroup and bittorrent users.","upstream":"https://sonarr.tv","icon":"sonarr"},
		{"unit":"radarr.service","label":"Radarr","description":"Movie organizer and manager for Usenet and BitTorrent users.","upstream":"https://radarr.video","icon":"radarr"},
		{"unit":"prowlarr.service","label":"Prowlarr","description":"Indexer manager and proxy for torrent trackers and Usenet.","upstream":"https://prowlarr.com","icon":"prowlarr"},
		{"unit":"postgresql.service","label":"PostgreSQL","upstream":"https://www.postgresql.org","icon":"postgresql"}`)},
	{src: "github:homelab-ngx/stack-immich", manifest: manifestOf("immich", "Immich, the self-hosted photo and video library.", `
		{"unit":"immich-server.service","label":"Immich","description":"High performance self-hosted photo and video management solution.","upstream":"https://immich.app","icon":"immich"},
		{"unit":"immich-machine-learning.service","label":"Immich Machine Learning","upstream":"https://immich.app","icon":"immich"}`)},
	{src: "github:homelab-ngx/stack-torrent", manifest: manifestOf("torrent", "qBittorrent, Transmission and Deluge behind one WireGuard tunnel.", `
		{"unit":"qbittorrent.service","label":"qBittorrent","description":"Free and reliable P2P BitTorrent client.","icon":"qbittorrent"},
		{"unit":"transmission.service","label":"Transmission","description":"Fast, easy and free BitTorrent client.","icon":"transmission"},
		{"unit":"deluge.service","label":"Deluge","description":"Lightweight, cross-platform BitTorrent client.","icon":"deluge"}`)},
	{src: "github:kim/stack-sonarr-helper", manifest: manifestOf("sonarr-helper", "Companion tool for Sonarr and Radarr.",
		`{"unit":"sonarr-cleaner.service","label":"Cleaner","description":"Cleans up finished imports from Sonarr."}`)},
	{src: "github:kim/stack-rtorrent", manifest: manifestOf("rtorrent", "rTorrent client for torrent downloads.",
		`{"unit":"rtorrent.service","label":"rTorrent","description":"Text-based ncurses torrent client."}`)},
	{src: "git+https://codeberg.org/kim/stack-rss", manifest: strings.Replace(manifestOf("freshrss", "Self-hosted RSS feed aggregator and café reader.",
		`{"unit":"freshrss.service","label":"FreshRSS","description":"Free, self-hostable RSS aggregator."}`), `"1.1"`, `"1.0"`, 1)},
	{src: "github:kim/stack-photo-gallery", manifest: manifestOf("photos-lite", "Minimal photo viewer.",
		`{"unit":"photo-viewer.service","label":"Gallery","description":"Browse family albums."}`)},
}

var fixtureExtra = []listed{
	// Two repos the main marketplace lists, in other forms: dropped.
	{src: "git+https://github.com/Homelab-NGX/Stack-Arr.git?ref=main", manifest: manifestOf("arr-duplicate", "Duplicate of stack-arr.", "")},
	{src: "github:homelab-ngx/stack-torrent/dev", manifest: manifestOf("torrent-duplicate", "Duplicate of stack-torrent.", "")},
	{src: "github:kim/stack-sonarr-unit", manifest: manifestOf("media-tools", "Auxiliary media tools.",
		`{"unit":"sonarr-exporter.service","label":"Metrics Exporter","description":"Exports library metrics."}`)},
	{src: "github:kim/stack-sonarr-desc", manifest: manifestOf("arr-notes", "Tracks release calendars for Sonarr.",
		`{"unit":"calendar.service","label":"Calendar","description":"Shows upcoming episodes."}`)},
}

func labels(res []MarketplaceSearchApp) []string {
	out := make([]string, len(res))
	for i, r := range res {
		out[i] = r.Label
	}
	return out
}

func TestSearchRanking(t *testing.T) {
	t.Parallel()
	caches := []cache{cacheOf(t, fixtureMain...), cacheOf(t, fixtureExtra...)}
	every := []string{
		"Actual Budget", "Calendar", "Cleaner", "Deluge", "FreshRSS",
		"Gallery", "Immich", "Metrics Exporter", "Prowlarr", "qBittorrent",
		"Radarr", "rTorrent", "Sonarr", "Transmission",
	}

	tests := []struct {
		name  string
		query string
		want  []string // labels in order
	}{
		{
			name:  "label (4) before unit (3) before description (1)",
			query: "sonarr",
			// Sonarr (label), Cleaner and Metrics Exporter (unit, by label),
			// Calendar (a single-app stack's description).
			want: []string{"Sonarr", "Cleaner", "Metrics Exporter", "Calendar"},
		},
		{
			name:  "a stack name matches every app of the stack",
			query: "arr",
			want:  []string{"Calendar", "Prowlarr", "Radarr", "Sonarr"},
		},
		{
			name:  "stack name before description, ties by label",
			query: "torrent",
			want:  []string{"Deluge", "qBittorrent", "Transmission", "Prowlarr", "rTorrent"},
		},
		{name: "a trailing s is dropped across tiers", query: "photos", want: []string{"Gallery", "Immich"}},
		{name: "a prefix", query: "qbit", want: []string{"qBittorrent"}},
		{name: "every token on one app", query: "usenet indexer", want: []string{"Prowlarr"}},
		{name: "stack name and app description", query: "arr movie", want: []string{"Radarr"}},
		{name: "a multi-app stack's description is not its apps'", query: "music", want: []string{}},
		{name: "no app has both tokens", query: "sonarr photos", want: []string{}},
		{name: "a service with no description is no app", query: "postgresql", want: []string{}},
		{name: "a trailing s kept under 4 letters", query: "rss", want: []string{"FreshRSS"}},
		{name: "the .service suffix is not matched", query: "service", want: []string{}},
		{name: "accents fold, NFC and NFD", query: "CAFÉ", want: []string{"FreshRSS"}},
		{name: "repeated tokens count once", query: "sonarr sonarr", want: []string{"Sonarr", "Cleaner", "Metrics Exporter", "Calendar"}},
		{name: "empty lists every app by label", query: "", want: every},
		{name: "whitespace is empty", query: "   \t  ", want: every},
		{name: "punctuation only finds nothing", query: "---!!!", want: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := searchCaches(caches, nil, tt.query)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(labels(got), tt.want) {
				t.Errorf("search %q = %v, want %v", tt.query, labels(got), tt.want)
			}
		})
	}
}

func TestTokenize(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][]string{
		"":                        nil,
		"Sonarr, Radarr & Lidarr": {"sonarr", "radarr", "lidarr"},
		"photos bus rss":          {"photo", "bus", "rss"},
		"Ærøskøbing Straße":       {"aeroskobing", "strasse"},
		"immich-server.service":   {"immich", "server", "service"},
		"日本語 app":                 {"日本語", "app"},
	} {
		if got := tokenize(in); !slices.Equal(got, want) {
			t.Errorf("tokenize(%q) = %q, want %q", in, got, want)
		}
	}
}

func hashName(url string) string {
	sum := sha256.Sum256([]byte(url))
	return "url." + hex.EncodeToString(sum[:])
}

const (
	wikiManifest = `{"version":"1.0","name":"wiki","nixpkgs":"nixos-unstable",
		"services":[{"unit":"wiki.service","label":"Wiki","description":"Notes."}]}`
	extraManifest = `{"version":"1.0","name":"extra","nixpkgs":"nixos-unstable",
		"services":[{"unit":"extra.service","label":"Extra","description":"Works with Sonarr."}]}`
)

func TestSearchCaches(t *testing.T) {
	t.Parallel()
	caches := []cache{
		cacheOf(t,
			listed{src: srcArr, manifest: arrManifest},
			listed{src: srcJellyfin, featured: true, manifest: jellyfinManifest},
			listed{src: srcPlain, manifest: plainManifest},
			listed{src: srcBad, problem: ProblemInvalidManifest},
			listed{src: "github:kim/stack-wiki", manifest: wikiManifest, problem: ProblemFetchFailed},
			listed{src: "github:kim/stack-unread"},
		),
		cacheOf(t,
			listed{src: "github:KIM/Stack-Arr/dev", featured: true, manifest: plainManifest},
			listed{src: "github:kim/stack-extra", featured: true, manifest: extraManifest},
		),
	}
	installed := source.Counts{}
	for _, s := range []string{"github:kim/stack-arr/main", "https://github.com/Kim/stack-arr", "github:kim/stack-bad", "github:kim/other"} {
		src, err := source.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		installed.Add(src)
	}

	all, err := searchCaches(caches, installed, "")
	if err != nil {
		t.Fatal(err)
	}
	// Featured first; the stack not read yet and the second listing of
	// arr are not shown.
	want := []string{"Extra", "Jellyfin", "kim/stack-bad", "plain", "Radarr", "Sonarr", "Wiki"}
	if !slices.Equal(labels(all), want) {
		t.Fatalf("labels = %v, want %v", labels(all), want)
	}
	by := map[string]MarketplaceSearchApp{}
	for _, r := range all {
		by[r.Label] = r
	}

	// Each app of a multi-app stack is its own result.
	arr := mustListing(t, arrManifest)
	wantSonarr := MarketplaceSearchApp{
		Unit: "sonarr.service", Label: "Sonarr", Description: "Series.",
		Icon:   hashName("https://example.org/sonarr.svg"),
		Source: srcArr, SourceParts: source.PartsOf(srcArr),
		Stack: "arr", StackApps: 2, Version: "1.0", Installed: 2,
	}
	if !reflect.DeepEqual(by["Sonarr"], wantSonarr) {
		t.Errorf("Sonarr =\n%+v\nwant\n%+v", by["Sonarr"], wantSonarr)
	}
	if r := by["Radarr"]; r.Unit != "radarr.service" || r.Icon != arr.Apps[1].Icon || r.Stack != "arr" || r.StackApps != 2 || r.Installed != 2 {
		t.Errorf("Radarr = %+v", r)
	}

	// A stack with no apps is one result, with no unit.
	plain := mustListing(t, plainManifest)
	wantPlain := MarketplaceSearchApp{
		Label: "plain", Description: "No apps here.", Icon: plain.Icon,
		Source: srcPlain, SourceParts: source.PartsOf(srcPlain),
		Stack: "plain", Version: "1.0",
	}
	if !reflect.DeepEqual(by["plain"], wantPlain) {
		t.Errorf("plain =\n%+v\nwant\n%+v", by["plain"], wantPlain)
	}

	// A stack with only a problem is one result named by its repo.
	wantBad := MarketplaceSearchApp{
		Label:  "kim/stack-bad",
		Source: srcBad, SourceParts: source.PartsOf(srcBad),
		Problem: ProblemInvalidManifest, ProblemDetail: "detail of invalid_manifest",
		Installed: 1,
	}
	if !reflect.DeepEqual(by["kim/stack-bad"], wantBad) {
		t.Errorf("bad =\n%+v\nwant\n%+v", by["kim/stack-bad"], wantBad)
	}

	// A stack whose fetch failed keeps its apps, with the problem.
	if r := by["Wiki"]; r.Unit != "wiki.service" || r.Problem != ProblemFetchFailed || r.ProblemDetail == "" || r.Stack != "wiki" {
		t.Errorf("Wiki = %+v", r)
	}
	if r := by["Jellyfin"]; !r.Featured || r.Icon != "jellyfin" || r.Installed != 0 {
		t.Errorf("Jellyfin = %+v", r)
	}

	for _, tt := range []struct {
		query string
		want  []string
	}{
		// A featured stack's weaker match still comes first.
		{"sonarr", []string{"Extra", "Sonarr"}},
		// A problem stack is found by its repo's name.
		{"bad", []string{"kim/stack-bad"}},
		{"stack", []string{"kim/stack-bad"}},
		// A stack with no apps is found by its name and description.
		{"plain", []string{"plain"}},
		{"apps here", []string{"plain"}},
	} {
		got, err := searchCaches(caches, installed, tt.query)
		if err != nil || !slices.Equal(labels(got), tt.want) {
			t.Errorf("search %q = %v, %v; want %v", tt.query, labels(got), err, tt.want)
		}
	}
}

func TestSearchInstalledAcrossSourceForms(t *testing.T) {
	t.Parallel()
	svc, ff, _, _ := newTestService(t)
	ctx := context.Background()

	serve(ff, DefaultSource, fixtureMain...)
	if _, err := svc.Refresh(ctx, defaultID(t, svc)); err != nil {
		t.Fatalf("refresh default: %v", err)
	}
	// A second marketplace lists arr and torrent again, in other forms.
	serve(ff, "github:kim/extra-marketplace", fixtureExtra...)
	if _, err := svc.Add(ctx, "github:kim/extra-marketplace"); err != nil {
		t.Fatalf("add extra: %v", err)
	}
	svc.bgWG.Wait()

	// The host's stacks, in other forms of the listed sources. Waiting
	// stacks count like approved ones.
	svc.SetInstalled(fakeInstalled{
		"github:Homelab-NGX/Stack-Arr/main",
		"github:homelab-ngx/stack-arr",
		"git+https://github.com/homelab-ngx/stack-immich.git",
		"git+https://GITHUB.COM/Homelab-NGX/stack-torrent?ref=v1",
		"github:HOMELAB-NGX/STACK-ACTUAL",
	})

	results, err := svc.Search(ctx, "")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	by := map[string]MarketplaceSearchApp{}
	for _, r := range results {
		by[r.Label] = r
		if r.Stack == "arr-duplicate" || r.Stack == "torrent-duplicate" {
			t.Errorf("a stack listed twice appeared again: %+v", r)
		}
	}
	if len(results) != 14 {
		t.Errorf("results = %v, want 14 apps", labels(results))
	}
	for label, want := range map[string]int{
		"Sonarr": 2, "Radarr": 2, "Prowlarr": 2, "Immich": 1, "qBittorrent": 1, "Transmission": 1,
		"Deluge": 1, "Actual Budget": 1, "FreshRSS": 0, "rTorrent": 0, "Gallery": 0, "Calendar": 0,
	} {
		got, ok := by[label]
		if !ok {
			t.Fatalf("no %q in the results", label)
		}
		if got.Installed != want {
			t.Errorf("%s: installed = %d, want %d", label, got.Installed, want)
		}
	}
	if r := by["Sonarr"]; r.StackApps != 3 || r.Stack != "arr" || r.Version != "1.1" || r.SourceParts.Name != "homelab-ngx/stack-arr" {
		t.Errorf("Sonarr = %+v", r)
	}
	if r := by["FreshRSS"]; r.Version != "1.0" || r.SourceParts.Owner != "codeberg.org" {
		t.Errorf("FreshRSS = %+v", r)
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

	// The seeded default has fetched_at=0 and next_try=0: it is due.
	serve(ff, DefaultSource, listed{src: srcArr, manifest: arrManifest})

	res, err := svc.Search(ctx, "")
	if err != nil {
		t.Fatalf("first Search: %v", err)
	}
	if len(res) != 0 {
		t.Fatalf("first Search = %v, want nothing before the refresh", labels(res))
	}
	svc.bgWG.Wait()
	if n := ff.fileCalls(DefaultSource, IndexFile); n != 1 {
		t.Fatalf("index reads = %d, want 1", n)
	}
	res, err = svc.Search(ctx, "sonarr")
	if err != nil || len(res) != 1 || res[0].Label != "Sonarr" || res[0].Stack != "arr" {
		t.Fatalf("second Search = %+v, %v; want Sonarr from arr", res, err)
	}

	// A search does not refresh a fetched marketplace, however old: the
	// ticker does.
	*now = now.Add(refreshInterval + time.Minute)
	if _, err := svc.Search(ctx, ""); err != nil {
		t.Fatalf("third Search: %v", err)
	}
	svc.bgWG.Wait()
	if n := ff.fileCalls(DefaultSource, IndexFile) + ff.headCalls(DefaultSource); n != 1 {
		t.Fatalf("index reads and heads after the fetch = %d, want 1", n)
	}
}

func TestSearchSkipsBackgroundRefreshWhenNextTryInFuture(t *testing.T) {
	t.Parallel()
	svc, ff, _, now := newTestService(t)
	ctx := context.Background()
	id := defaultID(t, svc)

	// Near the migration's added_at, a failure retries in 5 minutes.
	*now = time.Now().UTC()
	if _, err := svc.Refresh(ctx, id); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if n := ff.fileCalls(DefaultSource, IndexFile); n != 1 {
		t.Fatalf("index reads = %d, want 1", n)
	}

	// Before next_try a search does not refresh.
	*now = now.Add(2 * time.Minute)
	serve(ff, DefaultSource)
	if _, err := svc.Search(ctx, ""); err != nil {
		t.Fatal(err)
	}
	svc.bgWG.Wait()
	if n := ff.fileCalls(DefaultSource, IndexFile); n != 1 {
		t.Fatalf("index reads before next_try = %d, want 1", n)
	}

	// After it, a search does.
	*now = now.Add(4 * time.Minute)
	if _, err := svc.Search(ctx, ""); err != nil {
		t.Fatal(err)
	}
	svc.bgWG.Wait()
	if n := ff.fileCalls(DefaultSource, IndexFile); n != 2 {
		t.Fatalf("index reads after next_try = %d, want 2", n)
	}
}

type fakeIcons struct {
	mu    sync.Mutex
	icons map[string]stacks.Icon // by slug or URL
	err   map[string]error
	urls  []string // URLIcon calls
	slugs []string // SlugIcon calls
}

func (f *fakeIcons) get(key string) (stacks.Icon, error) {
	if err, ok := f.err[key]; ok {
		return stacks.Icon{}, err
	}
	if ic, ok := f.icons[key]; ok {
		return ic, nil
	}
	return stacks.Icon{}, httpx.NotFound("no_icon", "no icon %q", key)
}

func (f *fakeIcons) SlugIcon(slug string) (stacks.Icon, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slugs = append(f.slugs, slug)
	return f.get(slug)
}

func (f *fakeIcons) URLIcon(url string) (stacks.Icon, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.urls = append(f.urls, url)
	return f.get(url)
}

func (f *fakeIcons) calls() (slugs, urls []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.slugs), slices.Clone(f.urls)
}

const (
	testSVG  = `<svg xmlns="http://www.w3.org/2000/svg"/>`
	testPNG  = "\x89PNG\r\n\x1a\n"
	sonarrIc = "https://example.org/sonarr.svg"
)

func TestIcon(t *testing.T) {
	t.Parallel()
	svc, ff, _, _ := newTestService(t)
	ctx := context.Background()

	_, err := svc.Icon(ctx, "sonarr")
	wantProblem(t, err, http.StatusNotFound, "no_icon") // no icons wired

	serve(ff, DefaultSource, listed{src: srcArr, manifest: arrManifest}, listed{src: srcJellyfin, manifest: jellyfinManifest})
	if _, err := svc.Refresh(ctx, defaultID(t, svc)); err != nil {
		t.Fatal(err)
	}
	icons := &fakeIcons{icons: map[string]stacks.Icon{
		sonarrIc:   {Type: "image/svg+xml", Data: []byte(testSVG)},
		"jellyfin": {Type: "image/png", Data: []byte(testPNG)},
	}}
	svc.SetIcons(icons)

	// The search result names the https icon by its hash; that name is
	// fetched by its URL.
	res, err := svc.Search(ctx, "sonarr")
	if err != nil || len(res) != 1 || res[0].Icon != hashName(sonarrIc) {
		t.Fatalf("search = %+v, %v; want Sonarr with icon %s", res, err, hashName(sonarrIc))
	}
	ic, err := svc.Icon(ctx, res[0].Icon)
	if err != nil || string(ic.Data) != testSVG {
		t.Fatalf("Icon(%s) = %+v, %v", res[0].Icon, ic, err)
	}
	if _, urls := icons.calls(); !slices.Equal(urls, []string{sonarrIc}) {
		t.Errorf("URLIcon calls = %v, want [%s]", urls, sonarrIc)
	}

	// A hash no listed stack has is no icon, and nothing is fetched.
	for _, name := range []string{hashName("https://example.org/other.svg"), "url.", "url.zz"} {
		_, err = svc.Icon(ctx, name)
		wantProblem(t, err, http.StatusNotFound, "no_icon")
	}
	if _, urls := icons.calls(); len(urls) != 1 {
		t.Errorf("URLIcon calls = %v, want one", urls)
	}

	// A slug goes to the slug cache; a name that is neither does not.
	if ic, err := svc.Icon(ctx, "jellyfin"); err != nil || ic.Type != "image/png" {
		t.Errorf("Icon(jellyfin) = %+v, %v", ic, err)
	}
	for _, name := range []string{"Not_A_Slug", "a.svg", ""} {
		_, err = svc.Icon(ctx, name)
		wantProblem(t, err, http.StatusNotFound, "no_icon")
	}
	if slugs, _ := icons.calls(); !slices.Equal(slugs, []string{"jellyfin"}) {
		t.Errorf("SlugIcon calls = %v, want [jellyfin]", slugs)
	}
}

func TestHTTPMarketplacesSearchAndIcon(t *testing.T) {
	t.Parallel()
	svc, ff, _, _ := newTestService(t)
	serve(ff, DefaultSource, listed{src: srcArr, manifest: arrManifest}, listed{src: srcJellyfin, manifest: jellyfinManifest})
	if _, err := svc.Refresh(context.Background(), defaultID(t, svc)); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	svc.SetIcons(&fakeIcons{
		icons: map[string]stacks.Icon{
			sonarrIc:   {Type: "image/svg+xml", Data: []byte(testSVG)},
			"jellyfin": {Type: "image/png", Data: []byte(testPNG)},
		},
		err: map[string]error{"broken": httpx.BadGateway("icon_fetch_failed", "upstream 500")},
	})

	opMux, stackMux := http.NewServeMux(), http.NewServeMux()
	NewHTTP(svc).Register(httpx.APIs{
		Operator: httpx.NewAPI(opMux, "test", "1"),
		Stack:    httpx.NewAPI(stackMux, "test-stack", "1"),
	})
	get := func(h http.Handler, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	// Search is on both the operator and stack (ScopeRead) APIs.
	for name, h := range map[string]http.Handler{"operator": opMux, "stack": stackMux} {
		w := get(h, "/api/marketplaces-search?q=sonarr")
		var out []MarketplaceSearchApp
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s search: %d %s", name, w.Code, w.Body.String())
		}
		if len(out) != 1 || out[0].Label != "Sonarr" || out[0].Unit != "sonarr.service" || out[0].Stack != "arr" || out[0].Icon != hashName(sonarrIc) {
			t.Fatalf("%s search = %+v", name, out)
		}
	}

	if w := get(opMux, "/api/marketplaces-search?q="+strings.Repeat("x", MaxSearchQuery+1)); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"invalid_query"`) {
		t.Fatalf("overlong query = %d %s", w.Code, w.Body.String())
	}

	// An SVG carries a Content-Security-Policy and the cache headers, on
	// both APIs.
	for name, h := range map[string]http.Handler{"operator": opMux, "stack": stackMux} {
		w := get(h, "/api/marketplaces-icon/"+hashName(sonarrIc))
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/svg+xml" || w.Body.String() != testSVG {
			t.Fatalf("%s svg icon = %d %q %q", name, w.Code, w.Header().Get("Content-Type"), w.Body.String())
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "private, max-age=86400" || w.Header().Get("Content-Security-Policy") != svgCSP {
			t.Fatalf("%s svg headers = %v", name, w.Header())
		}
	}

	// A PNG has no CSP.
	if w := get(opMux, "/api/marketplaces-icon/jellyfin"); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || w.Body.String() != testPNG || w.Header().Get("Content-Security-Policy") != "" {
		t.Fatalf("png icon = %d %v %q", w.Code, w.Header(), w.Body.String())
	}

	for _, name := range []string{"missing", "Not_A_Slug", hashName("https://example.org/x.png")} {
		if w := get(opMux, "/api/marketplaces-icon/"+name); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"code":"no_icon"`) {
			t.Fatalf("icon %q = %d %s, want 404 no_icon", name, w.Code, w.Body.String())
		}
	}
	if w := get(opMux, "/api/marketplaces-icon/broken"); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"code":"icon_fetch_failed"`) {
		t.Fatalf("broken = %d %s, want 502 icon_fetch_failed", w.Code, w.Body.String())
	}
}

// fakeInstalled counts the stacks of the sources it lists.
type fakeInstalled []string

func (f fakeInstalled) SourceCounts(context.Context) (source.Counts, error) {
	out := source.Counts{}
	for _, s := range f {
		src, err := source.Parse(s)
		if err != nil {
			return nil, err
		}
		out.Add(src)
	}
	return out, nil
}
