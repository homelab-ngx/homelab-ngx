package backups

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/store"
)

func checkState(spec *runfile.Spec, result, errMsg string) *runfile.State {
	now := time.Date(2026, 11, 16, 12, 0, 5, 0, time.UTC)
	st := &runfile.State{
		Version: runfile.Version, StartedAt: now, UpdatedAt: now, FinishedAt: &now, Result: result,
	}
	for _, d := range spec.Destinations {
		it := runfile.Item{
			Kind: runfile.ItemDestination, DestinationID: d.ID, Destination: d.Name,
			Result: result, Error: errMsg, StartedAt: &now, FinishedAt: &now,
		}
		st.Items = append(st.Items, it)
	}
	if result != runfile.ResultSuccess && errMsg != "" {
		st.Error = errMsg
	}
	return st
}

func TestCheckDestinationRunsInBackupSliceAndRecordsResult(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.setState(func(spec *runfile.Spec) *runfile.State {
		return checkState(spec, runfile.ResultSuccess, "")
	})

	d := h.dest(resticInput("Offsite", "/mnt/disk/repo", resticPass))
	if d.LastCheck != nil {
		t.Fatalf("new destination last_check = %+v, want nil", d.LastCheck)
	}

	started, err := h.svc.CheckDestination(ctx, d.Id)
	if err != nil {
		t.Fatalf("CheckDestination: %v", err)
	}
	if started.Result != DestinationCheckRunning {
		t.Errorf("started.Result = %q, want running", started.Result)
	}
	h.svc.Wait()

	spec := h.lastSpec()
	if spec.Mode != runfile.ModeCheckRepo || len(spec.Destinations) != 1 || spec.Destinations[0].ID != d.Id {
		t.Fatalf("spec = %+v", spec)
	}
	h.mu.Lock()
	launch := h.launches[len(h.launches)-1]
	h.mu.Unlock()
	joined := strings.Join(launch.Args, "\x00")
	for _, want := range []string{
		"--unit=" + strings.TrimSuffix(checkUnitName(d.Id), ".service"),
		"--slice=" + Slice,
		"Nice=10",
		"IOSchedulingClass=idle",
		"ReadWritePaths=-/mnt/disk/repo",
		"--mode\x00" + runfile.ModeCheckRepo,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("systemd-run args missing %q: %v", want, launch.Args)
		}
	}

	got, err := h.svc.destinationByID(ctx, d.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastCheck == nil || got.LastCheck.Result != DestinationCheckSuccess || got.LastCheck.FinishedAt == nil || got.LastCheck.Error != "" {
		t.Fatalf("last_check = %+v", got.LastCheck)
	}
}

func TestCheckDestinationValidationAndGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)

	s3 := h.dest(s3Input("Bucket"))
	if _, err := h.svc.CheckDestination(ctx, s3.Id); invalidCode(err) != "invalid_destination" {
		t.Errorf("s3 check err = %v", err)
	}
	if _, err := h.svc.CheckDestination(ctx, 999); !errors.Is(err, ErrUnknownDestination) {
		t.Errorf("unknown dest err = %v", err)
	}
	unconfirmed := h.dest(resticInput("Fresh", "/mnt/disk/fresh", ""))
	if _, err := h.svc.CheckDestination(ctx, unconfirmed.Id); !errors.Is(err, ErrNotReady) {
		t.Errorf("unconfirmed dest err = %v, want ErrNotReady", err)
	}

	confirmed := h.dest(resticInput("Repo", "/mnt/disk/repo", resticPass))
	h.svc.BeginShutdown()
	if _, err := h.svc.CheckDestination(ctx, confirmed.Id); !errors.Is(err, ErrShuttingDown) {
		t.Errorf("shutting down err = %v, want ErrShuttingDown", err)
	}
	h.svc.CancelShutdown()

	// Concurrent check on the same destination is refused, and delete while checking is refused.
	h.setActive(true)
	if _, err := h.svc.CheckDestination(ctx, confirmed.Id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return h.launchCount() == 1 })
	if _, err := h.svc.CheckDestination(ctx, confirmed.Id); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("concurrent check err = %v, want ErrAlreadyRunning", err)
	}
	if err := h.svc.DeleteDestination(ctx, confirmed.Id); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("delete while checking err = %v, want ErrAlreadyRunning", err)
	}
	// Let the in-flight check finish.
	if err := runfile.WriteState(h.svc.checkStatePath(confirmed.Id), checkState(h.lastSpec(), runfile.ResultSuccess, "")); err != nil {
		t.Fatal(err)
	}
	h.setActive(false)
	h.svc.Wait()
}

func TestCheckDestinationFailureOpensAndResolvesProblem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.withNotifier()

	d := h.dest(resticInput("Offsite", "/mnt/disk/repo", resticPass))
	h.setState(func(spec *runfile.Spec) *runfile.State {
		return checkState(spec, runfile.ResultFailure, "Fatal: repository contains errors")
	})
	if _, err := h.svc.CheckDestination(ctx, d.Id); err != nil {
		t.Fatal(err)
	}
	h.svc.Wait()

	got, err := h.svc.destinationByID(ctx, d.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastCheck == nil || got.LastCheck.Result != DestinationCheckFailure ||
		!strings.Contains(got.LastCheck.Error, "repository contains errors") {
		t.Fatalf("last_check = %+v", got.LastCheck)
	}
	if !h.open(destCheckKey(d.Id)) {
		t.Fatalf("expected open problem %s", destCheckKey(d.Id))
	}

	// Verify the problem carries the structured code and path.
	problems, err := h.notify.OpenProblems(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found *notifications.ProblemState
	for i := range problems {
		if problems[i].Key == destCheckKey(d.Id) {
			found = &problems[i]
		}
	}
	if found == nil || found.Code != notifications.CodeBackupCheckFailed || found.Path != "/backups#destinations" {
		t.Fatalf("open problem = %+v", found)
	}

	// A passing check resolves the problem.
	h.setState(func(spec *runfile.Spec) *runfile.State {
		return checkState(spec, runfile.ResultSuccess, "")
	})
	if _, err := h.svc.CheckDestination(ctx, d.Id); err != nil {
		t.Fatal(err)
	}
	h.svc.Wait()
	if h.open(destCheckKey(d.Id)) {
		t.Errorf("problem %s stayed open after passing check", destCheckKey(d.Id))
	}

	// Failure followed by DeleteDestination also resolves the problem.
	h.setState(func(spec *runfile.Spec) *runfile.State {
		return checkState(spec, runfile.ResultFailure, "pack damaged")
	})
	if _, err := h.svc.CheckDestination(ctx, d.Id); err != nil {
		t.Fatal(err)
	}
	h.svc.Wait()
	if !h.open(destCheckKey(d.Id)) {
		t.Fatalf("expected problem %s to reopen", destCheckKey(d.Id))
	}
	if err := h.svc.DeleteDestination(ctx, d.Id); err != nil {
		t.Fatal(err)
	}
	if h.open(destCheckKey(d.Id)) {
		t.Errorf("problem %s stayed open after destination delete", destCheckKey(d.Id))
	}
}

func TestCheckDestinationHoldsDestinationLockAgainstRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)

	d := h.dest(resticInput("Offsite", "/mnt/disk/repo", resticPass))
	b, err := h.svc.Create(ctx, BackupInput{
		Name: "Nightly", DestinationIds: []int64{d.Id},
		Sources: []SourceInput{{Kind: SourcePath, Path: h.data}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Hold check in flight; a backup targeting the same destination must wait.
	var mu sync.Mutex
	var events []string
	record := func(e string) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}

	checkUnit := strings.TrimSuffix(checkUnitName(d.Id), ".service")
	backupUnit := strings.TrimSuffix(unitName(b.Id), ".service")
	checkLaunched := make(chan struct{})
	h.setActive(true)
	t.Cleanup(func() { h.setActive(false) })
	h.fake.On("systemd-run", "--unit="+checkUnit).Do(func(c cmdrunnerCmd) (cmdrunnerResult, error) {
		specPath := argAfter(c.Args, "--spec")
		spec, err := runfile.ReadSpec(specPath)
		if err != nil {
			return cmdrunnerResult{}, err
		}
		_ = os.Remove(specPath)
		h.mu.Lock()
		h.specs = append(h.specs, spec)
		h.launches = append(h.launches, c)
		h.mu.Unlock()
		record("check-launched")
		close(checkLaunched)
		return cmdrunnerResult{}, nil
	})
	h.fake.On("systemd-run", "--unit="+backupUnit).Do(func(c cmdrunnerCmd) (cmdrunnerResult, error) {
		specPath := argAfter(c.Args, "--spec")
		spec, err := runfile.ReadSpec(specPath)
		if err != nil {
			return cmdrunnerResult{}, err
		}
		_ = os.Remove(specPath)
		h.mu.Lock()
		h.specs = append(h.specs, spec)
		h.launches = append(h.launches, c)
		h.mu.Unlock()
		record("backup-launched")
		statePath := argAfter(c.Args, "--state")
		if err := runfile.WriteState(statePath, succeed(spec)); err != nil {
			return cmdrunnerResult{}, err
		}
		return cmdrunnerResult{}, nil
	})

	if _, err := h.svc.CheckDestination(ctx, d.Id); err != nil {
		t.Fatal(err)
	}
	waitChan(t, checkLaunched, "check did not launch")

	runID, err := h.svc.Trigger(ctx, b.Id, TriggerManual)
	if err != nil {
		t.Fatal(err)
	}
	// Give the backup goroutine time to reach the destination lock; it must NOT launch yet.
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	launchedWhileChecking := slices.Contains(events, "backup-launched")
	mu.Unlock()
	if launchedWhileChecking {
		t.Fatal("backup launched while destination check still held the destination lock")
	}

	// Finish the check -> releases the destination lock -> backup launches and succeeds.
	record("check-finishing")
	if err := runfile.WriteState(h.svc.checkStatePath(d.Id), checkState(h.lastSpec(), runfile.ResultSuccess, "")); err != nil {
		t.Fatal(err)
	}
	h.setActive(false)
	h.svc.Wait()

	if r := h.runRow(runID); r.Result != ResultSuccess {
		t.Fatalf("backup run after check = %+v", r)
	}
	mu.Lock()
	gotEvents := slices.Clone(events)
	mu.Unlock()
	wantEvents := []string{"check-launched", "check-finishing", "backup-launched"}
	if !slices.Equal(gotEvents, wantEvents) {
		t.Fatalf("event order = %v, want %v", gotEvents, wantEvents)
	}
}

func TestWeeklyCheckSchedule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.setState(func(spec *runfile.Spec) *runfile.State {
		return checkState(spec, runfile.ResultSuccess, "")
	})

	resticA := h.dest(resticInput("Alpha", "/mnt/disk/alpha", resticPass))
	resticB := h.dest(resticInput("Beta", "/mnt/disk/beta", resticPass))
	_ = h.dest(resticInput("Unconfirmed", "/mnt/disk/unconfirmed", ""))
	_ = h.dest(s3Input("Mirror"))

	// Newly created destinations are not due immediately.
	if due := h.svc.dueCheckDestinations(ctx); len(due) != 0 {
		t.Fatalf("due right after creation = %v, want empty", due)
	}

	// Six days later: still not due.
	h.advance(6 * 24 * time.Hour)
	if due := h.svc.dueCheckDestinations(ctx); len(due) != 0 {
		t.Fatalf("due after 6 days = %v, want empty", due)
	}

	// Seven days later: both confirmed restic destinations are due, nothing else.
	h.advance(24 * time.Hour)
	due := h.svc.dueCheckDestinations(ctx)
	if !slices.Equal(due, []int64{resticA.Id, resticB.Id}) {
		t.Fatalf("due after 7 days = %v, want [%d %d]", due, resticA.Id, resticB.Id)
	}

	// Run the scheduled sweep and wait for both checks to complete.
	h.svc.checkDueDestinations(ctx)
	h.svc.Wait()

	if h.launchCount() != 2 {
		t.Fatalf("launchCount = %d, want 2", h.launchCount())
	}
	for _, id := range []int64{resticA.Id, resticB.Id} {
		got, err := h.svc.destinationByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.LastCheck == nil || got.LastCheck.Result != DestinationCheckSuccess {
			t.Errorf("dest %d last_check = %+v", id, got.LastCheck)
		}
	}

	// Right after checking, nothing is due.
	if due := h.svc.dueCheckDestinations(ctx); len(due) != 0 {
		t.Fatalf("due right after check = %v, want empty", due)
	}
	// Seven days later, due again.
	h.advance(7 * 24 * time.Hour)
	if due := h.svc.dueCheckDestinations(ctx); len(due) != 2 {
		t.Fatalf("due 7 days after check = %v, want 2", due)
	}
}

func TestAdoptAndHaltDestinationCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.withNotifier()
	d := h.dest(resticInput("Offsite", "/mnt/disk/repo", resticPass))

	// Simulate a check left running by a previous daemon.
	started := h.clock().UnixMilli()
	if err := h.q.StartBackupDestinationCheck(ctx, store.StartBackupDestinationCheckParams{
		DestinationID: d.Id, StartedAt: started,
	}); err != nil {
		t.Fatal(err)
	}
	h.setActive(true)
	h.svc.adoptRunning(ctx)

	running, err := h.svc.Running(ctx)
	if err != nil || !slices.Contains(running, "check Offsite") {
		t.Fatalf("Running = %v %v", running, err)
	}
	if busy := h.svc.Busy(ctx); !slices.Contains(busy, "backup check Offsite") {
		t.Fatalf("Busy = %v", busy)
	}

	// Halt stops the check unit and records cancelled without opening a problem.
	unit := checkUnitName(d.Id)
	h.fake.On("systemctl", "stop", unit).Do(func(cmdrunnerCmd) (cmdrunnerResult, error) {
		h.setActive(false)
		return cmdrunnerResult{}, nil
	})
	// Write a non-final state file as the runner would before stopping.
	st := &runfile.State{
		Version: runfile.Version, StartedAt: h.clock(), UpdatedAt: h.clock(),
		Items: []runfile.Item{{Kind: runfile.ItemDestination, DestinationID: d.Id, Destination: d.Name, Result: runfile.ResultRunning}},
	}
	if err := os.MkdirAll(filepath.Dir(h.svc.checkStatePath(d.Id)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := runfile.WriteState(h.svc.checkStatePath(d.Id), st); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Halt(ctx, "check Offsite"); err != nil {
		t.Fatalf("Halt: %v", err)
	}
	h.svc.Wait()

	got, err := h.svc.destinationByID(ctx, d.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastCheck == nil || got.LastCheck.Result != DestinationCheckCancelled {
		t.Fatalf("last_check after halt = %+v", got.LastCheck)
	}
	if h.open(destCheckKey(d.Id)) {
		t.Errorf("stopped check opened a problem")
	}
}

func TestHTTPDestinationCheck(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.setState(func(spec *runfile.Spec) *runfile.State {
		return checkState(spec, runfile.ResultSuccess, "")
	})

	s3 := h.dest(s3Input("Mirror"))
	restic := h.dest(resticInput("Offsite", "/mnt/disk/repo", resticPass))

	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/check", s3.Id), "", nil); code != 400 || m["code"] != "invalid_destination" {
		t.Errorf("s3 check = %d %v", code, m)
	}
	if code, m := call(t, h, "POST", "/api/backup-destinations/999/check", "", nil); code != 404 || m["code"] != "unknown_destination" {
		t.Errorf("unknown check = %d %v", code, m)
	}
	var chk DestinationCheck
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/check", restic.Id), "", &chk); code != 202 || chk.Result != DestinationCheckRunning {
		t.Fatalf("restic check = %d %v %+v", code, m, chk)
	}
	h.svc.Wait()
	var list []Destination
	if code, _ := call(t, h, "GET", "/api/backup-destinations", "", &list); code != 200 {
		t.Fatalf("GET destinations = %d", code)
	}
	for _, d := range list {
		if d.Id == restic.Id && (d.LastCheck == nil || d.LastCheck.Result != DestinationCheckSuccess) {
			t.Errorf("restic last_check = %+v", d.LastCheck)
		}
		if d.Id == s3.Id && d.LastCheck != nil {
			t.Errorf("s3 last_check = %+v, want nil", d.LastCheck)
		}
	}
}
