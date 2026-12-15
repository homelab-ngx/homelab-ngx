package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/backups"
)

func captureRestoreCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	runErr := runApp(t, args...)
	w.Close()
	os.Stdout = old
	b, _ := io.ReadAll(r)
	r.Close()
	return string(b), runErr
}

func TestBackupRestorePlanAndStartCLI(t *testing.T) {
	oldPoll := restorePoll
	restorePoll = 5 * time.Millisecond
	t.Cleanup(func() { restorePoll = oldPoll })

	var gotPlan backups.RestorePlanInput
	var gotStart backups.RestoreStartInput
	polls := 0
	now := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/backup-destinations", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]backups.Destination{{
			Id:   7,
			Name: "Offsite",
			Kind: backups.KindRestic,
			Summary: &backups.DestinationSummary{
				UpdatedAt: now,
				Servers: []backups.DestinationServerSummary{{
					ServerId:    "srv-old-1",
					ServerName:  "oldbox",
					Stacks:      2,
					LastBackup:  now,
					CoreVersion: "0.7.10",
				}},
			},
		}})
	})
	mux.HandleFunc("POST /api/backup-destinations/7/restore-plan", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotPlan); err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(w).Encode(backups.RestorePlan{
			DestinationId:   7,
			DestinationName: "Offsite",
			ServerId:        "srv-old-1",
			Arrays:          []string{"/pool"},
			Stacks: []backups.RestorePlanStack{{
				Stack:       "pgcheck",
				SnapshotId:  "abc123450000",
				ShortId:     "abc12345",
				CoreVersion: "0.7.10",
				Folders: []backups.RestorePlanFolder{{
					Key:           "PGDATA",
					Kind:          "path_variable",
					DefaultTarget: "/pool/pgcheck",
					SizeBytes:     4096,
				}},
			}},
		})
	})
	mux.HandleFunc("POST /api/backup-destinations/7/restore", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotStart); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(backups.BackupRestoreOperation{
			Id:              12,
			DestinationId:   7,
			DestinationName: "Offsite",
			ServerId:        "srv-old-1",
			StartedAt:       now,
			Result:          backups.RestoreResultRunning,
			Stacks:          []backups.BackupRestoreStackItem{{Stack: "pgcheck", SnapshotId: "abc123450000", Result: backups.RestoreItemPending}},
		})
	})
	mux.HandleFunc("GET /api/backup-restores/12", func(w http.ResponseWriter, r *http.Request) {
		polls++
		res := backups.RestoreResultRunning
		stRes := backups.RestoreItemRunning
		phase := backups.RestorePhaseStarting
		if polls >= 2 {
			res = backups.RestoreResultSuccess
			stRes = backups.RestoreItemSuccess
			phase = backups.RestorePhaseDone
		}
		_ = json.NewEncoder(w).Encode(backups.BackupRestoreOperation{
			Id:              12,
			DestinationId:   7,
			DestinationName: "Offsite",
			ServerId:        "srv-old-1",
			StartedAt:       now,
			Result:          res,
			Stacks:          []backups.BackupRestoreStackItem{{Stack: "pgcheck", SnapshotId: "abc123450000", Result: stRes, Phase: phase}},
		})
	})
	serve(t, mux)

	out, err := captureRestoreCLI(t, "backup", "restore", "--plan", "--server", "oldbox", "--stack", "pgcheck@abc12345", "Offsite")
	if err != nil {
		t.Fatalf("restore --plan: %v", err)
	}
	if gotPlan.ServerId != "srv-old-1" || len(gotPlan.Stacks) != 1 || gotPlan.Stacks[0].SnapshotId != "abc12345" {
		t.Errorf("plan input = %+v", gotPlan)
	}
	if !strings.Contains(out, "PGDATA") || !strings.Contains(out, "/pool/pgcheck") {
		t.Errorf("plan output missing folder details:\n%s", out)
	}

	out, err = captureRestoreCLI(t, "backup", "restore", "--stack", "pgcheck@abc12345", "--restore-settings", "--restore-version", "--target", "pgcheck:PGDATA=/pool/pg2", "--skip", "pgcheck:/var/backup/pgcheck", "Offsite")
	if err != nil {
		t.Fatalf("restore run: %v", err)
	}
	if gotStart.ServerId != "srv-old-1" || len(gotStart.Stacks) != 1 || len(gotStart.Stacks[0].Folders) != 2 ||
		!gotStart.Stacks[0].RestoreSettings || !gotStart.Stacks[0].RestoreVersion {
		t.Errorf("start input = %+v", gotStart)
	}
	if !strings.Contains(out, "Restore 12 finished: success") {
		t.Errorf("restore output missing completion:\n%s", out)
	}
}
