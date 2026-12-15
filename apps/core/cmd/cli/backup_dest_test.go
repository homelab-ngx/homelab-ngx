package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/backups"
)

func withStdin(t *testing.T, input string, fn func()) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(input); err != nil {
		t.Fatal(err)
	}
	w.Close()
	old := os.Stdin
	os.Stdin = r
	defer func() {
		os.Stdin = old
		r.Close()
	}()
	fn()
}

func TestBackupDestAddIntentValidation(t *testing.T) {
	mux := http.NewServeMux()
	serve(t, mux)

	if err := runApp(t, "backup", "dest", "add", "--repository", "/mnt/repo", "Offsite"); err == nil || !strings.Contains(err.Error(), "--new or --existing") {
		t.Fatalf("missing intent err = %v", err)
	}
	if err := runApp(t, "backup", "dest", "add", "--new", "--existing", "--repository", "/mnt/repo", "Offsite"); err == nil || !strings.Contains(err.Error(), "--new or --existing") {
		t.Fatalf("both intents err = %v", err)
	}
	if err := runApp(t, "backup", "dest", "add", "--kind", "s3", "--new", "--endpoint", "https://s3.example.com", "--bucket", "bk", "--access-key-id", "ak", "Bucket"); err == nil || !strings.Contains(err.Error(), "cannot be restored") {
		t.Fatalf("s3 with --new err = %v", err)
	}
}

func TestBackupDestAddNewAndKitOut(t *testing.T) {
	kit := "# homelab-ngx backup recovery kit: Offsite\n# Without this repository location, credentials and password, the backup cannot be read.\nRESTIC_REPOSITORY=/mnt/repo\nRESTIC_PASSWORD=gen-pw\n"
	var gotInput backups.DestinationInput
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/backup-destinations", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotInput); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(backups.DestinationCreated{
			Destination: backups.Destination{
				Id: 1, Name: gotInput.Name, Kind: backups.KindRestic,
				Restic: &backups.ResticSettings{Repository: gotInput.Restic.Repository, EnvNames: []string{}},
			},
			GeneratedPassword: "gen-pw",
			RecoveryKit:       kit,
		})
	})
	serve(t, mux)

	kitFile := filepath.Join(t.TempDir(), "kit.txt")
	out, err := captureStdout(t, func() error {
		return runApp(t, "backup", "dest", "add", "--new", "--repository", "/mnt/repo", "--kit-out", kitFile, "Offsite")
	})
	if err != nil {
		t.Fatalf("dest add --new: %v", err)
	}
	if gotInput.Restic == nil || gotInput.Restic.Intent != backups.IntentNew {
		t.Fatalf("input = %+v, want intent=new", gotInput)
	}
	if !strings.Contains(out, "Recovery kit saved to "+kitFile) || !strings.Contains(out, "homelab backup dest confirm Offsite") {
		t.Errorf("stdout = %q", out)
	}
	b, err := os.ReadFile(kitFile)
	if err != nil || string(b) != kit {
		t.Errorf("kit file = %q %v", string(b), err)
	}
}

func TestBackupDestAddExistingProbesAndParsesRecoveryKit(t *testing.T) {
	var probeIn backups.DestinationProbeInput
	var createIn backups.DestinationInput
	probed := false
	lastBackup := time.Now().Add(-48 * time.Hour).UTC()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/backup-destinations/probe", func(w http.ResponseWriter, r *http.Request) {
		probed = true
		if err := json.NewDecoder(r.Body).Decode(&probeIn); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(backups.DestinationProbe{
			Ok: true, Status: backups.ProbeOK, RepoVersion: 2,
			Summary: &backups.DestinationSummary{
				UpdatedAt: time.Now().UTC(),
				Servers: []backups.DestinationServerSummary{{
					ServerId: "srv-1", ServerName: "homelab", Stacks: 28, LastBackup: lastBackup, CoreVersion: "0.7.3",
				}},
			},
		})
	})
	mux.HandleFunc("POST /api/backup-destinations", func(w http.ResponseWriter, r *http.Request) {
		if !probed {
			t.Error("POST /backup-destinations called before /probe")
		}
		if err := json.NewDecoder(r.Body).Decode(&createIn); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(backups.DestinationCreated{
			Destination: backups.Destination{
				Id: 2, Name: createIn.Name, Kind: backups.KindRestic, PasswordConfirmed: true,
				Restic: &backups.ResticSettings{Repository: createIn.Restic.Repository, EnvNames: []string{"B2_ACCOUNT_KEY"}},
			},
		})
	})
	serve(t, mux)

	kit := "# recovery kit\nRESTIC_REPOSITORY=b2:bucket:repo\nRESTIC_PASSWORD=my-pass\nB2_ACCOUNT_KEY=my-key\n"
	var out string
	var err error
	withStdin(t, kit, func() {
		out, err = captureStdout(t, func() error {
			return runApp(t, "backup", "dest", "add", "--existing", "--value-stdin", "OldBox")
		})
	})
	if err != nil {
		t.Fatalf("dest add --existing: %v", err)
	}
	if probeIn.Restic == nil || probeIn.Restic.Intent != backups.IntentExisting || probeIn.Restic.Repository != "b2:bucket:repo" || probeIn.Restic.Password != "my-pass" {
		t.Fatalf("probeIn = %+v", probeIn.Restic)
	}
	if createIn.Restic == nil || createIn.Restic.Env == nil || (*createIn.Restic.Env)["B2_ACCOUNT_KEY"] != "my-key" {
		t.Fatalf("createIn = %+v", createIn.Restic)
	}
	if !strings.Contains(out, "homelab: 28 stacks") || !strings.Contains(out, "Live Extension 0.7.3") {
		t.Errorf("stdout missing summary:\n%s", out)
	}
}

func TestBackupDestListRefreshAndRevealKit(t *testing.T) {
	now := time.Now().UTC()
	kit := "# homelab-ngx backup recovery kit: offsite\nRESTIC_REPOSITORY=b2:bk\nRESTIC_PASSWORD=pw123\n"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/backup-destinations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]backups.Destination{
			{
				Id: 1, Name: "offsite", Kind: backups.KindRestic, PasswordConfirmed: true,
				Restic: &backups.ResticSettings{Repository: "b2:bk", EnvNames: []string{}},
				Summary: &backups.DestinationSummary{
					UpdatedAt: now,
					Servers: []backups.DestinationServerSummary{{
						ServerId: "srv-1", ServerName: "homelab", Stacks: 4, LastBackup: now.Add(-2 * time.Hour), CoreVersion: "0.7.10",
					}},
				},
			},
			{
				Id: 2, Name: "mirror", Kind: backups.KindS3,
				S3: &backups.S3Settings{Endpoint: "https://s3.example.com", Bucket: "bk", AccessKeyId: "ak"},
			},
		})
	})
	mux.HandleFunc("POST /api/backup-destinations/1/refresh", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(backups.Destination{
			Id: 1, Name: "offsite", Kind: backups.KindRestic, PasswordConfirmed: true,
			Summary: &backups.DestinationSummary{
				UpdatedAt: now,
				Servers: []backups.DestinationServerSummary{{
					ServerId: "srv-1", ServerName: "homelab", Stacks: 5, LastBackup: now.Add(-time.Hour), CoreVersion: "0.7.10",
				}},
			},
		})
	})
	mux.HandleFunc("POST /api/backup-destinations/1/reveal-password", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"password":"pw123","recovery_kit":%q}`, kit)
	})
	serve(t, mux)

	listOut, err := captureStdout(t, func() error { return runApp(t, "backup", "dest", "list") })
	if err != nil {
		t.Fatalf("dest list: %v", err)
	}
	if !strings.Contains(listOut, "s3 (cannot be restored)") || !strings.Contains(listOut, "homelab: 4 stacks") {
		t.Errorf("listOut =\n%s", listOut)
	}

	refOut, err := captureStdout(t, func() error { return runApp(t, "backup", "dest", "refresh", "offsite") })
	if err != nil {
		t.Fatalf("dest refresh: %v", err)
	}
	if !strings.Contains(refOut, "homelab: 5 stacks") {
		t.Errorf("refOut = %q", refOut)
	}

	pwOut, err := captureStdout(t, func() error { return runApp(t, "backup", "dest", "reveal", "offsite") })
	if err != nil || strings.TrimSpace(pwOut) != "pw123" {
		t.Errorf("reveal = %q %v", pwOut, err)
	}

	kitOut, err := captureStdout(t, func() error { return runApp(t, "backup", "dest", "reveal", "offsite", "--kit") })
	if err != nil || kitOut != kit {
		t.Errorf("reveal --kit = %q %v", kitOut, err)
	}
}

func TestBackupDestPasswordChange(t *testing.T) {
	kit := "# homelab-ngx backup recovery kit: Offsite\nRESTIC_REPOSITORY=/mnt/repo\nRESTIC_PASSWORD=chosen-password-1\n"
	var got backups.PasswordChangeRequest
	calls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/backup-destinations", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]backups.Destination{
			{Id: 4, Name: "Offsite", Kind: backups.KindRestic, Restic: &backups.ResticSettings{Repository: "/mnt/repo", EnvNames: []string{}}},
			{Id: 5, Name: "Mirror", Kind: backups.KindS3},
		})
	})
	mux.HandleFunc("POST /api/backup-destinations/4/change-password", func(w http.ResponseWriter, r *http.Request) {
		calls++
		got = backups.PasswordChangeRequest{}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(backups.DestinationPasswordChanged{
			Destination: backups.Destination{Id: 4, Name: "Offsite", Kind: backups.KindRestic},
			RecoveryKit: kit, KeyId: "abc",
		})
	})
	serve(t, mux)

	var out string
	var err error
	withStdin(t, "chosen-password-1\n", func() {
		out, err = captureStdout(t, func() error {
			return runApp(t, "backup", "dest", "password", "--password-stdin", "Offsite")
		})
	})
	if err != nil {
		t.Fatalf("dest password: %v", err)
	}
	if got.Confirm != "Offsite" || got.Password != "chosen-password-1" {
		t.Errorf("request = %+v", got)
	}
	if !strings.Contains(out, "RESTIC_PASSWORD=chosen-password-1") || !strings.Contains(out, "old password still opens") {
		t.Errorf("stdout = %q", out)
	}

	kitFile := filepath.Join(t.TempDir(), "kit.txt")
	if _, err := captureStdout(t, func() error {
		return runApp(t, "backup", "dest", "password", "--kit-out", kitFile, "Offsite")
	}); err != nil {
		t.Fatalf("dest password generated: %v", err)
	}
	if got.Password != "" {
		t.Errorf("generated change sent password %q", got.Password)
	}
	if b, err := os.ReadFile(kitFile); err != nil || string(b) != kit {
		t.Errorf("kit file = %q %v", b, err)
	}

	if err := runApp(t, "backup", "dest", "password", "Mirror"); err == nil || !strings.Contains(err.Error(), "not a restic destination") {
		t.Errorf("s3 err = %v", err)
	}
	if calls != 2 {
		t.Errorf("change-password calls = %d, want 2", calls)
	}
}
