package stacks

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// The API says which steps an operation has and which it is on; nothing has
// to read the phase's words for that.
func wantSteps(t *testing.T, s Stack, step StackStep, steps ...StackStep) {
	t.Helper()
	if s.Operation == nil {
		t.Fatal("no operation")
	}
	if !slices.Equal(s.Operation.Steps, steps) || s.Operation.Step != step {
		t.Errorf("steps = %v on %q, want %v on %q (phase %q)", s.Operation.Steps, s.Operation.Step, steps, step, s.Operation.Phase)
	}
}

func TestAnInstallFetchesBuildsStartsAndChecks(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	wantSteps(t, finished(t, svc, svc.Start), StackStepHealth, StackStepFetch, StackStepBuild, StackStepStart, StackStepHealth)
}

func TestAStartOfABuiltStackStartsAndChecks(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	finished(t, svc, svc.Start)
	finished(t, svc, svc.Stop)
	wantSteps(t, finished(t, svc, svc.Start), StackStepHealth, StackStepStart, StackStepHealth)
}

func TestAStopHasNoSteps(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	finished(t, svc, svc.Start)
	if s := finished(t, svc, svc.Stop); len(s.Operation.Steps) != 0 || s.Operation.Step != "" {
		t.Errorf("a stop has steps %v on %q", s.Operation.Steps, s.Operation.Step)
	}
}

func TestAnUpdateOfARunningStackSwitchesAndChecks(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newRuntime(t)
	finished(t, svc, svc.Start)
	release(t, svc, fs, "bbbbbbb2", strings.Replace(immichManifest, `"port": 2283, "max_body": "50GB"`, `"port": 3001`, 1))
	wantSteps(t, finished(t, svc, svc.Update), StackStepHealth, StackStepFetch, StackStepBuild, StackStepSwitch, StackStepHealth)
}

func TestAnUpdateOfAStoppedStackEndsWithTheBuild(t *testing.T) {
	t.Parallel()
	svc, _, _ := newRuntime(t)
	wantSteps(t, finished(t, svc, svc.Update), StackStepBuild, StackStepFetch, StackStepBuild)
}

func TestAnUpdateThatWentBackStaysOnTheStepThatFailed(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	svc.healthTimeout = 0
	finished(t, svc, svc.Start)
	h.unhealthy["/nix/store/bbbbbbb2-system"] = true
	release(t, svc, fs, "bbbbbbb2", strings.Replace(immichManifest, `"port": 2283, "max_body": "50GB"`, `"port": 3001`, 1))
	s := finished(t, svc, svc.Update)
	if s.Operation.Error == "" {
		t.Fatal("the update of an unhealthy generation ended without an error")
	}
	// Going back switches and checks again; the update failed at its check.
	wantSteps(t, s, StackStepHealth, StackStepFetch, StackStepBuild, StackStepSwitch, StackStepHealth)
}

func TestARollbackSwitchesAndChecks(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newRuntime(t)
	finished(t, svc, svc.Start)
	release(t, svc, fs, "bbbbbbb2", immichManifest)
	finished(t, svc, svc.Update)
	s := finished(t, svc, func(ctx context.Context, name string) (Stack, error) { return svc.Rollback(ctx, name, 0) })
	wantSteps(t, s, StackStepHealth, StackStepSwitch, StackStepHealth)
}
