package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestFreezeKeepsTheStackRunningAndThawLetsItGo(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	ctx := context.Background()
	_, err := svc.Freeze(ctx, "immich")
	wantCode(t, err, http.StatusConflict, "stack_not_running")

	finished(t, svc, svc.Start)
	s, err := svc.Freeze(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Frozen || !s.Running {
		t.Fatalf("frozen=%v running=%v", s.Frozen, s.Running)
	}
	if n := len(h.CallsMatching("systemctl", "freeze", "--", "immich.scope")); n != 1 {
		t.Fatalf("freeze calls = %d; the scope is what freezes", n)
	}
	// The freeze held the slot for a moment only: the start stays the
	// stack's last operation.
	if s.Operation == nil || s.Operation.Kind != "start" {
		t.Errorf("operation = %+v", s.Operation)
	}

	s, err = svc.Thaw(ctx, "immich")
	if err != nil || s.Frozen || !s.Running {
		t.Fatalf("thaw: frozen=%v running=%v err=%v", s.Frozen, s.Running, err)
	}
	// A thaw of a stack that is not frozen does nothing.
	if _, err := svc.Thaw(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if n := len(h.CallsMatching("systemctl", "thaw")); n != 1 {
		t.Errorf("thaw calls = %d", n)
	}
}

func TestAFrozenStackRefusesWhatWouldCallIntoIt(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()
	finished(t, svc, svc.Start)
	release(t, svc, fs, "bbbbbbb2", immichManifest)
	if _, err := svc.Freeze(ctx, "immich"); err != nil {
		t.Fatal(err)
	}

	_, err := svc.Update(ctx, "immich")
	wantCode(t, err, http.StatusConflict, "stack_frozen")
	_, err = svc.Rollback(ctx, "immich", 0)
	wantCode(t, err, http.StatusConflict, "stack_frozen")
	_, err = svc.Start(ctx, "immich")
	wantCode(t, err, http.StatusConflict, "stack_frozen")
	_, err = svc.Restart(ctx, "immich")
	wantCode(t, err, http.StatusConflict, "stack_frozen")
	if q, _ := svc.UpdateAll(ctx); len(q) != 0 {
		t.Errorf("update all queued %v", q)
	}
	err = svc.UnitAction(ctx, "immich-server", "restart")
	wantCode(t, err, http.StatusConflict, "stack_frozen")
	if err := svc.RunPrepare(ctx, "immich", "immich-dump.service"); err == nil {
		t.Error("a prepare unit ran in a frozen stack")
	}
	if err := svc.RunAfter(ctx, "immich", "immich-after.service"); err == nil {
		t.Error("a post-backup unit ran in a frozen stack")
	}
	if err := svc.RunRestored(ctx, "immich", "immich-restored.service"); err == nil {
		t.Error("a post-restore unit ran in a frozen stack")
	}

	// The units are listed without asking the container.
	before := len(h.CallsMatching("systemctl", "--machine=immich"))
	for _, u := range svc.Units(ctx) {
		if u.ActiveState != "active" || u.SubState != "frozen" {
			t.Errorf("unit %+v", u)
		}
	}
	if n := len(h.CallsMatching("systemctl", "--machine=immich")); n != before {
		t.Errorf("the units list called into the frozen stack %d times", n-before)
	}

	// The monitor neither probes nor reports it.
	fails := map[string]int{}
	for range unhealthyAfter + 1 {
		svc.monitorOnce(ctx, fails)
	}
	if _, ok := h.problems["stack:immich"]; ok || len(fails) != 0 {
		t.Errorf("problems=%v fails=%v", h.problems, fails)
	}
	if n := len(h.CallsMatching("systemctl", "--machine=immich")); n != before {
		t.Errorf("the monitor called into the frozen stack")
	}
}

func TestStopThawsAFrozenStackFirst(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	ctx := context.Background()
	finished(t, svc, svc.Start)
	if _, err := svc.Freeze(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	s := finished(t, svc, svc.Stop)
	if s.Running || s.Frozen || s.Operation.Error != "" {
		t.Fatalf("running=%v frozen=%v op=%+v", s.Running, s.Frozen, s.Operation)
	}
	if len(h.CallsMatching("systemctl", "thaw")) != 1 {
		t.Error("the stop did not thaw the stack")
	}
}

func TestKillEndsAFrozenStack(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	ctx := context.Background()
	finished(t, svc, svc.Start)
	if _, err := svc.Freeze(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if got := svc.Frozen(ctx); len(got) != 1 || got[0] != "immich" {
		t.Fatalf("frozen = %v", got)
	}
	if err := svc.Kill(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if len(h.CallsMatching("systemctl", "kill", "--signal=SIGKILL", "--", "immich.scope")) != 1 {
		t.Error("the scope was not killed")
	}
	if err := svc.Halt(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if len(h.CallsMatching("systemctl", "thaw")) != 0 {
		t.Error("a killed stack was thawed")
	}
}

func TestKillUnitEndsOneUnitOrTheStack(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	ctx := context.Background()
	h.On("systemctl", "--machine=players", "kill").Reply("")
	if err := svc.KillUnit(ctx, "players", "plex.service"); err != nil {
		t.Fatal(err)
	}
	if len(h.CallsMatching("systemctl", "--machine=players", "kill", "--signal=SIGKILL", "--", "plex.service")) != 1 {
		t.Error("the unit inside the stack was not killed")
	}
	if len(h.CallsMatching("systemctl", "kill", "--signal=SIGKILL", "--", "players.scope")) != 0 {
		t.Error("the whole stack was killed for one unit")
	}
	if err := svc.KillUnit(ctx, "players", unitName("players")); err != nil {
		t.Fatal(err)
	}
	if len(h.CallsMatching("systemctl", "kill", "--signal=SIGKILL", "--", "players.scope")) != 1 {
		t.Error("the stack's own unit did not kill the stack")
	}
	h.On("systemctl", "--machine=media", "kill").Fail("Failed to connect to bus")
	if err := svc.KillUnit(ctx, "media", "plex.service"); err != nil {
		t.Fatal(err)
	}
	if len(h.CallsMatching("systemctl", "kill", "--signal=SIGKILL", "--", "media.scope")) != 1 {
		t.Error("a stack that does not answer was not killed whole")
	}
}

func TestAutostartAppliesOncePerBoot(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	ctx := context.Background()
	boot := "boot-1"
	svc.bootID = func() string { return boot }

	// A stack set to autostart starts at boot.
	svc.StartWanted(ctx)
	if !h.running {
		t.Fatal("a stack set to autostart did not start at boot")
	}

	// Stopped by the operator, it starts again at the next boot.
	finished(t, svc, svc.Stop)
	svc.StartWanted(ctx) // the daemon restarts within the same boot
	if h.running {
		t.Fatal("a daemon restart started a stack the operator stopped")
	}
	boot = "boot-2"
	svc.StartWanted(ctx)
	if !h.running {
		t.Fatal("a stack set to autostart did not start at the next boot")
	}

	// Off: it stays stopped at a boot, though it ran before.
	if _, err := svc.SetAutostart(ctx, "immich", false); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
	boot = "boot-3"
	svc.StartWanted(ctx)
	if h.running {
		t.Fatal("a stack not set to autostart started at boot")
	}
	if s, _ := svc.Get(ctx, "immich"); s.Autostart || s.WantRunning {
		t.Errorf("autostart=%v want_running=%v", s.Autostart, s.WantRunning)
	}
}

func TestTheLockKeepsAutostart(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	ctx := context.Background()
	if _, err := svc.SetAutostart(ctx, "immich", false); err != nil {
		t.Fatal(err)
	}
	l, err := svc.CurrentLock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a := l.Stacks[0].Autostart; a == nil || *a {
		t.Fatalf("lock autostart = %v", a)
	}
	b, _ := json.Marshal(l)
	var back Lock
	if err := json.Unmarshal(b, &back); err != nil || back.Stacks[0].Autostart == nil || *back.Stacks[0].Autostart {
		t.Fatalf("round trip: %s", b)
	}
}

// At boot the operator can get to a stack before the daemon starts it. The
// stack is started once that operation is done.
func TestStartWantedStartsAStackThatWasBusy(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	ctx := context.Background()
	svc.bootID = func() string { return "boot-1" }
	o, err := svc.begin(ctx, "immich", opUpdate)
	if err != nil {
		t.Fatal(err)
	}
	svc.StartWanted(ctx)
	h.mu.Lock()
	running := h.running
	h.mu.Unlock()
	if running {
		t.Fatal("the stack started under a running operation")
	}
	svc.finish("immich", o, nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.mu.Lock()
		running = h.running
		h.mu.Unlock()
		if running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the stack did not start once its operation ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// What the daemon does with a stack is written to the journal under the
// stack's name, for its Logs page. A health check is not written.
func TestOperationsAreWrittenAsStackEvents(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	var mu sync.Mutex
	var got []string
	svc.LogEventsTo(func(priority int, message string, fields map[string]string) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, fmt.Sprintf("%d %s %s", priority, fields[StackField], message))
		return nil
	})
	o, err := svc.begin(context.Background(), "immich", opUpdate)
	if err != nil {
		t.Fatal(err)
	}
	svc.phase(o, "building %s", "abc")
	svc.finish("immich", o, errors.New("building: boom"))
	check, err := svc.begin(context.Background(), "immich", opStart)
	if err != nil {
		t.Fatal(err)
	}
	check.check = true
	svc.phase(check, "waiting")
	svc.finish("immich", check, nil)
	if err := svc.Halt(context.Background(), "immich"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"6 immich update: building abc",
		"3 immich update failed: building: boom",
		"6 immich stopping for the host's shutdown; it starts again with the host",
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, want) {
		t.Errorf("events = %q\nwant     %q", got, want)
	}
}

// A stack added and never approved cannot start. Set to autostart, a boot
// must not make it wanted, or the monitor tries to install it every pass.
func TestAnUnapprovedStackDoesNotStartAtBoot(t *testing.T) {
	t.Parallel()
	svc, fs, h := newServiceOn(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", immichManifest)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetAutostart(ctx, "immich", true); err != nil {
		t.Fatal(err)
	}
	svc.bootID = func() string { return "boot-1" }
	svc.StartWanted(ctx)
	s, _ := svc.Get(ctx, "immich")
	if s.WantRunning || h.running {
		t.Fatalf("want_running=%v running=%v", s.WantRunning, h.running)
	}
	if !s.Autostart {
		t.Error("the boot changed the operator's autostart")
	}
}

// A new stack does not start at boot until it is approved: adding it is not
// choosing to keep it. The first approval (Approve and Install) turns Start
// at Boot on; a later approval leaves the operator's choice alone.
func TestTheFirstApprovalTurnsOnAutostart(t *testing.T) {
	t.Parallel()
	svc, fs, h := newServiceOn(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", immichManifest)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if s, _ := svc.Get(ctx, "immich"); s.Autostart {
		t.Fatal("a stack added and not approved autostarts")
	}
	svc.bootID = func() string { return "boot-1" }
	svc.StartWanted(ctx)
	if h.running {
		t.Fatal("a stack never approved started at boot")
	}

	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	if s, _ := svc.Get(ctx, "immich"); !s.Autostart {
		t.Fatal("the first approval did not turn on autostart")
	}
	svc.bootID = func() string { return "boot-2" }
	svc.StartWanted(ctx)
	if !h.running {
		t.Fatal("an approved stack set to autostart did not start at boot")
	}
	finished(t, svc, svc.Stop)

	// The operator turns it off; approving again keeps it off.
	if _, err := svc.SetAutostart(ctx, "immich", false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	if s, _ := svc.Get(ctx, "immich"); s.Autostart {
		t.Fatal("a later approval turned autostart back on")
	}
	svc.bootID = func() string { return "boot-3" }
	svc.StartWanted(ctx)
	if h.running {
		t.Fatal("a stack the operator turned off started at boot")
	}
}
