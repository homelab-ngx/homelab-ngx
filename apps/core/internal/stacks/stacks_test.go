package stacks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs/jobstest"
	"homelab-ngx.com/core/internal/routes"
	"homelab-ngx.com/core/internal/store/storetest"
)

// fakeSource serves one commit, or one error.
type fakeSource struct {
	f   Fetched
	err error
}

func (s *fakeSource) Fetch(context.Context, string) (Fetched, error) { return s.f, s.err }

func (s *fakeSource) set(rev, manifest string) {
	s.f, s.err = Fetched{Rev: rev, URL: "github:o/r/" + rev, Manifest: []byte(manifest)}, nil
}

func newService(t *testing.T) (*Service, *fakeSource) {
	t.Helper()
	svc, src, _ := newServiceOn(t)
	return svc, src
}

// storePaths holds the database file of each service's store, for rawDB.
var storePaths sync.Map

// rawDB is a second connection to the service's database, for a test that
// changes it behind the service's back.
func rawDB(t *testing.T, svc *Service) *sql.DB {
	t.Helper()
	path, _ := storePaths.Load(svc.st)
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// newServiceOn returns a service on a fake host, with its directories under
// the test's temp dir.
func newServiceOn(t *testing.T) (*Service, *fakeSource, *fakeHost) {
	t.Helper()
	dir := t.TempDir()
	st, path := storetest.Open(t)
	storePaths.Store(st, path)
	src, h := &fakeSource{}, newFakeHost()
	svc := New(st, jobstest.Start(t, st), src, Host{
		Runner: h, Domain: "example.com",
		StateDir: filepath.Join(dir, "state"), ProfilesDir: filepath.Join(dir, "profiles"), RoutesDir: filepath.Join(dir, "routes"),
		VarsDir: filepath.Join(dir, "vars"), AgeKeyFile: hostKey(t, dir), BuildsDir: filepath.Join(dir, "builds"),
		UnitsDir: filepath.Join(dir, "units"), CollectDelay: time.Millisecond,
	}, h, nil)
	svc.jobs.SetStackScopeChecker(svc.HasAPIScope)
	svc.now = func() time.Time { return time.UnixMilli(1_700_000_000_000) }
	svc.timeZone = func() string { return "Europe/Stockholm" }
	svc.resolveNixpkgs = func(_ context.Context, spec string) (string, error) { return fakeNixpkgs(spec), nil }
	svc.nixpkgsRelease = func(context.Context, string) (NixpkgsRelease, error) {
		return NixpkgsRelease{Version: "26.11", Modified: time.Unix(1_790_000_000, 0)}, nil
	}
	svc.listChannels = func(context.Context) ([]string, error) {
		return []string{"nixos-unstable", "nixos-26.11", "nixos-26.05"}, nil
	}
	svc.probe = func(context.Context, string) error { return nil }
	svc.healthEvery = time.Millisecond
	svc.bootID = func() string { return "" } // autostart is applied only where a test asks
	svc.imageVersion = func(context.Context, string) (string, error) { return "", errors.New("no registry in tests") }
	rsvc := routes.New(st, h, svc.host.RoutesDir, false, testRouteDomains{svc}, testRouteStacks{svc}, nil)
	svc.UseRoutes(testRouteSyncer{rsvc})
	return svc, src, h
}

type testRouteDomains struct{ svc *Service }

func (d testRouteDomains) DomainInfo(context.Context) (routes.DomainInfo, error) {
	dom := d.svc.Domain()
	if dom == "" {
		return routes.DomainInfo{}, nil
	}
	return routes.DomainInfo{Primary: dom, Domains: []string{dom}, DashboardHost: "homelab." + dom}, nil
}

type testRouteStacks struct{ svc *Service }

func (p testRouteStacks) StackSnapshots(ctx context.Context) ([]routes.StackSnapshot, error) {
	in, err := p.svc.RouteSnapshots(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]routes.StackSnapshot, len(in))
	for i, s := range in {
		out[i] = convertTestSnap(s)
	}
	return out, nil
}

func (p testRouteStacks) StackSnapshot(ctx context.Context, name string) (routes.StackSnapshot, bool, error) {
	s, ok, err := p.svc.RouteSnapshot(ctx, name)
	if err != nil || !ok {
		return routes.StackSnapshot{}, ok, err
	}
	return convertTestSnap(s), true, nil
}

func (p testRouteStacks) DeclineRouteGrant(ctx context.Context, stack, grantKey string) error {
	return p.svc.DeclineRouteGrant(ctx, stack, grantKey)
}

func (p testRouteStacks) RefreshVars(ctx context.Context, stack string) error {
	return p.svc.RefreshVars(ctx, stack)
}

func convertTestSnap(s StackRouteSnapshot) routes.StackSnapshot {
	grants := make([]routes.StackRouteGrant, len(s.RouteGrants))
	for i, g := range s.RouteGrants {
		grants[i] = routes.StackRouteGrant{Key: g.Key, Host: g.Host, Port: g.Port, MaxBody: g.MaxBody, Declined: g.Declined}
	}
	return routes.StackSnapshot{Name: s.Name, Approved: s.Approved, Running: s.Running, Addr: s.Addr, RouteGrants: grants}
}

type testRouteSyncer struct{ svc *routes.Service }

func (s testRouteSyncer) SyncStack(ctx context.Context, stack string) error {
	return s.svc.SyncStack(ctx, stack)
}
func (s testRouteSyncer) StartStack(ctx context.Context, stack, addr string) error {
	return s.svc.StartStack(ctx, stack, addr)
}
func (s testRouteSyncer) StopStack(ctx context.Context, stack string) error {
	return s.svc.StopStack(ctx, stack)
}
func (s testRouteSyncer) RemoveStack(ctx context.Context, stack string) error {
	return s.svc.RemoveStack(ctx, stack)
}
func (s testRouteSyncer) StackRoutes(ctx context.Context, stack string) []StackHostRoute {
	in, err := s.svc.RawRoutesForStack(ctx, stack)
	if err != nil {
		return nil
	}
	out := make([]StackHostRoute, len(in))
	for i, r := range in {
		out[i] = StackHostRoute{Host: r.Host, Port: r.Port, Suggested: r.Suggested, GrantKey: r.GrantKey}
	}
	return out
}

func domainRouteFile(svc *Service) string {
	return filepath.Join(svc.host.RoutesDir, "domain_"+svc.Domain()+"_routes.caddy")
}

func wantCode(t *testing.T, err error, status int, code string) {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) || p.Status != status || p.Code != code {
		t.Fatalf("err = %v, want %d %s", err, status, code)
	}
}

const src = "github:example/stack-immich"

func TestAddStoresTheStackUnapprovedWithEveryGrantWaiting(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	fs.set("aaaaaaa1", immichManifest)
	s, err := svc.Add(context.Background(), src, "")
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "immich" || s.Approved != nil || len(s.NewGrants) != 4 || s.Fetched.Rev != "aaaaaaa1" {
		t.Errorf("got %+v", s)
	}
	if s.Fetched.Manifest.Health.Http == nil || s.Fetched.Grants[0].Kind != StackGrantKindRoute || s.Fetched.Grants[0].Subject != "immich.example.com" {
		t.Errorf("manifest did not reach the API shape: %+v", s.Fetched)
	}
	_, err = svc.Add(context.Background(), src, "")
	wantCode(t, err, 409, "stack_exists")
}

func TestAddRefusals(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	ctx := context.Background()

	for _, bad := range []string{"path:/tmp/x", "tmp/x", "--help", "github:only-owner", "git+ssh://host/x?rev=1&dir=y", "http://example.com/x", "gitlab:o/r"} {
		_, err := svc.Add(ctx, bad, "")
		wantCode(t, err, 400, "invalid_source")
	}

	fs.err = errors.New("exit 1: repository not found")
	_, err := svc.Add(ctx, src, "")
	wantCode(t, err, 502, "fetch_failed")

	fs.f, fs.err = Fetched{}, ErrNoManifest
	_, err = svc.Add(ctx, src, "")
	wantCode(t, err, 422, "invalid_manifest")

	fs.set("aaaaaaa1", `{"version":"1.0","name":"immich","nixpkgs":"nixos-unstable","variables":[{"name":"X","kind":"path","default":"/nix/store","mount":"/x"}]}`)
	_, err = svc.Add(ctx, src, "")
	wantCode(t, err, 422, "invalid_manifest")

	if l, _ := svc.List(ctx); len(l) != 0 {
		t.Errorf("a refused add left a stack behind: %+v", l)
	}
}

func TestApproveOnlyTheCommitThatWasShown(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", immichManifest)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}

	// The repo moves on, with one more grant, before the operator approves.
	fs.set("bbbbbbb2", strings.Replace(immichManifest, `"egress": [`, `"egress": [{"to":"192.168.1.1/32","port":80},`, 1))
	if _, err := svc.Fetch(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Approve(ctx, "immich", "aaaaaaa1")
	wantCode(t, err, 409, "stale_rev")

	s, err := svc.Approve(ctx, "immich", "bbbbbbb2")
	if err != nil {
		t.Fatal(err)
	}
	egCount := 0
	if s.Approved != nil {
		for _, g := range s.Approved.Grants {
			if g.Kind == StackGrantKindEgress {
				egCount++
			}
		}
	}
	if s.Approved == nil || s.Approved.Rev != "bbbbbbb2" || len(s.NewGrants) != 0 || egCount != 2 {
		t.Errorf("got %+v", s)
	}

	_, err = svc.Approve(ctx, "nope", "x")
	wantCode(t, err, 404, "unknown_stack")
}

func TestFetchApprovesACommitThatAsksForNothingNew(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", immichManifest)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}

	// Before the first approval nothing is approved by a fetch.
	fs.set("bbbbbbb2", immichManifest)
	s, err := svc.Fetch(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if s.Approved != nil || len(s.NewGrants) != 4 {
		t.Fatalf("a fetch approved a stack nobody had approved: %+v", s)
	}
	if _, err := svc.Approve(ctx, "immich", "bbbbbbb2"); err != nil {
		t.Fatal(err)
	}

	// Same grants, new commit: approved at once.
	fs.set("ccccccc3", strings.Replace(immichManifest, `"port": 2283, "max_body": "50GB"`, `"port": 3001`, 1))
	s, err = svc.Fetch(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if s.Approved.Rev != "ccccccc3" || len(s.Approved.Grants) == 0 || !slices.Contains(s.Approved.Grants[0].Fields, StackGrantField{Name: GrantFieldPort, Value: "3001"}) || len(s.NewGrants) != 0 {
		t.Errorf("got %+v", s)
	}

	// One more grant: the fetched commit waits and the approved one stays.
	fs.set("ddddddd4", strings.Replace(immichManifest, `"egress": [`, `"egress": [{"to":"192.168.1.1/32","port":80},`, 1))
	s, err = svc.Fetch(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if s.Approved.Rev != "ccccccc3" || s.Fetched.Rev != "ddddddd4" || len(s.NewGrants) != 1 || s.NewGrants[0].Subject != "192.168.1.1/32" || len(s.NewGrants[0].Fields) != 1 || s.NewGrants[0].Fields[0] != (StackGrantField{Name: "port", Value: "80/tcp"}) {
		t.Errorf("got approved=%s fetched=%s new=%+v", s.Approved.Rev, s.Fetched.Rev, s.NewGrants)
	}
}

func TestARepoThatRenamesItselfKeepsItsInstalledName(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", immichManifest)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	// The manifest's name only suggests a name at install and names the
	// flake's system; the stack stays "immich".
	fs.set("bbbbbbb2", strings.Replace(immichManifest, `"name": "immich"`, `"name": "photos"`, 1))
	s, err := svc.Fetch(ctx, "immich")
	if err != nil || s.Name != "immich" || s.Fetched.Manifest.Name != "photos" {
		t.Errorf("fetch = %q from %q, %v", s.Name, s.Fetched.Manifest.Name, err)
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", immichManifest)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	wantCode(t, svc.Remove(ctx, "immich"), 404, "unknown_stack")
	_, err := svc.Get(ctx, "immich")
	wantCode(t, err, 404, "unknown_stack")
}

func TestNixSourceReadsTheManifestOfTheLockedCommit(t *testing.T) {
	t.Parallel()
	f := cmdrunnertest.NewFake()
	f.On("iets", "nix").Reply(`{"hash":"sha256-x","locked":{"owner":"example","repo":"stack-immich","rev":"abc123","type":"github"},"storePath":"/nix/store/xxx-source"}`)
	n := NewNixSource(f)
	n.readFile = func(root, rel string, maxBytes int64) ([]byte, error) {
		if root != "/nix/store/xxx-source" || (rel != ManifestFile && rel != FlakeFile) {
			t.Errorf("read %s/%s", root, rel)
		}
		if maxBytes != MaxManifestSize {
			t.Errorf("maxBytes = %d, want %d", maxBytes, MaxManifestSize)
		}
		return []byte("{}"), nil
	}
	got, err := n.Fetch(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if got.Rev != "abc123" || got.URL != "github:example/stack-immich/abc123" || string(got.Manifest) != "{}" {
		t.Errorf("got %+v", got)
	}
	args := f.Calls()[0].Args
	if args[len(args)-2] != "--" || args[len(args)-1] != src {
		t.Errorf("the source must follow --: %v", args)
	}

	git := cmdrunnertest.NewFake()
	git.On("iets", "nix").Reply(`{"locked":{"ref":"main","rev":"def456","type":"git","url":"ssh://git@github.com/example/stack-immich"},"storePath":"/nix/store/yyy-source"}`)
	n = NewNixSource(git)
	n.readFile = func(string, string, int64) ([]byte, error) { return []byte("{}"), nil }
	got, err = n.Fetch(context.Background(), "git+ssh://git@github.com/example/stack-immich")
	if err != nil || got.URL != "git+ssh://git@github.com/example/stack-immich?ref=main&rev=def456" {
		t.Errorf("git source: %+v, %v", got, err)
	}
	n.readFile = func(string, string, int64) ([]byte, error) { return nil, fs.ErrNotExist }
	if _, err := n.Fetch(context.Background(), "git+ssh://git@github.com/example/stack-immich"); !errors.Is(err, ErrNoManifest) {
		t.Errorf("err = %v, want ErrNoManifest", err)
	}

	// A stack in a folder: the whole repo is fetched, the manifest and
	// flake.nix are read in the folder, and the pinned reference keeps it.
	folder := cmdrunnertest.NewFake()
	folder.On("iets", "nix").Reply(`{"hash":"sha256-x","locked":{"owner":"example","repo":"mono","rev":"abc123","type":"github"},"storePath":"/nix/store/mono-source"}`)
	n = NewNixSource(folder)
	var reads []string
	n.readFile = func(root, rel string, _ int64) ([]byte, error) {
		reads = append(reads, root+"|"+rel)
		return []byte("{}"), nil
	}
	got, err = n.Fetch(context.Background(), "github:example/mono/dev?dir=stacks/immich")
	if err != nil || got.URL != "github:example/mono/abc123?dir=stacks/immich" || got.Dir != "stacks/immich" {
		t.Errorf("folder source: %+v, %v", got, err)
	}
	if want := []string{"/nix/store/mono-source|stacks/immich/" + ManifestFile, "/nix/store/mono-source|stacks/immich/" + FlakeFile}; !slices.Equal(reads, want) {
		t.Errorf("reads = %v, want %v", reads, want)
	}
	gitFolder := cmdrunnertest.NewFake()
	gitFolder.On("iets", "nix").Reply(`{"locked":{"ref":"main","rev":"def456","type":"git","url":"https://gitlab.com/o/mono","dir":"x"},"storePath":"/nix/store/yyy-source"}`)
	n = NewNixSource(gitFolder)
	n.readFile = func(string, string, int64) ([]byte, error) { return []byte("{}"), nil }
	got, err = n.Fetch(context.Background(), "git+https://gitlab.com/o/mono?ref=main&dir=x")
	if err != nil || got.URL != "git+https://gitlab.com/o/mono?ref=main&rev=def456&dir=x" {
		t.Errorf("git folder source: %+v, %v", got, err)
	}
	n.readFile = func(string, string, int64) ([]byte, error) { return nil, fs.ErrNotExist }
	if _, err := n.Fetch(context.Background(), "git+https://gitlab.com/o/mono?ref=main&dir=x"); !errors.Is(err, ErrNoManifest) || !strings.Contains(err.Error(), "in x") {
		t.Errorf("err = %v, want ErrNoManifest in x", err)
	}

	unlocked := cmdrunnertest.NewFake()
	unlocked.On("iets", "nix").Reply(`{"locked":{"type":"path","path":"/tmp/x"},"storePath":"/nix/store/zzz-source"}`)
	if _, err := NewNixSource(unlocked).Fetch(context.Background(), src); err == nil {
		t.Error("a source without a commit was accepted")
	}
}

func TestApproveRefusesAHostPortAnotherStackForwards(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", mediaManifest)
	if _, err := svc.Add(ctx, "github:example/stack-media", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "media", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	fs.set("bbbbbbb1", `{"version":"1.0","name":"tv","nixpkgs":"nixos-unstable","grants":{"ports":[{"port":32400,"from":["192.168.1.5/32"]}]}}`)
	if _, err := svc.Add(ctx, "github:example/stack-tv", ""); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Approve(ctx, "tv", "bbbbbbb1")
	wantCode(t, err, 409, "port_taken")
}

// fakeNixpkgs is what a channel resolves to in tests: its name padded to a
// commit; a commit is itself.
func fakeNixpkgs(spec string) string {
	if commitRE.MatchString(spec) {
		return spec
	}
	return (strings.Repeat("0", 40) + fmt.Sprintf("%x", spec))[len(fmt.Sprintf("%x", spec)):]
}
