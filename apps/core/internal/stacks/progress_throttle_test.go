package stacks

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store"
)

func emitNixProgressLines(onLine func(stream, line string), nCopy, nBuild int) time.Duration {
	start := time.Now()
	onLine("stderr", `@nix {"action":"start","id":1,"type":103,"level":3}`)
	onLine("stderr", `@nix {"action":"start","id":2,"type":100,"level":3,"fields":["/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-big-pkg"]}`)
	onLine("stderr", `@nix {"action":"result","id":1,"type":106,"fields":[100,340000000]}`)
	for i := 1; i <= nCopy; i++ {
		onLine("stderr", fmt.Sprintf(`@nix {"action":"result","id":2,"type":105,"fields":[%d,340000000,1,0]}`, i*1000))
	}
	onLine("stderr", `@nix {"action":"stop","id":2}`)
	onLine("stderr", `@nix {"action":"stop","id":1}`)

	onLine("stderr", fmt.Sprintf(`@nix {"action":"msg","level":3,"msg":"these %d derivations will be built:"}`, nBuild))
	onLine("stderr", `@nix {"action":"start","id":10,"type":104,"level":3}`)
	for i := 1; i <= nBuild; i++ {
		onLine("stderr", fmt.Sprintf(`@nix {"action":"result","id":10,"type":105,"fields":[%d,%d,1,0]}`, i, nBuild))
	}
	onLine("stderr", `@nix {"action":"stop","id":10}`)
	return time.Since(start)
}

func TestBulkUpdateThousandsOfNixProgressLinesBoundedCommits(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	svc.mu.Lock()
	svc.jobs = nil
	svc.mu.Unlock()
	addBuiltStack(t, svc, fs, h, "alpha", true)
	addBuiltStack(t, svc, fs, h, "beta", true)

	fs.set("rev-alpha-2", `{"version":"1.0","name":"alpha","nixpkgs":"nixos-unstable","health":{"units":["alpha.service"]}}`)
	if _, err := svc.Fetch(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "alpha", "rev-alpha-2"); err != nil {
		t.Fatal(err)
	}
	fs.set("rev-beta-2", `{"version":"1.0","name":"beta","nixpkgs":"nixos-unstable","health":{"units":["beta.service"]}}`)
	if _, err := svc.Fetch(ctx, "beta"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "beta", "rev-beta-2"); err != nil {
		t.Fatal(err)
	}

	var totalEmit time.Duration
	origRunner := svc.r
	wrapped := &ctxRunner{base: origRunner}
	wrapped.setHook(func(rctx context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error) {
		if c.Name == "iets" && len(c.Args) > 3 && c.Args[3] == "build" && c.OnLine != nil {
			totalEmit += emitNixProgressLines(c.OnLine, 1000, 1000)
			res, err := origRunner.Run(rctx, cmdrunner.Cmd{
				Module: c.Module, Name: c.Name, Args: c.Args, Env: c.Env,
				DropStderr: c.DropStderr,
			})
			return true, res, err
		}
		return false, cmdrunner.Result{}, nil
	})
	svc.r = wrapped
	svc.UseJobs(j)

	commitsBefore := svc.st.TxCommits()
	res, err := svc.UpdateAllWithJob(ctx, nil)
	if err != nil {
		t.Fatalf("UpdateAllWithJob: %v", err)
	}
	if res.JobId == nil {
		t.Fatalf("UpdateAllWithJob missing JobId: %+v", res)
	}
	updJob := waitForJobTerminal(t, j, *res.JobId)
	commits := svc.st.TxCommits() - commitsBefore
	t.Logf("bulk update (4000 nix progress lines across 2 stacks): tx_commits=%d producer_emit=%s state=%s", commits, totalEmit, updJob.State)

	if updJob.State != jobs.StateCompleted {
		t.Fatalf("job state = %s, want completed (%+v)", updJob.State, updJob)
	}
	if commits > 25 {
		t.Fatalf("tx_commits = %d, want <= 25 for 4000 nix progress lines", commits)
	}
	if totalEmit > 2*time.Second {
		t.Fatalf("producer emit took %s, want <= 2s (progress writes must not throttle nix output)", totalEmit)
	}
}

func TestSingleStackUpdateThousandsOfNixProgressLinesBoundedCommits(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	svc.mu.Lock()
	svc.jobs = nil
	svc.mu.Unlock()
	addBuiltStack(t, svc, fs, h, "alpha", true)

	fs.set("rev-alpha-2", `{"version":"1.0","name":"alpha","nixpkgs":"nixos-unstable","health":{"units":["alpha.service"]}}`)
	if _, err := svc.Fetch(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "alpha", "rev-alpha-2"); err != nil {
		t.Fatal(err)
	}

	var totalEmit time.Duration
	origRunner := svc.r
	wrapped := &ctxRunner{base: origRunner}
	wrapped.setHook(func(rctx context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error) {
		if c.Name == "iets" && len(c.Args) > 3 && c.Args[3] == "build" && c.OnLine != nil {
			totalEmit += emitNixProgressLines(c.OnLine, 1000, 1000)
			res, err := origRunner.Run(rctx, cmdrunner.Cmd{
				Module: c.Module, Name: c.Name, Args: c.Args, Env: c.Env,
				DropStderr: c.DropStderr,
			})
			return true, res, err
		}
		return false, cmdrunner.Result{}, nil
	})
	svc.r = wrapped
	svc.UseJobs(j)

	commitsBefore := svc.st.TxCommits()
	_, err := svc.Update(ctx, "alpha")
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	list := waitForJobCount(t, j, 1)
	updJob := waitForJobTerminal(t, j, list[0].ID)
	commits := svc.st.TxCommits() - commitsBefore
	t.Logf("single stack update (2000 nix progress lines): tx_commits=%d producer_emit=%s state=%s", commits, totalEmit, updJob.State)

	if updJob.State != jobs.StateCompleted {
		t.Fatalf("job state = %s, want completed (%+v)", updJob.State, updJob)
	}
	if commits > 15 {
		t.Fatalf("tx_commits = %d, want <= 15 for 2000 nix progress lines", commits)
	}
	if totalEmit > 2*time.Second {
		t.Fatalf("producer emit took %s, want <= 2s", totalEmit)
	}
}

func TestSingleStackUpdatePipeDrainsIndependentlyOfDatabase(t *testing.T) {
	t.Parallel()
	svc, j, fs, h, _ := newJobsRuntime(t)
	ctx := context.Background()

	svc.mu.Lock()
	svc.jobs = nil
	svc.mu.Unlock()
	addBuiltStack(t, svc, fs, h, "alpha", true)

	fs.set("rev-alpha-2", `{"version":"1.0","name":"alpha","nixpkgs":"nixos-unstable","health":{"units":["alpha.service"]}}`)
	if _, err := svc.Fetch(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "alpha", "rev-alpha-2"); err != nil {
		t.Fatal(err)
	}

	origRunner := svc.r
	wrapped := &ctxRunner{base: origRunner}
	var childDur time.Duration
	var childTimedOut bool
	wrapped.setHook(func(rctx context.Context, c cmdrunner.Cmd) (bool, cmdrunner.Result, error) {
		if c.Name == "iets" && len(c.Args) > 3 && c.Args[3] == "build" && c.OnLine != nil {
			fakeRes, err := origRunner.Run(rctx, cmdrunner.Cmd{
				Module: c.Module, Name: c.Name, Args: c.Args, Env: c.Env,
				DropStderr: c.DropStderr,
			})
			if err != nil {
				return true, fakeRes, err
			}
			// Hold a SQLite write transaction open for the entire duration of the
			// child process (releasing only once the child finishes, or after a 3s
			// safety deadline). If pipe draining waited on SQLite, the child would
			// fill the 64 KiB kernel pipe buffer and stall until the safety deadline.
			locked := make(chan struct{})
			release := make(chan struct{})
			txDone := make(chan error, 1)
			go func() {
				txDone <- svc.st.Tx(context.Background(), func(_ *store.Queries) error {
					close(locked)
					select {
					case <-release:
					case <-time.After(3 * time.Second):
						childTimedOut = true
					}
					return nil
				})
			}()
			<-locked

			start := time.Now()
			realRes, runErr := (cmdrunner.OS{}).Run(rctx, cmdrunner.Cmd{
				Module:     "stacks",
				Name:       os.Args[0],
				Args:       []string{"-test.run=^TestNixProgressProducerHelper$"},
				Env:        []string{"HOMELAB_NIX_PROGRESS_HELPER=1", "HOMELAB_NIX_OUT_PATH=" + strings.TrimSpace(fakeRes.Stdout)},
				DropStderr: true,
				OnLine:     c.OnLine,
			})
			childDur = time.Since(start)
			close(release)
			<-txDone
			return true, realRes, runErr
		}
		return false, cmdrunner.Result{}, nil
	})
	svc.r = wrapped
	svc.UseJobs(j)

	commitsBefore := svc.st.TxCommits()
	if _, err := svc.Update(ctx, "alpha"); err != nil {
		t.Fatalf("Update: %v", err)
	}
	list := waitForJobCount(t, j, 1)
	updJob := waitForJobTerminal(t, j, list[0].ID)
	commits := svc.st.TxCommits() - commitsBefore
	t.Logf("real subprocess (4000 nix lines while DB locked): child_dur=%s tx_commits=%d timed_out=%v", childDur, commits, childTimedOut)

	if updJob.State != jobs.StateCompleted {
		t.Fatalf("job state = %s, want completed (%+v)", updJob.State, updJob)
	}
	if childTimedOut {
		t.Fatalf("child process stalled waiting for SQLite write lock (child_dur=%s)", childDur)
	}
	if commits > 15 {
		t.Fatalf("tx_commits = %d, want <= 15", commits)
	}
}

// TestNixProgressProducerHelper writes thousands of @nix progress lines to
// stderr (~300 KiB, well above the 64 KiB kernel pipe buffer) when invoked as a
// child process by TestSingleStackUpdatePipeDrainsIndependentlyOfDatabase.
func TestNixProgressProducerHelper(t *testing.T) {
	if os.Getenv("HOMELAB_NIX_PROGRESS_HELPER") == "" {
		return
	}
	var sb strings.Builder
	sb.WriteString("@nix {\"action\":\"start\",\"id\":1,\"type\":103,\"level\":3}\n")
	sb.WriteString("@nix {\"action\":\"start\",\"id\":2,\"type\":100,\"level\":3,\"fields\":[\"/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-big-pkg\"]}\n")
	sb.WriteString("@nix {\"action\":\"msg\",\"level\":3,\"msg\":\"these 2000 derivations will be built:\"}\n")
	sb.WriteString("@nix {\"action\":\"start\",\"id\":10,\"type\":104,\"level\":3}\n")
	for i := 1; i <= 2000; i++ {
		fmt.Fprintf(&sb, "@nix {\"action\":\"result\",\"id\":2,\"type\":105,\"fields\":[%d,340000000,1,0]}\n", i*1000)
		fmt.Fprintf(&sb, "@nix {\"action\":\"result\",\"id\":10,\"type\":105,\"fields\":[%d,2000,1,0]}\n", i)
	}
	sb.WriteString("@nix {\"action\":\"stop\",\"id\":10}\n")
	sb.WriteString("@nix {\"action\":\"stop\",\"id\":2}\n")
	sb.WriteString("@nix {\"action\":\"stop\",\"id\":1}\n")
	_, _ = os.Stderr.WriteString(sb.String())
	_, _ = os.Stdout.WriteString(os.Getenv("HOMELAB_NIX_OUT_PATH") + "\n")
	os.Exit(0)
}
