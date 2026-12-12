package memprofile

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"homelab-ngx.com/core/internal/cmdrunner"
)

// Units the profile sets memory properties on. They are runtime properties
// (systemctl set-property --runtime): gone after a reboot, set again at the
// daemon's start.
const (
	machineSlice = "machine.slice"      // the stacks
	backupSlice  = "backup.slice"       // backup runs and previews
	nixDaemon    = "nix-daemon.service" // every Nix build (see nixbuild)
	nixEval      = "nix-eval.slice"     // the daemon's nix clients (nixbuild.EvalSlice)
	oomdService  = "systemd-oomd.service"
	oomdSocket   = "systemd-oomd.socket"
	journald     = "systemd-journald.service"
)

// coreUnits keep MemoryMin so the host stays reachable under pressure.
var coreUnits = []string{"homelab-daemon.service", "sshd.service"}

const (
	// coreMin is the memory the core units keep.
	coreMin = 64 * mib
	// backupBackedOff is backup.slice's MemoryHigh while memory is short.
	backupBackedOff = 512 * mib
	// oomdLimit is the memory pressure at which systemd-oomd kills the
	// work that can wait (over its default 30 s).
	oomdLimit = "50%"
)

// prop is one unit property; an empty value puts back the boot value.
type prop struct{ key, value string }

// unitGroup is one tunable written as unit properties.
type unitGroup struct {
	name  string
	value string
	units []string
	props []prop
	// backedOff marks a value held lower while memory is short.
	backedOff bool
}

// stacksLow is machine.slice's MemoryLow: the working set and 1 GiB, at
// most 60% of RAM, in 64 MiB steps so a sweep does not move it for noise.
func stacksLow(total, workingSet int64) int64 {
	v := min(workingSet+gib, total*60/100)
	return v - v%(64*mib)
}

// backupHigh is backup.slice's MemoryHigh: an eighth of RAM, between 1 and
// 2 GiB. Its MemoryMax is 2 GiB above.
func backupHigh(total int64) int64 { return min(max(total/8, gib), 2*gib) }

// nixMax is nix-daemon.service's MemoryMax: the spare RAM and 2 GiB, at
// least 2 GiB and at most 60% of RAM. Its MemoryHigh is four fifths of it.
func nixMax(total, spare int64) int64 {
	return min(max(2*gib, spare+2*gib), total*60/100)
}

// evalMax is nix-eval.slice's MemoryMax, where the daemon's nix clients
// evaluate a stack. A stack's evaluation peaks under 700 MiB, so twice
// that leaves room without letting a runaway one take the build's memory.
// Its MemoryHigh is four fifths of it.
const evalMax = 1536 * mib

// unitPlan is the unit properties of a profile.
func unitPlan(prof MemoryProfile, spare MemorySpare, backedOff bool) []unitGroup {
	on := prof.tuned()
	total := spare.Total
	val := func(n int64) string {
		if !on {
			return ""
		}
		return strconv.FormatInt(n, 10)
	}
	str := func(s string) string {
		if !on {
			return ""
		}
		return s
	}
	label := func(s string) string { return str(s) }

	low := stacksLow(total, spare.WorkingSet)
	high := backupHigh(total)
	bmax := high + 2*gib
	if backedOff {
		high = backupBackedOff
	}
	nmax := nixMax(total, spare.Spare)
	return []unitGroup{
		{name: "stacks_low", value: label(human(low)), units: []string{machineSlice},
			props: []prop{{"MemoryLow", val(low)}}},
		{name: "backup_limit", value: label(human(high) + "/" + human(bmax)), units: []string{backupSlice}, backedOff: on && backedOff,
			props: []prop{
				{"MemoryHigh", val(high)}, {"MemoryMax", val(bmax)},
				{"ManagedOOMMemoryPressure", str("kill")}, {"ManagedOOMMemoryPressureLimit", str(oomdLimit)},
			}},
		{name: "nix_limit", value: label(human(nmax*4/5) + "/" + human(nmax)), units: []string{nixDaemon},
			props: []prop{
				{"MemoryHigh", val(nmax * 4 / 5)}, {"MemoryMax", val(nmax)},
				{"ManagedOOMMemoryPressure", str("kill")}, {"ManagedOOMMemoryPressureLimit", str(oomdLimit)},
			}},
		{name: "eval_limit", value: label(human(evalMax*4/5) + "/" + human(evalMax)), units: []string{nixEval},
			props: []prop{
				{"MemoryHigh", val(evalMax * 4 / 5)}, {"MemoryMax", val(evalMax)},
				{"ManagedOOMMemoryPressure", str("kill")}, {"ManagedOOMMemoryPressureLimit", str(oomdLimit)},
			}},
		{name: "core_min", value: label(human(coreMin)), units: coreUnits,
			props: []prop{{"MemoryMin", val(coreMin)}}},
	}
}

// human is a size to a tenth of a GiB, or in MiB below one.
func human(n int64) string {
	if n >= gib {
		return strconv.FormatFloat(float64(n)/gib, 'f', 1, 64) + "G"
	}
	return strconv.FormatInt(n/mib, 10) + "M"
}

// systemd runs systemctl and remembers what it set, so a sweep that
// changes nothing runs nothing.
type systemd struct {
	r cmdrunner.Runner
	// applied is the last property line set on each unit.
	applied map[string]string
	// missing are units systemd does not know.
	missing map[string]bool
}

func (s *systemd) run(ctx context.Context, args ...string) (cmdrunner.Result, error) {
	return s.r.Run(ctx, cmdrunner.Cmd{Module: module, Name: "systemctl", Args: args})
}

// show reads properties of a unit, with its LoadState.
func (s *systemd) show(ctx context.Context, unit string, keys []string) (map[string]string, error) {
	res, err := s.run(ctx, "show", unit, "--property="+strings.Join(append([]string{"LoadState"}, keys...), ","))
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, line := range strings.Split(res.Stdout, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			out[k] = v
		}
	}
	return out, nil
}

// bootValue turns a value systemctl show prints into one set-property
// takes back.
func bootValue(key, v string) string {
	if key == "ManagedOOMMemoryPressureLimit" && !strings.HasSuffix(v, "%") {
		if v == "" || v == "0" {
			return "0%"
		}
	}
	return v
}

// applyUnits sets the groups' properties, recording each unit's values
// before its first change.
func (s *systemd) applyUnits(ctx context.Context, boot *bootState, groups []unitGroup) ([]MemoryTunable, bool) {
	recorded := false
	out := make([]MemoryTunable, 0, len(groups))
	for _, g := range groups {
		t := MemoryTunable{Name: g.name, Value: g.value, State: MemSet}
		if g.value == "" {
			t.State = MemBoot
		}
		if g.backedOff {
			t.State = MemBackedOff
		}
		known := 0
		for _, u := range g.units {
			if s.missing[u] {
				continue
			}
			keys := make([]string, len(g.props))
			for i, p := range g.props {
				keys[i] = p.key
			}
			key := u + " " + g.name
			// Going back to the boot values, a unit that never changed is
			// left without drop-ins: its values are compared first.
			back := g.value == ""
			need := back && s.applied[key] == ""
			for _, k := range keys {
				if _, ok := boot.Props[u+" "+k]; !ok {
					need = true
				}
			}
			var got map[string]string
			if need {
				var err error
				got, err = s.show(ctx, u, keys)
				if err != nil {
					t.State, t.Detail = MemRefused, err.Error()
					continue
				}
				if got["LoadState"] == "not-found" {
					s.missing[u] = true
					continue
				}
				for _, k := range keys {
					if _, ok := boot.Props[u+" "+k]; !ok {
						boot.Props[u+" "+k] = bootValue(k, got[k])
						recorded = true
					}
				}
			}
			known++
			args := []string{"set-property", "--runtime", u}
			same := got != nil
			for _, p := range g.props {
				v := p.value
				if v == "" {
					v = boot.Props[u+" "+p.key]
				}
				if v == "" {
					continue
				}
				if got != nil && bootValue(p.key, got[p.key]) != v {
					same = false
				}
				args = append(args, p.key+"="+v)
			}
			line := strings.Join(args, " ")
			if s.applied[key] == line || len(args) == 3 || (back && same) {
				s.applied[key] = line
				continue
			}
			if _, err := s.run(ctx, args...); err != nil {
				t.State, t.Detail = MemRefused, fmt.Sprintf("%s: %v", u, err)
				continue
			}
			s.applied[key] = line
		}
		if known == 0 && t.State != MemRefused {
			t.State, t.Detail = MemUnsupported, "no such unit"
		}
		out = append(out, t)
	}
	return out, recorded
}

// isActive is a unit's ActiveState.
func (s *systemd) isActive(ctx context.Context, unit string) string {
	res, _ := s.run(ctx, "show", unit, "--property=ActiveState,LoadState")
	if strings.Contains(res.Stdout, "LoadState=not-found") {
		return "not-found"
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "ActiveState="); ok {
			return v
		}
	}
	return ""
}

// ensureOomd starts systemd-oomd for a tuned profile, and stops it again
// for Minimal when the host booted without it.
func (s *systemd) ensureOomd(ctx context.Context, boot *bootState, on bool) (MemoryTunable, bool) {
	t := MemoryTunable{Name: "oomd"}
	recorded := false
	for _, u := range []string{oomdSocket, oomdService} {
		if _, ok := boot.Units[u]; !ok {
			boot.Units[u] = s.isActive(ctx, u)
			recorded = true
		}
	}
	if boot.Units[oomdService] == "not-found" {
		t.State, t.Detail = MemUnsupported, "no systemd-oomd"
		return t, recorded
	}
	state := s.isActive(ctx, oomdService)
	if on {
		t.Value, t.State = "active", MemSet
		if state != "active" {
			if _, err := s.run(ctx, "start", oomdSocket, oomdService); err != nil {
				t.State, t.Detail = MemRefused, err.Error()
			}
		}
		return t, recorded
	}
	t.State = MemBoot
	if boot.Units[oomdService] != "active" && state == "active" {
		if _, err := s.run(ctx, "stop", oomdService, oomdSocket); err != nil {
			t.State, t.Detail = MemRefused, err.Error()
		}
	}
	return t, recorded
}

// journalSync is the journal's SyncIntervalSec under a profile; empty is
// journald's own (5 min). Messages of priority CRIT and above are synced
// at once whatever it is.
func journalSync(prof MemoryProfile) string {
	return map[MemoryProfile]string{Balanced: "15m", Generous: "30m"}[prof]
}

// JournaldConf is a journald drop-in for the profile. Every stack reads the
// same one (stack-base.nix); an empty section keeps journald's defaults.
func JournaldConf(prof MemoryProfile) string {
	if v := journalSync(prof); v != "" {
		return "[Journal]\nSyncIntervalSec=" + v + "\n"
	}
	return "[Journal]\n"
}

// ensureJournald writes or removes the host journal's drop-in and has
// journald read it again when it changed.
func (s *systemd) ensureJournald(ctx context.Context, path string, prof MemoryProfile) MemoryTunable {
	t := MemoryTunable{Name: "journal_sync", Value: journalSync(prof), State: MemSet}
	if t.Value == "" {
		t.State = MemBoot
	}
	old, err := os.ReadFile(path)
	exists := err == nil
	changed := false
	if t.Value == "" {
		if exists {
			if err := os.Remove(path); err != nil {
				t.State, t.Detail = MemRefused, describe(err)
				return t
			}
			changed = true
		}
	} else if want := JournaldConf(prof); !exists || string(old) != want {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.State, t.Detail = MemRefused, describe(err)
			return t
		}
		if err := writeAtomic(path, want); err != nil {
			t.State, t.Detail = MemRefused, describe(err)
			return t
		}
		changed = true
	}
	if changed {
		if _, err := s.run(ctx, "try-reload-or-restart", journald); err != nil {
			t.State, t.Detail = MemRefused, err.Error()
		}
	}
	return t
}

func writeAtomic(path, content string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// module names this package to cmdrunner and the logs.
const module = "memprofile"
