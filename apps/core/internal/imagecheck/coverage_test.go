package imagecheck

import (
	"strings"
	"testing"
)

func TestCoverage(t *testing.T) {
	steps := func(ns ...int) map[int]string {
		m := map[int]string{}
		for _, n := range ns {
			m[n] = "a step"
		}
		return m
	}
	full := versionPlan{Version: "0.7.10", Next: "0.7.12", NextImage: "0.7.12", Broken: "0.7.12.1", Under: "0.7.12"}
	coreOnly := versionPlan{Version: "0.7.10", Next: "0.7.11", NextImage: "0.7.10"}
	fell := steps(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 13, 14, 15, 16, 17, 18, 19)
	fell[11] = "0.7.12.1 installs in one operation; its broken image falls back to 0.7.12"

	for _, tc := range []struct {
		name    string
		c       coverage
		p       versionPlan
		file    []string
		summary string
	}{
		{
			name: "every scenario, with the fall back",
			c:    coverage{Scenarios: []string{"installer", "host", "updates", "beside", "under"}, Steps: fell, Broken: "0.7.12.1"},
			p:    full,
			file: []string{
				"scenarios=installer,host,updates,beside,under",
				"steps=1,2,3,4,5,6,7,8,9,10,11,13,14,15,16,17,18,19",
				"fallback=true",
				"fallback_line=0.7.12.1 installs in one operation; its broken image falls back to 0.7.12",
				"host_build=false",
				"not_checked=",
			},
			summary: "(installer, host, updates, beside, under): 0.7.10 → 0.7.12, fell back from 0.7.12.1",
		},
		{
			// Step 11 passed, as a reboot.
			name: "core-only",
			c:    coverage{Scenarios: []string{"installer", "host", "updates"}, Steps: steps(1, 9, 10, 11), Skipped: []string{"a", "b"}},
			p:    coreOnly,
			file: []string{
				"scenarios=installer,host,updates", "steps=1,9,10,11",
				"fallback=false", "fallback_line=", "host_build=false", "not_checked=a, b",
			},
			summary: "(installer, host, updates): 0.7.10 → core 0.7.11 (image 0.7.10)",
		},
		{
			// The third version is there, but nothing installed it.
			name: "under alone, with three versions built",
			c:    coverage{Scenarios: []string{"under"}, Steps: steps(14, 15), Broken: "0.7.12.1"},
			p:    full,
			file: []string{
				"scenarios=under", "steps=14,15",
				"fallback=false", "fallback_line=", "host_build=false", "not_checked=",
			},
			summary: "(under): 0.7.12",
		},
		{
			name: "one version, with a build on the host",
			c:    coverage{Scenarios: []string{"installer", "host", "updates"}, Steps: steps(1, 12)},
			p:    versionPlan{Version: "0.7.10", Under: "0.7.10"},
			file: []string{
				"scenarios=installer,host,updates", "steps=1,12",
				"fallback=false", "fallback_line=", "host_build=true", "not_checked=",
			},
			summary: "(installer, host, updates): 0.7.10",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := tc.c.file(), strings.Join(tc.file, "\n")+"\n"; got != want {
				t.Errorf("file:\n%s\nwant:\n%s", got, want)
			}
			if got := tc.c.summary(tc.p); got != tc.summary {
				t.Errorf("summary: %q, want %q", got, tc.summary)
			}
		})
	}
}
