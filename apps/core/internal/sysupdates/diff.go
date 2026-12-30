package sysupdates

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/iets"
)

// outputSuffixRe matches the output name that ends a store path's version,
// "-lib" in "2.15.0-lib". A word such as "-unstable" looks the same.
var outputSuffixRe = regexp.MustCompile(`-([a-z]+|lib32|lib64)$`)

// ClosureChanges leaves out shared versions and packages that only gained an output.
func ClosureChanges(packages []iets.Package) []UpdateChange {
	changes := []UpdateChange{}
	for _, p := range packages {
		a, b := packageVersions(p.A), packageVersions(p.B)
		from, to := versionsNotIn(a, b), versionsNotIn(b, a)
		if from == "" && to == "" {
			continue
		}
		changes = append(changes, UpdateChange{
			Name: p.Name,
			From: from,
			To:   to,
			Kind: UpdateChangeKind(changeKind(from, to)),
		})
	}
	return changes
}

// packageVersions are the versions in vs without their output names, sorted,
// each once. A store path without a version has none.
func packageVersions(vs []string) []string {
	var out []string
	for _, v := range vs {
		if v = outputSuffixRe.ReplaceAllString(v, ""); v != "" {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// versionsNotIn lists the versions of vs that other lacks.
func versionsNotIn(vs, other []string) string {
	var out []string
	for _, v := range vs {
		if !slices.Contains(other, v) {
			out = append(out, v)
		}
	}
	return strings.Join(out, ", ")
}

func changeKind(from, to string) string {
	switch {
	case from == "" && to == "":
		return "changed"
	case from == "":
		return "added"
	case to == "":
		return "removed"
	}
	last := func(s string) string { p := strings.Split(s, ", "); return p[len(p)-1] }
	switch c := compareVersions(last(from), last(to)); {
	case c < 0:
		return "upgrade"
	case c > 0:
		return "downgrade"
	}
	return "changed"
}

// compareVersions compares dotted/dashed versions segment by segment,
// numerically where both segments are numbers: close enough to systemd's
// order for package versions and for ours (0.0.YYYYMMDDHHMM, then semver).
func compareVersions(a, b string) int {
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == '.' || r == '-' || r == '_' || r == '+' })
	}
	as, bs := split(a), split(b)
	for i := 0; i < len(as) && i < len(bs); i++ {
		an, aerr := strconv.Atoi(as[i])
		bn, berr := strconv.Atoi(bs[i])
		if aerr == nil && berr == nil {
			if an != bn {
				if an < bn {
					return -1
				}
				return 1
			}
			continue
		}
		if c := strings.Compare(as[i], bs[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(as) < len(bs):
		return -1
	case len(as) > len(bs):
		return 1
	}
	return 0
}
