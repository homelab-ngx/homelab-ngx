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
	"path"
	"reflect"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/source"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/store"
	"homelab-ngx.com/core/internal/store/storetest"
)

// Stack manifests as their repos hold them.
const (
	jellyfinManifest = `{"version":"1.1","name":"jellyfin","description":"A media server.","nixpkgs":"nixos-unstable",
		"services":[{"unit":"jellyfin.service","label":"Jellyfin","description":"Stream your media.","upstream":"https://jellyfin.org"}]}`
	arrManifest = `{"version":"1.0","name":"arr","description":"The arr apps.","nixpkgs":"nixos-unstable",
		"services":[
			{"unit":"sonarr.service","label":"Sonarr","description":"Series.","icon":"https://example.org/sonarr.svg"},
			{"unit":"radarr.service","label":"Radarr","description":"Movies."},
			{"unit":"postgresql.service","label":"Database"}
		]}`
	plainManifest   = `{"version":"1.0","name":"plain","description":"No apps here.","nixpkgs":"nixos-unstable","health":{"units":["web.service"]}}`
	invalidManifest = `{"version":"1.0","name":"bad","nixpkgs":"nixos-unstable","icon":"no good"}`
)

// tooNewManifest declares the minor after the host's and fails a rule the
// host knows, so the host cannot tell whether a newer one would pass.
func tooNewManifest() string {
	return fmt.Sprintf(`{"version":"1.%d","name":"app","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":8080,"from":["127.0.0.1/32"]}]}}`,
		stacks.HostManifestMinor()+1)
}

type fakeFile struct {
	data []byte
	err  error
}

type fakeRepo struct {
	commit  string
	headErr error // fails Head and File: the repo cannot be reached
	fileErr error // fails File only: the fetch of the new commit fails
	files   map[string]fakeFile
}

// fakeFiles is a set of repos keyed by the stored source of the repo's
// root; a file's name is its path in the repo. A repo it does not have
// cannot be reached.
type fakeFiles struct {
	mu    sync.Mutex
	repos map[string]*fakeRepo
	heads map[string]int
	reads map[string]int // source + " " + name
}

func newFakeFiles() *fakeFiles {
	return &fakeFiles{repos: map[string]*fakeRepo{}, heads: map[string]int{}, reads: map[string]int{}}
}

func stored(s string) string {
	src, err := source.Parse(s)
	if err != nil {
		panic(err)
	}
	return src.String()
}

// rootOf is the stored source of the root of src's repo.
func rootOf(src string) string {
	s, err := source.Parse(src)
	if err != nil {
		panic(err)
	}
	return s.Root().String()
}

// repo returns src's repo, made at commit "c0" when it is new. f.mu is held.
func (f *fakeFiles) repo(src string) *fakeRepo {
	r := f.repos[rootOf(src)]
	if r == nil {
		r = &fakeRepo{commit: "c0", files: map[string]fakeFile{}}
		f.repos[rootOf(src)] = r
	}
	return r
}

// put makes src hold name at commit.
func (f *fakeFiles) put(src, commit, name, data string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.repo(src)
	r.commit = commit
	r.files[name] = fakeFile{data: []byte(data)}
}

// putErr makes reading name from src fail with err at commit.
func (f *fakeFiles) putErr(src, commit, name string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.repo(src)
	r.commit = commit
	r.files[name] = fakeFile{err: err}
}

// empty makes src a repo with no files at commit.
func (f *fakeFiles) empty(src, commit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repo(src).commit = commit
}

func (f *fakeFiles) setCommit(src, commit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repo(src).commit = commit
}

// failFiles makes every File of src fail with err (nil heals it); Head
// still answers.
func (f *fakeFiles) failFiles(src string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repo(src).fileErr = err
}

// unreachable makes Head and File of src fail with err (nil heals it).
func (f *fakeFiles) unreachable(src string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repo(src).headErr = err
}

func (f *fakeFiles) headCalls(src string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.heads[stored(src)]
}

func (f *fakeFiles) fileCalls(src, name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[stored(src)+" "+name]
}

var errUnreachable = errors.New("connection refused")

func (f *fakeFiles) Head(_ context.Context, src source.Source) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heads[src.String()]++
	r := f.repos[src.Root().String()]
	switch {
	case r == nil:
		return "", errUnreachable
	case r.headErr != nil:
		return "", r.headErr
	}
	return r.commit, nil
}

func (f *fakeFiles) File(_ context.Context, src source.Source, name string, maxBytes int64) (string, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads[src.String()+" "+name]++
	want := map[string]int64{IndexFile: MaxIndexSize, path.Join(src.Dir(), stacks.ManifestFile): stacks.MaxManifestSize}[name]
	if want == 0 || maxBytes != want {
		return "", nil, fmt.Errorf("unexpected read of %s (max %d)", name, maxBytes)
	}
	r := f.repos[src.Root().String()]
	switch {
	case r == nil:
		return "", nil, errUnreachable
	case r.headErr != nil:
		return "", nil, r.headErr
	case r.fileErr != nil:
		return "", nil, r.fileErr
	}
	file, ok := r.files[name]
	switch {
	case !ok:
		return r.commit, nil, fmt.Errorf("%s has no %s: %w", src.Repo(), name, fs.ErrNotExist)
	case errors.Is(file.err, fs.ErrNotExist), errors.Is(file.err, stacks.ErrFileInvalid):
		return r.commit, nil, file.err
	case file.err != nil:
		return "", nil, file.err
	}
	return r.commit, file.data, nil
}

func newTestService(t *testing.T) (*Service, *fakeFiles, *store.Store, *time.Time) {
	t.Helper()
	st, _ := storetest.Open(t)
	ff := newFakeFiles()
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

// storedCache reads marketplace id's cache from its row.
func storedCache(t *testing.T, st *store.Store, id int64) cache {
	t.Helper()
	row, err := st.Queries().GetMarketplace(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return decodeCache(row.IndexJson)
}

// bySource is c's stacks by stored source.
func bySource(c cache) map[string]cachedStack {
	out := map[string]cachedStack{}
	for _, s := range c.Stacks {
		out[s.Source] = s
	}
	return out
}

func defaultID(t *testing.T, svc *Service) int64 {
	t.Helper()
	list, err := svc.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range list {
		if m.Source == DefaultSource {
			return m.ID
		}
	}
	t.Fatal("no default marketplace")
	return 0
}

func mustListing(t *testing.T, manifest string) *stacks.Listing {
	t.Helper()
	l, err := stacks.ListManifest([]byte(manifest))
	if err != nil {
		t.Fatalf("ListManifest: %v", err)
	}
	return &l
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

	// The default is an ordinary row: it can be removed and added back.
	if err := svc.Remove(ctx, def.ID); err != nil {
		t.Fatalf("remove default: %v", err)
	}
	if list, err = svc.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("after remove: %+v, %v", list, err)
	}
	ff.put(DefaultSource, "m1", IndexFile, indexOf(`{"source":"github:kim/stack-jellyfin"}`))
	ff.put("github:kim/stack-jellyfin", "j1", stacks.ManifestFile, jellyfinManifest)
	readded, err := svc.Add(ctx, DefaultSource)
	if err != nil {
		t.Fatalf("re-add default: %v", err)
	}
	if readded.State != StatePending || readded.Stacks != 0 {
		t.Errorf("re-added = %+v, want pending", readded)
	}
	svc.bgWG.Wait()
	if list, err = svc.List(ctx); err != nil || len(list) != 1 || list[0].State != StateFetched || list[0].Stacks != 1 {
		t.Fatalf("after the background refresh: %+v, %v", list, err)
	}
}

func TestAddReadsOnlyTheIndex(t *testing.T) {
	t.Parallel()
	svc, ff, st, _ := newTestService(t)
	svc.closeBackground() // no refresh after the add
	ctx := context.Background()

	ff.put("github:kim/market", "m1", IndexFile, indexOf(
		`{"source":"github:kim/stack-jellyfin"}`,
		`{"source":"git+ssh://git@example.org/kim/private"}`,
	))
	ff.put("github:kim/stack-jellyfin", "j1", stacks.ManifestFile, jellyfinManifest)

	m, err := svc.Add(ctx, "https://github.com/kim/market")
	if err != nil {
		t.Fatal(err)
	}
	if m.Source != "github:kim/market" || m.Name != "kim/market" || m.State != StatePending ||
		m.Stacks != 0 || m.Skipped != 0 || m.FetchedAt != nil || m.Error != "" {
		t.Errorf("added = %+v, want pending github:kim/market", m)
	}
	if n := ff.fileCalls("github:kim/market", IndexFile); n != 1 {
		t.Errorf("index reads = %d, want 1", n)
	}
	if n := ff.fileCalls("github:kim/stack-jellyfin", stacks.ManifestFile) + ff.headCalls("github:kim/stack-jellyfin"); n != 0 {
		t.Errorf("stack reads = %d, want 0", n)
	}
	if c := storedCache(t, st, m.ID); c.Commit != "" || len(c.Stacks) != 0 {
		t.Errorf("cache after add = %+v, want none", c)
	}
}

func TestAddRefusals(t *testing.T) {
	t.Parallel()
	svc, ff, _, _ := newTestService(t)
	svc.closeBackground()
	ctx := context.Background()

	for _, tt := range []struct {
		name, given string
		setup       func()
		status      int
		code        string
	}{
		{name: "plain http", given: "http://git.example.org/kim/marketplace", status: http.StatusBadRequest, code: "invalid_source"},
		{name: "empty", given: "", status: http.StatusBadRequest, code: "invalid_source"},
		{name: "the default as a pasted page", given: "https://github.com/Homelab-NGX/marketplace", status: http.StatusConflict, code: "marketplace_exists"},
		{name: "ssh", given: "git@example.org:kim/marketplace.git", status: http.StatusUnprocessableEntity, code: "not_public"},
		{name: "local", given: "/srv/marketplace", status: http.StatusUnprocessableEntity, code: "not_public"},
		{name: "a folder", given: "github:kim/market?dir=stacks", status: http.StatusBadRequest, code: "invalid_source"},
		{name: "a folder's page", given: "https://github.com/kim/market/tree/main/stacks", status: http.StatusBadRequest, code: "invalid_source"},
		{
			name: "refused by the reader as not public", given: "git+https://example.org/kim/odd",
			setup: func() {
				ff.putErr("git+https://example.org/kim/odd", "o1", IndexFile, fmt.Errorf("%w: example.org/kim/odd", ErrNotPublic))
			},
			status: http.StatusUnprocessableEntity, code: "not_public",
		},
		{
			name: "no index", given: "github:kim/no-index",
			setup:  func() { ff.empty("github:kim/no-index", "n1") },
			status: http.StatusUnprocessableEntity, code: "no_index",
		},
		{
			name: "not JSON", given: "github:kim/bad-json",
			setup:  func() { ff.put("github:kim/bad-json", "b1", IndexFile, "not json") },
			status: http.StatusUnprocessableEntity, code: "invalid_index",
		},
		{
			name: "the generated 1.0 index", given: "github:kim/old",
			setup:  func() { ff.put("github:kim/old", "o1", IndexFile, `{"version":"1.0","stacks":[]}`) },
			status: http.StatusUnprocessableEntity, code: "invalid_index",
		},
		{
			name: "a symlink", given: "github:kim/symlink",
			setup: func() {
				ff.putErr("github:kim/symlink", "s1", IndexFile, fmt.Errorf("%w: marketplace.json is not a regular file", stacks.ErrFileInvalid))
			},
			status: http.StatusUnprocessableEntity, code: "invalid_index",
		},
		{name: "unreachable", given: "github:kim/offline", status: http.StatusBadGateway, code: "fetch_failed"},
	} {
		if tt.setup != nil {
			tt.setup()
		}
		_, err := svc.Add(ctx, tt.given)
		t.Run(tt.name, func(t *testing.T) { wantProblem(t, err, tt.status, tt.code) })
	}

	// A good add, then the same repo in other forms; another branch is
	// another marketplace.
	ff.put("github:kim/mixed", "m1", IndexFile, indexOf())
	ff.put("github:kim/mixed/dev", "m1", IndexFile, indexOf())
	if _, err := svc.Add(ctx, "github:kim/mixed"); err != nil {
		t.Fatalf("add mixed: %v", err)
	}
	for _, again := range []string{"github:kim/mixed", "https://github.com/KIM/mixed.git", DefaultSource} {
		_, err := svc.Add(ctx, again)
		wantProblem(t, err, http.StatusConflict, "marketplace_exists")
	}
	if _, err := svc.Add(ctx, "github:kim/mixed/dev"); err != nil {
		t.Fatalf("add another branch: %v", err)
	}

	// Fill up to MaxMarketplaces (the default and two kim/mixed are 3).
	for i := 3; i < MaxMarketplaces; i++ {
		src := fmt.Sprintf("github:kim/m-%d", i)
		ff.put(src, "m1", IndexFile, indexOf())
		if _, err := svc.Add(ctx, src); err != nil {
			t.Fatalf("add %s: %v", src, err)
		}
	}
	ff.put("github:kim/over-limit", "m1", IndexFile, indexOf())
	_, err := svc.Add(ctx, "github:kim/over-limit")
	wantProblem(t, err, http.StatusConflict, "too_many_marketplaces")
}

// The stacks the refresh tests list, as their repos are first.
const (
	srcJellyfin = "github:kim/stack-jellyfin"
	srcArr      = "github:kim/stack-arr"
	srcPlain    = "git+https://codeberg.org/kim/stack-plain"
	srcNone     = "github:kim/stack-none"
	srcBad      = "github:kim/stack-bad"
	srcNew      = "github:kim/stack-new"
	srcBig      = "github:kim/stack-big"
	srcDown     = "github:kim/stack-down"
)

func listedMarketplace(ff *fakeFiles) {
	ff.put(DefaultSource, "m1", IndexFile, indexOf(
		`{"source":"`+srcJellyfin+`","featured":true}`,
		`{"source":"`+srcArr+`"}`,
		`{"source":"git+https://codeberg.org/kim/stack-plain.git"}`,
		`{"source":"`+srcNone+`"}`,
		`{"source":"`+srcBad+`"}`,
		`{"source":"`+srcNew+`"}`,
		`{"source":"`+srcBig+`"}`,
		`{"source":"`+srcDown+`"}`,
		`{"path":"../outside"}`,
		`{"source":"git+ssh://git@example.org/kim/private"}`,
	))
	ff.put(srcJellyfin, "j1", stacks.ManifestFile, jellyfinManifest)
	ff.put(srcArr, "a1", stacks.ManifestFile, arrManifest)
	ff.put(srcPlain, "p1", stacks.ManifestFile, plainManifest)
	ff.empty(srcNone, "n1")
	ff.put(srcBad, "b1", stacks.ManifestFile, invalidManifest)
	ff.put(srcNew, "w1", stacks.ManifestFile, tooNewManifest())
	ff.putErr(srcBig, "g1", stacks.ManifestFile, fmt.Errorf("%w: homelab-stack.json is larger than 1048576 bytes", stacks.ErrFileInvalid))
	// srcDown is not a repo the fake has: it cannot be reached.
}

// manifestReads counts the reads of every listed stack's manifest.
func manifestReads(ff *fakeFiles) map[string]int {
	out := map[string]int{}
	for _, s := range []string{srcJellyfin, srcArr, srcPlain, srcNone, srcBad, srcNew, srcBig, srcDown} {
		out[s] = ff.fileCalls(s, stacks.ManifestFile)
	}
	return out
}

func TestRefreshReadsEachStack(t *testing.T) {
	t.Parallel()
	svc, ff, st, now := newTestService(t)
	ctx := context.Background()
	id := defaultID(t, svc)
	listedMarketplace(ff)

	m, err := svc.Refresh(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.State != StateFetched || m.Stacks != 8 || m.Skipped != 2 || m.Error != "" || m.FetchedAt == nil || !m.FetchedAt.Equal(*now) {
		t.Fatalf("refreshed = %+v, want fetched with 8 stacks and 2 skipped", m)
	}
	c := storedCache(t, st, id)
	if c.Commit != "m1" || c.Rules != listingRules {
		t.Errorf("cache commit, rules = %q, %q", c.Commit, c.Rules)
	}
	wantOrder := []string{srcJellyfin, srcArr, srcPlain, srcNone, srcBad, srcNew, srcBig, srcDown}
	for i, s := range c.Stacks {
		if s.Source != wantOrder[i] {
			t.Errorf("stack %d = %s, want %s", i, s.Source, wantOrder[i])
		}
	}
	got := bySource(c)
	for _, tt := range []struct {
		src      string
		featured bool
		commit   string
		manifest string // the listing's manifest; "" none
		problem  StackProblem
	}{
		{srcJellyfin, true, "j1", jellyfinManifest, ""},
		{srcArr, false, "a1", arrManifest, ""},
		{srcPlain, false, "p1", plainManifest, ""},
		{srcNone, false, "n1", "", ProblemNoManifest},
		{srcBad, false, "b1", "", ProblemInvalidManifest},
		{srcNew, false, "w1", "", ProblemManifestTooNew},
		{srcBig, false, "g1", "", ProblemInvalidManifest},
		{srcDown, false, "", "", ProblemFetchFailed},
	} {
		s := got[tt.src]
		if s.Featured != tt.featured || s.Commit != tt.commit || s.Problem != tt.problem {
			t.Errorf("%s: featured %v commit %q problem %q, want %v %q %q", tt.src, s.Featured, s.Commit, s.Problem, tt.featured, tt.commit, tt.problem)
		}
		if (s.Problem == "") != (s.ProblemDetail == "") {
			t.Errorf("%s: problem %q with detail %q", tt.src, s.Problem, s.ProblemDetail)
		}
		switch {
		case tt.manifest == "" && s.Listing != nil:
			t.Errorf("%s: listing %+v, want none", tt.src, s.Listing)
		case tt.manifest != "" && !reflect.DeepEqual(s.Listing, mustListing(t, tt.manifest)):
			t.Errorf("%s: listing %+v, want %+v", tt.src, s.Listing, mustListing(t, tt.manifest))
		}
	}

	// Nothing has moved: marketplace.json and the read stacks are not
	// fetched again, the unreached one is tried again, and the skipped
	// count stays.
	before := manifestReads(ff)
	*now = now.Add(time.Hour)
	m, err = svc.Refresh(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.State != StateFetched || m.Stacks != 8 || m.Skipped != 2 || !m.FetchedAt.Equal(*now) {
		t.Errorf("second refresh = %+v", m)
	}
	if n := ff.fileCalls(DefaultSource, IndexFile); n != 1 {
		t.Errorf("index reads = %d, want 1", n)
	}
	if n := ff.headCalls(DefaultSource); n != 1 {
		t.Errorf("index heads = %d, want 1", n)
	}
	after := manifestReads(ff)
	for s, n := range after {
		want := before[s]
		if s == srcDown {
			want++
		}
		if n != want {
			t.Errorf("%s: manifest reads %d, want %d", s, n, want)
		}
	}
	if !reflect.DeepEqual(storedCache(t, st, id), c) {
		t.Errorf("cache changed with nothing moved:\n%+v\nwant\n%+v", storedCache(t, st, id), c)
	}

	// arr moves and its fetch fails: the last listing stays, with
	// fetch_failed. jellyfin moves to an invalid manifest: it loses its
	// listing. An unreachable no-manifest repo turns fetch_failed.
	ff.setCommit(srcArr, "a2")
	ff.failFiles(srcArr, errors.New("early EOF"))
	ff.put(srcJellyfin, "j2", stacks.ManifestFile, invalidManifest)
	ff.unreachable(srcNone, errUnreachable)
	if _, err := svc.Refresh(ctx, id); err != nil {
		t.Fatal(err)
	}
	got = bySource(storedCache(t, st, id))
	if s := got[srcArr]; s.Problem != ProblemFetchFailed || s.ProblemDetail == "" || s.Commit != "a1" || !reflect.DeepEqual(s.Listing, mustListing(t, arrManifest)) {
		t.Errorf("failed arr = %+v, want its a1 listing with fetch_failed", s)
	}
	if s := got[srcJellyfin]; s.Problem != ProblemInvalidManifest || s.Listing != nil || s.Commit != "j2" || !s.Featured {
		t.Errorf("invalid jellyfin = %+v, want invalid_manifest at j2, featured, no listing", s)
	}
	if s := got[srcNone]; s.Problem != ProblemFetchFailed || s.Commit != "" {
		t.Errorf("unreached none = %+v, want fetch_failed with no commit", s)
	}

	// arr heals: it is read at once, without waiting for a new commit.
	ff.failFiles(srcArr, nil)
	if _, err := svc.Refresh(ctx, id); err != nil {
		t.Fatal(err)
	}
	if s := bySource(storedCache(t, st, id))[srcArr]; s.Problem != "" || s.ProblemDetail != "" || s.Commit != "a2" || s.Listing == nil {
		t.Errorf("healed arr = %+v, want listed at a2", s)
	}
}

func TestRefreshRereadsOnNewRules(t *testing.T) {
	t.Parallel()
	svc, ff, st, _ := newTestService(t)
	ctx := context.Background()
	id := defaultID(t, svc)
	ff.put(DefaultSource, "m1", IndexFile, indexOf(`{"source":"`+srcJellyfin+`"}`))
	ff.put(srcJellyfin, "j1", stacks.ManifestFile, jellyfinManifest)
	if _, err := svc.Refresh(ctx, id); err != nil {
		t.Fatal(err)
	}

	// The cache was made by other rules (an older host).
	c := storedCache(t, st, id)
	c.Rules = "1.0/0"
	raw, _ := json.Marshal(c)
	if _, err := st.Queries().UpdateMarketplaceFetched(ctx, store.UpdateMarketplaceFetchedParams{IndexJson: string(raw), FetchedAt: 1, ID: id}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Refresh(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n := ff.fileCalls(srcJellyfin, stacks.ManifestFile); n != 2 {
		t.Errorf("manifest reads = %d, want 2", n)
	}
	if n := ff.fileCalls(DefaultSource, IndexFile); n != 1 {
		t.Errorf("index reads = %d, want 1: the index is not read again for new rules", n)
	}
	if c := storedCache(t, st, id); c.Rules != listingRules || len(c.Stacks) != 1 || c.Stacks[0].Listing == nil {
		t.Errorf("cache = %+v, want one listed stack by %q", c, listingRules)
	}
}

func TestRefreshReadsAMovedIndex(t *testing.T) {
	t.Parallel()
	svc, ff, st, _ := newTestService(t)
	ctx := context.Background()
	id := defaultID(t, svc)
	ff.put(DefaultSource, "m1", IndexFile, indexOf(`{"source":"`+srcJellyfin+`"}`, `{"source":"`+srcArr+`"}`))
	ff.put(srcJellyfin, "j1", stacks.ManifestFile, jellyfinManifest)
	ff.put(srcArr, "a1", stacks.ManifestFile, arrManifest)
	if _, err := svc.Refresh(ctx, id); err != nil {
		t.Fatal(err)
	}

	// The index drops arr and features jellyfin: jellyfin's listing is
	// kept without a fetch, and arr is gone.
	ff.put(DefaultSource, "m2", IndexFile, indexOf(`{"source":"`+srcJellyfin+`","featured":true}`, `{"path":"/x"}`))
	m, err := svc.Refresh(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.Stacks != 1 || m.Skipped != 1 {
		t.Errorf("refreshed = %+v, want 1 stack and 1 skipped", m)
	}
	c := storedCache(t, st, id)
	if c.Commit != "m2" || len(c.Stacks) != 1 || c.Stacks[0].Source != srcJellyfin || !c.Stacks[0].Featured || c.Stacks[0].Listing == nil {
		t.Errorf("cache = %+v", c)
	}
	if n := ff.fileCalls(srcJellyfin, stacks.ManifestFile); n != 1 {
		t.Errorf("jellyfin reads = %d, want 1", n)
	}
}

func TestFailedIndexRefreshKeepsTheCache(t *testing.T) {
	t.Parallel()
	svc, ff, st, now := newTestService(t)
	ctx := context.Background()
	id := defaultID(t, svc)
	ff.put(DefaultSource, "m1", IndexFile, indexOf(`{"source":"`+srcJellyfin+`"}`, `{"source":"`+srcArr+`"}`))
	ff.put(srcJellyfin, "j1", stacks.ManifestFile, jellyfinManifest)
	ff.put(srcArr, "a1", stacks.ManifestFile, arrManifest)
	first, err := svc.Refresh(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	good := storedCache(t, st, id)

	for _, tt := range []struct {
		name  string
		setup func()
		code  string
	}{
		{"invalid index", func() { ff.put(DefaultSource, "m2", IndexFile, `{"version":"1.0","stacks":[]}`) }, "invalid_index"},
		{"no index", func() { ff.putErr(DefaultSource, "m3", IndexFile, fs.ErrNotExist) }, "no_index"},
		{"unreachable", func() { ff.unreachable(DefaultSource, errUnreachable) }, "fetch_failed"},
	} {
		tt.setup()
		*now = now.Add(2 * time.Hour)
		m, err := svc.Refresh(ctx, id)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if m.State != StateFailed || m.Error != tt.code || m.ErrorAt == nil || !m.ErrorAt.Equal(*now) {
			t.Errorf("%s: %+v, want failed %s", tt.name, m, tt.code)
		}
		if m.Stacks != 2 || m.FetchedAt == nil || !m.FetchedAt.Equal(*first.FetchedAt) {
			t.Errorf("%s: the last good index was not kept: %+v", tt.name, m)
		}
		if !reflect.DeepEqual(storedCache(t, st, id), good) {
			t.Errorf("%s: the cache changed", tt.name)
		}
		row, _ := st.Queries().GetMarketplace(ctx, id)
		if row.NextTry != now.Add(refreshInterval).UnixMilli() {
			t.Errorf("%s: next try = %d, want a day on", tt.name, row.NextTry)
		}
	}

	// It heals.
	ff.unreachable(DefaultSource, nil)
	ff.put(DefaultSource, "m4", IndexFile, indexOf(`{"source":"`+srcArr+`"}`))
	*now = now.Add(time.Hour)
	m, err := svc.Refresh(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.State != StateFetched || m.Error != "" || m.ErrorAt != nil || m.Stacks != 1 || !m.FetchedAt.Equal(*now) {
		t.Errorf("healed = %+v", m)
	}
}

func TestRefreshReadsAnOlderHostsIndexAsNoCache(t *testing.T) {
	t.Parallel()
	svc, ff, st, _ := newTestService(t)
	ctx := context.Background()
	id := defaultID(t, svc)

	// What an older host cached: the generated 1.0 index.
	old := `{"version":"1.0","stacks":[{"source":"github:kim/stack-jellyfin","name":"jellyfin","version":"1.1",
		"services":[{"unit":"jellyfin.service","label":"Jellyfin","description":"Stream your media."}]}]}`
	if _, err := st.Queries().UpdateMarketplaceFetched(ctx, store.UpdateMarketplaceFetchedParams{IndexJson: old, FetchedAt: 1, ID: id}); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.Search(ctx, ""); err != nil || len(res) != 0 {
		t.Errorf("search over an older host's index = %+v, %v; want nothing", res, err)
	}

	ff.put(DefaultSource, "m1", IndexFile, indexOf(`{"source":"`+srcJellyfin+`"}`))
	ff.put(srcJellyfin, "j1", stacks.ManifestFile, jellyfinManifest)
	if _, err := svc.Refresh(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n := ff.fileCalls(DefaultSource, IndexFile) + ff.fileCalls(srcJellyfin, stacks.ManifestFile); n != 2 {
		t.Errorf("reads = %d, want the index and the manifest", n)
	}
	if res, err := svc.Search(ctx, ""); err != nil || len(res) != 1 || res[0].Label != "Jellyfin" {
		t.Errorf("search after the refresh = %+v, %v", res, err)
	}
}

func TestNeverFetchedBackoff(t *testing.T) {
	t.Parallel()
	svc, ff, st, now := newTestService(t)
	ctx := context.Background()

	// Align the fake clock with the seeded row's added_at, 2 minutes on.
	row, err := st.Queries().GetMarketplaceBySource(ctx, DefaultSource)
	if err != nil {
		t.Fatal(err)
	}
	addedAt := time.UnixMilli(row.AddedAt)
	tries := func() int { return ff.fileCalls(DefaultSource, IndexFile) }
	at := func(d time.Duration, want int) {
		t.Helper()
		*now = addedAt.Add(d)
		if err := svc.RefreshDue(ctx); err != nil {
			t.Fatal(err)
		}
		if tries() != want {
			t.Fatalf("tries at +%v = %d, want %d", d, tries(), want)
		}
	}
	nextTry := func() int64 {
		t.Helper()
		row, err := st.Queries().GetMarketplace(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		return row.NextTry
	}

	// First try at +2m fails: the next is 5m on (+7m).
	at(2*time.Minute, 1)
	row, _ = st.Queries().GetMarketplace(ctx, row.ID)
	if row.NextTry != now.Add(5*time.Minute).UnixMilli() || row.Error != "fetch_failed" || row.FetchedAt != 0 {
		t.Fatalf("after the 1st fail: next_try=%d error=%q fetched_at=%d", row.NextTry, row.Error, row.FetchedAt)
	}
	at(6*time.Minute, 1) // not due
	at(7*time.Minute, 2) // due, fails, still within the first hour
	if nextTry() != now.Add(5*time.Minute).UnixMilli() {
		t.Fatal("next_try at +7m is not 5m on")
	}
	at(61*time.Minute, 3) // past the first hour: the next is an hour on
	if nextTry() != now.Add(time.Hour).UnixMilli() {
		t.Fatal("next_try at +61m is not an hour on")
	}
	at(90*time.Minute, 3)

	// At +121m it succeeds: the next is a day on.
	ff.put(DefaultSource, "m1", IndexFile, indexOf())
	at(121*time.Minute, 4)
	row, _ = st.Queries().GetMarketplace(ctx, row.ID)
	if row.Error != "" || row.FetchedAt != now.UnixMilli() || row.NextTry != now.Add(24*time.Hour).UnixMilli() {
		t.Fatalf("after success: error=%q fetched_at=%d next_try=%d", row.Error, row.FetchedAt, row.NextTry)
	}
	fetched := time.UnixMilli(row.FetchedAt)

	// A day on it is due again; the index has moved, so it is read.
	ff.setCommit(DefaultSource, "m2")
	at(121*time.Minute+23*time.Hour, 4)
	at(121*time.Minute+24*time.Hour, 5)
	row, _ = st.Queries().GetMarketplace(ctx, row.ID)
	if time.UnixMilli(row.FetchedAt).Sub(fetched) != 24*time.Hour {
		t.Fatalf("fetched_at did not move a day on: %d", row.FetchedAt)
	}
}

func TestRunTicker(t *testing.T) {
	t.Parallel()
	svc, ff, _, _ := newTestService(t)
	svc.firstTick = 5 * time.Millisecond
	svc.tickEvery = 5 * time.Millisecond
	ff.put(DefaultSource, "m1", IndexFile, indexOf())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Run(ctx)
	}()

	// Wait for the refresh to be stored, not only started: cancelling
	// between the fetch and the write would lose it.
	fetched := func() bool {
		list, err := svc.List(context.Background())
		return err == nil && len(list) == 1 && list[0].State == StateFetched
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !fetched() {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	if ff.fileCalls(DefaultSource, IndexFile) < 1 {
		t.Fatal("Run did not refresh")
	}
	if !fetched() {
		t.Fatal("after Run the default is not fetched")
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

	// GET /marketplaces is on both the operator and stack (ScopeRead) APIs.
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

	// POST /marketplaces is operator only.
	rec := httptest.NewRecorder()
	stackMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/marketplaces", bytes.NewBufferString(`{"source":"github:kim/m"}`)))
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("stack POST /marketplaces = %d, want 404/405", rec.Code)
	}

	// It adds a pending marketplace (201).
	ff.put("github:kim/m", "m1", IndexFile, indexOf(`{"source":"`+srcJellyfin+`"}`))
	ff.put(srcJellyfin, "j1", stacks.ManifestFile, jellyfinManifest)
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
	if added.Source != "github:kim/m" || added.State != StatePending {
		t.Fatalf("added = %+v", added)
	}
	svc.bgWG.Wait()

	// A refresh answers 200 with the marketplace.
	rec = httptest.NewRecorder()
	opMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/marketplaces/%d/refresh", added.ID), nil))
	var refreshed Marketplace
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &refreshed) != nil || refreshed.State != StateFetched || refreshed.Stacks != 1 {
		t.Fatalf("POST refresh = %d: %s", rec.Code, rec.Body.String())
	}

	// A delete answers 204.
	rec = httptest.NewRecorder()
	opMux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/marketplaces/%d", added.ID), nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestRefreshReadsStacksInFolders(t *testing.T) {
	t.Parallel()
	svc, ff, st, now := newTestService(t)
	ctx := context.Background()
	id := defaultID(t, svc)

	const (
		mono       = "github:kim/monorepo"
		inJellyfin = DefaultSource + "?dir=stacks/jellyfin"
		inArr      = DefaultSource + "?dir=stacks/arr"
		inEmpty    = DefaultSource + "?dir=stacks/empty"
		inPlain    = mono + "?dir=apps/plain"
	)
	ff.put(DefaultSource, "m1", IndexFile, indexOf(
		`{"path":"stacks/jellyfin","featured":true}`,
		`{"path":"stacks/arr"}`,
		`{"source":"`+inPlain+`"}`,
		`{"path":"stacks/empty"}`,
		`{"source":"`+inPlain+`/"}`,
		`{"source":"`+inArr+`"}`,
	))
	ff.put(DefaultSource, "m1", "stacks/jellyfin/"+stacks.ManifestFile, jellyfinManifest)
	ff.put(DefaultSource, "m1", "stacks/arr/"+stacks.ManifestFile, arrManifest)
	// The monorepo's root holds another stack, which is not listed.
	ff.put(mono, "p1", stacks.ManifestFile, arrManifest)
	ff.put(mono, "p1", "apps/plain/"+stacks.ManifestFile, plainManifest)

	m, err := svc.Refresh(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.State != StateFetched || m.Stacks != 4 || m.Skipped != 2 {
		t.Fatalf("refreshed = %+v, want 4 stacks and 2 skipped", m)
	}
	c := storedCache(t, st, id)
	got := bySource(c)
	for _, tt := range []struct {
		src      string
		featured bool
		commit   string
		manifest string
		problem  StackProblem
	}{
		{inJellyfin, true, "m1", jellyfinManifest, ""},
		{inArr, false, "m1", arrManifest, ""},
		{inPlain, false, "p1", plainManifest, ""},
		{inEmpty, false, "m1", "", ProblemNoManifest},
	} {
		s, ok := got[tt.src]
		if !ok {
			t.Fatalf("no %s in %+v", tt.src, c.Stacks)
		}
		if s.Featured != tt.featured || s.Commit != tt.commit || s.Problem != tt.problem {
			t.Errorf("%s: featured %v commit %q problem %q, want %v %q %q", tt.src, s.Featured, s.Commit, s.Problem, tt.featured, tt.commit, tt.problem)
		}
		switch {
		case tt.manifest == "" && s.Listing != nil:
			t.Errorf("%s: listing %+v, want none", tt.src, s.Listing)
		case tt.manifest != "" && !reflect.DeepEqual(s.Listing, mustListing(t, tt.manifest)):
			t.Errorf("%s: listing %+v, want %+v", tt.src, s.Listing, mustListing(t, tt.manifest))
		}
	}
	if d := got[inEmpty].ProblemDetail; d != "folder stacks/empty of the repo has no "+stacks.ManifestFile {
		t.Errorf("no_manifest detail = %q", d)
	}
	if n := ff.fileCalls(mono, stacks.ManifestFile); n != 0 {
		t.Errorf("the monorepo's root manifest was read %d times", n)
	}

	// Nothing has moved: no stack is read again, the marketplace's own
	// folders included.
	reads := func() int {
		n := 0
		for _, s := range []string{inJellyfin, inArr, inEmpty, inPlain} {
			n += ff.fileCalls(s, path.Join(mustSource(t, s).Dir(), stacks.ManifestFile))
		}
		return n
	}
	before := reads()
	*now = now.Add(25 * time.Hour)
	if _, err := svc.Refresh(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n := reads(); n != before || before != 4 {
		t.Errorf("manifest reads = %d after %d, want 4 and none again", n, before)
	}
	if n := ff.fileCalls(DefaultSource, IndexFile); n != 1 {
		t.Errorf("index reads = %d, want 1", n)
	}
	if !reflect.DeepEqual(storedCache(t, st, id), c) {
		t.Errorf("cache changed with nothing moved:\n%+v\nwant\n%+v", storedCache(t, st, id), c)
	}

	// Search lists each folder as its own stack and counts what is
	// installed from that folder only.
	svc.SetInstalled(fakeInstalled{inArr, mono, "github:homelab-ngx/marketplace"})
	results, err := svc.Search(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]MarketplaceSearchApp{}
	for _, r := range results {
		by[r.Source+" "+r.Label] = r
	}
	if len(results) != 5 {
		t.Errorf("results = %v, want Jellyfin, Sonarr, Radarr, plain and the empty folder", labels(results))
	}
	for key, want := range map[string]struct {
		installed int
		folder    string
	}{
		inJellyfin + " Jellyfin": {0, "stacks/jellyfin"},
		inArr + " Sonarr":        {1, "stacks/arr"},
		inArr + " Radarr":        {1, "stacks/arr"},
		inPlain + " plain":       {0, "apps/plain"},
	} {
		r, ok := by[key]
		if !ok {
			t.Errorf("no %q in %v", key, labels(results))
			continue
		}
		if r.Installed != want.installed || r.SourceParts.Folder != want.folder {
			t.Errorf("%s: installed %d folder %q, want %d %q", key, r.Installed, r.SourceParts.Folder, want.installed, want.folder)
		}
	}
	if r := by[inEmpty+" homelab-ngx/marketplace"]; r.Problem != ProblemNoManifest || r.SourceParts.Folder != "stacks/empty" {
		t.Errorf("empty folder = %+v, want no_manifest in stacks/empty", r)
	}
}
