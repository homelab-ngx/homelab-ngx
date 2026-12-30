package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs/jobstest"
	"homelab-ngx.com/core/internal/services"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/store"
)

// captureOutput captures stdout and stderr written by fn.
func captureOutput(t *testing.T, fn func() error) (stdout, stderr string, err error) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	defer func() {
		os.Stdout, os.Stderr = oldOut, oldErr
	}()
	ferr := fn()
	outW.Close()
	errW.Close()
	ob, _ := io.ReadAll(outR)
	eb, _ := io.ReadAll(errR)
	return string(ob), string(eb), ferr
}

// withTTYInput pretends stdin is a terminal delivering input.
func withTTYInput(t *testing.T, input string, fn func()) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.WriteString(input)
	w.Close()
	oldStdin := os.Stdin
	oldTTY := stdinIsTerminal
	os.Stdin = r
	stdinIsTerminal = func() bool { return true }
	defer func() {
		os.Stdin = oldStdin
		stdinIsTerminal = oldTTY
	}()
	fn()
}

func torrentFixture(approved bool) stacks.Stack {
	svcs := []stacks.StackManifestService{
		{Unit: "vpn.service", Label: "VPN", Required: true},
		{Unit: "qbittorrent.service", Label: "qBittorrent"},
		{Unit: "qui.service", Label: "qui", Needs: []string{"qbittorrent.service"}},
		{Unit: "transmission.service", Label: "Transmission"},
		{Unit: "deluged.service", Label: "Deluge", Units: []string{"delugeweb.service"}},
	}
	grants := []stacks.StackGrant{
		{Key: "route:qbittorrent", Kind: stacks.StackGrantKindRoute, Subject: "qbittorrent.home.example", Fields: []stacks.StackGrantField{{Name: "port", Value: "8080"}}},
		{Key: "route:transmission", Kind: stacks.StackGrantKindRoute, Subject: "transmission.home.example", Fields: []stacks.StackGrantField{{Name: "port", Value: "9091"}}},
		{Key: "storage:DOWNLOADS", Kind: stacks.StackGrantKindStorage, Subject: "DOWNLOADS", Fields: []stacks.StackGrantField{{Name: "mount", Value: "/downloads"}, {Name: "mode", Value: "read-write"}}, MayFail: true, RequiresRestart: true},
		{Key: "api:read", Kind: stacks.StackGrantKindAPI, Subject: "read", Fields: []stacks.StackGrantField{}, RequiresRestart: true},
		{Key: "api:control", Kind: stacks.StackGrantKindAPI, Subject: "control", Fields: []stacks.StackGrantField{}, RequiresRestart: true},
	}
	rev := stacks.StackRevision{
		Rev:      "abcdef1234567890",
		Url:      "github:o/stack-torrent/abcdef1234567890",
		At:       time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC),
		Services: svcs,
		Grants:   grants,
		Manifest: stacks.StackManifest{
			Version: "14",
			Name:    "torrent",
			Health:  stacks.StackManifestHealth{Units: []string{"vpn.service", "qbittorrent.service", "qui.service", "transmission.service", "deluged.service", "delugeweb.service"}},
		},
	}
	s := stacks.Stack{
		Name:             "torrent",
		Source:           "github:o/stack-torrent",
		Address:          "10.99.0.2",
		Fetched:          rev,
		DisabledServices: []string{},
		DeclinedGrants:   []string{},
		NewGrants:        grants,
		NewServices:      svcs,
		VariablesReady:   true,
	}
	if approved {
		cp := rev
		s.Approved = &cp
		s.NewGrants = []stacks.StackGrant{}
		s.NewServices = []stacks.StackManifestService{}
		s.Generation = 1
		s.Running = true
		s.WantRunning = true
	}
	return s
}

func TestStackApproveFlagsBeforeAndAfterArgs(t *testing.T) {
	for _, tc := range []struct {
		name         string
		argv         []string
		wantDisabled []string
		wantDeclined []string
		wantNilDis   bool
		wantNilDec   bool
	}{
		{
			name:       "plain approve omits disabled and declined",
			argv:       []string{"stacks", "approve", "torrent", "abcdef1"},
			wantNilDis: true,
			wantNilDec: true,
		},
		{
			name:         "flags after args",
			argv:         []string{"stacks", "approve", "torrent", "abcdef1", "--disable", "transmission.service", "--disable=deluged.service", "--decline", "route:transmission", "--decline", "storage:DOWNLOADS"},
			wantDisabled: []string{"transmission.service", "deluged.service"},
			wantDeclined: []string{"route:transmission", "storage:DOWNLOADS"},
		},
		{
			name:         "flags before args",
			argv:         []string{"stacks", "approve", "--disable", "deluged.service", "--decline", "route:transmission", "torrent", "abcdef1"},
			wantDisabled: []string{"deluged.service"},
			wantDeclined: []string{"route:transmission"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got stacks.StackApprove
			cur := torrentFixture(false)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/stacks/torrent", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(cur)
			})
			mux.HandleFunc("POST /api/stacks/torrent/enabled/check", func(w http.ResponseWriter, r *http.Request) {
				var in stacks.StackEnabledCheckIn
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Error(err)
				}
				dis := []string{}
				if in.Disabled != nil {
					dis = slices.Clone(*in.Disabled)
				}
				target := ""
				if in.Toggle != nil && in.Toggle.Service != "" {
					target = in.Toggle.Service
					if !in.Toggle.On && !slices.Contains(dis, target) {
						dis = append(dis, target)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(stacks.StackEnabledCheck{
					Disabled:     dis,
					Declined:     []string{},
					Switched:     []string{},
					ToggleTarget: target,
				})
			})
			mux.HandleFunc("POST /api/stacks/torrent/approve", func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
				}
				ans := torrentFixture(true)
				ans.Generation = 0
				ans.Running = false
				if got.Disabled != nil {
					ans.DisabledServices = *got.Disabled
				}
				if got.Declined != nil {
					ans.DeclinedGrants = *got.Declined
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(ans)
			})
			serve(t, mux)

			stdout, stderr, err := captureOutput(t, func() error { return runApp(t, tc.argv...) })
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Rev != cur.Fetched.Rev {
				t.Errorf("rev = %q, want %q", got.Rev, cur.Fetched.Rev)
			}
			if tc.wantNilDis {
				if got.Disabled != nil {
					t.Errorf("Disabled = %v, want nil", *got.Disabled)
				}
			} else if got.Disabled == nil || !slices.Equal(*got.Disabled, tc.wantDisabled) {
				t.Errorf("Disabled = %v, want %v", got.Disabled, tc.wantDisabled)
			}
			if tc.wantNilDec {
				if got.Declined != nil {
					t.Errorf("Declined = %v, want nil", *got.Declined)
				}
			} else if got.Declined == nil || !slices.Equal(*got.Declined, tc.wantDeclined) {
				t.Errorf("Declined = %v, want %v", got.Declined, tc.wantDeclined)
			}
			if !strings.Contains(stdout, "✔ torrent approved at abcdef123456.") {
				t.Errorf("stdout = %q", stdout)
			}
			if slices.Contains(tc.wantDeclined, "storage:DOWNLOADS") {
				if !strings.Contains(stderr, "Warning: declining storage:DOWNLOADS may keep the stack from starting.") {
					t.Errorf("stderr lacks may_fail warning: %q", stderr)
				}
			} else if strings.Contains(stderr, "Warning:") {
				t.Errorf("unexpected stderr warning: %q", stderr)
			}
		})
	}
}

func TestStackApproveDependentsPromptAndFlag(t *testing.T) {
	serveNeededBy := func(t *testing.T) *[][]string {
		t.Helper()
		var calls [][]string
		cur := torrentFixture(false)
		verdicts := []stacks.StackServiceVerdict{
			{Unit: "vpn.service", Label: "VPN", On: true, Locked: true, LockReason: stacks.ServiceLockRequired},
			{Unit: "qbittorrent.service", Label: "qBittorrent", On: false},
			{Unit: "qui.service", Label: "qui", Needs: []string{"qbittorrent.service"}, On: false},
			{Unit: "transmission.service", Label: "Transmission", On: true},
			{Unit: "deluged.service", Label: "Deluge", Units: []string{"delugeweb.service"}, On: true},
		}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/stacks/torrent", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(cur)
		})
		mux.HandleFunc("POST /api/stacks/torrent/enabled/check", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(stacks.StackEnabledCheck{
				Disabled:     []string{"qbittorrent.service", "qui.service"},
				Declined:     []string{},
				Switched:     []string{"qui.service"},
				ToggleTarget: "qbittorrent.service",
				Services:     verdicts,
			})
		})
		mux.HandleFunc("POST /api/stacks/torrent/approve", func(w http.ResponseWriter, r *http.Request) {
			var req stacks.StackApprove
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			var d []string
			if req.Disabled != nil {
				d = *req.Disabled
			}
			calls = append(calls, d)
			ans := torrentFixture(true)
			ans.DisabledServices = d
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ans)
		})
		serve(t, mux)
		return &calls
	}

	t.Run("non-TTY fails and preserves needed_by APIError", func(t *testing.T) {
		serveNeededBy(t)
		err := runApp(t, "--json", "stacks", "approve", "torrent", "abcdef1", "--disable", "qbittorrent.service")
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "needed_by" {
			t.Fatalf("want needed_by APIError, got %v", err)
		}
		var buf bytes.Buffer
		renderError(&buf, true, err)
		if !strings.Contains(buf.String(), `"code":"needed_by"`) || !strings.Contains(buf.String(), `"qui.service"`) {
			t.Errorf("rendered JSON error = %q", buf.String())
		}
	})

	t.Run("with-dependents adds qui.service and succeeds", func(t *testing.T) {
		calls := serveNeededBy(t)
		stdout, _, err := captureOutput(t, func() error {
			return runApp(t, "stacks", "approve", "torrent", "abcdef1", "--disable", "qbittorrent.service", "--with-dependents")
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(*calls) != 1 || !slices.Equal((*calls)[0], []string{"qbittorrent.service", "qui.service"}) {
			t.Errorf("calls = %v", *calls)
		}
		if !strings.Contains(stdout, "qui (qui.service)") {
			t.Errorf("stdout = %q", stdout)
		}
	})

	t.Run("interactive TTY prompt confirms and disables dependents", func(t *testing.T) {
		calls := serveNeededBy(t)
		withTTYInput(t, "y\n", func() {
			stdout, stderr, err := captureOutput(t, func() error {
				return runApp(t, "stacks", "approve", "torrent", "abcdef1", "--disable", "qbittorrent.service")
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(stderr, "qui (qui.service)") || !strings.Contains(stderr, "Disable them too?") {
				t.Errorf("stderr = %q", stderr)
			}
			if len(*calls) != 1 || !strings.Contains(stdout, "approved") {
				t.Errorf("calls=%v stdout=%q", *calls, stdout)
			}
		})
	})

	t.Run("interactive TTY prompt cancel stops without approving", func(t *testing.T) {
		calls := serveNeededBy(t)
		withTTYInput(t, "n\n", func() {
			_, _, err := captureOutput(t, func() error {
				return runApp(t, "stacks", "approve", "torrent", "abcdef1", "--disable", "qbittorrent.service")
			})
			if err == nil || !strings.Contains(err.Error(), "canceled") {
				t.Fatalf("want cancel error, got %v", err)
			}
			if len(*calls) != 0 {
				t.Errorf("calls = %v, want 0", *calls)
			}
		})
	})
}

func TestStackServicesListAndMutations(t *testing.T) {
	cur := torrentFixture(true)
	cur.DisabledServices = []string{"deluged.service"}
	unitList := []services.ServiceInfo{
		{Name: "torrent-vpn", UnitName: "torrent-vpn.service", Stack: "torrent", ActiveState: "active", SubState: "exited"},
		{Name: "torrent-qbittorrent", UnitName: "torrent-qbittorrent.service", Stack: "torrent", ActiveState: "active", SubState: "running"},
		{Name: "torrent-qui", UnitName: "torrent-qui.service", Stack: "torrent", ActiveState: "active", SubState: "running"},
		{Name: "torrent-transmission", UnitName: "torrent-transmission.service", Stack: "torrent", ActiveState: "inactive", SubState: "dead", Skipped: true},
		{Name: "torrent-deluged", UnitName: "torrent-deluged.service", Stack: "torrent", ActiveState: "inactive", SubState: "dead", Masked: true},
		{Name: "torrent-delugeweb", UnitName: "torrent-delugeweb.service", Stack: "torrent", ActiveState: "inactive", SubState: "dead", Masked: true},
	}

	var putBodies [][]string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/torrent", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cur)
	})
	mux.HandleFunc("GET /api/services", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(unitList)
	})
	mux.HandleFunc("POST /api/stacks/torrent/enabled/check", func(w http.ResponseWriter, r *http.Request) {
		var in stacks.StackEnabledCheckIn
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		dis := slices.Clone(cur.DisabledServices)
		if in.Disabled != nil {
			dis = slices.Clone(*in.Disabled)
		}
		switched := []string{}
		target := ""
		if in.Toggle != nil && in.Toggle.Service != "" {
			switch in.Toggle.Service {
			case "qbittorrent", "qbittorrent.service":
				target = "qbittorrent.service"
				if !in.Toggle.On {
					dis = mergeUnique(dis, []string{"qbittorrent.service", "qui.service"})
					switched = []string{"qui.service"}
				}
			case "delugeweb", "deluged", "deluged.service":
				target = "deluged.service"
				if in.Toggle.On {
					dis = slices.DeleteFunc(dis, func(x string) bool { return x == "deluged.service" })
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(stacks.StackEnabledCheck{
			Disabled:     dis,
			Declined:     cur.DeclinedGrants,
			Switched:     switched,
			ToggleTarget: target,
			Services: []stacks.StackServiceVerdict{
				{Unit: "qbittorrent.service", Label: "qBittorrent"},
				{Unit: "qui.service", Label: "qui"},
				{Unit: "deluged.service", Label: "Deluge", Units: []string{"delugeweb.service"}},
			},
		})
	})
	mux.HandleFunc("PUT /api/stacks/torrent/enabled", func(w http.ResponseWriter, r *http.Request) {
		var req stacks.StackEnabledSet
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.Disabled != nil {
			putBodies = append(putBodies, *req.Disabled)
			cur.DisabledServices = *req.Disabled
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cur)
	})
	serve(t, mux)

	// Both `homelab stacks services <stack>` and `homelab stacks services list <stack>` list services.
	for _, argv := range [][]string{
		{"stacks", "services", "torrent"},
		{"stacks", "services", "list", "torrent"},
	} {
		out, err := captureStdout(t, func() error { return runApp(t, argv...) })
		if err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		for _, want := range []string{
			"SERVICE", "STATE", "UNITS", "NOTES",
			"vpn.service", "VPN", "active", "required",
			"qui.service", "needs qbittorrent.service",
			"transmission.service", "skipped", "skipped by systemd condition",
			"deluged.service", "Deluge", "disabled", "delugeweb.service",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%v output lacks %q:\n%s", argv, want, out)
			}
		}
	}

	// JSON output for `stacks services`.
	jsonOut, err := captureStdout(t, func() error { return runApp(t, "--json", "stacks", "services", "torrent") })
	if err != nil {
		t.Fatal(err)
	}
	var rows []cliStackService
	if err := json.Unmarshal([]byte(jsonOut), &rows); err != nil {
		t.Fatalf("json unmarshal: %v (%s)", err, jsonOut)
	}
	if len(rows) != 5 || !rows[3].Skipped || rows[3].State != "skipped" || !rows[4].Disabled {
		t.Errorf("unexpected rows: %+v", rows)
	}

	// `stacks services disable` with dependents and `--with-dependents`.
	out, err := captureStdout(t, func() error {
		return runApp(t, "stacks", "services", "disable", "torrent", "qbittorrent", "--with-dependents")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "qBittorrent (qbittorrent.service)") || !strings.Contains(out, "qui (qui.service)") {
		t.Errorf("disable output: %q", out)
	}
	last := putBodies[len(putBodies)-1]
	if !slices.Contains(last, "deluged.service") || !slices.Contains(last, "qbittorrent.service") || !slices.Contains(last, "qui.service") {
		t.Errorf("last PUT = %v", last)
	}

	// `stacks services enable` on a secondary unit of a group forwards to the daemon and prints the resolved service.
	out, err = captureStdout(t, func() error {
		return runApp(t, "stacks", "services", "enable", "torrent", "delugeweb")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Enabled Deluge (deluged.service, delugeweb.service)") || !strings.Contains(out, "homelab services start torrent-deluged.service") {
		t.Errorf("enable output: %q", out)
	}

	// `stacks services set --enable-all` clears disabled list.
	out, err = captureStdout(t, func() error {
		return runApp(t, "stacks", "services", "set", "torrent", "--enable-all")
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(putBodies[len(putBodies)-1]) != 0 || !strings.Contains(out, "All services enabled in torrent.") {
		t.Errorf("set --enable-all: body=%v out=%q", putBodies[len(putBodies)-1], out)
	}

	// Rejects missing or conflicting flags on set.
	if err := runApp(t, "stacks", "services", "set", "torrent"); err == nil {
		t.Error("expected error when neither --disable nor --enable-all given")
	}
	if err := runApp(t, "stacks", "services", "set", "torrent", "--disable", "qui", "--enable-all"); err == nil {
		t.Error("expected error when both --disable and --enable-all given")
	}
}

func TestStackGrantsListAndMutations(t *testing.T) {
	cur := torrentFixture(true)
	cur.DeclinedGrants = []string{"route:transmission"}
	var saved []string

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/torrent", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cur)
	})
	mux.HandleFunc("POST /api/stacks/torrent/enabled/check", func(w http.ResponseWriter, r *http.Request) {
		var in stacks.StackEnabledCheckIn
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		dec := slices.Clone(cur.DeclinedGrants)
		if in.Declined != nil {
			dec = slices.Clone(*in.Declined)
		}
		if in.Toggle != nil && in.Toggle.Grant != "" {
			if in.Toggle.Grant == "route:nope" {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"type":"about:blank","title":"Unprocessable Entity","status":422,"code":"unknown_grant","detail":"stack \"torrent\" has no grant \"route:nope\""}`))
				return
			}
			if in.Toggle.On {
				dec = slices.DeleteFunc(dec, func(k string) bool { return k == in.Toggle.Grant })
			} else if !slices.Contains(dec, in.Toggle.Grant) {
				dec = append(dec, in.Toggle.Grant)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(stacks.StackEnabledCheck{
			Disabled: cur.DisabledServices,
			Declined: dec,
			Switched: []string{},
		})
	})
	mux.HandleFunc("PUT /api/stacks/torrent/enabled", func(w http.ResponseWriter, r *http.Request) {
		var req stacks.StackEnabledSet
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.Declined != nil {
			saved = *req.Declined
			cur.DeclinedGrants = *req.Declined
			cur.RestartNeeded = slices.Contains(*req.Declined, "storage:DOWNLOADS")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cur)
	})
	serve(t, mux)

	// List via shorthand and explicit `list`.
	for _, argv := range [][]string{
		{"stacks", "grants", "torrent"},
		{"stacks", "grants", "list", "torrent"},
	} {
		out, err := captureStdout(t, func() error { return runApp(t, argv...) })
		if err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		for _, want := range []string{
			"KEY", "KIND", "SUBJECT", "PORT", "MOUNT", "MODE", "STATUS", "EFFECT", "NOTES",
			"route:qbittorrent", "qbittorrent.home.example", "8080", "approved", "live",
			"route:transmission", "declined",
			"storage:DOWNLOADS", "/downloads", "read-write", "restart", "may fail if declined",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%v output lacks %q:\n%s", argv, want, out)
			}
		}
	}

	// JSON output for `stacks grants`.
	jsonOut, err := captureStdout(t, func() error { return runApp(t, "--json", "stacks", "grants", "torrent") })
	if err != nil {
		t.Fatal(err)
	}
	var rows []cliStackGrant
	if err := json.Unmarshal([]byte(jsonOut), &rows); err != nil {
		t.Fatalf("json unmarshal: %v", err)
	}
	if len(rows) != 5 || !rows[1].Declined || !rows[2].MayFail || !rows[2].RequiresRestart {
		t.Errorf("unexpected rows: %+v", rows)
	}

	// Decline a may_fail + requires_restart grant -> warns on stderr and notes restart needed on stdout.
	stdout, stderr, err := captureOutput(t, func() error {
		return runApp(t, "stacks", "grants", "decline", "torrent", "storage:DOWNLOADS")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(saved, []string{"route:transmission", "storage:DOWNLOADS"}) {
		t.Errorf("saved = %v", saved)
	}
	if !strings.Contains(stderr, "Warning: declining storage:DOWNLOADS may keep the stack from starting.") {
		t.Errorf("stderr = %q", stderr)
	}
	if !strings.Contains(stdout, "Restart the stack to apply it: homelab stacks restart torrent") {
		t.Errorf("stdout = %q", stdout)
	}

	// Approve a declined grant back -> live change says Applied live.
	stdout, stderr, err = captureOutput(t, func() error {
		return runApp(t, "stacks", "grants", "approve", "torrent", "storage:DOWNLOADS")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(saved, []string{"route:transmission"}) {
		t.Errorf("saved = %v", saved)
	}
	if strings.Contains(stderr, "Warning:") {
		t.Errorf("unexpected warning on approve: %q", stderr)
	}
	if !strings.Contains(stdout, "Applied live.") {
		t.Errorf("stdout = %q", stdout)
	}

	// Unknown grant key rejected on `grants approve`.
	if err := runApp(t, "stacks", "grants", "approve", "torrent", "route:nope"); err == nil || !strings.Contains(err.Error(), "has no grant") {
		t.Errorf("expected unknown grant error, got %v", err)
	}

	// `stacks grants set --approve-all` clears declined grants.
	stdout, _, err = captureOutput(t, func() error {
		return runApp(t, "stacks", "grants", "set", "torrent", "--approve-all")
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 0 || !strings.Contains(stdout, "All grants approved for torrent.") {
		t.Errorf("set --approve-all: saved=%v out=%q", saved, stdout)
	}
}

func TestServicesStatusDisableAndEnable(t *testing.T) {
	cur := torrentFixture(true)
	unitList := []services.ServiceInfo{
		{Name: "torrent-vpn", UnitName: "torrent-vpn.service", Stack: "torrent", ActiveState: "active", SubState: "exited"},
		{Name: "torrent-qbittorrent", UnitName: "torrent-qbittorrent.service", Stack: "torrent", ActiveState: "active", SubState: "running"},
		{Name: "torrent-qui", UnitName: "torrent-qui.service", Stack: "torrent", ActiveState: "active", SubState: "running"},
		{Name: "torrent-transmission", UnitName: "torrent-transmission.service", Stack: "torrent", ActiveState: "inactive", SubState: "dead", Skipped: true},
		{Name: "torrent-deluged", UnitName: "torrent-deluged.service", Stack: "torrent", ActiveState: "inactive", SubState: "dead", Masked: true},
		{Name: "frozen-app", UnitName: "frozen-app.service", Stack: "frozen", ActiveState: "active", SubState: "frozen"},
	}

	var putDisabled []string

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/services", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(unitList)
	})
	mux.HandleFunc("POST /api/stacks/torrent/enabled/check", func(w http.ResponseWriter, r *http.Request) {
		var in stacks.StackEnabledCheckIn
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		verdicts := []stacks.StackServiceVerdict{
			{Unit: "qbittorrent.service", Label: "qBittorrent"},
			{Unit: "qui.service", Label: "qui"},
			{Unit: "transmission.service", Label: "Transmission"},
			{Unit: "deluged.service", Label: "Deluge", Units: []string{"delugeweb.service"}},
		}
		var out stacks.StackEnabledCheck
		out.Services = verdicts
		switch in.Toggle.Service {
		case "torrent-transmission":
			out.ToggleTarget = "transmission.service"
			out.Disabled = []string{"transmission.service"}
		case "torrent-qbittorrent":
			out.ToggleTarget = "qbittorrent.service"
			out.Switched = []string{"qui.service"}
			out.Disabled = []string{"qbittorrent.service", "qui.service"}
		case "torrent-deluged":
			out.ToggleTarget = "deluged.service"
			out.Disabled = []string{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("PUT /api/stacks/torrent/enabled", func(w http.ResponseWriter, r *http.Request) {
		var req stacks.StackEnabledSet
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.Disabled != nil {
			putDisabled = *req.Disabled
			cur.DisabledServices = *req.Disabled
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cur)
	})
	serve(t, mux)

	// `services status` clearly distinguishes active, skipped, disabled, and frozen.
	out, err := captureStdout(t, func() error { return runApp(t, "services", "status") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"UNIT", "STACK", "STATE",
		"torrent-vpn.service", "active",
		"torrent-transmission.service", "skipped",
		"torrent-deluged.service", "disabled",
		"frozen-app.service", "frozen",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("services status lacks %q:\n%s", want, out)
		}
	}

	// Direct disable without dependents.
	out, err = captureStdout(t, func() error { return runApp(t, "services", "disable", "torrent-transmission") })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Disabled torrent-transmission") || !slices.Equal(putDisabled, []string{"transmission.service"}) {
		t.Errorf("out=%q putDisabled=%v", out, putDisabled)
	}

	// Disable with dependents in non-TTY / --json fails with needed_by preserved.
	err = runApp(t, "--json", "services", "disable", "torrent-qbittorrent")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "needed_by" {
		t.Fatalf("want needed_by APIError, got %v", err)
	}

	// Disable with dependents + --with-dependents disables both via PUT /stacks/torrent/enabled.
	out, err = captureStdout(t, func() error {
		return runApp(t, "services", "disable", "torrent-qbittorrent", "--with-dependents")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(putDisabled, []string{"qbittorrent.service", "qui.service"}) {
		t.Errorf("putDisabled = %v", putDisabled)
	}
	if !strings.Contains(out, "qBittorrent (qbittorrent.service)") || !strings.Contains(out, "qui (qui.service)") {
		t.Errorf("out = %q", out)
	}

	// Disable with dependents interactively on a TTY prompts and confirms.
	putDisabled = nil
	cur.DisabledServices = []string{}
	withTTYInput(t, "yes\n", func() {
		stdout, stderr, err := captureOutput(t, func() error {
			return runApp(t, "services", "disable", "torrent-qbittorrent")
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stderr, "qBittorrent (qbittorrent.service) is needed by: qui (qui.service).") {
			t.Errorf("stderr = %q", stderr)
		}
		if !slices.Equal(putDisabled, []string{"qbittorrent.service", "qui.service"}) || !strings.Contains(stdout, "Disabled") {
			t.Errorf("putDisabled=%v stdout=%q", putDisabled, stdout)
		}
	})

	// Enable calls check + PUT /stacks/torrent/enabled and prints start hint.
	out, err = captureStdout(t, func() error { return runApp(t, "services", "enable", "torrent-deluged") })
	if err != nil {
		t.Fatal(err)
	}
	if len(putDisabled) != 0 || !strings.Contains(out, "homelab services start torrent-deluged") {
		t.Errorf("putDisabled=%v out=%q", putDisabled, out)
	}
}

func TestStackShowAndListWithChoicesAndNewServices(t *testing.T) {
	first := torrentFixture(false)
	upd := torrentFixture(true)
	upd.Name = "arr"
	upd.DisabledServices = []string{"deluged.service"}
	upd.DeclinedGrants = []string{"route:transmission", "api:control"}
	upd.UpdateState = stacks.NeedsApproval
	upd.Fetched.Rev = "9999999999999999"
	upd.NewServices = []stacks.StackManifestService{{Unit: "bazarr.service", Label: "Bazarr"}}
	upd.NewGrants = []stacks.StackGrant{}

	items := []stacks.Stack{first, upd}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(items)
	})
	mux.HandleFunc("GET /api/stacks/torrent", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(first)
	})
	mux.HandleFunc("GET /api/stacks/arr", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(upd)
	})
	serve(t, mux)

	listOut, err := captureStdout(t, func() error { return runApp(t, "stacks", "list") })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listOut, "1 new service(s)") {
		t.Errorf("stacks list lacks new service waiting text:\n%s", listOut)
	}

	firstOut, err := captureStdout(t, func() error { return runApp(t, "stacks", "show", "torrent") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Services:",
		"vpn.service", "required",
		"deluged.service", "units: delugeweb.service",
		"route:qbittorrent",
		"storage:DOWNLOADS", "may fail if declined",
		"Pass --disable <service> or --decline <grant-key> to turn any off.",
	} {
		if !strings.Contains(firstOut, want) {
			t.Errorf("first show lacks %q:\n%s", want, firstOut)
		}
	}

	updOut, err := captureStdout(t, func() error { return runApp(t, "stacks", "show", "arr") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Disabled: Deluge (deluged.service, delugeweb.service)",
		"Declined: route:transmission, api:control",
		"API:      read (on 10.99.0.1 port 7781)",
		"New services in the fetched commit:",
		"bazarr.service",
	} {
		if !strings.Contains(updOut, want) {
			t.Errorf("update show lacks %q:\n%s", want, updOut)
		}
	}
}

type fakeStackSource struct {
	rev      string
	manifest []byte
}

func (f *fakeStackSource) Fetch(_ context.Context, source string) (stacks.Fetched, error) {
	return stacks.Fetched{
		Rev:      f.rev,
		URL:      source + "/" + f.rev,
		Manifest: f.manifest,
	}, nil
}

type inactiveRunner struct{}

func (inactiveRunner) Run(_ context.Context, _ cmdrunner.Cmd) (cmdrunner.Result, error) {
	return cmdrunner.Result{Stdout: "inactive\n"}, nil
}

func TestCLIRealDaemonApproveServicesAndGrants(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, "test.db"), store.Options{Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	manifest := []byte(`{
		"version": "1.0",
		"name": "torrent",
		"nixpkgs": "nixos-unstable",
		"grants": {
			"routes": [
				{"host": "qb.home.example", "port": 8080},
				{"host": "tr.home.example", "port": 9091}
			]
		},
		"variables": [
			{"name": "DOWNLOADS", "kind": "path", "mount": "/downloads", "required": true, "description": "Downloads folder"}
		],
		"services": [
			{"unit": "vpn.service", "label": "VPN", "required": true},
			{"unit": "qbittorrent.service", "label": "qBittorrent"},
			{"unit": "qui.service", "label": "qui", "needs": ["qbittorrent.service"]},
			{"unit": "transmission.service", "label": "Transmission"},
			{"unit": "deluged.service", "label": "Deluge", "with": ["delugeweb.service"]}
		]
	}`)
	src := &fakeStackSource{rev: "11111112222222", manifest: manifest}
	svc := stacks.New(st, jobstest.Start(t, st), src, stacks.Host{
		Runner:   inactiveRunner{},
		StateDir: filepath.Join(dir, "state"),
		UnitsDir: filepath.Join(dir, "units"),
		VarsDir:  filepath.Join(dir, "vars"),
	}, nil, nil)
	if _, err := svc.Add(context.Background(), "github:example/stack-torrent", ""); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	stacks.NewHTTP(svc).Register(httpx.APIs{Operator: httpx.NewAPI(mux, "test", "1")})
	serve(t, mux)

	// 1. Show before approval displays services and grant keys with may-fail hint.
	showOut, err := captureStdout(t, func() error { return runApp(t, "stacks", "show", "torrent") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"vpn.service", "required", "route:tr.home.example", "storage:DOWNLOADS", "may fail if declined"} {
		if !strings.Contains(showOut, want) {
			t.Errorf("show lacks %q:\n%s", want, showOut)
		}
	}

	// 2. Approve disabling qbittorrent without --with-dependents fails with real 409 needed_by.
	err = runApp(t, "--json", "stacks", "approve", "torrent", "1111111", "--disable", "qbittorrent.service")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 409 || apiErr.Code != "needed_by" {
		t.Fatalf("want 409 needed_by, got %v", err)
	}
	if !slices.Equal(apiErr.StringSlice("needed_by"), []string{"qui.service"}) {
		t.Errorf("needed_by = %v, want [qui.service]", apiErr.StringSlice("needed_by"))
	}

	// 3. Approve with --with-dependents and --decline succeeds atomically, warning on may-fail storage grant.
	stdout, stderr, err := captureOutput(t, func() error {
		return runApp(t, "stacks", "approve", "torrent", "1111111",
			"--disable", "qbittorrent.service", "--with-dependents",
			"--decline", "route:tr.home.example", "--decline", "storage:DOWNLOADS")
	})
	if err != nil {
		t.Fatalf("approve failed: %v", err)
	}
	if !strings.Contains(stdout, "✔ torrent approved at 111111122222.") || !strings.Contains(stdout, "qui (qui.service)") {
		t.Errorf("stdout = %q", stdout)
	}
	if !strings.Contains(stderr, "Warning: declining storage:DOWNLOADS may keep the stack from starting.") {
		t.Errorf("stderr = %q", stderr)
	}

	// 4. Disabling required service fails with real 409 required_service.
	err = runApp(t, "stacks", "services", "disable", "torrent", "vpn.service")
	if !errors.As(err, &apiErr) || apiErr.Status != 409 || apiErr.Code != "required_service" {
		t.Fatalf("want 409 required_service, got %v", err)
	}

	// 5. Disabling by secondary unit of Deluge group disables deluged.service.
	out, err := captureStdout(t, func() error {
		return runApp(t, "stacks", "services", "disable", "torrent", "delugeweb")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Deluge (deluged.service, delugeweb.service)") {
		t.Errorf("out = %q", out)
	}

	// 6. Enabling qui before first build enables qbittorrent too.
	out, err = captureStdout(t, func() error {
		return runApp(t, "stacks", "services", "enable", "torrent", "qui")
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "qBittorrent (qbittorrent.service)") || !strings.Contains(out, "qui (qui.service)") {
		t.Errorf("out = %q", out)
	}

	// 7. Listing grants reflects declined set and approves storage:DOWNLOADS back.
	grantsOut, err := captureStdout(t, func() error { return runApp(t, "stacks", "grants", "torrent") })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(grantsOut, "storage:DOWNLOADS") || !strings.Contains(grantsOut, "may fail: stack may not start") {
		t.Errorf("grantsOut:\n%s", grantsOut)
	}
	if _, err := captureStdout(t, func() error {
		return runApp(t, "stacks", "grants", "approve", "torrent", "storage:DOWNLOADS")
	}); err != nil {
		t.Fatal(err)
	}
	jsonOut, err := captureStdout(t, func() error { return runApp(t, "--json", "stacks", "grants", "torrent") })
	if err != nil {
		t.Fatal(err)
	}
	var rows []cliStackGrant
	if err := json.Unmarshal([]byte(jsonOut), &rows); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Key == "storage:DOWNLOADS" && r.Declined {
			t.Errorf("storage:DOWNLOADS still declined after approve")
		}
		if r.Key == "route:tr.home.example" && !r.Declined {
			t.Errorf("route:tr.home.example should still be declined")
		}
	}
}
