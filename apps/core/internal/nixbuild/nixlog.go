package nixbuild

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// nix's structured log (--log-format internal-json) is one event a line,
// each after this prefix. An activity starts, reports results and stops;
// a msg is a line nix would have printed.
const nixLogPrefix = "@nix "

// The activity and result types read here (nix's logging.hh). Others,
// such as the ones a vendor's nix adds, are passed over.
const (
	nixActCopyPath  = 100
	nixActCopyPaths = 103
	nixActBuilds    = 104
	nixActBuild     = 105

	nixResBuildLogLine     = 101
	nixResSetPhase         = 104
	nixResProgress         = 105
	nixResSetExpected      = 106
	nixResPostBuildLogLine = 107

	// nix prints what is at or below this level without --verbose.
	nixLevelInfo = 3
)

type nixEvent struct {
	Action string            `json:"action"`
	ID     uint64            `json:"id"`
	Type   int               `json:"type"`
	Level  int               `json:"level"`
	Text   string            `json:"text"`
	Msg    string            `json:"msg"`
	Fields []json.RawMessage `json:"fields"`
}

type nixActivity struct {
	kind    int
	name    string
	phase   string
	started time.Time
	// done and expected are bytes of a path being copied.
	done, expected int64
}

// nixLog follows one nix build through its structured log: what it plans,
// what runs now and what it printed. It is not safe for concurrent use.
type nixLog struct {
	acts map[uint64]*nixActivity
	// built and fetched are as nix counts them; the totals are the plan it
	// printed, or its own count when it printed none.
	built, toBuild, running int
	fetched, toFetch        int
	copied, toCopy          int64
	// errs are nix's error messages, for the operation's error.
	errs []string
}

var (
	ansiRE      = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	willBuildRE = regexp.MustCompile(`^these (\d+) derivations will be built`)
	willFetchRE = regexp.MustCompile(`^these (\d+) paths will be fetched`)
	storeNameRE = regexp.MustCompile(`^/nix/store/[0-9a-z]{32}-`)
)

const (
	oneBuildMsg = "this derivation will be built"
	oneFetchMsg = "this path will be fetched"
	nixLevelErr = 0
	errorIndent = "       "
	// maxNixErrors caps the error messages kept for the operation's error.
	maxNixErrors = 20
)

// storeName is a store path's name without its hash and .drv:
// /nix/store/<hash>-hello-2.12.drv is hello-2.12.
func storeName(path string) string {
	return strings.TrimSuffix(storeNameRE.ReplaceAllString(path, ""), ".drv")
}

func eventString(f []json.RawMessage, i int) string {
	var s string
	if i < len(f) {
		_ = json.Unmarshal(f[i], &s)
	}
	return s
}

func eventInt(f []json.RawMessage, i int) int64 {
	var n int64
	if i < len(f) {
		_ = json.Unmarshal(f[i], &n)
	}
	return n
}

// parseNixEvent reads one line of the log. ok is false for a line that is
// not an event, which is kept as nix printed it.
func parseNixEvent(line string) (ev nixEvent, ok bool) {
	rest, found := strings.CutPrefix(line, nixLogPrefix)
	if !found {
		return ev, false
	}
	return ev, json.Unmarshal([]byte(rest), &ev) == nil
}

// apply takes one event and returns the lines it adds to the readable
// log: what nix prints with --print-build-logs, a build's output after its
// package's name.
func (n *nixLog) apply(ev nixEvent, now time.Time) []string {
	if n.acts == nil {
		n.acts = map[uint64]*nixActivity{}
	}
	switch ev.Action {
	case "start":
		switch ev.Type {
		case nixActBuild, nixActCopyPath:
			n.acts[ev.ID] = &nixActivity{kind: ev.Type, name: storeName(eventString(ev.Fields, 0)), started: now}
		case nixActBuilds, nixActCopyPaths:
			n.acts[ev.ID] = &nixActivity{kind: ev.Type}
		}
		if ev.Text != "" && ev.Level <= nixLevelInfo {
			return []string{ansiRE.ReplaceAllString(ev.Text, "")}
		}
	case "stop":
		if a := n.acts[ev.ID]; a != nil {
			if a.kind == nixActCopyPath {
				n.copied += max(a.done, a.expected)
			}
			delete(n.acts, ev.ID)
		}
	case "result":
		a := n.acts[ev.ID]
		switch ev.Type {
		case nixResSetExpected:
			// The bytes every path to copy unpacks to, reported on the
			// activity of the whole build.
			if eventInt(ev.Fields, 0) == nixActCopyPath {
				n.toCopy = max(n.toCopy, eventInt(ev.Fields, 1))
			}
		case nixResBuildLogLine, nixResPostBuildLogLine:
			if a != nil {
				return []string{a.name + "> " + ansiRE.ReplaceAllString(eventString(ev.Fields, 0), "")}
			}
		case nixResSetPhase:
			if a != nil {
				a.phase = eventString(ev.Fields, 0)
			}
		case nixResProgress:
			if a == nil {
				break
			}
			done, expected, running := eventInt(ev.Fields, 0), eventInt(ev.Fields, 1), eventInt(ev.Fields, 2)
			switch a.kind {
			case nixActBuilds:
				n.built, n.running = int(done), int(running)
			case nixActCopyPaths:
				n.fetched = int(done)
				n.toFetch = max(n.toFetch, int(expected))
			case nixActCopyPath:
				a.done, a.expected = done, expected
			}
		}
	case "msg":
		msg := strings.TrimRight(ansiRE.ReplaceAllString(ev.Msg, ""), "\n")
		if ev.Level > nixLevelInfo || msg == "" {
			return nil
		}
		if ev.Level == nixLevelErr && len(n.errs) < maxNixErrors {
			n.errs = append(n.errs, msg)
		}
		if m := willBuildRE.FindStringSubmatch(msg); m != nil {
			n.toBuild, _ = strconv.Atoi(m[1])
		} else if strings.HasPrefix(msg, oneBuildMsg) {
			n.toBuild = 1
		} else if m := willFetchRE.FindStringSubmatch(msg); m != nil {
			n.toFetch, _ = strconv.Atoi(m[1])
		} else if strings.HasPrefix(msg, oneFetchMsg) {
			n.toFetch = 1
		}
		lines := strings.Split(msg, "\n")
		if ev.Level == nixLevelErr {
			// nix indents an error's further lines and iets does not. The
			// indent is what tells them from the next message in the log.
			for i, l := range lines[1:] {
				if l != "" && !strings.HasPrefix(l, " ") {
					lines[i+1] = errorIndent + l
				}
			}
		}
		return lines
	}
	return nil
}

// errorText is nix's own account of a failed build; "" when it gave none.
func (n *nixLog) errorText() string {
	return strings.Join(n.errs, "\n")
}

// buildCounts returns the current built and planned derivation counts without
// allocating a full view.
func (n *nixLog) buildCounts() (built, toBuild int) {
	building := 0
	for _, a := range n.acts {
		if a.kind == nixActBuild {
			building++
		}
	}
	return n.built, max(n.toBuild, n.built+building)
}

// view is the build as the operator sees it now.
func (n *nixLog) view() *StackBuildProgress {
	v := &StackBuildProgress{
		Built: n.built, Fetched: n.fetched, ToFetch: max(n.toFetch, n.fetched),
		FetchedBytes: n.copied, Building: []StackBuildingPackage{},
	}
	for _, a := range n.acts {
		switch a.kind {
		case nixActBuild:
			v.Building = append(v.Building, StackBuildingPackage{Name: a.name, Phase: a.phase, StartedAt: a.started})
		case nixActCopyPath:
			v.Fetching++
			v.FetchedBytes += a.done
		}
	}
	// nix plans before it builds; a build it did not plan still counts.
	v.ToBuild = max(n.toBuild, n.built+len(v.Building))
	v.ToFetchBytes = max(n.toCopy, v.FetchedBytes)
	slices.SortFunc(v.Building, func(a, b StackBuildingPackage) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return v
}

// StackBuildingPackage is a package nix is building now.
type StackBuildingPackage struct {
	// Name The package's name and version.
	Name string `json:"name" doc:"The package's name and version."`

	// Phase The build phase it is in, such as buildPhase; empty before the first.
	Phase     string    `json:"phase" doc:"The build phase it is in, such as buildPhase; empty before the first."`
	StartedAt time.Time `json:"started_at"`
}

// StackBuildProgress is how far the build of a stack is.
type StackBuildProgress struct {
	// Building The packages being built now, oldest first.
	Building []StackBuildingPackage `json:"building" doc:"The packages being built now, oldest first."`

	// Built Packages built so far.
	Built int `json:"built" doc:"Packages built so far."`

	// Fetched Packages fetched so far from a binary cache.
	Fetched int `json:"fetched" doc:"Packages fetched so far from a binary cache."`

	// FetchedBytes Bytes of the fetched packages, unpacked.
	FetchedBytes int64 `json:"fetched_bytes" doc:"Bytes of the fetched packages, unpacked."`

	// Fetching Packages being fetched now.
	Fetching int `json:"fetching" doc:"Packages being fetched now."`

	// ToBuild Packages nix plans to build; it can grow while the build runs.
	ToBuild int `json:"to_build" doc:"Packages nix plans to build; it can grow while the build runs."`

	// ToFetch Packages nix plans to fetch.
	ToFetch int `json:"to_fetch" doc:"Packages nix plans to fetch."`

	// ToFetchBytes Bytes of the packages to fetch, unpacked.
	ToFetchBytes int64 `json:"to_fetch_bytes" doc:"Bytes of the packages to fetch, unpacked."`
}
