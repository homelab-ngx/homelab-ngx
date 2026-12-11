package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/backups"
)

func TestBackupRestoreStackAndPreviousCopyCLI(t *testing.T) {
	var gotReq backups.InstalledRestoreRequest
	var swapped, removed bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/backup-destinations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"id":1,"name":"offsite","kind":"restic","restic":{"repository":"b2:bk","env_names":[]},"password_confirmed":true,"used_by":[]}]`)
	})
	mux.HandleFunc("POST /api/backup-destinations/1/restore-installed", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"id":"restore-1","destination_id":1,"snapshot_id":"aaaa1111","stack":"photos","status":"success","phase":"restored","started_at":"2026-12-10T04:00:00Z","finished_at":"2026-12-10T04:00:05Z","previous_copy_path":"/cache/appdata/photos.old","started":true,"restored_folders":["/var/lib/photos"],"skipped_folders":["UPLOAD_LOCATION"]}`)
	})
	mux.HandleFunc("POST /api/stacks/photos/previous-copy/swap", func(w http.ResponseWriter, _ *http.Request) {
		swapped = true
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"name":"photos","running":true,"previous_copy":{"created_at":"2026-12-10T04:01:00Z","size_bytes":4096,"path":"/cache/appdata/photos.old"}}`)
	})
	mux.HandleFunc("DELETE /api/stacks/photos/previous-copy", func(w http.ResponseWriter, _ *http.Request) {
		removed = true
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"name":"photos","running":true}`)
	})

	serve(t, mux)

	out, err := captureStdout(t, func() error {
		return runApp(t, "backup", "restore-stack", "offsite", "aaaa1111", "--restore-settings", "--restore-version", "--skip", "UPLOAD_LOCATION", "--target", "DATA=/pool/data")
	})
	if err != nil {
		t.Fatalf("restore-stack: %v", err)
	}
	if !strings.Contains(out, "Restored photos") || !strings.Contains(out, "photos.old") {
		t.Fatalf("unexpected restore-stack output:\n%s", out)
	}
	if gotReq.Snapshot != "aaaa1111" || !gotReq.RestoreSettings || !gotReq.RestoreVersion || len(gotReq.Folders) != 2 {
		t.Fatalf("gotReq = %+v", gotReq)
	}

	out, err = captureStdout(t, func() error {
		return runApp(t, "stacks", "previous-copy", "swap", "photos")
	})
	if err != nil {
		t.Fatalf("swap: %v", err)
	}
	if !swapped || !strings.Contains(out, "Swapped photos") {
		t.Fatalf("swap failed: swapped=%v out=%q", swapped, out)
	}

	out, err = captureStdout(t, func() error {
		return runApp(t, "stacks", "previous-copy", "rm", "photos")
	})
	if err != nil {
		t.Fatalf("rm: %v", err)
	}
	if !removed || !strings.Contains(out, "Removed previous copy") {
		t.Fatalf("rm failed: removed=%v out=%q", removed, out)
	}
}
