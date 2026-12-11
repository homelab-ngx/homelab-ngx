package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestBackupBrowseCLI(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/backup-destinations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[
			{"id":1,"name":"offsite","kind":"restic","restic":{"repository":"b2:bk","env_names":[]},"password_confirmed":true,"used_by":[]},
			{"id":2,"name":"mirror","kind":"s3","s3":{"endpoint":"https://s3.example","region":"","bucket":"bk","prefix":"","access_key_id":"k"},"password_confirmed":false,"used_by":[]}
		]`)
	})
	mux.HandleFunc("GET /api/backup-destinations/1/browse", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"destination_id":1,
			"destination_name":"offsite",
			"servers":[{
				"server_id":"srv-uuid-1",
				"server_name":"homelab",
				"core_version":"0.7.10",
				"last_backup":"2026-12-10T04:00:00Z",
				"stack_count":2,
				"path_count":1,
				"server_snapshots":1,
				"total_snapshots":5
			}]
		}`)
	})
	mux.HandleFunc("GET /api/backup-destinations/1/browse/servers/srv-uuid-1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"destination_id":1,
			"destination_name":"offsite",
			"server_id":"srv-uuid-1",
			"server_name":"homelab",
			"core_version":"0.7.10",
			"last_backup":"2026-12-10T04:00:00Z",
			"stacks":[{
				"stack":"immich",
				"label":"Photos",
				"commit":"1234567890abcdef",
				"core_version":"0.7.10",
				"nixpkgs":"nixos-26.05",
				"nixpkgs_rev":"abcdef1",
				"last_backup":"2026-12-10T04:00:00Z",
				"size":64000,
				"snapshot_count":2,
				"latest_snapshot_id":"bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222",
				"newer_format":false
			}],
			"server_snapshots":[{
				"id":"cccc3333",
				"short_id":"cccc3333",
				"time":"2026-12-10T04:00:00Z",
				"backup":"nightly",
				"size":4096,
				"files":1
			}],
			"paths":[{
				"path":"/pool/docs",
				"last_backup":"2026-12-10T04:00:00Z",
				"size":12000,
				"snapshot_count":1,
				"latest_snapshot_id":"dddd4444",
				"snapshots":[{"id":"dddd4444","short_id":"dddd4444","time":"2026-12-10T04:00:00Z","backup":"docs","size":12000,"files":3}]
			}]
		}`)
	})
	mux.HandleFunc("GET /api/backup-destinations/1/browse/servers/srv-uuid-1/stacks/immich", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"destination_id":1,
			"destination_name":"offsite",
			"server_id":"srv-uuid-1",
			"server_name":"homelab",
			"stack":"immich",
			"label":"Photos",
			"snapshots":[
				{"id":"bbbb2222bbbb2222","short_id":"bbbb2222","time":"2026-12-10T04:00:00Z","backup":"nightly","size":64000,"files":15},
				{"id":"aaaa1111aaaa1111","short_id":"aaaa1111","time":"2026-12-09T04:00:00Z","backup":"nightly","size":50000,"files":12}
			]
		}`)
	})
	mux.HandleFunc("GET /api/backup-destinations/1/browse/snapshots/bbbb2222bbbb2222", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"destination_id":1,
			"destination_name":"offsite",
			"id":"bbbb2222bbbb2222",
			"short_id":"bbbb2222",
			"kind":"stack",
			"time":"2026-12-10T04:00:00Z",
			"backup":"nightly",
			"server_id":"srv-uuid-1",
			"server_name":"homelab",
			"core_version":"0.7.10",
			"format":1,
			"newer_format":false,
			"size":64000,
			"files":15,
			"stack":"immich",
			"label":"Photos",
			"source":"github:homelab-ngx/stack-immich",
			"commit":"1234567890abcdef",
			"nixpkgs":"nixos-26.05",
			"nixpkgs_rev":"abcdef1234",
			"min_version":"1.4",
			"skipped_folders":["thumbs"],
			"folders":[
				{"key":"state","label":"App data","kind":"state","host_path":"/cache/immich","variable":"","container_path":"","snapshot_path":"/stack/state","size":5000,"files":2},
				{"key":"photos","label":"Library","kind":"path_variable","host_path":"/pool/photos","variable":"UPLOAD_DIR","container_path":"","snapshot_path":"/stack/photos","size":59000,"files":13}
			],
			"sections":[],
			"path":""
		}`)
	})
	serve(t, mux)

	// 1. Servers
	out, err := captureStdout(t, func() error { return runApp(t, "backup", "browse", "offsite") })
	if err != nil {
		t.Fatalf("browse servers: %v", err)
	}
	if !strings.Contains(out, "homelab") || !strings.Contains(out, "srv-uuid-1") || !strings.Contains(out, "0.7.10") {
		t.Errorf("servers output = %q", out)
	}

	// 2. Server (resolving by friendly name "homelab")
	out, err = captureStdout(t, func() error { return runApp(t, "backup", "browse", "offsite", "homelab") })
	if err != nil {
		t.Fatalf("browse server: %v", err)
	}
	if !strings.Contains(out, "immich") || !strings.Contains(out, "1234567") || !strings.Contains(out, "/pool/docs") || !strings.Contains(out, "cccc3333") {
		t.Errorf("server output = %q", out)
	}

	// 3. Stack snapshots + latest folders with sizes
	out, err = captureStdout(t, func() error { return runApp(t, "backup", "browse", "offsite", "homelab", "immich") })
	if err != nil {
		t.Fatalf("browse stack: %v", err)
	}
	if !strings.Contains(out, "bbbb2222") || !strings.Contains(out, "aaaa1111") || !strings.Contains(out, "Library") || !strings.Contains(out, "/pool/photos") || !strings.Contains(out, "thumbs") {
		t.Errorf("stack output = %q", out)
	}

	// 4. JSON mode on stack
	outJSON, err := captureStdout(t, func() error { return runApp(t, "--json", "backup", "browse", "offsite", "srv-uuid-1", "immich") })
	if err != nil {
		t.Fatalf("browse stack --json: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(outJSON), &parsed); err != nil || parsed["latest"] == nil {
		t.Fatalf("invalid json output: %v (%s)", err, outJSON)
	}

	// 5. Explicit snapshot inspection
	out, err = captureStdout(t, func() error { return runApp(t, "backup", "browse", "offsite", "homelab", "immich", "bbbb2222bbbb2222") })
	if err != nil {
		t.Fatalf("browse snapshot: %v", err)
	}
	if !strings.Contains(out, "Snapshot: bbbb2222 (stack)") || !strings.Contains(out, "Library") {
		t.Errorf("snapshot output = %q", out)
	}

	// 6. S3 destination refused
	if _, err := captureStdout(t, func() error { return runApp(t, "backup", "browse", "mirror") }); err == nil || !strings.Contains(err.Error(), "only restic destinations") {
		t.Fatalf("expected s3 refusal, got %v", err)
	}
}
