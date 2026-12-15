package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/urfave/cli/v2"
	"homelab-ngx.com/core/internal/sysupdates"
)

func TestUpdateExtensionAndCoreAliasInvokeSameOperation(t *testing.T) {
	oldPoll := deployPoll
	deployPoll = time.Millisecond
	t.Cleanup(func() { deployPoll = oldPoll })

	var paths []string
	var polls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/system-updates/image/core", func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":42,"kind":"core-update","version":"0.8.1","phase":"Apply core","step":"apply","result":"running"}`)
	})
	mux.HandleFunc("GET /api/system-updates/deploys", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if polls.Add(1)%2 == 1 {
			fmt.Fprint(w, `[{"id":42,"kind":"core-update","version":"0.8.1","phase":"Restart","step":"restart","result":"running"}]`)
			return
		}
		fmt.Fprint(w, `[{"id":42,"kind":"core-update","version":"0.8.1","phase":"Health check","step":"health","result":"healthy"}]`)
	})
	serve(t, mux)

	extOut, err := captureStdout(t, func() error { return runApp(t, "update", "extension") })
	if err != nil {
		t.Fatalf("update extension: %v", err)
	}
	coreOut, err := captureStdout(t, func() error { return runApp(t, "update", "core") })
	if err != nil {
		t.Fatalf("update core: %v", err)
	}
	if extOut != coreOut {
		t.Fatalf("human output differs:\nextension:\n%s\ncore:\n%s", extOut, coreOut)
	}
	for _, want := range []string{"Operation: Live Extension update", "Version:   0.8.1", "Result:    Completed"} {
		if !strings.Contains(extOut, want) {
			t.Errorf("output missing %q:\n%s", want, extOut)
		}
	}
	if strings.Contains(strings.ToLower(extOut), "reboot") {
		t.Errorf("Live Extension update output should not mention reboot:\n%s", extOut)
	}

	extJSON, err := captureStdout(t, func() error { return runApp(t, "--json", "update", "extension") })
	if err != nil {
		t.Fatalf("--json update extension: %v", err)
	}
	coreJSON, err := captureStdout(t, func() error { return runApp(t, "--json", "update", "core") })
	if err != nil {
		t.Fatalf("--json update core: %v", err)
	}
	if extJSON != coreJSON {
		t.Fatalf("JSON output differs:\nextension:\n%s\ncore:\n%s", extJSON, coreJSON)
	}
	var got sysupdates.CoreDeploy
	if err := json.Unmarshal([]byte(extJSON), &got); err != nil || got.Kind != sysupdates.KindCoreUpdate || got.Version != "0.8.1" {
		t.Fatalf("unexpected JSON %q (err=%v)", extJSON, err)
	}

	wantPaths := []string{
		"POST /api/system-updates/image/core",
		"POST /api/system-updates/image/core",
		"POST /api/system-updates/image/core",
		"POST /api/system-updates/image/core",
	}
	if !slices.Equal(paths, wantPaths) {
		t.Fatalf("paths = %v, want %v", paths, wantPaths)
	}
}

func TestUpdateExtensionAndCoreAliasFailureAndExitCode(t *testing.T) {
	oldPoll := deployPoll
	deployPoll = time.Millisecond
	t.Cleanup(func() { deployPoll = oldPoll })

	var exitCode int
	oldExiter := cli.OsExiter
	cli.OsExiter = func(code int) { exitCode = code }
	t.Cleanup(func() { cli.OsExiter = oldExiter })

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/system-updates/image/core", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":99,"kind":"core-update","version":"0.8.2","phase":"Apply core","step":"apply","result":"running"}`)
	})
	mux.HandleFunc("GET /api/system-updates/deploys", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"id":99,"kind":"core-update","version":"0.8.2","phase":"Roll back","step":"health","rolling_back":true,"result":"rolled_back","reason":"health check failed","failed_units":["caddy.service"]}]`)
	})
	serve(t, mux)

	for _, cmd := range []string{"extension", "core"} {
		exitCode = 0
		out, err := captureStdout(t, func() error { return runApp(t, "update", cmd) })
		var exitErr cli.ExitCoder
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || exitCode != 1 {
			t.Fatalf("update %s: want exit code 1, got err=%v exitCode=%d", cmd, err, exitCode)
		}
		for _, want := range []string{"Operation: Live Extension update", "Result:    Rolled back", "Reason:    health check failed", "Failed unit: caddy.service"} {
			if !strings.Contains(out, want) {
				t.Errorf("update %s output missing %q:\n%s", cmd, want, out)
			}
		}
	}
}

func TestUpdateStatusSeparatesComponentsReleaseAndScheduledReboot(t *testing.T) {
	var scheduledBody string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/system-updates/image", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"booted": "0.7.0",
			"installed": [
				{"version": "0.8.0", "state": "pending", "tries_left": 3},
				{"version": "0.7.0", "state": "booted"},
				{"version": "0.6.0", "state": "good"},
				{"version": "0.7.1", "state": "bad"}
			],
			"available": ["0.8.1"],
			"pending_reboot": true,
			"fell_back_from": "0.7.1",
			"boot_check": "stacks did not start",
			"core": {
				"active": "0.7.2",
				"installed": ["0.7.2", "0.7.1"],
				"available": ["0.8.1", "0.8.0"],
				"fell_back_from": "0.7.3"
			},
			"release": {
				"latest": "0.8.1",
				"image": "0.8.0"
			}
		}`)
	})
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"version":"0.7.2"}`)
	})
	mux.HandleFunc("GET /api/system-updates/deploys", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[{"kind":"install","version":"0.8.0","step":"install","result":"healthy"}]`)
	})
	mux.HandleFunc("GET /api/system/power", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, scheduledBody)
	})
	serve(t, mux)

	// Without a scheduled reboot, output must not imply one is scheduled.
	scheduledBody = `{"phase":"idle","steps":[],"busy":[],"boot_id":"b1","expected_seconds":90}`
	out, err := captureStdout(t, func() error { return runApp(t, "update", "status") })
	if err != nil {
		t.Fatalf("update status: %v", err)
	}
	for _, want := range []string{
		"OS Image\n",
		"  Active:          0.7.0\n",
		"  Pending reboot:  0.8.0 (3 tries left)\n",
		"  Fallback:        0.6.0\n",
		"  Failed:          0.7.1\n",
		"  Fell back from:  0.7.1\n",
		"  Staged:          0.8.1 (install with: homelab update image)\n",
		"  Boot check:      stacks did not start\n",
		"Live Extension\n",
		"  Active:          0.7.2\n",
		"  Pending reboot:  0.8.1\n",
		"  Fallback:        0.7.1\n",
		"  Fell back from:  0.7.3\n",
		"  Staged:          0.8.0\n",
		"Release\n",
		"  Available:       0.8.1 (OS Image 0.8.0)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("update status missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Scheduled ") {
		t.Errorf("update status implied scheduled reboot when none was scheduled:\n%s", out)
	}

	// With a scheduled reboot, show it clearly.
	at := time.Date(2026, 12, 16, 3, 30, 0, 0, time.UTC)
	scheduledBody = fmt.Sprintf(`{"phase":"idle","steps":[],"busy":[],"boot_id":"b1","expected_seconds":90,"scheduled":{"action":"reboot","at":%q}}`, at.Format(time.RFC3339))
	outWithSched, err := captureStdout(t, func() error { return runApp(t, "update", "status") })
	if err != nil {
		t.Fatalf("update status (scheduled): %v", err)
	}
	if !strings.Contains(outWithSched, "Scheduled reboot: ") || !strings.Contains(outWithSched, "homelab system cancel") {
		t.Errorf("update status missing scheduled reboot:\n%s", outWithSched)
	}

	// --json preserves the ImageStatus contract verbatim.
	jsonOut, err := captureStdout(t, func() error { return runApp(t, "--json", "update", "status") })
	if err != nil {
		t.Fatalf("--json update status: %v", err)
	}
	var st sysupdates.ImageStatus
	if err := json.Unmarshal([]byte(jsonOut), &st); err != nil || st.Booted != "0.7.0" || st.Core.Active != "0.7.2" || st.Release.Latest != "0.8.1" {
		t.Fatalf("unexpected JSON %q (err=%v)", jsonOut, err)
	}
}

func TestUpdateStatusExtensionSelection(t *testing.T) {
	for _, tt := range []struct {
		name, running, selected    string
		restart, fallback, unknown string
	}{
		{"restart", "2", "3", "3", "1", ""},
		{"rollback", "3", "2", "2", "1", ""},
		{"unselected newer file", "2", "2", "", "1", "3"},
		{"missing selection", "2", "", "", "", "3,1"},
		{"missing daemon version", "", "3", "", "", "3,2,1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			if tt.running != "" {
				mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprintf(w, `{"version":%q}`, tt.running)
				})
			}
			serve(t, mux)
			st := sysupdates.ImageStatus{Core: sysupdates.CoreExtension{
				Active: tt.selected, Installed: []string{"3", "2", "1"},
			}}
			got := extensionStatus(t.Context(), st)
			if got.active != tt.running || got.restart != tt.restart || got.reboot != "" ||
				strings.Join(got.fallback, ",") != tt.fallback || strings.Join(got.unknown, ",") != tt.unknown {
				t.Fatalf("unexpected extension versions: %+v", got)
			}
		})
	}
}

func TestUpdateStatusKeepsUnconfirmedExtensionStaged(t *testing.T) {
	for _, tt := range []struct{ name, records, oneshot string }{
		{"no history", `[]`, ""},
		{"later download", `[{"kind":"download"},{"kind":"install","version":"2","step":"install","result":"healthy"}]`, ""},
		{"different boot", `[{"kind":"install","version":"2","step":"install","result":"healthy"}]`, "1"},
		{"image only", `[{"kind":"image-update","version":"2","step":"install","result":"healthy"}]`, ""},
		{"extension applied", `[{"kind":"install","version":"2","step":"health","result":"healthy"}]`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/system-updates/deploys", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, tt.records)
			})
			serve(t, mux)
			st := sysupdates.ImageStatus{
				Booted: "1", PendingReboot: true, Oneshot: tt.oneshot,
				Installed: []sysupdates.ImageVersion{{Version: "2", State: "pending"}, {Version: "1", State: "booted"}},
				Core:      sysupdates.CoreExtension{Available: []string{"3"}},
			}
			got := extensionStatus(t.Context(), st)
			if got.reboot != "" || !slices.Equal(got.staged, st.Core.Available) {
				t.Fatalf("unexpected extension versions: %+v", got)
			}
		})
	}
}

func TestUpdateHelpShowsExtensionPreferredAndCoreAlias(t *testing.T) {
	var buf bytes.Buffer
	app := &cli.App{
		Name:      "homelab",
		Writer:    &buf,
		ErrWriter: &buf,
		Commands:  []*cli.Command{updateCmd()},
	}
	if err := app.Run([]string{"homelab", "update", "--help"}); err != nil {
		t.Fatalf("update --help: %v", err)
	}
	help := buf.String()
	for _, want := range []string{"extension, core", "Live Extension", "OS Image", "status", "image"} {
		if !strings.Contains(help, want) {
			t.Errorf("update --help missing %q:\n%s", want, help)
		}
	}
}

func TestUpdateExtensionNowAndQueuedJobFollow(t *testing.T) {
	oldPoll := deployPoll
	deployPoll = time.Millisecond
	t.Cleanup(func() { deployPoll = oldPoll })

	var gotBody map[string]bool
	var jobCalls int
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/system-updates/image/core", func(w http.ResponseWriter, r *http.Request) {
		gotBody = nil
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		if gotBody != nil && !gotBody["wait_for_jobs"] {
			fmt.Fprint(w, `{"id":55,"kind":"core-update","version":"0.8.3","phase":"Apply","step":"apply","result":"running"}`)
			return
		}
		fmt.Fprint(w, `{"id":12,"job_id":12,"kind":"core-update","phase":"Queued","result":"running"}`)
	})
	mux.HandleFunc("GET /api/jobs/12", func(w http.ResponseWriter, _ *http.Request) {
		jobCalls++
		w.Header().Set("Content-Type", "application/json")
		if jobCalls == 1 {
			fmt.Fprint(w, `{"id":12,"feature":"updates","action":"update.extension","target":{"kind":"live_extension","id":"live-extension","label":"Live Extension"},"initiator":{"kind":"operator"},"state":"queued","steps":[],"wait":{"code":"jobs_running","detail":"Waiting for Nightly to finish."},"links":{},"attempt":1,"retried_by":[],"items":[]}`)
			return
		}
		fmt.Fprint(w, `{"id":12,"feature":"updates","action":"update.extension","target":{"kind":"live_extension","id":"live-extension","label":"Live Extension"},"initiator":{"kind":"operator"},"state":"running","steps":[],"links":{"feature_record_kind":"core_deploy","feature_record_id":"55"},"attempt":1,"retried_by":[],"items":[]}`)
	})
	mux.HandleFunc("GET /api/system-updates/deploys", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"id":55,"kind":"core-update","version":"0.8.3","phase":"Done","step":"health","result":"healthy"}]`)
	})
	serve(t, mux)

	// 1. Default waits for queued job to start deploy 55 and finishes cleanly.
	if _, err := captureStdout(t, func() error { return runApp(t, "update", "extension") }); err != nil {
		t.Fatalf("update extension (queued): %v", err)
	}
	if jobCalls < 2 {
		t.Fatalf("expected job polling while queued, got %d calls", jobCalls)
	}

	// 2. --now sends wait_for_jobs: false.
	if _, err := captureStdout(t, func() error { return runApp(t, "update", "extension", "--now") }); err != nil {
		t.Fatalf("update extension --now: %v", err)
	}
	if gotBody == nil || gotBody["wait_for_jobs"] {
		t.Fatalf("expected wait_for_jobs=false, got %+v", gotBody)
	}
}

func TestUpdateStatusUsesVerifiedCoreExtensionFieldsFromAPI(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/system-updates/image", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"booted": "0.7.0",
			"installed": [
				{"version": "0.8.0", "state": "pending", "tries_left": 3},
				{"version": "0.7.0", "state": "booted"}
			],
			"available": [],
			"pending_reboot": true,
			"core": {
				"active": "0.7.1",
				"running": "0.7.0",
				"pending_restart": "0.7.1",
				"pending_reboot": "0.8.0",
				"installed": ["0.7.1", "0.7.0", "0.6.9"],
				"available": ["0.8.0"],
				"failed": ["0.7.2"]
			},
			"release": {"latest": "0.8.0", "image": "0.8.0"}
		}`)
	})
	mux.HandleFunc("GET /api/system/power", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"phase":"idle","steps":[],"busy":[],"boot_id":"b1","expected_seconds":90}`)
	})
	serve(t, mux)

	out, err := captureStdout(t, func() error { return runApp(t, "update", "status") })
	if err != nil {
		t.Fatalf("update status: %v", err)
	}
	for _, want := range []string{
		"Live Extension\n",
		"  Active:          0.7.0\n",
		"  Pending restart: 0.7.1\n",
		"  Pending reboot:  0.8.0\n",
		"  Fallback:        0.6.9\n",
		"  Failed:          0.7.2\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("update status missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Staged:          0.8.0") {
		t.Errorf("deferred extension 0.8.0 should not also appear as Staged:\n%s", out)
	}
}

func TestUpdateCheckAndPinnedDownload(t *testing.T) {
	oldPoll := deployPoll
	deployPoll = time.Millisecond
	t.Cleanup(func() { deployPoll = oldPoll })

	var checkCalled bool
	var downloadBody map[string]string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/system-updates/image/check", func(w http.ResponseWriter, _ *http.Request) {
		checkCalled = true
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"booted":"0.7.12","installed":[{"version":"0.7.12","state":"booted"}],"available":[],"pending_reboot":false,"core":{"active":"0.7.18","running":"0.7.18","installed":["0.7.18"],"available":[]},"release":{"latest":"0.7.19","image":"0.7.19"}}`)
	})
	mux.HandleFunc("GET /api/system/power", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"phase":"idle","steps":[],"busy":[],"boot_id":"b1","expected_seconds":90}`)
	})
	mux.HandleFunc("POST /api/system-updates/image/download", func(w http.ResponseWriter, r *http.Request) {
		downloadBody = nil
		_ = json.NewDecoder(r.Body).Decode(&downloadBody)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":77,"kind":"download","version":"0.7.19","phase":"Downloaded 0.7.19","step":"prepare","result":"healthy"}`)
	})
	mux.HandleFunc("GET /api/system-updates/deploys", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"id":77,"kind":"download","version":"0.7.19","phase":"Downloaded 0.7.19","step":"prepare","result":"healthy"}]`)
	})
	serve(t, mux)

	out, err := captureStdout(t, func() error { return runApp(t, "update", "check") })
	if err != nil {
		t.Fatalf("update check: %v", err)
	}
	if !checkCalled || !strings.Contains(out, "Available:       0.7.19") {
		t.Fatalf("checkCalled=%v out:\n%s", checkCalled, out)
	}

	if _, err := captureStdout(t, func() error { return runApp(t, "update", "download", "--version", "0.7.19") }); err != nil {
		t.Fatalf("update download --version: %v", err)
	}
	if downloadBody["version"] != "0.7.19" {
		t.Fatalf("downloadBody = %+v, want version 0.7.19", downloadBody)
	}
}
