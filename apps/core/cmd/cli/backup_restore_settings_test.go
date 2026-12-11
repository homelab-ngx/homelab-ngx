package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/backups"
)

func TestBackupRestoreSettingsCLI(t *testing.T) {
	var gotReq backups.ServerSettingsRestoreRequest
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/backup-destinations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"id":1,"name":"offsite","kind":"restic","restic":{"repository":"b2:bk","env_names":[]},"password_confirmed":true,"used_by":[]}]`)
	})
	mux.HandleFunc("POST /api/backup-destinations/1/restore-settings", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"destination_id":1,"snapshot_id":"cccc3333","server_id":"s1","server_name":"homelab","core_version":"0.7.9","taken_at":"2026-12-01T04:00:00Z","result":"restored","sections":[
			{"kind":"arrays","result":"restored","error":"","count":1,"kept":[],"arrays":[{"uuid":"u1","label":"Media","outcome":"imported","error":""}]},
			{"kind":"host_settings","result":"restored","error":"","count":3,"kept":["network"],"arrays":[]},
			{"kind":"backups","result":"missing","error":"","count":0,"kept":[],"arrays":[]}]}`)
	})
	serve(t, mux)

	out, err := captureStdout(t, func() error {
		return runApp(t, "backup", "restore-settings", "offsite", "cccc3333", "--section", "backups", "--section", "arrays,host_settings")
	})
	if err != nil {
		t.Fatalf("restore-settings: %v", err)
	}
	if gotReq.Snapshot != "cccc3333" || !slices.Equal(gotReq.Sections, []backups.BrowseServerSectionKind{"backups", "arrays", "host_settings"}) {
		t.Fatalf("gotReq = %+v", gotReq)
	}
	for _, want := range []string{"arrays: 1 restored", "Media (u1): imported", "kept as they are: network", "backups: not in this snapshot"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}

	if _, err := captureStdout(t, func() error {
		return runApp(t, "backup", "restore-settings", "offsite", "cccc3333", "--all")
	}); err != nil {
		t.Fatal(err)
	}
	if len(gotReq.Sections) != 5 {
		t.Fatalf("--all sent %v", gotReq.Sections)
	}
	if err := runApp(t, "backup", "restore-settings", "offsite", "cccc3333"); err == nil || !strings.Contains(err.Error(), "--section") {
		t.Fatalf("no section picked: %v", err)
	}
	if err := runApp(t, "backup", "restore-settings", "offsite", "cccc3333", "--section", "stacks"); err == nil {
		t.Fatal("an unknown section was taken")
	}
}
