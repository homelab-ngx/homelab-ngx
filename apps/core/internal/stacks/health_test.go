package stacks

import (
	"context"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
)

func TestHealthIsTheContainerAndItsServicesTogether(t *testing.T) {
	unit := func(name, state string, masked, skipped bool) Unit {
		return Unit{Stack: "immich", Unit: name, Name: "immich-" + name, ActiveState: state, Masked: masked, Skipped: skipped}
	}
	up := Stack{Name: "immich", Generation: 2, Running: true, WantRunning: true}
	cases := []struct {
		name   string
		stack  Stack
		units  []Unit
		state  StackHealthState
		counts [2]int
		failed []string
	}{
		{"never built", Stack{Name: "immich"}, nil, StackNotInstalled, [2]int{0, 0}, nil},
		{"stopped", Stack{Name: "immich", Generation: 2}, []Unit{unit("server", "inactive", false, false)}, StackStopped, [2]int{0, 1}, nil},
		{"wanted and down", Stack{Name: "immich", Generation: 2, WantRunning: true}, nil, StackStarting, [2]int{0, 0}, nil},
		{"all active", up, []Unit{unit("server", "active", false, false), unit("ml", "active", false, false)}, StackRunning, [2]int{2, 2}, nil},
		{"one not up yet", up, []Unit{unit("server", "active", false, false), unit("ml", "activating", false, false)}, StackDegraded, [2]int{1, 2}, nil},
		{"one failed", up, []Unit{unit("server", "active", false, false), unit("ml", "failed", false, false)}, StackDegraded, [2]int{1, 2}, []string{"immich-ml"}},
		{"a disabled one is not counted", up, []Unit{unit("server", "active", false, false), unit("ml", "inactive", true, false)}, StackRunning, [2]int{1, 1}, nil},
		{"a condition-skipped one is not counted", up, []Unit{unit("server", "active", false, false), unit("ml", "inactive", false, true)}, StackRunning, [2]int{1, 1}, nil},
		{"another stack's are not counted", up, []Unit{unit("server", "active", false, false), {Stack: "git", Unit: "gitea", ActiveState: "failed"}}, StackRunning, [2]int{1, 1}, nil},
		{"frozen", Stack{Name: "immich", Generation: 2, Running: true, Frozen: true}, []Unit{unit("server", "active", false, false)}, StackFrozen, [2]int{1, 1}, nil},
	}
	for _, c := range cases {
		h := healthOf(c.stack, c.units)
		if h.State != c.state || h.Active != c.counts[0] || h.Total != c.counts[1] || !slices.Equal(h.Failed, c.failed) {
			t.Errorf("%s: %+v", c.name, h)
		}
		if h.Failed == nil {
			t.Errorf("%s: failed is null in the answer", c.name)
		}
	}
}

func TestConditionSkippedUnitDetection(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		p    map[string]string
		want bool
	}{
		{
			"Condition*= unmet",
			map[string]string{"LoadState": "loaded", "ActiveState": "inactive", "Result": "success", "ConditionResult": "no", "ConditionTimestampMonotonic": "64644599317"},
			true,
		},
		{
			"ExecCondition= skipped",
			map[string]string{"LoadState": "loaded", "ActiveState": "inactive", "Result": "exec-condition", "ConditionResult": "no", "ConditionTimestampMonotonic": "64644601764"},
			true,
		},
		{
			"ExecCondition= skipped with ConditionResult=yes",
			map[string]string{"LoadState": "loaded", "ActiveState": "inactive", "Result": "exec-condition", "ConditionResult": "yes", "ConditionTimestampMonotonic": "64644601764"},
			true,
		},
		{
			"running service",
			map[string]string{"LoadState": "loaded", "ActiveState": "active", "Result": "success", "ConditionResult": "yes", "ConditionTimestampMonotonic": "64644598749"},
			false,
		},
		{
			"genuinely failed service",
			map[string]string{"LoadState": "loaded", "ActiveState": "failed", "Result": "exit-code", "ConditionResult": "yes", "ConditionTimestampMonotonic": "64644603955"},
			false,
		},
		{
			"failed unit restarted with unmet condition stays failed",
			map[string]string{"LoadState": "loaded", "ActiveState": "failed", "Result": "signal", "ConditionResult": "no", "ConditionTimestampMonotonic": "64719858274"},
			false,
		},
		{
			"manually stopped or exited-0 service",
			map[string]string{"LoadState": "loaded", "ActiveState": "inactive", "Result": "success", "ConditionResult": "yes", "ConditionTimestampMonotonic": "64644610278"},
			false,
		},
		{
			"never started yet (still booting)",
			map[string]string{"LoadState": "loaded", "ActiveState": "inactive", "Result": "success", "ConditionResult": "no", "ConditionTimestampMonotonic": "0"},
			false,
		},
		{
			"nonexistent unit",
			map[string]string{"LoadState": "not-found", "ActiveState": "inactive", "Result": "success", "ConditionResult": "no", "ConditionTimestampMonotonic": "0"},
			false,
		},
		{
			"masked unit",
			map[string]string{"LoadState": "masked", "ActiveState": "inactive", "Result": "success", "ConditionResult": "no", "ConditionTimestampMonotonic": "0"},
			false,
		},
	}
	for _, c := range cases {
		if got := unitConditionSkipped(c.p); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestHealthCheckPassesConditionSkippedUnitAndFailsBrokenOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Helper to set up a two-unit stack where immich-server is active and
	// immich-ml returns the given is-active stdout and systemctl show output.
	// Using a 5-arg prefix beats newFakeHost's 3-arg is-active rule.
	setup := func(t *testing.T, mlActive, mlShow string) (*Service, *fakeSource, *fakeHost) {
		t.Helper()
		svc, fs, h := newServiceOn(t)
		fs.set("aaaaaaa1", twoUnitManifest)
		if _, err := svc.Add(ctx, src, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
			t.Fatal(err)
		}
		h.On("systemctl", "--machine=immich", "is-active", "--", "immich-server.service").Reply("active\n")
		h.On("systemctl", "--machine=immich", "is-active", "--", mlUnit).Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
			if mlActive == "active" {
				return ok("active\n")
			}
			return fail(3, mlActive+"\n")
		})
		h.On("systemctl", "--machine=immich", "show").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
			var blocks []string
			for _, a := range c.Args {
				switch a {
				case "immich-server.service":
					blocks = append(blocks, "Id=immich-server.service\nLoadState=loaded\nActiveState=active\nSubState=running\nResult=success\nConditionResult=yes\nConditionTimestampMonotonic=100\n")
				case mlUnit:
					blocks = append(blocks, mlShow)
				}
			}
			return cmdrunner.Result{Stdout: strings.Join(blocks, "\n")}, nil
		})
		return svc, fs, h
	}

	// 1. Condition*= unmet: start and update both pass, and the unit shows as skipped.
	t.Run("condition result no passes and shows skipped", func(t *testing.T) {
		t.Parallel()
		mlShow := "Id=immich-ml.service\nLoadState=loaded\nActiveState=inactive\nSubState=dead\nResult=success\nConditionResult=no\nConditionTimestampMonotonic=64644599317\n"
		svc, fs, h := setup(t, "inactive", mlShow)

		s := finished(t, svc, svc.Start)
		if s.Operation.Error != "" {
			t.Fatalf("start failed with condition-skipped unit: %s", s.Operation.Error)
		}
		if len(h.CallsMatching("systemctl", "--machine=immich", "show")) == 0 {
			t.Fatal("expected checkHealth to inspect inactive unit via systemctl show")
		}
		if s.Health.State != StackRunning || s.Health.Active != 1 || s.Health.Total != 1 {
			t.Fatalf("health = %+v, want running 1/1", s.Health)
		}
		units := svc.Units(ctx)
		var ml *Unit
		for i := range units {
			if units[i].Unit == mlUnit {
				ml = &units[i]
			}
		}
		if ml == nil || !ml.Skipped || ml.Masked || ml.ActiveState != "inactive" {
			t.Fatalf("ml unit = %+v, want Skipped=true inactive", ml)
		}

		// An update with the unit still condition-skipped must not roll back.
		fs.set("bbbbbbb2", twoUnitManifest)
		if _, err := svc.Fetch(ctx, "immich"); err != nil {
			t.Fatal(err)
		}
		s = finished(t, svc, svc.Update)
		if s.Operation.Error != "" || s.Generation != 2 {
			t.Fatalf("update rolled back or failed: gen=%d err=%q", s.Generation, s.Operation.Error)
		}
	})

	// 2. ExecCondition= exiting 1..254: passes and shows as skipped.
	t.Run("exec-condition passes and shows skipped", func(t *testing.T) {
		t.Parallel()
		mlShow := "Id=immich-ml.service\nLoadState=loaded\nActiveState=inactive\nSubState=dead\nResult=exec-condition\nConditionResult=no\nConditionTimestampMonotonic=64644601764\n"
		svc, _, _ := setup(t, "inactive", mlShow)

		s := finished(t, svc, svc.Start)
		if s.Operation.Error != "" || s.Health.State != StackRunning {
			t.Fatalf("start with exec-condition skipped unit: err=%q health=%+v", s.Operation.Error, s.Health)
		}
		if err := svc.checkHealth(ctx, "immich", "10.99.0.2", viewEnabled(Manifest{Health: Health{Units: []string{"immich-server.service", mlUnit}}}, nil, nil)); err != nil {
			t.Fatalf("checkHealth: %v", err)
		}
	})

	// 3. A genuinely failed unit still fails the health check and rolls back updates.
	t.Run("genuinely failed unit still fails", func(t *testing.T) {
		t.Parallel()
		mlShow := "Id=immich-ml.service\nLoadState=loaded\nActiveState=failed\nSubState=failed\nResult=exit-code\nConditionResult=yes\nConditionTimestampMonotonic=64644603955\n"
		svc, _, _ := setup(t, "failed", mlShow)
		svc.healthTimeout = 0

		if err := svc.checkHealth(ctx, "immich", "10.99.0.2", viewEnabled(Manifest{Health: Health{Units: []string{"immich-server.service", mlUnit}}}, nil, nil)); err == nil || !strings.Contains(err.Error(), mlUnit) {
			t.Fatalf("checkHealth = %v, want failure naming %s", err, mlUnit)
		}
		s := finished(t, svc, svc.Start)
		if s.Operation.Error == "" || !strings.Contains(s.Operation.Error, mlUnit) {
			t.Fatalf("start error = %q, want failure naming %s", s.Operation.Error, mlUnit)
		}
	})

	// 4. An inactive unit whose condition was never evaluated (or that was stopped) still fails.
	for _, tc := range []struct {
		name string
		show string
	}{
		{"manually stopped", "Id=immich-ml.service\nLoadState=loaded\nActiveState=inactive\nSubState=dead\nResult=success\nConditionResult=yes\nConditionTimestampMonotonic=64644610278\n"},
		{"never started yet", "Id=immich-ml.service\nLoadState=loaded\nActiveState=inactive\nSubState=dead\nResult=success\nConditionResult=no\nConditionTimestampMonotonic=0\n"},
		{"not-found unit", "Id=immich-ml.service\nLoadState=not-found\nActiveState=inactive\nSubState=dead\nResult=success\nConditionResult=no\nConditionTimestampMonotonic=0\n"},
	} {
		t.Run(tc.name+" still fails", func(t *testing.T) {
			t.Parallel()
			svc, _, _ := setup(t, "inactive", tc.show)
			if err := svc.checkHealth(ctx, "immich", "10.99.0.2", viewEnabled(Manifest{Health: Health{Units: []string{"immich-server.service", mlUnit}}}, nil, nil)); err == nil || !strings.Contains(err.Error(), mlUnit) {
				t.Fatalf("checkHealth = %v for %s unit, want failure naming %s", err, tc.name, mlUnit)
			}
		})
	}
}

// The stack's own answer says it runs the moment its start has ended; a
// reader does not wait for the services to be read again.
func TestAStackIsRunningInTheAnswerThatSaysItsStartEnded(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	h.On("systemctl", "--machine=immich", "show").Reply("Id=immich-server.service\nActiveState=active\nSubState=running\n")
	// Read while it is stopped, so the units are remembered as inactive.
	if s, err := svc.Get(context.Background(), "immich"); err != nil || s.Health.State != StackNotInstalled {
		t.Fatalf("before: %+v, %v", s.Health, err)
	}
	svc.Units(context.Background())
	s := finished(t, svc, svc.Start)
	if s.Health.State != StackRunning || s.Health.Active != s.Health.Total || s.Health.Total == 0 {
		t.Errorf("after the start ended: %+v", s.Health)
	}
}
