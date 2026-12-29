package stacks

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/services"
	"homelab-ngx.com/core/internal/store"
)

func attempts(t *testing.T, svc *Service) []StackUpdate {
	t.Helper()
	l, err := svc.Updates(context.Background(), "immich", 0)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestAttemptsRecordInstallAndUpdateWithTheirPackageChanges(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	// iets exits 1 when the closures differ.
	h.On("iets", "diff", "--closure", "--json", "/nix/store/aaaaaaa1-system", "/nix/store/bbbbbbb2-system").
		FailCode(1, `{"a":"/nix/store/aaaaaaa1-system","b":"/nix/store/bbbbbbb2-system","equal":false,`+
			`"packages":[{"change":"changed","name":"immich","a":["2.3.0"],"b":["2.4.0"]}]}`)
	finished(t, svc, svc.Start)
	release(t, svc, fs, "bbbbbbb2", immichManifest)
	finished(t, svc, svc.Update)

	l := attempts(t, svc)
	if len(l) != 2 {
		t.Fatalf("attempts = %+v", l)
	}
	up, in := l[0], l[1]
	if in.Kind != "install" || in.Result != "healthy" || in.ToGeneration != 1 || in.FromGeneration != 0 || in.FinishedAt == nil {
		t.Errorf("install = %+v", in)
	}
	if up.Kind != "update" || up.Result != "healthy" || up.Rev != "bbbbbbb2" || up.FromGeneration != 1 || up.ToGeneration != 2 {
		t.Errorf("update = %+v", up)
	}
	if len(up.Changes) != 1 || up.Changes[0].Name != "immich" || up.Changes[0].To != "2.4.0" {
		t.Errorf("changes = %+v", up.Changes)
	}
	one, err := svc.UpdateAttempt(context.Background(), up.Id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(one.Log, "building bbbbbbb2") || !strings.Contains(one.Log, "running generation 2") {
		t.Errorf("log:\n%s", one.Log)
	}
}

func TestPackageChanges(t *testing.T) {
	t.Parallel()
	const equal = `{"a":"/a","b":"/b","equal":true,"packages":[]}`
	const differ = `{"a":"/a","b":"/b","equal":false,"packages":[{"change":"changed","name":"immich","a":["2.3.0"],"b":["2.4.0"]}]}`
	for _, c := range []struct {
		name, out string
		code      int
		changes   int
		err       string // "" = none
	}{
		{"equal", equal, 0, 0, ""},
		{"different", differ, 1, 1, ""},
		{"not started", "", 1, 0, "exited with code 1: no scope"},
		{"failed", "", 2, 0, "exited with code 2: no scope"},
		{"not a diff", "{}", 0, 0, "no packages list"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newFakeHost()
			h.On("iets").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
				res := cmdrunner.Result{Cmd: "iets", ExitCode: c.code, Stdout: c.out}
				if c.code == 0 {
					return res, nil
				}
				res.Stderr = "no scope"
				return res, &cmdrunner.Error{Result: res}
			})
			got, err := (&Service{r: h}).packageChanges(context.Background(), "/a", "/b")
			if len(got) != c.changes {
				t.Errorf("changes = %+v, want %d", got, c.changes)
			}
			if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("err = %v, want %q", err, c.err)
			}
		})
	}
}

func TestAttemptsRecordARollbackAndItsReason(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	svc.healthTimeout = 0
	finished(t, svc, svc.Start)
	h.unhealthy["/nix/store/bbbbbbb2-system"] = true
	release(t, svc, fs, "bbbbbbb2", strings.Replace(immichManifest, `"port": 2283, "max_body": "50GB"`, `"port": 3001`, 1))
	finished(t, svc, svc.Update)

	up := attempts(t, svc)[0]
	if up.Result != "rolled_back" || !strings.Contains(up.Reason, "immich-server.service is failed") || up.ToGeneration != 2 {
		t.Errorf("attempt = %+v", up)
	}
}

func TestAttemptsRecordAFailedBuild(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	finished(t, svc, svc.Start)
	release(t, svc, fs, "bbbbbbb2", immichManifest)
	h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "build").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		c.OnLine("stderr", "error: builder for '/nix/store/x.drv' failed")
		return fail(1, "")
	})
	finished(t, svc, svc.Update)

	up := attempts(t, svc)[0]
	if up.Result != "build_failed" || up.ToGeneration != 0 {
		t.Errorf("attempt = %+v", up)
	}
	one, _ := svc.UpdateAttempt(context.Background(), up.Id)
	if !strings.Contains(one.Log, "builder for '/nix/store/x.drv' failed") {
		t.Errorf("log:\n%s", one.Log)
	}
}

func TestADaemonRestartMarksAttemptsInterrupted(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	ctx := context.Background()
	if _, err := svc.st.Queries().InsertStackUpdate(ctx, store.InsertStackUpdateParams{Stack: "immich", Kind: "update", Now: 1}); err != nil {
		t.Fatal(err)
	}
	svc.StartWanted(ctx)
	if a := attempts(t, svc)[0]; a.Result != "interrupted" || a.FinishedAt == nil {
		t.Errorf("attempt = %+v", a)
	}
}

func TestRollbackToAChosenGeneration(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	finished(t, svc, svc.Start)
	release(t, svc, fs, "bbbbbbb2", immichManifest)
	finished(t, svc, svc.Update)
	release(t, svc, fs, "ccccccc3", immichManifest)
	finished(t, svc, svc.Update)

	ctx := context.Background()
	_, err := svc.Rollback(ctx, "immich", 3)
	wantCode(t, err, 409, "generation_unavailable")
	_, err = svc.Rollback(ctx, "immich", 9)
	wantCode(t, err, 409, "generation_unavailable")

	s := finished(t, svc, func(ctx context.Context, name string) (Stack, error) { return svc.Rollback(ctx, name, 1) })
	if s.Generation != 1 || h.current != 1 || s.Operation.Error != "" {
		t.Errorf("generation=%d profile=%d operation=%+v", s.Generation, h.current, s.Operation)
	}
	if a := attempts(t, svc)[0]; a.Kind != "rollback" || a.FromGeneration != 3 || a.ToGeneration != 1 || a.Rev != "aaaaaaa1" || a.Result != "healthy" {
		t.Errorf("attempt = %+v", a)
	}
}

func TestUpdateAllSkipsStacksThatWaitForApproval(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newRuntime(t)
	finished(t, svc, svc.Start)
	ctx := context.Background()

	// A commit that asks for a new grant is not approved, so nothing runs.
	fs.set("bbbbbbb2", strings.Replace(immichManifest, `{"to": "host", "port": 25}`, `{"to": "host", "port": 25}, {"to": "192.168.1.102/32", "port": 1883}`, 1))
	if _, err := svc.Fetch(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if s, _ := svc.Get(ctx, "immich"); s.UpdateState != NeedsApproval {
		t.Fatalf("update state = %s", s.UpdateState)
	}
	if q, err := svc.UpdateAll(ctx); err != nil || len(q) != 0 {
		t.Fatalf("queued = %v, %v", q, err)
	}

	release(t, svc, fs, "ccccccc3", immichManifest)
	if s, _ := svc.Get(ctx, "immich"); s.UpdateState != CommitsAvailable {
		t.Fatalf("update state = %s", s.UpdateState)
	}
	q, err := svc.UpdateAll(ctx)
	if err != nil || len(q) != 1 || q[0] != "immich" {
		t.Fatalf("queued = %v, %v", q, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		s, _ := svc.Get(ctx, "immich")
		if s.Generation == 2 && s.Operation != nil && s.Operation.FinishedAt != nil {
			if s.UpdateState != UpToDate {
				t.Errorf("update state after = %s", s.UpdateState)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("update all did not update immich: %+v", s.Operation)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestUsageComesFromTheSampler(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	finished(t, svc, svc.Start)
	ctx := context.Background()
	if got := svc.Measured(ctx); len(got) != 1 || got[0].Name != "immich" || !slices.Contains(got[0].Units, "immich-server.service") {
		t.Fatalf("measured = %+v", got)
	}
	svc.SetUsage(func(key string) *services.Usage {
		switch key {
		case "immich":
			return &services.Usage{CpuPercent: 50, MemoryBytes: 3000}
		case "immich/immich-server.service":
			return &services.Usage{MemoryBytes: 600}
		}
		return nil
	})
	if u := svc.usageOf("immich"); u == nil || u.MemoryBytes != 3000 || u.CpuPercent != 50 {
		t.Fatalf("stack usage = %+v", u)
	}
	for _, x := range svc.Units(ctx) {
		if x.Unit == "immich-server.service" && (x.Usage == nil || x.Usage.MemoryBytes != 600) {
			t.Errorf("unit usage = %+v", x.Usage)
		}
	}
}

func TestGitHistoryReadsALocalCheckout(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	commit := func(msg string) string {
		_ = os.WriteFile(filepath.Join(repo, "f"), []byte(msg), 0o644)
		run("add", "f")
		run("commit", "-q", "-m", msg)
		return run("rev-parse", "HEAD")
	}
	first := commit("first")
	commit("second")
	head := commit("third")

	// The test runs as the checkout's owner; impersonating it needs root.
	h := gitHistory{r: cmdrunner.OS{}, ownerOf: func(string) string { return "" }}
	ctx := context.Background()
	got, dirty, err := h.Log(ctx, "x", "git+file://"+repo, first, head)
	if err != nil {
		t.Fatal(err)
	}
	if dirty || len(got) != 2 || got[0].Subject != "third" || got[1].Subject != "second" || got[0].Rev != head {
		t.Fatalf("commits = %+v dirty=%v", got, dirty)
	}
	_ = os.WriteFile(filepath.Join(repo, "f"), []byte("edited"), 0o644)
	if _, dirty, _ := h.Log(ctx, "x", "git+file://"+repo, head, head); !dirty {
		t.Error("an edited checkout is not dirty")
	}
	// An unknown since lists the last commits instead.
	if got, _, _ := h.Log(ctx, "x", "git+file://"+repo, strings.Repeat("0", 40), head); len(got) != 3 {
		t.Errorf("commits = %+v", got)
	}
}

func TestALocalSourceReadsItsCommittedTree(t *testing.T) {
	t.Parallel()
	h := newFakeHost()
	h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "flake", "prefetch").
		Reply(`{"hash":"sha256-abc+/=","storePath":"/nix/store/xyz-source","locked":{"type":"git","rev":"r1"}}`)
	svc := &Service{r: h, ownerOf: func(string) string { return "alice" }}
	ref, err := svc.buildRef(context.Background(), "git+file:///home/alice/repos/x?ref=HEAD&rev=r1")
	if err != nil || ref != "path:/nix/store/xyz-source?narHash=sha256-abc%2B%2F%3D" {
		t.Fatalf("buildRef = %q, %v", ref, err)
	}
	// A path owned by root (or with no local owner) is still copied into the
	// store: Nix's pure evaluation refuses an absolute path in the wrapper.
	svc.ownerOf = func(string) string { return "" }
	ref, err = svc.buildRef(context.Background(), "git+file:///srv/root/repo?ref=HEAD&rev=r1")
	if err != nil || ref != "path:/nix/store/xyz-source?narHash=sha256-abc%2B%2F%3D" {
		t.Fatalf("root-owned buildRef = %q, %v", ref, err)
	}
	calls := h.CallsMatching("iets", "nix")
	if len(calls) != 2 || calls[0].AsUser != "alice" || calls[1].AsUser != "" {
		t.Errorf("prefetch calls = %+v", calls)
	}
	if ref, _ := svc.buildRef(context.Background(), "github:o/r/r1"); ref != "github:o/r/r1" {
		t.Errorf("a remote is built as is: %q", ref)
	}
}

func TestAttemptNotifications(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	finished(t, svc, svc.Start)
	h.mu.Lock()
	installSent := slices.Clone(h.sent)
	h.sent = nil
	h.mu.Unlock()
	if len(installSent) != 1 || installSent[0].Severity != notifications.Info || installSent[0].Event != "stack.install" || installSent[0].Title != "Stack immich installed" {
		t.Fatalf("install sent = %+v", installSent)
	}

	release(t, svc, fs, "bbbbbbb2", immichManifest)
	finished(t, svc, svc.Update)
	h.mu.Lock()
	updateSent := slices.Clone(h.sent)
	h.sent = nil
	h.mu.Unlock()
	if len(updateSent) != 1 || updateSent[0].Severity != notifications.Info || updateSent[0].Event != "stack.update" || updateSent[0].Title != "Stack immich updated" {
		t.Fatalf("update sent = %+v", updateSent)
	}

	if _, err := svc.Rollback(context.Background(), "immich", 1); err != nil {
		t.Fatal(err)
	}
	finishedWait(t, svc, "immich")
	h.mu.Lock()
	rbSent := slices.Clone(h.sent)
	h.sent = nil
	h.mu.Unlock()
	if len(rbSent) != 1 || rbSent[0].Severity != notifications.Info || rbSent[0].Event != "stack.rollback" || rbSent[0].Title != "Stack immich rolled back" {
		t.Fatalf("rollback sent = %+v", rbSent)
	}

	release(t, svc, fs, "ccccccc3", immichManifest)
	h.On("iets", "nix", "--extra-experimental-features", "nix-command flakes", "build").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		return fail(1, "")
	})
	finished(t, svc, svc.Update)
	h.mu.Lock()
	failSent := slices.Clone(h.sent)
	h.mu.Unlock()
	if len(failSent) != 1 || failSent[0].Severity != notifications.Alert || failSent[0].Event != "stack.update" || failSent[0].Title != "Stack immich build failed" {
		t.Fatalf("build fail sent = %+v", failSent)
	}
}

func finishedWait(t *testing.T, svc *Service, name string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		s, err := svc.Get(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		if s.Operation == nil || s.Operation.FinishedAt != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("stack %s operation never finished", name)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestBuildLog(t *testing.T) {
	t.Parallel()

	var empty BuildLog
	if got := empty.String(); got != "" {
		t.Fatalf("empty log = %q", got)
	}

	var small BuildLog
	small.Line("step 1")
	small.Line("step 2")
	if got := small.String(); got != "step 1\nstep 2\n" {
		t.Fatalf("small log = %q", got)
	}

	// Filling head and part of tail without exceeding maxBuildLog drops nothing.
	var mid BuildLog
	mid.Line("head-first")
	mid.Line(strings.Repeat("a", maxBuildLog/2-len("head-first\n")-1))
	mid.Line("tail-last")
	got := mid.String()
	if strings.Contains(got, "bytes left out") {
		t.Fatalf("within-cap log unexpectedly dropped bytes")
	}
	if !strings.HasPrefix(got, "head-first\n") || !strings.HasSuffix(got, "tail-last\n") {
		t.Fatalf("within-cap log lost head or tail")
	}

	// Exceeding maxBuildLog keeps head, drops middle on a line boundary, and keeps newest tail.
	var big BuildLog
	pad := strings.Repeat("x", 1024)
	big.Line("HEAD-MARKER-" + pad[:1011]) // 1024 bytes with '\n'
	for i := range 400 {
		big.Line(fmt.Sprintf("%03d-%s", i, pad[:1019]))
	}
	tailLine := fmt.Sprintf("TAIL-MARKER-%s", pad[:1011])
	big.Line(tailLine)
	out := big.String()
	if !strings.HasPrefix(out, "HEAD-MARKER-") {
		t.Fatalf("capped log lost head: %.40q", out)
	}
	if !strings.HasSuffix(out, tailLine+"\n") {
		t.Fatalf("capped log lost tail: %q", out[max(0, len(out)-40):])
	}
	if !strings.Contains(out, "[… ") || !strings.Contains(out, " bytes left out …]\n") {
		t.Fatalf("capped log missing drop marker")
	}
	if len(out) > maxBuildLog+64 {
		t.Fatalf("capped log grew too large: %d > %d", len(out), maxBuildLog+64)
	}
}
