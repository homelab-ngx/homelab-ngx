package stacks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// A disabled service is a service of the stack's manifest (by its main unit)
// that the operator masked: its main unit and every unit in its units list
// (helpers included) stop at once, stay stopped across restarts and updates,
// and cannot be started until enabled again.
//
// /etc in a stack is its NixOS system's, rebuilt on every switch, and a
// runtime mask (/run/systemd/system) ranks below it, so neither can mask a
// NixOS unit. /run/systemd/system.control ranks above /etc: a "<unit> ->
// /dev/null" link there masks it. The daemon keeps those links in a
// directory on the host's tmpfs (Host.UnitsDir/<name>) and binds it
// read-only at /run/systemd/system.control when it boots a stack that has a
// disabled service. A stack booted without that bind gets the link written
// into its own /run instead; either way a daemon-reload makes it count.

// stackMaskDir is where a stack's systemd reads the masks.
const stackMaskDir = "/run/systemd/system.control"

// unitsDir is the host's directory of the stack's mask links.
func (s *Service) unitsDir(name string) string { return filepath.Join(s.host.UnitsDir, name) }

// disabledServicesFor returns the main units of m's resolved services that are
// present in stored and not marked required, in m.ResolvedServices() order.
// A stored entry that m no longer has (or that is now grouped under another
// service) is ignored.
func disabledServicesFor(stored []string, m Manifest) []string {
	if len(stored) == 0 {
		return nil
	}
	var out []string
	for _, s := range m.ResolvedServices() {
		if !s.Required && slices.Contains(stored, s.Unit) {
			out = append(out, s.Unit)
		}
	}
	return out
}

// expandMasks expands disabled services (by main unit) into every unit that
// must be masked under m: each disabled service's main unit plus its grouped
// units and helpers, in manifest order.
func expandMasks(disabledServices []string, m Manifest) []string {
	if len(disabledServices) == 0 {
		return nil
	}
	var out []string
	for _, s := range m.ResolvedServices() {
		if !slices.Contains(disabledServices, s.Unit) {
			continue
		}
		for _, u := range s.AllUnits() {
			if !slices.Contains(out, u) {
				out = append(out, u)
			}
		}
	}
	return out
}

// liveMasks are all units of manifest m that must be masked for r: each
// disabled service expanded to its main unit and every unit in its units list
// (helpers included). A unit a disabled service gains in a newer manifest is
// included automatically.
func liveMasks(r store.Stack, m Manifest) []string {
	return expandMasks(disabledServicesFor(storedMasks(r), m), m)
}

// enabled is units without the disabled ones.
func enabled(units, masks []string) []string {
	out := []string{}
	for _, u := range units {
		if !slices.Contains(masks, u) {
			out = append(out, u)
		}
	}
	return out
}

// diffMasks returns units present only in newMasks (added) and only in
// oldMasks (removed).
func diffMasks(oldMasks, newMasks []string) (added, removed []string) {
	for _, u := range newMasks {
		if !slices.Contains(oldMasks, u) {
			added = append(added, u)
		}
	}
	for _, u := range oldMasks {
		if !slices.Contains(newMasks, u) {
			removed = append(removed, u)
		}
	}
	return added, removed
}

// stackMasks are the masked units of the stack name under manifest m;
// none when the stack cannot be read.
func (s *Service) stackMasks(ctx context.Context, name string, m Manifest) []string {
	r, err := s.st.Queries().GetStack(ctx, name)
	if err != nil {
		return nil
	}
	return liveMasks(r, m)
}

// writeMasks makes the stack's mask directory hold a link for each of
// masks and nothing else. The directory is changed in place, never
// replaced: a running stack may have it bound.
func (s *Service) writeMasks(name string, masks []string) error {
	if s.host.UnitsDir == "" {
		return nil
	}
	dir := s.unitsDir(name)
	// Readable by all: inside the stack the directory belongs to nobody,
	// and the stack's systemd must read it.
	if err := mkdirs(0o755, s.host.UnitsDir, dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !slices.Contains(masks, e.Name()) {
			errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	for _, u := range masks {
		p := filepath.Join(dir, u)
		if t, err := os.Readlink(p); err == nil && t == os.DevNull {
			continue
		}
		_ = os.RemoveAll(p)
		errs = append(errs, os.Symlink(os.DevNull, p))
	}
	return errors.Join(errs...)
}

// removeMasks deletes a removed stack's mask directory.
func (s *Service) removeMasks(name string) error {
	if s.host.UnitsDir == "" {
		return nil
	}
	return os.RemoveAll(s.unitsDir(name))
}

// maskBound reports whether the boot arguments bind the mask directory.
func maskBound(args []string) bool {
	return slices.ContainsFunc(args, isMaskBind)
}

func isMaskBind(arg string) bool {
	return strings.HasPrefix(arg, "--bind-ro=") && strings.HasSuffix(arg, ":"+stackMaskDir)
}

// targetManifest returns the stack's approved manifest when approved, else its
// fetched manifest (before the first approval).
func targetManifest(r store.Stack) (Manifest, error) {
	if approved, ok, err := approvedManifest(r); err != nil || ok {
		return approved, err
	}
	return decode(r.FetchedManifest)
}

// applyLiveMasks updates a running stack's masks from oldMasks to newMasks,
// reloads systemd once, and stops every newly masked unit.
func (s *Service) applyLiveMasks(ctx context.Context, r store.Stack, oldMasks, newMasks []string) error {
	added, removed := diffMasks(oldMasks, newMasks)
	if len(added) == 0 && len(removed) == 0 {
		return nil
	}
	if err := s.syncLiveMasks(ctx, r, added, removed); err != nil {
		return err
	}
	if len(added) > 0 {
		return s.stopUnits(ctx, r.Name, added)
	}
	return nil
}

// syncLiveMasks makes added and removed mask links count in a running stack.
// A stack booted with the mask directory bound sees what writeMasks wrote on
// the host; one booted without it gets the links updated in its own /run,
// which its next boot replaces with the bind.
func (s *Service) syncLiveMasks(ctx context.Context, r store.Stack, added, removed []string) error {
	name := r.Name
	if !maskBound(bootedArgs(r)) {
		bin := stackProfile + "/system/sw/bin/"
		var steps [][]string
		if len(removed) > 0 {
			cmd := []string{bin + "rm", "-f", "--"}
			for _, u := range removed {
				cmd = append(cmd, stackMaskDir+"/"+u)
			}
			steps = append(steps, cmd)
		}
		if len(added) > 0 {
			steps = append(steps, []string{bin + "mkdir", "-p", "--", stackMaskDir})
			for _, u := range added {
				steps = append(steps, []string{bin + "ln", "-sfn", "--", os.DevNull, stackMaskDir + "/" + u})
			}
		}
		for _, cmd := range steps {
			args := append([]string{"--machine=" + name, "--wait", "--collect", "--quiet", "--"}, cmd...)
			if _, err := s.run(ctx, time.Minute, "systemd-run", args...); err != nil {
				return fmt.Errorf("updating masks in stack %s: %w", name, err)
			}
		}
	}
	if _, err := s.run(ctx, time.Minute, "systemctl", "--machine="+name, "daemon-reload"); err != nil {
		return fmt.Errorf("reloading systemd in stack %s: %w", name, err)
	}
	return nil
}

// stopUnits stops one or more units inside a running stack.
func (s *Service) stopUnits(ctx context.Context, name string, units []string) error {
	if len(units) == 0 {
		return nil
	}
	args := append([]string{"--machine=" + name, "stop", "--"}, units...)
	if _, err := s.run(ctx, 5*time.Minute, "systemctl", args...); err != nil {
		return fmt.Errorf("stopping %s in stack %s: %w", strings.Join(units, ", "), name, err)
	}
	return nil
}

func maskedProblem(name string) *httpx.Problem {
	return httpx.Conflict("unit_masked", "%s is disabled; enable it first", name)
}

// unitMasked reports whether unit of the stack is disabled now (either
// directly or as a member of a disabled service group).
func (s *Service) unitMasked(ctx context.Context, stack, unit string) bool {
	r, err := s.row(ctx, stack)
	if err != nil {
		return false
	}
	if m, err := s.runningManifest(ctx, r); err == nil && m.Present {
		return slices.Contains(liveMasks(r, m), unit)
	}
	return slices.Contains(storedMasks(r), unit)
}
