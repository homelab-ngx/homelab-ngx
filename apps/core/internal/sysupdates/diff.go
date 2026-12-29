package sysupdates

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// outputSuffixRe matches the output name that ends a store path's version,
// "-lib" in "2.15.0-lib". A word such as "-unstable" looks the same.
var outputSuffixRe = regexp.MustCompile(`-([a-z]+|lib32|lib64)$`)

// ParseClosureDiff turns the output of `iets diff --closure --json` into
// version changes. A version both sides have is left out, and so is a
// package whose versions are then the same, such as one that only gained an
// output or has no version.
func ParseClosureDiff(out string) ([]UpdateChange, error) {
	var diff struct {
		Packages *[]struct {
			Name string   `json:"name"`
			A    []string `json:"a"`
			B    []string `json:"b"`
		} `json:"packages"`
	}
	if err := json.Unmarshal([]byte(out), &diff); err != nil {
		return nil, fmt.Errorf("reading the closure diff: %w", err)
	}
	if diff.Packages == nil {
		return nil, errors.New("reading the closure diff: it has no packages list")
	}
	changes := []UpdateChange{}
	for _, p := range *diff.Packages {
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
	return changes, nil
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
