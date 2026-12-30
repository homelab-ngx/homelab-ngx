package drafts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs/jobstest"
	"homelab-ngx.com/core/internal/source"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/store/storetest"
)

// fakeStacks is the installed stacks; fetched records the Fetch calls.
// tree is every stack's commit, approved or fetched; moveErr fails SetSource.
type fakeStacks struct {
	list    []stacks.Stack
	fetched []string
	tree    string
	moveErr error
}

func (f *fakeStacks) ApprovedTree(_ context.Context, name string) (string, string, string, error) {
	for _, st := range f.list {
		if st.Name == name {
			return f.tree, st.Source, "abcdef1234567", nil
		}
	}
	return "", "", "", errors.New("no such stack")
}

func (f *fakeStacks) Tree(_ context.Context, name string) (string, string, string, error) {
	for _, st := range f.list {
		if st.Name == name {
			return f.tree, st.Source, "abcdef1234567", nil
		}
	}
	return "", "", "", httpx.NotFound("unknown_stack", "no stack named %q is installed", name)
}

func (f *fakeStacks) SetSource(_ context.Context, name, source string) (stacks.Stack, error) {
	if f.moveErr != nil {
		return stacks.Stack{}, f.moveErr
	}
	for i := range f.list {
		if f.list[i].Name == name {
			f.list[i].Source = source
		}
	}
	return stacks.Stack{Name: name, Source: source}, nil
}

func (f *fakeStacks) List(context.Context) ([]stacks.Stack, error) { return f.list, nil }
func (f *fakeStacks) Sources(context.Context) (map[string]string, error) {
	out := map[string]string{}
	for _, st := range f.list {
		out[st.Name] = st.Source
	}
	return out, nil
}
func (f *fakeStacks) Fetch(_ context.Context, name string) (stacks.Stack, error) {
	f.fetched = append(f.fetched, name)
	return stacks.Stack{Name: name}, nil
}
func (f *fakeStacks) Domain() string               { return "example.test" }
func (f *fakeStacks) StoreGate() *stacks.StoreGate { return nil }

func newService(t *testing.T) (*Service, *fakeStacks) {
	t.Helper()
	st, _ := storetest.Open(t)
	fs := &fakeStacks{}
	s := New(filepath.Join(t.TempDir(), "drafts"), parseRunner{t: t}, st, jobstest.Start(t, st), fs, stacks.GPU{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return s, fs
}

// file is the text of the draft's file at p; "" when it has none.
func file(d Draft, p string) string {
	for _, f := range d.Files {
		if f.Path == p {
			return f.Content
		}
	}
	return ""
}

func paths(d Draft) []string {
	var out []string
	for _, f := range d.Files {
		out = append(out, f.Path)
	}
	return out
}

func write(p, content string) DraftChange { return DraftChange{Path: p, Content: &content} }

func code(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

func TestCreateStartsFromTheTemplate(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	d, err := s.Create(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	tmpl := Template("site")
	if strings.Join(paths(d), " ") != "flake.nix homelab-stack.json" || file(d, "flake.nix") != tmpl["flake.nix"] ||
		len(d.Rev) != 40 || d.Source != "git+file://"+filepath.Join(s.Dir(), "site") {
		t.Fatalf("draft = %+v", d)
	}
	if !strings.Contains(file(d, "homelab-stack.json"), `"name": "site"`) {
		t.Fatalf("the template keeps its placeholder: %s", file(d, "homelab-stack.json"))
	}
	if _, err := source.Parse(d.Source); err != nil {
		t.Fatalf("%s is not a source the stacks accept", d.Source)
	}
	// The template passes its own check.
	c, err := s.Check(ctx, "site", nil)
	if err != nil || !c.OK || !c.Saved || c.Rev != d.Rev {
		t.Fatalf("check = %+v, %v", c, err)
	}
	if _, err := s.Create(ctx, "site"); code(err) != "draft_exists" {
		t.Fatalf("second create: %v", err)
	}
	if _, err := s.Create(ctx, "Bad_Name"); code(err) != "invalid_name" {
		t.Fatalf("bad name: %v", err)
	}
	l, err := s.List(ctx)
	if err != nil || len(l) != 1 || l[0].Name != "site" || l[0].Rev != d.Rev {
		t.Fatalf("list = %+v, %v", l, err)
	}
}

func TestCreateRefusesAnInstalledStacksName(t *testing.T) {
	s, fs := newService(t)
	fs.list = []stacks.Stack{{Name: "immich", Source: "github:o/immich"}}
	if _, err := s.Create(context.Background(), "immich"); code(err) != "stack_exists" {
		t.Fatalf("err = %v", err)
	}
}

func TestSaveCommitsOnlyAChange(t *testing.T) {
	s, fs := newService(t)
	ctx := context.Background()
	d, err := s.Create(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	same, err := s.Save(ctx, "site", DraftSave{Changes: []DraftChange{write("flake.nix", file(d, "flake.nix"))}})
	if err != nil || same.Rev != d.Rev {
		t.Fatalf("an unchanged save made a commit: %v", err)
	}
	flake := strings.Replace(file(d, "flake.nix"), "autoindex on;", "autoindex off;", 1)
	saved, err := s.Save(ctx, "site", DraftSave{Changes: []DraftChange{write("flake.nix", flake)}, Message: "No index"})
	if err != nil || saved.Rev == d.Rev || file(saved, "flake.nix") != flake {
		t.Fatalf("save = %+v, %v", saved, err)
	}
	msg, err := s.git(ctx, s.repo("site"), "log", "-1", "--format=%s %an")
	if err != nil || msg != "No index homelab dashboard" {
		t.Fatalf("commit = %q, %v", msg, err)
	}
	if len(fs.fetched) != 0 {
		t.Fatalf("fetched %v with nothing installed", fs.fetched)
	}

	// Installed, a save makes the stack read the new commit.
	fs.list = []stacks.Stack{{Name: "site", Source: d.Source}}
	if _, err := s.Save(ctx, "site", DraftSave{Changes: []DraftChange{write("flake.nix", flake+"\n")}}); err != nil {
		t.Fatal(err)
	}
	if len(fs.fetched) != 1 || fs.fetched[0] != "site" {
		t.Fatalf("fetched = %v", fs.fetched)
	}
}

func TestSaveFormatsValidManifestAndKeepsInvalid(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	d, err := s.Create(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}

	// The starting template is already formatted.
	tmpl := file(d, stacks.ManifestFile)
	wantTmpl, err := stacks.FormatManifest([]byte(tmpl))
	if err != nil {
		t.Fatal(err)
	}
	if tmpl != string(wantTmpl) {
		t.Fatalf("template manifest is not formatted:\ngot:\n%s\nwant:\n%s", tmpl, wantTmpl)
	}

	// A valid unformatted manifest is rewritten into the standard layout on Save,
	// without leaking the host domain into route labels.
	messy := `{
  "health": { "units": ["nginx.service"], "http": { "path": "/", "port": 8080 } },
  "grants": {
    "routes": [
      {
        "host": "site",
        "port": 8080
      }
    ]
  },
  "variables": [
    {
      "name": "OPT",
      "kind": "env",
      "description": "Optional.",
      "required": false
    }
  ],
  "nixpkgs": "nixos-unstable",
  "name": "site",
  "version": "1.0"
}`
	saved, err := s.Save(ctx, "site", DraftSave{Changes: []DraftChange{write(stacks.ManifestFile, messy)}})
	if err != nil {
		t.Fatalf("save messy manifest: %v", err)
	}
	want, err := stacks.FormatManifest([]byte(messy))
	if err != nil {
		t.Fatal(err)
	}
	got := file(saved, stacks.ManifestFile)
	if got != string(want) {
		t.Fatalf("saved manifest was not formatted:\ngot:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(got, "example.test") {
		t.Fatalf("saved manifest leaked host domain:\n%s", got)
	}

	// An invalid manifest (work in progress) still saves as written.
	wip := `{ "version": "1.0", "name": "site"`
	savedWIP, err := s.Save(ctx, "site", DraftSave{Changes: []DraftChange{write(stacks.ManifestFile, wip)}})
	if err != nil {
		t.Fatalf("save invalid manifest: %v", err)
	}
	if file(savedWIP, stacks.ManifestFile) != wip {
		t.Fatalf("invalid manifest changed on save: %q", file(savedWIP, stacks.ManifestFile))
	}
}

func TestCheckReportsManifestErrorsWithTheirField(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	d, err := s.Create(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	changes := []DraftChange{
		write("homelab-stack.json", strings.Replace(file(d, "homelab-stack.json"), `"port": 8080 }]`, `"port": 0 }]`, 1)),
		write("flake.nix", "{ outputs = _: { }; }"),
	}
	c, err := s.Check(ctx, "site", &changes)
	if err != nil {
		t.Fatal(err)
	}
	if c.OK || c.Saved || len(c.Problems) != 2 {
		t.Fatalf("check = %+v", c)
	}
	if p := c.Problems[0]; p.File != stacks.ManifestFile || !strings.Contains(p.Message, "grants.routes[0]") {
		t.Fatalf("manifest problem = %+v", p)
	}
	if p := c.Problems[1]; p.File != stacks.FlakeFile || !strings.Contains(p.Message, "nixosModules.default") {
		t.Fatalf("flake problem = %+v", p)
	}
	// The last check is kept on the draft.
	got, err := s.Get(ctx, "site")
	if err != nil || got.Check == nil || got.Check.OK {
		t.Fatalf("draft check = %+v, %v", got.Check, err)
	}
	// Unknown fields are reported at authoring time so typos are caught.
	if p := CheckFiles("site", `{"version": "1.0", "name": "site", "nixpkgs": "nixos-unstable", "desciption": "x"}`, "nixosModules"); len(p) != 1 || !strings.Contains(p[0].Message, "desciption") {
		t.Fatalf("unknown field: %+v", p)
	}
	if p := CheckFiles("site", `{"version": "1.0", "nmae": "x"}`, "nixosModules"); len(p) < 1 || !strings.Contains(p[len(p)-1].Message, "nmae") {
		t.Fatalf("typo on required field: %+v", p)
	}
}

func TestDeleteRefusesAnInstalledDraft(t *testing.T) {
	s, fs := newService(t)
	ctx := context.Background()
	d, err := s.Create(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	fs.list = []stacks.Stack{{Name: "site", Source: d.Source + "?ref=HEAD"}}
	if err := s.Delete(ctx, "site"); code(err) != "draft_installed" {
		t.Fatalf("delete installed: %v", err)
	}
	fs.list = nil
	if err := s.Delete(ctx, "site"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "site"); code(err) != "unknown_draft" {
		t.Fatalf("get after delete: %v", err)
	}
	// The name is free again.
	if _, err := s.Create(ctx, "site"); err != nil {
		t.Fatal(err)
	}
}

func TestBuildKeepsTheResultAndNixsError(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	d, err := s.Create(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	var got stacks.FileBuild
	s.build = func(_ context.Context, b stacks.FileBuild) (string, error) {
		got = b
		b.OnLine("evaluating…")
		<-release
		b.OnLine("\x1b[31;1merror:\x1b[0m attribute 'nginxx' missing")
		b.OnLine("       at «stack»/flake.nix:12:9:")
		b.OnLine("some later line")
		return "", errors.New("nix build failed (exit 1)")
	}
	running, err := s.Build(ctx, "site")
	if err != nil || running.Build == nil || running.Build.Result != BuildRunning {
		t.Fatalf("build = %+v, %v", running.Build, err)
	}
	if _, err := s.Build(ctx, "site"); code(err) != "build_running" {
		t.Fatalf("second build: %v", err)
	}
	if err := s.Delete(ctx, "site"); code(err) != "build_running" {
		t.Fatalf("delete while building: %v", err)
	}
	close(release)
	var b *DraftBuild
	for range 200 {
		v, err := s.Get(ctx, "site")
		if err != nil {
			t.Fatal(err)
		}
		if b = v.Build; b.Result != BuildRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if b.Result != BuildFailed || b.Rev != d.Rev || b.FinishedAt == nil {
		t.Fatalf("build = %+v", b)
	}
	if b.Error != "error: attribute 'nginxx' missing\n       at «stack»/flake.nix:12:9:" {
		t.Fatalf("error = %q", b.Error)
	}
	if !strings.Contains(b.Log, "evaluating…") {
		t.Fatalf("log = %q", b.Log)
	}
	if got.Name != "site" || got.Ref != d.Source+"?ref=main&rev="+d.Rev {
		t.Fatalf("built %+v", got)
	}

	// A build stored as running that no daemon runs was interrupted.
	s.storeBuild(ctx, "site", DraftBuild{Rev: d.Rev, Result: BuildRunning})
	v, err := s.Get(ctx, "site")
	if err != nil || v.Build.Result != BuildInterrupted {
		t.Fatalf("stale build = %+v, %v", v.Build, err)
	}
}

func TestNixErrorFallsBackToTheError(t *testing.T) {
	if got := nixError("copying\n", errors.New("copying the files: boom")); got != "copying the files: boom" {
		t.Fatalf("got %q", got)
	}
}

type parseRunner struct {
	t      *testing.T
	source string
	result cmdrunner.Result
}

func (r parseRunner) Run(ctx context.Context, c cmdrunner.Cmd) (cmdrunner.Result, error) {
	if c.Name == "git" {
		return cmdrunner.OS{}.Run(ctx, c)
	}
	r.t.Helper()
	want := []string{"parse", "--check", "--log-format", "internal-json", "/dev/stdin"}
	if c.Name != "iets" || !slices.Equal(c.Args, want) || c.Stdin == nil {
		r.t.Fatalf("unexpected parser command: %+v", c)
	}
	if data, err := io.ReadAll(c.Stdin); err != nil || (r.source != "" && string(data) != r.source) {
		r.t.Fatalf("stdin = %q, %v", data, err)
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 2*time.Second || c.MemoryMax != 256<<20 {
		r.t.Fatalf("deadline = %v, memory limit = %d", deadline, c.MemoryMax)
	}
	if r.result.ExitCode != 0 {
		return r.result, &cmdrunner.Error{Result: r.result, Err: errors.New("parser failed")}
	}
	return r.result, nil
}

func TestParseNix(t *testing.T) {
	s, _ := newService(t)
	for _, tc := range []struct {
		name, source string
		exit         int
		stderr, want string // the problem
		failed       string // the error of a file that was not checked
	}{
		{"valid", "{ }", 0, "", "", ""},
		{"syntax", "{\n  x = ;\n}", 1,
			`@nix {"action":"msg","code":"parse","column":7,"file":"/dev/stdin:2:7","level":0,"line":2,"msg":"error: syntax error, unexpected ';'\n       at /dev/stdin:2:7","raw_msg":"syntax error, unexpected ';'"}` + "\n",
			"line 2, column 7: syntax error, unexpected ';'\n    x = ;\n        ^", ""},
		{"undefined variable", "{\n  x = foo;\n}", 1,
			`@nix {"action":"msg","code":"undefined-var","column":7,"line":2,"raw_msg":"undefined variable 'foo'"}`,
			"line 2, column 7: undefined variable 'foo'\n    x = foo;\n        ^", ""},
		{"tab", "{\n\tx = y;\n}", 1,
			`@nix {"code":"parse","column":6,"line":2,"raw_msg":"undefined variable 'y'"}`,
			"line 2, column 6: undefined variable 'y'\n      x = y;\n          ^", ""},
		{"unreadable", "{ }", 1,
			`@nix {"action":"msg","code":"io","column":null,"file":null,"line":null,"raw_msg":"cannot read /dev/stdin: Is a directory"}`,
			"", "Could not check web.nix: cannot read /dev/stdin: Is a directory."},
		{"after another line", "x", 1,
			"warning: x\n" + `@nix {"code":"parse","column":1,"line":1,"raw_msg":"syntax error"}`,
			"line 1, column 1: syntax error\n  x\n  ^", ""},
		{"line past end", "{ }", 1,
			`@nix {"code":"parse","column":1,"line":2,"raw_msg":"syntax error"}`,
			"line 2, column 1: syntax error", ""},
		{"scope not started", "{ }", 1, "Failed to start transient scope unit: Access denied\n", "", "Could not check web.nix. See the daemon log for details."},
		{"cut record", "{ }", 1, `@nix {"code":"par`, "", "Could not check web.nix. See the daemon log for details."},
		{"another code", "{ }", 1, `@nix {"code":"internal","raw_msg":"bug"}`, "", "Could not check web.nix. See the daemon log for details."},
		{"killed or missing", "{ }", -1, "", "", "Could not check web.nix. See the daemon log for details."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.r = parseRunner{t, tc.source, cmdrunner.Result{ExitCode: tc.exit, Stderr: tc.stderr}}
			got, err := s.parseNix(t.Context(), "web.nix", tc.source)
			failed := ""
			if err != nil {
				failed = err.Error()
			}
			if got != tc.want || !strings.HasSuffix(failed, tc.failed) || (failed == "") != (tc.failed == "") {
				t.Fatalf("problem = %q, err = %v", got, err)
			}
			if err != nil && code(err) != checkFailed {
				t.Fatalf("code = %q", code(err))
			}
		})
	}
}

func TestParseNixTruncatesALongLineAroundTheColumn(t *testing.T) {
	s, _ := newService(t)
	source := strings.Repeat("a", 149) + "?" + strings.Repeat("b", 150) + "\n"
	s.r = parseRunner{t: t, source: source, result: cmdrunner.Result{ExitCode: 1,
		Stderr: `@nix {"code":"parse","column":150,"line":1,"raw_msg":"syntax error"}`}}
	got, err := s.parseNix(t.Context(), "web.nix", source)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(got, "\n")
	if len(lines) != 3 || lines[0] != "line 1, column 150: syntax error" {
		t.Fatalf("problem = %q", got)
	}
	src := strings.TrimPrefix(lines[1], sourceIndent)
	runes := []rune(src)
	if len(runes) > maxSourceWidth || !strings.HasPrefix(src, "…") || !strings.HasSuffix(src, "…") {
		t.Fatalf("source line was not cut to %d columns: %q", maxSourceWidth, src)
	}
	spaces := strings.Count(strings.TrimPrefix(lines[2], sourceIndent), " ")
	if spaces >= len(runes) || runes[spaces] != '?' {
		t.Fatalf("caret is not under column 150: %q\n%s", lines[1], lines[2])
	}
}

// A check that could not read a file stores no result.
func TestFailedCheckIsNotStored(t *testing.T) {
	s, _ := newService(t)
	if _, err := s.Create(t.Context(), "site"); err != nil {
		t.Fatal(err)
	}
	killed := cmdrunner.Result{ExitCode: -1}
	s.r = parseRunner{t: t, result: killed}
	if _, err := s.Check(t.Context(), "site", nil); code(err) != checkFailed {
		t.Fatalf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	s.r = cancelRunner{parseRunner{t: t, result: killed}, cancel}
	if _, err := s.Check(ctx, "site", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if d, err := s.Get(t.Context(), "site"); err != nil || d.Check != nil {
		t.Fatalf("stored check = %+v, %v", d.Check, err)
	}
}

// A file that could not be read hides no problem found in the others.
func TestUnreadFileKeepsProblems(t *testing.T) {
	s, _ := newService(t)
	if _, err := s.Create(t.Context(), "site"); err != nil {
		t.Fatal(err)
	}
	s.r = parseRunner{t: t, result: cmdrunner.Result{ExitCode: -1}}
	c, err := s.Check(t.Context(), "site", &[]DraftChange{write("homelab-stack.json", "{")})
	if err != nil || c.OK || len(c.Problems) != 1 || c.Problems[0].File != "homelab-stack.json" {
		t.Fatalf("a bad manifest: %+v, %v", c, err)
	}
	s.r = firstUnread{parseRunner{t: t, result: cmdrunner.Result{ExitCode: 1,
		Stderr: `@nix {"code":"parse","raw_msg":"syntax error","line":1,"column":1}`}}, new(int)}
	c, err = s.Check(t.Context(), "site", &[]DraftChange{write("a.nix", "{ }"), write("b.nix", "{")})
	if err != nil || c.OK || len(c.Problems) != 2 || c.Problems[0].File != "b.nix" || c.Problems[1].File != "flake.nix" {
		t.Fatalf("a bad file after an unread one: %+v, %v", c, err)
	}
}

// firstUnread fails to read the first file.
type firstUnread struct {
	parseRunner
	n *int
}

func (r firstUnread) Run(ctx context.Context, c cmdrunner.Cmd) (cmdrunner.Result, error) {
	if c.Name == "iets" {
		if *r.n++; *r.n == 1 {
			r.result = cmdrunner.Result{ExitCode: -1}
		}
	}
	return r.parseRunner.Run(ctx, c)
}

func TestParseNixTimeout(t *testing.T) {
	s, _ := newService(t)
	s.r = parseRunner{t: t, result: cmdrunner.Result{ExitCode: -1}}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := s.parseNix(ctx, "web.nix", "{ }"); code(err) != checkFailed || !strings.Contains(err.Error(), "Could not check web.nix: the check timed out.") {
		t.Fatalf("err = %v", err)
	}
}

// cancelRunner is a client that leaves while a file is parsed.
type cancelRunner struct {
	parseRunner
	cancel context.CancelFunc
}

func (r cancelRunner) Run(ctx context.Context, c cmdrunner.Cmd) (cmdrunner.Result, error) {
	if c.Name == "iets" {
		defer r.cancel()
	}
	return r.parseRunner.Run(ctx, c)
}

func TestCheckParsesFlakeNix(t *testing.T) {
	if _, err := exec.LookPath("iets"); err != nil {
		t.Skip("iets is not installed")
	}
	s, _ := newService(t)
	ctx := context.Background()
	s.r = cmdrunner.OS{}
	if _, err := s.r.Run(ctx, cmdrunner.Cmd{Module: "drafts", Name: "true", MemoryMax: 256 << 20}); err != nil {
		t.Skip("systemd scope unavailable:", err)
	}
	if _, err := s.Create(ctx, "site"); err != nil {
		t.Fatal(err)
	}
	changes := []DraftChange{write("flake.nix", "{{{{\n  outputs !!= _: { nixosModules.default = { }; };\n}\n")}
	c, err := s.Check(ctx, "site", &changes)
	if err != nil {
		t.Fatal(err)
	}
	if c.OK || len(c.Problems) != 1 || c.Problems[0].File != "flake.nix" ||
		!strings.HasPrefix(c.Problems[0].Message, "line 1, column 2: syntax error") ||
		!strings.Contains(c.Problems[0].Message, "\n  {{{{") {
		t.Fatalf("check = %+v", c)
	}
	if c, _ := s.Check(ctx, "site", &[]DraftChange{}); !c.OK {
		t.Fatalf("the template: %+v", c)
	}
	// Another Nix file is parsed when it changed, under its own path.
	changes = []DraftChange{write("modules/web.nix", "{ x = ; }\n")}
	c, err = s.Check(ctx, "site", &changes)
	if err != nil || c.OK || len(c.Problems) != 1 || c.Problems[0].File != "modules/web.nix" {
		t.Fatalf("check = %+v, %v", c, err)
	}
	if _, err := s.Save(ctx, "site", DraftSave{Changes: changes}); err != nil {
		t.Fatal(err)
	}
	// A check of the saved files parses every Nix file.
	if c, _ := s.Check(ctx, "site", nil); c.OK || len(c.Problems) != 1 || c.Problems[0].File != "modules/web.nix" {
		t.Fatalf("saved check = %+v", c)
	}
	changes = []DraftChange{write("modules/web.nix", "{\n  x = a: foo;\n}")}
	c, err = s.Check(ctx, "site", &changes)
	if err != nil || len(c.Problems) != 1 || c.Problems[0].Message != "line 2, column 10: undefined variable 'foo'\n    x = a: foo;\n           ^" {
		t.Fatalf("undefined variable = %+v, %v", c, err)
	}
}

func TestSaveAddsRenamesAndDeletesFiles(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	d, err := s.Create(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	// A binary file in the repo is listed, kept and never sent.
	png := []byte{0x89, 'P', 'N', 'G', 0, 1, 2}
	if err := os.WriteFile(filepath.Join(s.repo("site"), "logo.png"), png, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := s.git(ctx, s.repo("site"), "add", "logo.png"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.commit(ctx, "site", "Logo"); err != nil {
		t.Fatal(err)
	}

	d, err = s.Save(ctx, "site", DraftSave{Changes: []DraftChange{
		write("modules/web/default.nix", "{ }\n"),
		write("README", "hello\n"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(paths(d), " "); got != "README flake.nix homelab-stack.json logo.png modules/web/default.nix" {
		t.Fatalf("files = %s", got)
	}
	for _, f := range d.Files {
		if f.Path == "logo.png" && (!f.Binary || f.Content != "" || f.Size != int64(len(png))) {
			t.Fatalf("logo = %+v", f)
		}
	}
	// A rename is a delete and a write; the emptied folder goes.
	d, err = s.Save(ctx, "site", DraftSave{Changes: []DraftChange{
		{Path: "modules/web/default.nix", Delete: true},
		write("web.nix", "{ }\n"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(paths(d), " "); got != "README flake.nix homelab-stack.json logo.png web.nix" {
		t.Fatalf("files = %s", got)
	}
	if _, err := os.Stat(filepath.Join(s.repo("site"), "modules")); !os.IsNotExist(err) {
		t.Fatalf("modules/ is left: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(s.repo("site"), "logo.png")); string(b) != string(png) {
		t.Fatal("the binary file changed")
	}
	status, err := s.git(ctx, s.repo("site"), "status", "--porcelain")
	if err != nil || status != "" {
		t.Fatalf("the working tree is not committed: %q, %v", status, err)
	}

	// Refused changes leave the draft as it was.
	for _, tc := range []struct {
		change DraftChange
		code   string
	}{
		{DraftChange{Path: "flake.nix", Delete: true}, "required_file"},
		{DraftChange{Path: "nothing.nix", Delete: true}, "unknown_file"},
		{write("../escape", "x"), "invalid_path"},
		{write("/etc/x", "x"), "invalid_path"},
		{write("a//b", "x"), "invalid_path"},
		{write(".git/config", "x"), "invalid_path"},
		{write("sub/.git/hooks/x", "x"), "invalid_path"},
		{write("README/x", "x"), "path_taken"},
		{write("web.nix/x", "x"), "path_taken"},
		{DraftChange{Path: "README"}, "invalid_change"},
		{write(strings.Repeat("a", maxPath+1), "x"), "invalid_path"},
		{write("big", strings.Repeat("a", maxFile+1)), "file_too_large"},
	} {
		if _, err := s.Save(ctx, "site", DraftSave{Changes: []DraftChange{write("ok.nix", "{ }\n"), tc.change}}); code(err) != tc.code {
			t.Errorf("%s: err = %v, want %s", tc.change.Path, err, tc.code)
		}
	}
	after, err := s.Get(ctx, "site")
	if err != nil || after.Rev != d.Rev || len(after.Files) != len(d.Files) {
		t.Fatalf("a refused save changed the draft: %+v, %v", paths(after), err)
	}
}

func TestSaveRefusesTooManyFiles(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	if _, err := s.Create(ctx, "site"); err != nil {
		t.Fatal(err)
	}
	var changes []DraftChange
	for i := range maxFiles {
		changes = append(changes, write(fmt.Sprintf("f/%d", i), "x"))
	}
	if _, err := s.Save(ctx, "site", DraftSave{Changes: changes}); code(err) != "too_many_files" {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateFromCopiesATree(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	src := t.TempDir()
	tmpl := Template("photos")
	for p, content := range map[string]string{
		"homelab-stack.json": tmpl["homelab-stack.json"], "flake.nix": tmpl["flake.nix"],
		"modules/app.nix": "{ }\n", ".git/HEAD": "ref: refs/heads/main\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, p), []byte(content), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(src, "run.sh"), []byte("#!/bin/sh\n"), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := s.createFrom(ctx, "photos", src, "Copy of github:o/photos at abc", ""); err != nil {
		t.Fatal(err)
	}
	d, err := s.Get(ctx, "photos")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(paths(d), " "); got != "flake.nix homelab-stack.json modules/app.nix run.sh" {
		t.Fatalf("files = %s", got)
	}
	if fi, err := os.Stat(filepath.Join(s.repo("photos"), "run.sh")); err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("run.sh = %v, %v", fi.Mode(), err)
	}
	if msg, _ := s.git(ctx, s.repo("photos"), "log", "-1", "--format=%s"); msg != "Copy of github:o/photos at abc" {
		t.Fatalf("commit = %q", msg)
	}
	// A tree without the stack's files is not a stack.
	if err := s.createFrom(ctx, "empty", t.TempDir(), "x", ""); code(err) != "not_a_stack" {
		t.Fatalf("empty: %v", err)
	}
	if _, err := os.Stat(s.repo("empty")); !os.IsNotExist(err) {
		t.Fatalf("a failed copy left its repo: %v", err)
	}
}
