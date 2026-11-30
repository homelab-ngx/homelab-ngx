package sysupdates

import (
	"slices"
	"testing"
)

func TestEveryKindHasStepsAndEveryStepItsWords(t *testing.T) {
	for _, kind := range []string{KindBuild, KindDownload, KindCoreUpdate, KindImageUpdate, KindInstall} {
		steps := deploySteps[kind]
		if len(steps) == 0 {
			t.Errorf("%s has no steps", kind)
		}
		for _, step := range steps {
			if stepWords[step] == "" {
				t.Errorf("%s: step %q has no words", kind, step)
			}
		}
	}
}

// A record written before records carried steps has only its phase.
func TestAnOldRecordGetsItsStepsFromItsPhase(t *testing.T) {
	cases := []struct {
		name string
		in   CoreDeploy
		step string
		same bool
	}{
		{"on a step", CoreDeploy{Kind: KindCoreUpdate, Phase: "Restart", Result: DeployRunning}, StepRestart, false},
		{"went back", CoreDeploy{Kind: KindInstall, Phase: "Roll back", Result: DeployRolledBack}, StepHealth, false},
		{"nothing newer", CoreDeploy{Kind: KindDownload, Phase: "Up to date: the newest release is 0.5.0", Result: DeployHealthy}, "", true},
		{"already built", CoreDeploy{Kind: KindBuild, Phase: "Already up to date with main (abc1234)", Result: DeployHealthy}, "", true},
		{"ended in other words", CoreDeploy{Kind: KindBuild, Phase: "Built 0.5.1", Result: DeployHealthy}, "", false},
	}
	for _, c := range cases {
		got := withSteps(c.in)
		if !slices.Equal(got.Steps, deploySteps[c.in.Kind]) || got.Step != c.step || got.Unchanged != c.same {
			t.Errorf("%s: steps=%v step=%q unchanged=%v", c.name, got.Steps, got.Step, got.Unchanged)
		}
	}
}

func TestARecordWithStepsIsLeftAlone(t *testing.T) {
	in := CoreDeploy{Kind: KindInstall, Steps: []string{StepInstall}, Step: StepInstall, Phase: "Restart", Result: DeployRunning}
	if got := withSteps(in); !slices.Equal(got.Steps, in.Steps) || got.Step != StepInstall {
		t.Errorf("steps=%v step=%q", got.Steps, got.Step)
	}
}
