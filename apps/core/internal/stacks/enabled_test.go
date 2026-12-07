package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
)

func slicePtr(s ...string) *[]string {
	out := slices.Clone(s)
	if out == nil {
		out = []string{}
	}
	return &out
}

// TestEvaluateEnabledTable tests the pure decision function directly at the
// module's interface with no SQLite database and no faked command runner.
func TestEvaluateEnabledTable(t *testing.T) {
	t.Parallel()

	// Chain: c needs b, b needs a; req is required and needs base (via extra edge or manifest);
	// opt is standalone; grp has grouped sub-unit + helper.
	baseManifest := mustParse(t, `{
  "version": "1.0",
  "name": "app",
  "nixpkgs": "nixos-unstable",
  "grants": {
    "routes": [{"host": "a.home.example", "port": 8080}],
    "gpu": true
  },
  "variables": [
    {"name": "DATA", "kind": "path", "mount": "/data", "required": true, "description": "data"},
    {"name": "API_KEY", "kind": "secret", "required": true, "description": "key"}
  ],
  "services": [
    {"unit": "req.service", "label": "Core", "required": true},
    {"unit": "base.service", "label": "Base"},
    {"unit": "a.service", "label": "A"},
    {"unit": "b.service", "label": "B", "needs": ["a.service"]},
    {"unit": "c.service", "label": "C", "needs": ["b.service"]},
    {"unit": "grp.service", "label": "Group", "with": ["grp-web.service", "grp-job.timer"]}
  ],
  "health": {"units": ["req.service", "base.service", "a.service", "b.service", "c.service", "grp.service", "grp-web.service"]}
}`)

	twoOptionalManifest := mustParse(t, `{
  "version": "1.0",
  "name": "pair",
  "nixpkgs": "nixos-unstable",
  "services": [
    {"unit": "x.service"},
    {"unit": "y.service", "needs": ["x.service"]}
  ],
  "health": {"units": ["x.service", "y.service"]}
}`)

	type wantVerdict struct {
		on           bool
		locked       bool
		lockReason   StackServiceLockReason
		switchesWith []string
	}

	cases := []struct {
		name          string
		in            enabledCheckInput
		wantStatus    int
		wantCode      string
		wantDisabled  []string
		wantDeclined  []string
		wantSwitched  []string
		wantTarget    string
		wantVarsReady bool
		wantMissing   []string
		wantRestart   bool
		wantBlocker   bool
		wantVerdicts  map[string]wantVerdict
	}{
		{
			name: "initial verdicts lock required and needed-by-required services",
			in: enabledCheckInput{
				StackName:    "app",
				Manifest:     baseManifest,
				ExtraEdges:   []serviceEdge{{Dependent: "req.service", Needed: "base.service"}},
				VarsReadable: true,
			},
			wantDisabled:  []string{},
			wantDeclined:  []string{},
			wantSwitched:  []string{},
			wantVarsReady: false,
			wantMissing:   []string{"DATA", "API_KEY"},
			wantVerdicts: map[string]wantVerdict{
				"req.service":  {on: true, locked: true, lockReason: ServiceLockRequired},
				"base.service": {on: true, locked: true, lockReason: ServiceLockRequired},
				"a.service":    {on: true, locked: false, switchesWith: []string{"b.service", "c.service"}},
				"b.service":    {on: true, locked: false, switchesWith: []string{"c.service"}},
				"c.service":    {on: true, locked: false},
				"grp.service":  {on: true, locked: false},
			},
		},
		{
			name: "disabling service needed by required service returns required_service not needed_by",
			in: enabledCheckInput{
				StackName:    "app",
				Manifest:     baseManifest,
				ExtraEdges:   []serviceEdge{{Dependent: "req.service", Needed: "base.service"}},
				VarsReadable: true,
				In:           StackEnabledCheckIn{Disabled: slicePtr("base.service")},
			},
			wantStatus: 409,
			wantCode:   "required_service",
		},
		{
			name: "toggling off service needed by required service returns required_service",
			in: enabledCheckInput{
				StackName:    "app",
				Manifest:     baseManifest,
				ExtraEdges:   []serviceEdge{{Dependent: "req.service", Needed: "base.service"}},
				VarsReadable: true,
				In:           StackEnabledCheckIn{Toggle: &StackEnabledToggle{Service: "base", On: false}},
			},
			wantStatus: 409,
			wantCode:   "required_service",
		},
		{
			name: "toggling off a cascades through b and c",
			in: enabledCheckInput{
				StackName:    "app",
				Manifest:     baseManifest,
				VarsReadable: true,
				In:           StackEnabledCheckIn{Toggle: &StackEnabledToggle{Service: "a", On: false}},
			},
			wantDisabled:  []string{"a.service", "b.service", "c.service"},
			wantDeclined:  []string{},
			wantSwitched:  []string{"b.service", "c.service"},
			wantTarget:    "a.service",
			wantVarsReady: false,
			wantMissing:   []string{"DATA", "API_KEY"},
			wantVerdicts: map[string]wantVerdict{
				"a.service": {on: false, locked: false},
				"b.service": {on: false, locked: false, switchesWith: []string{"a.service"}},
				"c.service": {on: false, locked: false, switchesWith: []string{"a.service", "b.service"}},
			},
		},
		{
			name: "toggling on c cascades needs a and b",
			in: enabledCheckInput{
				StackName:      "app",
				Manifest:       baseManifest,
				StoredDisabled: []string{"a.service", "b.service", "c.service"},
				VarsReadable:   true,
				In:             StackEnabledCheckIn{Toggle: &StackEnabledToggle{Service: "app-c", On: true}},
			},
			wantDisabled:  []string{},
			wantDeclined:  []string{},
			wantSwitched:  []string{"a.service", "b.service"},
			wantTarget:    "c.service",
			wantVarsReady: false,
			wantMissing:   []string{"DATA", "API_KEY"},
		},
		{
			name: "toggle resolves grouped sub-unit and host unit name",
			in: enabledCheckInput{
				StackName:    "app",
				Manifest:     baseManifest,
				VarsReadable: true,
				In:           StackEnabledCheckIn{Toggle: &StackEnabledToggle{Service: "app-grp-web", On: false}},
			},
			wantDisabled:  []string{"grp.service"},
			wantDeclined:  []string{},
			wantSwitched:  []string{},
			wantTarget:    "grp.service",
			wantVarsReady: false,
			wantMissing:   []string{"DATA", "API_KEY"},
		},
		{
			name: "explicit disabled rejects sub-unit with unknown_service",
			in: enabledCheckInput{
				StackName:    "app",
				Manifest:     baseManifest,
				VarsReadable: true,
				In:           StackEnabledCheckIn{Disabled: slicePtr("grp-web.service")},
			},
			wantStatus: 422,
			wantCode:   "unknown_service",
		},
		{
			name: "extra systemd edge extends cascade and locks needed-by-required",
			in: enabledCheckInput{
				StackName:    "app",
				Manifest:     baseManifest,
				ExtraEdges:   []serviceEdge{{Dependent: "req.service", Needed: "grp.service"}},
				VarsReadable: true,
				In:           StackEnabledCheckIn{Toggle: &StackEnabledToggle{Service: "grp.service", On: false}},
			},
			wantStatus: 409,
			wantCode:   "required_service",
		},
		{
			name: "disabling x would cascade y leaving zero services so x is locked as last_service",
			in: enabledCheckInput{
				StackName:    "pair",
				Manifest:     twoOptionalManifest,
				VarsReadable: true,
			},
			wantDisabled:  []string{},
			wantDeclined:  []string{},
			wantSwitched:  []string{},
			wantVarsReady: true,
			wantMissing:   []string{},
			wantVerdicts: map[string]wantVerdict{
				"x.service": {on: true, locked: true, lockReason: ServiceLockLastService},
				"y.service": {on: true, locked: false},
			},
		},
		{
			name: "toggling off x on pair hits last_unit",
			in: enabledCheckInput{
				StackName:    "pair",
				Manifest:     twoOptionalManifest,
				VarsReadable: true,
				In:           StackEnabledCheckIn{Toggle: &StackEnabledToggle{Service: "x.service", On: false}},
			},
			wantStatus: 409,
			wantCode:   "last_unit",
		},
		{
			name: "declining required path variable satisfies variables_ready and flags restart on running stack",
			in: enabledCheckInput{
				StackName:    "app",
				Manifest:     baseManifest,
				Vars:         []storedVar{{Name: "API_KEY", Value: "secret", Secret: true}},
				VarsReadable: true,
				Running:      true,
				In:           StackEnabledCheckIn{Toggle: &StackEnabledToggle{Grant: "storage:DATA", On: false}},
			},
			wantDisabled:  []string{},
			wantDeclined:  []string{"storage:DATA"},
			wantSwitched:  []string{},
			wantTarget:    "storage:DATA",
			wantVarsReady: true,
			wantMissing:   []string{},
			wantRestart:   true,
		},
		{
			name: "declining live route on running stack does not flag restart",
			in: enabledCheckInput{
				StackName:    "app",
				Manifest:     baseManifest,
				Vars:         []storedVar{{Name: "DATA", Value: "/pool/data"}, {Name: "API_KEY", Value: "secret", Secret: true}},
				VarsReadable: true,
				Running:      true,
				In:           StackEnabledCheckIn{Toggle: &StackEnabledToggle{Grant: "route:a.home.example", On: false}},
			},
			wantDisabled:  []string{},
			wantDeclined:  []string{"route:a.home.example"},
			wantSwitched:  []string{},
			wantTarget:    "route:a.home.example",
			wantVarsReady: true,
			wantMissing:   []string{},
			wantRestart:   false,
		},
		{
			name: "approval carryover strips newly requested grants from stored declined",
			in: enabledCheckInput{
				StackName:         "app",
				Manifest:          baseManifest,
				StoredDeclined:    []string{"route:a.home.example", "gpu"},
				ApprovalCarryover: true,
				NewGrantKeys:      []string{"gpu"},
				Vars:              []storedVar{{Name: "DATA", Value: "/pool/data"}, {Name: "API_KEY", Value: "secret", Secret: true}},
				VarsReadable:      true,
			},
			wantDisabled:  []string{},
			wantDeclined:  []string{"route:a.home.example"},
			wantSwitched:  []string{},
			wantVarsReady: true,
			wantMissing:   []string{},
		},
		{
			name: "stale stored disabled service blocking required surfaces blocker on read check",
			in: enabledCheckInput{
				StackName:      "app",
				Manifest:       baseManifest,
				ExtraEdges:     []serviceEdge{{Dependent: "req.service", Needed: "base.service"}},
				StoredDisabled: []string{"base.service"},
				Vars:           []storedVar{{Name: "DATA", Value: "/pool/data"}, {Name: "API_KEY", Value: "secret", Secret: true}},
				VarsReadable:   true,
			},
			wantDisabled:  []string{"base.service"},
			wantDeclined:  []string{},
			wantSwitched:  []string{},
			wantVarsReady: true,
			wantMissing:   []string{},
			wantBlocker:   true,
		},
		{
			name: "invalid toggle with both service and grant returns 422",
			in: enabledCheckInput{
				StackName:    "app",
				Manifest:     baseManifest,
				VarsReadable: true,
				In:           StackEnabledCheckIn{Toggle: &StackEnabledToggle{Service: "a.service", Grant: "gpu", On: false}},
			},
			wantStatus: 422,
			wantCode:   "invalid_toggle",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := evaluateEnabled(tc.in)
			if tc.wantCode != "" {
				var p *httpx.Problem
				if !errors.As(err, &p) || p.Status != tc.wantStatus || p.Code != tc.wantCode {
					t.Fatalf("err = %v, want %d %s", err, tc.wantStatus, tc.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !slices.Equal(got.Disabled, tc.wantDisabled) {
				t.Errorf("Disabled = %v, want %v", got.Disabled, tc.wantDisabled)
			}
			if !slices.Equal(got.Declined, tc.wantDeclined) {
				t.Errorf("Declined = %v, want %v", got.Declined, tc.wantDeclined)
			}
			if !slices.Equal(got.Switched, tc.wantSwitched) {
				t.Errorf("Switched = %v, want %v", got.Switched, tc.wantSwitched)
			}
			if got.ToggleTarget != tc.wantTarget {
				t.Errorf("ToggleTarget = %q, want %q", got.ToggleTarget, tc.wantTarget)
			}
			if got.VariablesReady != tc.wantVarsReady {
				t.Errorf("VariablesReady = %v, want %v", got.VariablesReady, tc.wantVarsReady)
			}
			if !slices.Equal(got.MissingVariables, tc.wantMissing) {
				t.Errorf("MissingVariables = %v, want %v", got.MissingVariables, tc.wantMissing)
			}
			if got.RestartNeeded != tc.wantRestart {
				t.Errorf("RestartNeeded = %v, want %v", got.RestartNeeded, tc.wantRestart)
			}
			if (got.Blocker != nil) != tc.wantBlocker {
				t.Errorf("Blocker = %+v, want present=%v", got.Blocker, tc.wantBlocker)
			}
			byUnit := map[string]StackServiceVerdict{}
			for _, v := range got.Services {
				byUnit[v.Unit] = v
			}
			for unit, w := range tc.wantVerdicts {
				v, ok := byUnit[unit]
				if !ok {
					t.Errorf("missing verdict for %s", unit)
					continue
				}
				if v.On != w.on || v.Locked != w.locked || v.LockReason != w.lockReason || !slices.Equal(v.SwitchesWith, w.switchesWith) {
					t.Errorf("verdict[%s] = {on:%v locked:%v reason:%q switches:%v}, want %+v",
						unit, v.On, v.Locked, v.LockReason, v.SwitchesWith, w)
				}
			}
		})
	}
}

func TestCloseDisabledTable(t *testing.T) {
	t.Parallel()
	m := mustParse(t, `{
  "version": "1.0",
  "name": "app",
  "nixpkgs": "nixos-unstable",
  "services": [
    {"unit": "req.service", "required": true},
    {"unit": "reqdep.service"},
    {"unit": "a.service"},
    {"unit": "b.service", "needs": ["a.service"]},
    {"unit": "c.service", "needs": ["b.service"]}
  ],
  "health": {"units": ["req.service", "reqdep.service", "a.service", "b.service", "c.service"]}
}`)
	sg := newServiceGraph(m, serviceEdge{Dependent: "req.service", Needed: "reqdep.service"})

	t.Run("closes non-required dependents and reports added", func(t *testing.T) {
		closed, added, blocker := closeDisabled(sg, []string{"a.service", "dropped.service"})
		if blocker != nil {
			t.Fatalf("unexpected blocker: %+v", blocker)
		}
		if !slices.Equal(closed, []string{"a.service", "b.service", "c.service"}) {
			t.Errorf("closed = %v", closed)
		}
		if !slices.Equal(added, []string{"b.service", "c.service"}) {
			t.Errorf("added = %v", added)
		}
	})

	t.Run("blocks when required service is stored disabled", func(t *testing.T) {
		_, _, blocker := closeDisabled(sg, []string{"req.service"})
		if blocker == nil || !slices.Equal(blocker.Required, []string{"req.service"}) || !slices.Equal(blocker.Disabled, []string{"req.service"}) {
			t.Fatalf("blocker = %+v", blocker)
		}
	})

	t.Run("blocks when required service needs a disabled service", func(t *testing.T) {
		_, _, blocker := closeDisabled(sg, []string{"reqdep.service"})
		if blocker == nil || !slices.Equal(blocker.Required, []string{"req.service"}) || !slices.Equal(blocker.Disabled, []string{"reqdep.service"}) {
			t.Fatalf("blocker = %+v", blocker)
		}
	})

	t.Run("blocks when closing leaves zero services enabled", func(t *testing.T) {
		pair := mustParse(t, `{
  "version": "1.0",
  "name": "pair",
  "nixpkgs": "nixos-unstable",
  "services": [{"unit": "x.service"}, {"unit": "y.service", "needs": ["x.service"]}],
  "health": {"units": ["x.service", "y.service"]}
}`)
		_, _, blocker := closeDisabled(newServiceGraph(pair), []string{"x.service"})
		if blocker == nil || !blocker.AllDisabled || !slices.Equal(blocker.Disabled, []string{"x.service"}) {
			t.Fatalf("blocker = %+v", blocker)
		}
	})
}

func TestHTTPEnabledIsOperatorOnly(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newServiceOn(t)
	fs.set("aaaaaaa1", torrentDisableManifest)
	ctx := context.Background()
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}

	opMux, stackMux := http.NewServeMux(), http.NewServeMux()
	NewHTTP(svc).Register(httpx.APIs{
		Operator: httpx.NewAPI(opMux, "t", "1"),
		Stack:    httpx.NewAPI(stackMux, "t", "1"),
	})

	// Stack API does not expose check or set enabled.
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/stacks/torrent/enabled/check"},
		{http.MethodPut, "/api/stacks/torrent/enabled"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader([]byte(`{}`)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		stackMux.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s on stack API = %d, want 404/405", tc.method, tc.path, w.Code)
		}
	}

	// Old endpoints are gone from Operator API too.
	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/api/stacks/torrent/services"},
		{http.MethodPut, "/api/stacks/torrent/grants"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader([]byte(`{}`)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		opMux.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("removed %s %s on operator API = %d, want 404/405", tc.method, tc.path, w.Code)
		}
	}

	// Check endpoint answers verdicts on Operator API.
	req := httptest.NewRequest(http.MethodPost, "/api/stacks/torrent/enabled/check", bytes.NewReader([]byte(`{"toggle":{"service":"qbittorrent","on":false}}`)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	opMux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /enabled/check = %d: %s", w.Code, w.Body)
	}
	var chk StackEnabledCheck
	if err := json.Unmarshal(w.Body.Bytes(), &chk); err != nil {
		t.Fatal(err)
	}
	if chk.ToggleTarget != "qbittorrent.service" || !slices.Equal(chk.Switched, []string{"qui.service"}) ||
		!slices.Equal(chk.Disabled, []string{"qbittorrent.service", "qui.service"}) {
		t.Fatalf("check = %+v", chk)
	}
}

func TestStaleChoiceClosedOnUpdateStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v1 := `{
  "version": "1.0",
  "name": "stale",
  "nixpkgs": "nixos-unstable",
  "services": [
    {"unit": "core.service", "required": true},
    {"unit": "a.service"},
    {"unit": "b.service"}
  ],
  "health": {"units": ["core.service", "a.service", "b.service"]}
}`
	// v2 makes b depend on a (no new service, no new grant -> auto-approves).
	v2 := `{
  "version": "1.0",
  "name": "stale",
  "nixpkgs": "nixos-unstable",
  "services": [
    {"unit": "core.service", "required": true},
    {"unit": "a.service"},
    {"unit": "b.service", "needs": ["a.service"]}
  ],
  "health": {"units": ["core.service", "a.service", "b.service"]}
}`
	svc, fs, h := newServiceOn(t)
	h.On("systemctl", "--machine=stale").Reply("")
	h.On("systemctl", "--machine=stale", "is-active").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		if h.deadUnits[c.Args[len(c.Args)-1]] {
			return fail(3, "failed\n")
		}
		return ok("active\n")
	})
	fs.set("aaaaaaa1", v1)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	dis := []string{"a.service"}
	if _, err := svc.ApproveStack(ctx, "stale", StackApprove{Rev: "aaaaaaa1", Disabled: &dis}); err != nil {
		t.Fatal(err)
	}
	h.deadUnits["a.service"] = true
	if s := finishedOn(t, svc, "stale", svc.Start); s.Operation.Error != "" {
		t.Fatalf("start: %s", s.Operation.Error)
	}

	// Fetch v2 -> auto-approves, no blocker because b is optional.
	fs.set("bbbbbbb2", v2)
	s, err := svc.Fetch(ctx, "stale")
	if err != nil {
		t.Fatal(err)
	}
	if s.UpdateBlocker != nil {
		t.Fatalf("unexpected blocker: %+v", s.UpdateBlocker)
	}

	// Update closes disabled over v2, disabling b with a, persists it, and logs it in the update attempt.
	h.deadUnits["b.service"] = true
	s = finishedOn(t, svc, "stale", svc.Update)
	if s.Operation.Error != "" || s.Generation != 2 {
		t.Fatalf("update: gen=%d op=%+v", s.Generation, s.Operation)
	}
	if !slices.Equal(s.DisabledServices, []string{"a.service", "b.service"}) {
		t.Fatalf("disabled_services = %v, want [a.service b.service]", s.DisabledServices)
	}
	attempts, err := svc.Updates(ctx, "stale", 10)
	if err != nil || len(attempts) == 0 {
		t.Fatalf("updates = %v, %v", attempts, err)
	}
	full, err := svc.UpdateAttempt(ctx, attempts[0].Id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(full.Log, "disabled b.service") {
		t.Errorf("update attempt log missing closure note:\n%s", full.Log)
	}
}

func TestStaleChoiceBlocksUpdateWhenRequiredAffected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v1 := `{
  "version": "1.0",
  "name": "reqblock",
  "nixpkgs": "nixos-unstable",
  "services": [
    {"unit": "core.service", "required": true},
    {"unit": "helper.service"}
  ],
  "health": {"units": ["core.service", "helper.service"]}
}`
	// v2 marks helper.service required and core.service needs it (helper was already disabled).
	v2 := `{
  "version": "1.0",
  "name": "reqblock",
  "nixpkgs": "nixos-unstable",
  "services": [
    {"unit": "core.service", "required": true, "needs": ["helper.service"]},
    {"unit": "helper.service", "required": true}
  ],
  "health": {"units": ["core.service", "helper.service"]}
}`
	svc, fs, h := newServiceOn(t)
	h.On("systemctl", "--machine=reqblock").Reply("")
	h.On("systemctl", "--machine=reqblock", "is-active").Do(func(c cmdrunner.Cmd) (cmdrunner.Result, error) {
		if h.deadUnits[c.Args[len(c.Args)-1]] {
			return fail(3, "failed\n")
		}
		return ok("active\n")
	})
	fs.set("aaaaaaa1", v1)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	dis := []string{"helper.service"}
	if _, err := svc.ApproveStack(ctx, "reqblock", StackApprove{Rev: "aaaaaaa1", Disabled: &dis}); err != nil {
		t.Fatal(err)
	}
	h.deadUnits["helper.service"] = true
	if s := finishedOn(t, svc, "reqblock", svc.Start); s.Operation.Error != "" {
		t.Fatalf("start: %s", s.Operation.Error)
	}

	fs.set("bbbbbbb2", v2)
	s, err := svc.Fetch(ctx, "reqblock")
	if err != nil {
		t.Fatal(err)
	}
	if s.UpdateBlocker == nil || !slices.Equal(s.UpdateBlocker.Required, []string{"core.service", "helper.service"}) || !slices.Equal(s.UpdateBlocker.Disabled, []string{"helper.service"}) {
		t.Fatalf("update_blocker = %+v", s.UpdateBlocker)
	}
	_, err = svc.Update(ctx, "reqblock")
	wantCode(t, err, 409, "required_service")

	queued, err := svc.UpdateAll(ctx)
	if err != nil || len(queued) != 0 {
		t.Fatalf("UpdateAll queued blocked stack: %v, %v", queued, err)
	}

	// Enabling helper.service clears the blocker and allows the update to run.
	empty := []string{}
	s, err = svc.SetEnabled(ctx, "reqblock", StackEnabledSet{Disabled: &empty})
	if err != nil {
		t.Fatal(err)
	}
	if s.UpdateBlocker != nil {
		t.Fatalf("blocker did not clear: %+v", s.UpdateBlocker)
	}
	delete(h.deadUnits, "helper.service")
	s = finishedOn(t, svc, "reqblock", svc.Update)
	if s.Operation.Error != "" || s.Generation != 2 {
		t.Fatalf("update after unblock: gen=%d op=%+v", s.Generation, s.Operation)
	}
}

func TestDecliningPathGrantDoesNotTriggerRebuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, fs, _ := newServiceOn(t)
	svc.statDir = func(string) error { return nil }
	svc.statOwner = func(string) (uint32, uint32, error) { return 2000, 2000, nil }
	fs.set("aaaaaaa1", `{
  "version": "1.0",
  "name": "immich",
  "nixpkgs": "nixos-unstable",
  "variables": [
    {"name": "DATA", "kind": "path", "mount": "/data", "owner": "immich", "group": "immich", "required": true, "description": "data"}
  ],
  "health": {"units": ["immich-server.service"]}
}`)
	if _, err := svc.Add(ctx, src, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetVariable(ctx, "immich", "DATA", StackVariableSet{Value: "/pool/data"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "immich", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	s := finished(t, svc, svc.Start)
	if s.Operation.Error != "" || s.UpdateState != UpToDate {
		t.Fatalf("start: state=%s op=%+v", s.UpdateState, s.Operation)
	}

	// Declining storage:DATA sets restart_needed but NEVER triggers owners/rebuild update.
	decl := []string{"storage:DATA"}
	s, err := svc.SetEnabled(ctx, "immich", StackEnabledSet{Declined: &decl})
	if err != nil {
		t.Fatal(err)
	}
	if !s.RestartNeeded {
		t.Error("expected RestartNeeded = true after declining storage:DATA")
	}
	if s.UpdateState != UpToDate || len(s.UpdateReasons) != 0 {
		t.Errorf("declining path grant triggered rebuild: state=%s reasons=%v", s.UpdateState, s.UpdateReasons)
	}
}
