package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// torrentDisableManifest models a multi-service version 14 stack with:
//   - vpn.service (required)
//   - qbittorrent.service
//   - qui.service (needs qbittorrent.service)
//   - deluged.service (group: delugeweb.service + deluge-cleanup.timer + deluge-watch.path)
//   - transmission.service (ungrouped health unit)
const torrentDisableManifest = `{
  "version": "1.0",
  "name": "torrent",
  "nixpkgs": "nixos-unstable",
  "services": [
    {"unit": "vpn.service", "label": "VPN", "required": true},
    {"unit": "qbittorrent.service", "label": "qBittorrent"},
    {"unit": "qui.service", "label": "qui", "needs": ["qbittorrent.service"]},
    {"unit": "deluged.service", "label": "Deluge", "with": ["delugeweb.service", "deluge-cleanup.timer", "deluge-watch.path"]}
  ],
  "health": {
    "units": ["vpn.service", "qbittorrent.service", "qui.service", "deluged.service", "delugeweb.service", "transmission.service"]
  }
}`

// newTorrentStack sets up a running v14 torrent stack on a fake host.
func newTorrentStack(t *testing.T) (*Service, *fakeSource, *fakeHost) {
	t.Helper()
	svc, fs, h := newServiceOn(t)
	h.On("systemctl", "--machine=torrent").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		if h.frozen {
			return fail(1, "Failed to connect to bus: Connection timed out")
		}
		return ok("")
	})
	h.On("systemctl", "--machine=torrent", "is-active").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		if !h.running || h.deadUnits[c.Args[len(c.Args)-1]] {
			return fail(3, "failed\n")
		}
		return ok("active\n")
	})
	fs.set("aaaaaaa1", torrentDisableManifest)
	ctx := context.Background()
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "torrent", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	if s := finishedOn(t, svc, "torrent", svc.Start); s.Operation.Error != "" {
		t.Fatalf("start: %s", s.Operation.Error)
	}
	return svc, fs, h
}

func wantNeededBy(t *testing.T, err error, want []string) *httpx.Problem {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) || p.Status != 409 || p.Code != "needed_by" {
		t.Fatalf("err = %v, want 409 needed_by", err)
	}
	got, _ := p.Ext["needed_by"].([]string)
	if !slices.Equal(got, want) {
		t.Fatalf("needed_by = %v, want %v (detail: %s)", got, want, p.Detail)
	}
	return p
}

func TestGroupDisableAndEnableActsOnWholeServiceAndHelpers(t *testing.T) {
	t.Parallel()
	svc, _, h := newTorrentStack(t)
	ctx := context.Background()
	calls := since(h)

	// Disabling via a secondary grouped unit disables the whole Deluge service
	// (main unit, grouped health unit, and helper timer/path units).
	if err := toggleService(ctx, svc, "torrent", "torrent-delugeweb", false); err != nil {
		t.Fatal(err)
	}

	s, err := svc.Get(ctx, "torrent")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.DisabledServices, []string{"deluged.service"}) {
		t.Fatalf("disabled_services = %v, want [deluged.service]", s.DisabledServices)
	}

	// Host mask dir has symlinks for all 4 units (including helpers).
	wantUnits := []string{"deluged.service", "delugeweb.service", "deluge-cleanup.timer", "deluge-watch.path"}
	for _, u := range wantUnits {
		l, err := os.Readlink(filepath.Join(svc.unitsDir("torrent"), u))
		if err != nil || l != os.DevNull {
			t.Errorf("mask link for %s = %q, %v", u, l, err)
		}
	}

	// Live container received mask links for all 4 units, one daemon-reload,
	// and one stop covering all 4 units.
	var gotCmds []string
	for _, c := range calls() {
		gotCmds = append(gotCmds, argv(c))
	}
	if !slices.Contains(gotCmds, "systemctl --machine=torrent stop -- deluged.service delugeweb.service deluge-cleanup.timer deluge-watch.path") {
		t.Errorf("expected stop of all group units + helpers, got:\n%s", strings.Join(gotCmds, "\n"))
	}
	if n := len(calls("systemctl", "--machine=torrent", "daemon-reload")); n != 1 {
		t.Errorf("daemon-reload count = %d, want 1", n)
	}

	// Units() marks both health units masked and does not list helpers.
	if m := masked(t, svc); !slices.Equal(m, []string{"deluged.service", "delugeweb.service"}) {
		t.Errorf("masked health units = %v", m)
	}
	for _, u := range svc.Units(ctx) {
		if u.Unit == "deluge-cleanup.timer" || u.Unit == "deluge-watch.path" {
			t.Errorf("helper unit %s leaked into Units()", u.Unit)
		}
	}

	// Neither main unit nor grouped secondary unit can be started while masked.
	wantCode(t, svc.UnitAction(ctx, "torrent-deluged", "start"), 409, "unit_masked")
	wantCode(t, svc.UnitAction(ctx, "torrent-delugeweb", "start"), 409, "unit_masked")
	wantCode(t, svc.UnitAction(ctx, "torrent-delugeweb", "restart"), 409, "unit_masked")

	// Health check and Measured skip both health units of the disabled group.
	h.deadUnits["deluged.service"] = true
	h.deadUnits["delugeweb.service"] = true
	r, _ := svc.row(ctx, "torrent")
	if err := svc.probeStack(ctx, r); err != nil {
		t.Errorf("probeStack failed with grouped service disabled: %v", err)
	}
	for _, m := range svc.Measured(ctx) {
		if slices.Contains(m.Units, "deluged.service") || slices.Contains(m.Units, "delugeweb.service") {
			t.Errorf("measured still contains disabled group units: %v", m.Units)
		}
	}

	// Disabling again via main unit is an idempotent no-op.
	calls = since(h)
	if err := toggleService(ctx, svc, "torrent", "torrent-deluged", false); err != nil || len(calls("systemctl", "--machine=torrent", "stop")) != 0 {
		t.Errorf("second disable: %v, calls=%v", err, calls())
	}

	// Enabling via secondary unit unmasks all 4 units and starts nothing.
	calls = since(h)
	if err := toggleService(ctx, svc, "torrent", "torrent-delugeweb", true); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(svc.unitsDir("torrent")); len(entries) != 0 {
		t.Errorf("mask links left after enable: %v", entries)
	}
	if len(calls("systemctl", "--machine=torrent", "start")) != 0 {
		t.Error("enabling started a unit")
	}
	if m := masked(t, svc); len(m) != 0 {
		t.Errorf("masked after enable = %v", m)
	}
	if s, _ := svc.Get(ctx, "torrent"); len(s.DisabledServices) != 0 {
		t.Errorf("disabled_services after enable = %v", s.DisabledServices)
	}
}

func TestDisableDependentsNeedsAndConfirmAndEnableWithNeeds(t *testing.T) {
	t.Parallel()
	// Transitive chain: c needs b, b needs a; plus vpn (required).
	chainManifest := `{
	  "version": "1.0",
	  "name": "chain",
	  "nixpkgs": "nixos-unstable",
	  "services": [
	    {"unit": "vpn.service", "required": true},
	    {"unit": "a.service", "with": ["a-helper.timer"]},
	    {"unit": "b.service", "needs": ["a.service"]},
	    {"unit": "c.service", "needs": ["b.service"]}
	  ],
	  "health": {"units": ["vpn.service", "a.service", "b.service", "c.service"]}
	}`
	svc, fs, h := newServiceOn(t)
	h.On("systemctl", "--machine=chain").Reply("")
	h.On("systemctl", "--machine=chain", "is-active").Reply("active\n")
	fs.set("aaaaaaa1", chainManifest)
	ctx := context.Background()
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "chain", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	finishedOn(t, svc, "chain", svc.Start)

	// CheckEnabled toggling a off reports switched=[b.service, c.service] and full disabled list.
	chk, err := svc.CheckEnabled(ctx, "chain", StackEnabledCheckIn{
		Toggle: &StackEnabledToggle{Service: "chain-a", On: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	if chk.ToggleTarget != "a.service" || !slices.Equal(chk.Switched, []string{"b.service", "c.service"}) {
		t.Fatalf("check toggle off = %+v", chk)
	}

	// SetEnabled without all dependents returns 409 needed_by.
	onlyA := []string{"a.service"}
	_, err = svc.SetEnabled(ctx, "chain", StackEnabledSet{Disabled: &onlyA})
	wantNeededBy(t, err, []string{"b.service", "c.service"})
	ab := []string{"a.service", "b.service"}
	_, err = svc.SetEnabled(ctx, "chain", StackEnabledSet{Disabled: &ab})
	wantNeededBy(t, err, []string{"c.service"})

	// Confirming with the full set disables a, b, c (and a-helper.timer) together.
	s, err := svc.SetEnabled(ctx, "chain", StackEnabledSet{Disabled: &chk.Disabled})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.DisabledServices, []string{"a.service", "b.service", "c.service"}) {
		t.Fatalf("disabled_services = %v", s.DisabledServices)
	}
	if _, err := os.Readlink(filepath.Join(svc.unitsDir("chain"), "a-helper.timer")); err != nil {
		t.Errorf("helper link missing: %v", err)
	}

	// Enabling c automatically enables what it needs (b and a) and unmasks their helpers.
	calls := since(h)
	if err := toggleService(ctx, svc, "chain", "chain-c", true); err != nil {
		t.Fatal(err)
	}
	if s, _ := svc.Get(ctx, "chain"); len(s.DisabledServices) != 0 {
		t.Errorf("disabled_services after enable-with-needs = %v", s.DisabledServices)
	}
	if entries, _ := os.ReadDir(svc.unitsDir("chain")); len(entries) != 0 {
		t.Errorf("mask links remaining: %v", entries)
	}
	if len(calls("systemctl", "--machine=chain", "start")) != 0 {
		t.Error("enable-with-needs started units")
	}
}

func TestSystemdRequiredByBoundByAndUnitFileFallback(t *testing.T) {
	t.Parallel()
	// Manifest without needs: systemd RequiredBy/BoundBy is the
	// only dependency source once built.
	noNeedsManifest := `{
	  "version": "1.0",
	  "name": "sysdep",
	  "nixpkgs": "nixos-unstable",
	  "health": {"units": ["vpn.service", "base.service", "req.service", "bound.service", "chain.service"]}
	}`
	svc, fs, h := newServiceOn(t)

	// Build a fake NixOS system directory on disk with real systemd unit files,
	// drop-ins (testing reset + add), and a .requires/ symlink directory.
	fakeSys := filepath.Join(t.TempDir(), "nixos-system")
	unitDir := filepath.Join(fakeSys, "etc", "systemd", "system")
	if err := os.MkdirAll(filepath.Join(unitDir, "req.service.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(unitDir, "chain.service.requires"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "req.service"), []byte("[Unit]\nRequires=ignored.service\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Drop-in resets Requires= then sets base.service and a non-health unit.
	if err := os.WriteFile(filepath.Join(unitDir, "req.service.d", "10-override.conf"), []byte("[Unit]\nRequires=\nRequires=base.service nonhealth.service\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "bound.service"), []byte("[Unit]\nBindsTo=base.service\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(unitDir, "chain.service.requires", "req.service")); err != nil {
		t.Fatal(err)
	}

	h.On("systemctl", "--machine=sysdep").Reply("")
	h.On("systemctl", "--machine=sysdep", "is-active").Reply("active\n")

	// Live systemd show output: includes RequiredBy, BoundBy, and a non-health unit
	// (nonhealth.service) that must be ignored.
	liveShow := strings.Join([]string{
		"Id=base.service\nRequiredBy=req.service nonhealth.service\nBoundBy=bound.service\n",
		"Id=req.service\nRequiredBy=chain.service\nBoundBy=\n",
		"Id=bound.service\nRequiredBy=\nBoundBy=\n",
		"Id=chain.service\nRequiredBy=\nBoundBy=\n",
		"Id=vpn.service\nRequiredBy=\nBoundBy=\n",
	}, "\n")
	showMuted := false
	h.On("systemctl", "--machine=sysdep", "show").Do(func(cmdrunner.Cmd) (cmdrunner.Result, error) {
		if showMuted {
			// Mirrors real systemd when units are masked: RequiredBy/BoundBy are empty.
			return ok("Id=base.service\nRequiredBy=\nBoundBy=\n\nId=req.service\nRequiredBy=\nBoundBy=\n\nId=bound.service\nRequiredBy=\nBoundBy=\n\nId=chain.service\nRequiredBy=\nBoundBy=\n\nId=vpn.service\nRequiredBy=\nBoundBy=\n")
		}
		return ok(liveShow)
	})

	fs.set("aaaaaaa1", noNeedsManifest)
	ctx := context.Background()
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "sysdep", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	finishedOn(t, svc, "sysdep", svc.Start)
	// Point generation 1's system path at fakeSys so unitFileHardDeps reads the
	// real unit files, drop-ins and .requires/ directory on disk.
	g, err := svc.st.Queries().GetStackGeneration(ctx, store.GetStackGenerationParams{Stack: "sysdep", ID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.st.Queries().UpsertStackGeneration(ctx, store.UpsertStackGenerationParams{
		Stack: g.Stack, ID: g.ID, Rev: g.Rev, Url: g.Url, Manifest: g.Manifest,
		System: fakeSys, Now: g.BuiltAt, NixpkgsRev: g.NixpkgsRev, HostIds: g.HostIds,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Live running stack: checking toggle off on base cascades to req, bound, chain (not nonhealth).
	chk, err := svc.CheckEnabled(ctx, "sysdep", StackEnabledCheckIn{
		Toggle: &StackEnabledToggle{Service: "sysdep-base", On: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(chk.Switched, []string{"req.service", "bound.service", "chain.service"}) {
		t.Fatalf("switched = %v, want [req.service bound.service chain.service]", chk.Switched)
	}

	// Confirming disables all four together.
	if _, err := svc.SetEnabled(ctx, "sysdep", StackEnabledSet{Disabled: &chk.Disabled}); err != nil {
		t.Fatal(err)
	}

	// 2. While masked, real systemd returns empty RequiredBy/BoundBy; unit-file
	// fallback still enforces needs on enable and SetEnabled!
	showMuted = true
	partial := []string{"base.service", "req.service", "bound.service"}
	_, err = svc.SetEnabled(ctx, "sysdep", StackEnabledSet{Disabled: &partial})
	wantNeededBy(t, err, []string{"chain.service"})

	if err := toggleService(ctx, svc, "sysdep", "sysdep-chain", true); err != nil {
		t.Fatal(err)
	}
	// Enabling chain automatically enabled req and base; bound stays disabled.
	if s, _ := svc.Get(ctx, "sysdep"); !slices.Equal(s.DisabledServices, []string{"bound.service"}) {
		t.Fatalf("disabled_services after enable chain = %v, want [bound.service]", s.DisabledServices)
	}

	// 3. Stopped built stack: unit-file fallback still reports switched dependents.
	finishedOn(t, svc, "sysdep", svc.Stop)
	chk, err = svc.CheckEnabled(ctx, "sysdep", StackEnabledCheckIn{
		Toggle: &StackEnabledToggle{Service: "sysdep-base", On: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(chk.Switched, []string{"req.service", "chain.service"}) {
		t.Fatalf("stopped switched = %v, want [req.service chain.service]", chk.Switched)
	}
}

func TestGroupedUnitWithSystemdRequiresDoesNotSelfConflict(t *testing.T) {
	t.Parallel()
	svc, _, h := newTorrentStack(t)
	ctx := context.Background()

	// Real NixOS deluge module has delugeweb.service Requires=deluged.service,
	// while the v14 manifest groups delugeweb.service inside deluged.service.
	h.On("systemctl", "--machine=torrent", "show").Reply(
		"Id=deluged.service\nRequiredBy=delugeweb.service\nBoundBy=\n\nId=delugeweb.service\nRequiredBy=\nBoundBy=\n",
	)
	if err := toggleService(ctx, svc, "torrent", "torrent-deluged", false); err != nil {
		t.Fatalf("disabling grouped deluged failed despite same-group Requires: %v", err)
	}
	if s, _ := svc.Get(ctx, "torrent"); !slices.Equal(s.DisabledServices, []string{"deluged.service"}) {
		t.Fatalf("disabled_services = %v", s.DisabledServices)
	}
}

func TestRequiredAndLastUnitAndUnknownServiceRefusals(t *testing.T) {
	t.Parallel()
	svc, _, _ := newTorrentStack(t)
	ctx := context.Background()

	// Required service cannot be disabled via toggle or SetEnabled.
	wantCode(t, toggleService(ctx, svc, "torrent", "torrent-vpn", false), 409, "required_service")
	vpnOnly := []string{"vpn.service"}
	_, err := svc.SetEnabled(ctx, "torrent", StackEnabledSet{Disabled: &vpnOnly})
	wantCode(t, err, 409, "required_service")

	// Unknown service and sub-unit name are rejected with 422 unknown_service.
	nope := []string{"nope.service"}
	_, err = svc.SetEnabled(ctx, "torrent", StackEnabledSet{Disabled: &nope})
	wantCode(t, err, 422, "unknown_service")
	sub := []string{"delugeweb.service"}
	_, err = svc.SetEnabled(ctx, "torrent", StackEnabledSet{Disabled: &sub})
	wantCode(t, err, 422, "unknown_service")

	// A stack whose only service has two grouped health units still hits 409 last_unit.
	singleGroupManifest := `{
	  "version": "1.0",
	  "name": "solo",
	  "nixpkgs": "nixos-unstable",
	  "services": [
	    {"unit": "deluged.service", "with": ["delugeweb.service"]}
	  ]
	}`
	solo, fs, h := newServiceOn(t)
	h.On("systemctl", "--machine=solo").Reply("")
	h.On("systemctl", "--machine=solo", "is-active").Reply("active\n")
	fs.set("aaaaaaa1", singleGroupManifest)
	if _, err := solo.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := solo.Approve(ctx, "solo", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	finishedOn(t, solo, "solo", solo.Start)

	wantCode(t, toggleService(ctx, solo, "solo", "solo-deluged", false), 409, "last_unit")
	wantCode(t, toggleService(ctx, solo, "solo", "solo-delugeweb", false), 409, "last_unit")
	soloDis := []string{"deluged.service"}
	_, err = solo.SetEnabled(ctx, "solo", StackEnabledSet{Disabled: &soloDis})
	wantCode(t, err, 409, "last_unit")
}

func TestPreBuildSetServicesAndApproveDisabled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("pre-build PUT survives approve and takes effect on first boot", func(t *testing.T) {
		t.Parallel()
		svc, fs, h := newServiceOn(t)
		h.On("systemctl", "--machine=torrent").Reply("")
		h.On("systemctl", "--machine=torrent", "is-active").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
			if h.deadUnits[c.Args[len(c.Args)-1]] {
				return fail(3, "failed\n")
			}
			return ok("active\n")
		})
		fs.set("aaaaaaa1", torrentDisableManifest)
		s, err := svc.Add(ctx, src, "")
		if err != nil {
			t.Fatal(err)
		}
		if s.Generation != 0 || s.Approved != nil || len(s.DisabledServices) != 0 {
			t.Fatalf("after add: gen=%d approved=%v disabled=%v", s.Generation, s.Approved, s.DisabledServices)
		}

		// Pre-build validation checks required and needs.
		vpnDis := []string{"vpn.service"}
		_, err = svc.SetEnabled(ctx, "torrent", StackEnabledSet{Disabled: &vpnDis})
		wantCode(t, err, 409, "required_service")
		qbDis := []string{"qbittorrent.service"}
		_, err = svc.SetEnabled(ctx, "torrent", StackEnabledSet{Disabled: &qbDis})
		wantNeededBy(t, err, []string{"qui.service"})

		// Pre-build PUT succeeds before Approve and before Start.
		bothDis := []string{"transmission.service", "deluged.service"}
		s, err = svc.SetEnabled(ctx, "torrent", StackEnabledSet{Disabled: &bothDis})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(s.DisabledServices, []string{"deluged.service", "transmission.service"}) {
			t.Fatalf("disabled_services = %v", s.DisabledServices)
		}

		// Approve without disabled keeps the stored disabled services.
		s, err = svc.Approve(ctx, "torrent", "aaaaaaa1")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(s.DisabledServices, []string{"deluged.service", "transmission.service"}) {
			t.Fatalf("disabled_services after approve = %v", s.DisabledServices)
		}

		// First boot binds masks (including delugeweb and helpers) and passes health
		// even while all disabled units are dead.
		h.deadUnits["transmission.service"] = true
		h.deadUnits["deluged.service"] = true
		h.deadUnits["delugeweb.service"] = true
		s = finishedOn(t, svc, "torrent", svc.Start)
		if s.Operation.Error != "" || !s.Running {
			t.Fatalf("first start failed: %+v", s.Operation)
		}
		for _, u := range []string{"transmission.service", "deluged.service", "delugeweb.service", "deluge-cleanup.timer", "deluge-watch.path"} {
			if l, err := os.Readlink(filepath.Join(svc.unitsDir("torrent"), u)); err != nil || l != os.DevNull {
				t.Errorf("first boot missing mask for %s: %q, %v", u, l, err)
			}
		}
		boots := h.CallsMatching("systemd-run", "--unit=homelab-stack-torrent")
		if len(boots) == 0 || !strings.Contains(argv(boots[len(boots)-1]), "--bind-ro="+svc.unitsDir("torrent")+":/run/systemd/system.control") {
			t.Errorf("first boot did not bind mask dir")
		}
	})

	t.Run("approve disabled is atomic and empty array clears stored set", func(t *testing.T) {
		t.Parallel()
		svc, fs, _ := newServiceOn(t)
		fs.set("aaaaaaa1", torrentDisableManifest)
		if _, err := svc.Add(ctx, src, ""); err != nil {
			t.Fatal(err)
		}

		// Invalid disabled fails without approving.
		bad := []string{"qbittorrent.service"}
		_, err := svc.ApproveStack(ctx, "torrent", StackApprove{Rev: "aaaaaaa1", Disabled: &bad})
		wantNeededBy(t, err, []string{"qui.service"})
		if s, _ := svc.Get(ctx, "torrent"); s.Approved != nil || len(s.DisabledServices) != 0 {
			t.Fatalf("invalid approve mutated stack: approved=%v disabled=%v", s.Approved, s.DisabledServices)
		}

		// Stale rev fails without writing disabled.
		good := []string{"transmission.service"}
		_, err = svc.ApproveStack(ctx, "torrent", StackApprove{Rev: "wrongrev", Disabled: &good})
		wantCode(t, err, 409, "stale_rev")
		if s, _ := svc.Get(ctx, "torrent"); s.Approved != nil || len(s.DisabledServices) != 0 {
			t.Fatalf("stale approve mutated stack: approved=%v disabled=%v", s.Approved, s.DisabledServices)
		}

		// Valid approve applies both atomically.
		s, err := svc.ApproveStack(ctx, "torrent", StackApprove{Rev: "aaaaaaa1", Disabled: &good})
		if err != nil {
			t.Fatal(err)
		}
		if s.Approved == nil || s.Approved.Rev != "aaaaaaa1" || !slices.Equal(s.DisabledServices, []string{"transmission.service"}) {
			t.Fatalf("after approve: approved=%v disabled=%v", s.Approved, s.DisabledServices)
		}

		// Re-approving with empty disabled clears the stored set.
		empty := []string{}
		s, err = svc.ApproveStack(ctx, "torrent", StackApprove{Rev: "aaaaaaa1", Disabled: &empty})
		if err != nil {
			t.Fatal(err)
		}
		if len(s.DisabledServices) != 0 {
			t.Fatalf("expected empty disabled_services, got %v", s.DisabledServices)
		}
	})
}

func TestUpdateCarryOverGainedUnitsAndNewServiceApproval(t *testing.T) {
	t.Parallel()
	svc, fs, h := newTorrentStack(t)
	ctx := context.Background()

	// Disable Deluge before the updates.
	if err := toggleService(ctx, svc, "torrent", "torrent-deluged", false); err != nil {
		t.Fatal(err)
	}
	h.deadUnits["deluged.service"] = true
	h.deadUnits["delugeweb.service"] = true

	// 1. Update adds a new health unit AND a new helper unit to the already-disabled
	// Deluge service, with no new service and no new grant: auto-approved, and
	// both newly gained units are masked before switch-to-configuration.
	v2 := strings.Replace(torrentDisableManifest,
		`"with": ["delugeweb.service", "deluge-cleanup.timer", "deluge-watch.path"]`,
		`"with": ["delugeweb.service", "deluge-extra.service", "deluge-cleanup.timer", "deluge-watch.path", "deluge-new.timer"]`, 1)
	v2 = strings.Replace(v2,
		`"delugeweb.service", "transmission.service"`,
		`"delugeweb.service", "deluge-extra.service", "transmission.service"`, 1)

	fs.set("bbbbbbb2", v2)
	s, err := svc.Fetch(ctx, "torrent")
	if err != nil {
		t.Fatal(err)
	}
	if s.Approved.Rev != "bbbbbbb2" || s.UpdateState != CommitsAvailable || len(s.NewServices) != 0 {
		t.Fatalf("expected auto-approve when existing service gains units: approved=%s state=%s newSvcs=%v",
			s.Approved.Rev, s.UpdateState, s.NewServices)
	}
	h.deadUnits["deluge-extra.service"] = true
	calls := since(h)
	s = finishedOn(t, svc, "torrent", svc.Update)
	if s.Operation.Error != "" || s.Generation != 2 {
		t.Fatalf("update failed: gen=%d op=%+v", s.Generation, s.Operation)
	}
	for _, u := range []string{"deluged.service", "delugeweb.service", "deluge-extra.service", "deluge-new.timer"} {
		if l, err := os.Readlink(filepath.Join(svc.unitsDir("torrent"), u)); err != nil || l != os.DevNull {
			t.Errorf("missing mask for %s after update: %q, %v", u, l, err)
		}
	}
	// Verify mask links for gained units were synced before switch-to-configuration.
	var cmdList []string
	for _, c := range calls() {
		cmdList = append(cmdList, argv(c))
	}
	maskIdx := slices.IndexFunc(cmdList, func(s string) bool {
		return strings.Contains(s, "deluge-extra.service") && strings.Contains(s, "ln -sfn")
	})
	switchIdx := slices.IndexFunc(cmdList, func(s string) bool { return strings.Contains(s, "switch-to-configuration") })
	if maskIdx < 0 || switchIdx < 0 || maskIdx > switchIdx {
		t.Errorf("expected gained unit to be masked before switch-to-configuration (maskIdx=%d switchIdx=%d):\n%s",
			maskIdx, switchIdx, strings.Join(cmdList, "\n"))
	}

	// 2. Update introduces a NEW service (rtorrent.service) with NO new grants:
	// waits for approval (UpdateState == NeedsApproval, NewServices lists it).
	v3 := strings.Replace(v2,
		`"transmission.service"]`,
		`"transmission.service", "rtorrent.service"]`, 1)
	fs.set("ccccccc3", v3)
	s, err = svc.Fetch(ctx, "torrent")
	if err != nil {
		t.Fatal(err)
	}
	if s.Approved.Rev != "bbbbbbb2" || s.Fetched.Rev != "ccccccc3" || s.UpdateState != NeedsApproval {
		t.Fatalf("new service update did not wait for approval: approved=%s fetched=%s state=%s",
			s.Approved.Rev, s.Fetched.Rev, s.UpdateState)
	}
	if len(s.NewGrants) != 0 || len(s.NewServices) != 1 || s.NewServices[0].Unit != "rtorrent.service" {
		t.Fatalf("new_grants=%v new_services=%+v", s.NewGrants, s.NewServices)
	}

	// Approving with disabled=[deluged, rtorrent] keeps deluged disabled and
	// disables rtorrent before the update switches to gen 3.
	dis := []string{"deluged.service", "rtorrent.service"}
	s, err = svc.ApproveStack(ctx, "torrent", StackApprove{Rev: "ccccccc3", Disabled: &dis})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.DisabledServices, []string{"deluged.service", "rtorrent.service"}) {
		t.Fatalf("disabled_services after update approve = %v", s.DisabledServices)
	}
	h.deadUnits["rtorrent.service"] = true
	s = finishedOn(t, svc, "torrent", svc.Update)
	if s.Operation.Error != "" || s.Generation != 3 {
		t.Fatalf("gen 3 update failed: gen=%d op=%+v", s.Generation, s.Operation)
	}
	if l, err := os.Readlink(filepath.Join(svc.unitsDir("torrent"), "rtorrent.service")); err != nil || l != os.DevNull {
		t.Errorf("rtorrent.service not masked after update: %q, %v", l, err)
	}
}

func TestHTTPSetServicesAndApproveDisabled(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newServiceOn(t)
	fs.set("aaaaaaa1", torrentDisableManifest)
	ctx := context.Background()
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	NewHTTP(svc).Register(httpx.APIs{Operator: httpx.NewAPI(mux, "t", "1")})

	doJSON := func(method, path string, body any) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w, out
	}

	// PUT /api/stacks/torrent/enabled returns 409 needed_by with needed_by list.
	w, body := doJSON("PUT", "/api/stacks/torrent/enabled", map[string]any{"disabled": []string{"qbittorrent.service"}})
	if w.Code != 409 || body["code"] != "needed_by" {
		t.Fatalf("PUT enabled needed_by: %d %s", w.Code, w.Body)
	}
	deps, _ := body["needed_by"].([]any)
	if len(deps) != 1 || deps[0] != "qui.service" {
		t.Fatalf("needed_by = %v, want [qui.service]", body["needed_by"])
	}

	// PUT /api/stacks/torrent/enabled with full set succeeds before build.
	w, _ = doJSON("PUT", "/api/stacks/torrent/enabled", map[string]any{"disabled": []string{"qbittorrent.service", "qui.service"}})
	if w.Code != 200 {
		t.Fatalf("PUT enabled: %d %s", w.Code, w.Body)
	}
	var st Stack
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || !slices.Equal(st.DisabledServices, []string{"qbittorrent.service", "qui.service"}) {
		t.Fatalf("PUT enabled body: %v, disabled=%v", err, st.DisabledServices)
	}

	// POST /api/stacks/torrent/approve with absent disabled keeps the stored set.
	w, _ = doJSON("POST", "/api/stacks/torrent/approve", map[string]any{"rev": "aaaaaaa1"})
	if w.Code != 200 {
		t.Fatalf("POST approve: %d %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || !slices.Equal(st.DisabledServices, []string{"qbittorrent.service", "qui.service"}) {
		t.Fatalf("approve absent disabled: %v, disabled=%v", err, st.DisabledServices)
	}

	// POST /api/stacks/torrent/approve with disabled overrides the set.
	w, _ = doJSON("POST", "/api/stacks/torrent/approve", map[string]any{"rev": "aaaaaaa1", "disabled": []string{"deluged.service"}})
	if w.Code != 200 {
		t.Fatalf("POST approve with disabled: %d %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || !slices.Equal(st.DisabledServices, []string{"deluged.service"}) {
		t.Fatalf("approve with disabled: %v, disabled=%v", err, st.DisabledServices)
	}
}
