package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBackupDestCheckCLI(t *testing.T) {
	oldPoll := destCheckPoll
	destCheckPoll = time.Millisecond
	t.Cleanup(func() { destCheckPoll = oldPoll })

	var reads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/backup-destinations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		n := reads.Add(1)
		switch {
		case n <= 2:
			fmt.Fprint(w, `[{"id":7,"name":"offsite","kind":"restic","restic":{"repository":"b2:bk","env_names":[]},"password_confirmed":true,"used_by":[],"last_check":{"started_at":"2026-12-10T10:00:00Z","finished_at":null,"result":"running","error":""}}]`)
		default:
			fmt.Fprint(w, `[{"id":7,"name":"offsite","kind":"restic","restic":{"repository":"b2:bk","env_names":[]},"password_confirmed":true,"used_by":[],"last_check":{"started_at":"2026-12-10T10:00:00Z","finished_at":"2026-12-10T10:00:12Z","result":"success","error":""}}]`)
		}
	})
	mux.HandleFunc("POST /api/backup-destinations/7/check", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"started_at":"2026-12-10T10:00:00Z","finished_at":null,"result":"running","error":""}`)
	})
	serve(t, mux)

	out, err := captureStdout(t, func() error { return runApp(t, "backup", "dest", "check", "offsite") })
	if err != nil {
		t.Fatalf("backup dest check: %v", err)
	}
	if !strings.Contains(out, "Repository check of offsite passed") || !strings.Contains(out, "12s") {
		t.Errorf("stdout = %q", out)
	}

	// --no-wait returns right after POST 202.
	out, err = captureStdout(t, func() error { return runApp(t, "backup", "dest", "check", "offsite", "--no-wait") })
	if err != nil {
		t.Fatalf("backup dest check --no-wait: %v", err)
	}
	if !strings.Contains(out, "Started repository check of offsite") {
		t.Errorf("no-wait stdout = %q", out)
	}
}

func TestBackupDestCheckCLIFailure(t *testing.T) {
	oldPoll := destCheckPoll
	destCheckPoll = time.Millisecond
	t.Cleanup(func() { destCheckPoll = oldPoll })

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/backup-destinations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"id":7,"name":"offsite","kind":"restic","restic":{"repository":"b2:bk","env_names":[]},"password_confirmed":true,"used_by":[],"last_check":{"started_at":"2026-12-10T10:00:00Z","finished_at":"2026-12-10T10:00:05Z","result":"failure","error":"Fatal: repository contains errors"}}]`)
	})
	mux.HandleFunc("POST /api/backup-destinations/7/check", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"started_at":"2026-12-10T10:00:00Z","finished_at":null,"result":"running","error":""}`)
	})
	serve(t, mux)

	_, err := captureStdout(t, func() error { return runApp(t, "backup", "dest", "check", "offsite") })
	if err == nil || !strings.Contains(err.Error(), "repository contains errors") {
		t.Fatalf("err = %v, want repository contains errors", err)
	}
}
