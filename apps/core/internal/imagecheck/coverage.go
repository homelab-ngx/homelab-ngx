package imagecheck

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// coverage is what a run did, as opposed to what it was asked for. CI
// records it with the commit, and a release reads it to decide whether the
// check has to run again (.github/scripts/image-check-reuse).
type coverage struct {
	Scenarios []string       // the scenarios that ran and passed, in the table's order
	Steps     map[int]string // the steps that passed, by number, with their headings
	Broken    string         // the version installed broken, or ""
	Skipped   []string       // the parts left out on a version from before them
}

// fallback is step 11's heading when the step broke an OS Image and saw the
// host fall back. On a run without a broken version, step 11 is a plain
// reboot or did not run, and fallback is "".
func (c coverage) fallback() string {
	if c.Broken == "" {
		return ""
	}
	return c.Steps[11]
}

// hostBuild says whether step 12 built an update on the host.
func (c coverage) hostBuild() bool { return c.Steps[12] != "" }

// file is the coverage as key=value lines.
func (c coverage) file() string {
	var steps []string
	ns := make([]int, 0, len(c.Steps))
	for n := range c.Steps {
		ns = append(ns, n)
	}
	slices.Sort(ns)
	for _, n := range ns {
		steps = append(steps, strconv.Itoa(n))
	}
	return fmt.Sprintf("scenarios=%s\nsteps=%s\nfallback=%v\nfallback_line=%s\nhost_build=%v\nnot_checked=%s\n",
		strings.Join(c.Scenarios, ","), strings.Join(steps, ","), c.fallback() != "", c.fallback(), c.hostBuild(),
		strings.Join(c.Skipped, ", "))
}

// summary is the run in a few words: the scenarios, the versions they ran on,
// and the fall back only when step 11 proved it.
func (c coverage) summary(p versionPlan) string {
	s := "(" + strings.Join(c.Scenarios, ", ") + "): "
	var vs []string
	if slices.Contains(c.Scenarios, "installer") {
		vs = append(vs, p.Version)
	}
	switch {
	case c.Steps[9] == "":
	case p.CoreOnly():
		vs = append(vs, fmt.Sprintf("core %s (image %s)", p.Next, p.NextImage))
	default:
		vs = append(vs, p.Next)
	}
	s += strings.Join(vs, " → ")
	if slices.Contains(c.Scenarios, "under") && !slices.Contains(vs, p.Under) {
		if len(vs) > 0 {
			s += "; "
		}
		s += p.Under
	}
	if c.fallback() != "" {
		s += ", fell back from " + c.Broken
	}
	return s
}
