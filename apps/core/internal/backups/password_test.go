package backups

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"homelab-ngx.com/core/backup-runner/runfile"
)

const chosenPass = "my-chosen-Password.2026"

func TestCreateNewDestinationWithChosenPassword(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)

	in := resticInput("Repo", "/mnt/disk/repo", "")
	in.Restic.Password = chosenPass
	created, err := h.svc.CreateDestination(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if created.GeneratedPassword != "" {
		t.Errorf("generated_password = %q for a chosen password", created.GeneratedPassword)
	}
	if !strings.Contains(created.RecoveryKit, "RESTIC_PASSWORD="+chosenPass+"\n") {
		t.Errorf("recovery kit lacks the chosen password:\n%s", created.RecoveryKit)
	}
	if created.Destination.PasswordConfirmed {
		t.Error("a new repository's kit must be confirmed before runs")
	}
	ps := h.lastProbeSpec()
	if ps.Probe.Mode != runfile.ProbeNew || !ps.Probe.Init || ps.Destinations[0].Password != chosenPass {
		t.Errorf("probe = %+v password %q, want new+init with the chosen password", ps.Probe, ps.Destinations[0].Password)
	}
	got, err := h.svc.RevealPassword(ctx, created.Destination.Id, "Repo")
	if err != nil || got.Password != chosenPass {
		t.Fatalf("reveal = %+v %v", got, err)
	}
}

func TestChangePassword(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)

	d := h.dest(resticInput("Offsite", "b2:bucket:repo", resticPass))
	if !d.PasswordConfirmed {
		t.Fatal("an existing repository starts confirmed")
	}
	h.setProbeState(probeStateOf(runfile.ProbeResult{Status: runfile.ProbeStatusOK, KeyID: "abc123"}))

	if _, err := h.svc.ChangePassword(ctx, d.Id, PasswordChangeRequest{Confirm: "offsite", Password: chosenPass}); !errors.Is(err, ErrConfirm) {
		t.Fatalf("wrong confirm = %v, want ErrConfirm", err)
	}
	if _, err := h.svc.ChangePassword(ctx, d.Id, PasswordChangeRequest{Confirm: "Offsite", Password: "short"}); invalidCode(err) != "invalid_password" {
		t.Fatalf("short password = %v, want invalid_password", err)
	}
	before := h.probeCount()
	if _, err := h.svc.ChangePassword(ctx, d.Id, PasswordChangeRequest{Confirm: "Offsite", Password: resticPass}); invalidCode(err) != "same_password" {
		t.Fatalf("same password = %v, want same_password", err)
	}
	if h.probeCount() != before {
		t.Error("a refused change launched the runner")
	}

	// A chosen password: the runner adds a key with it, using the old one.
	out, err := h.svc.ChangePassword(ctx, d.Id, PasswordChangeRequest{Confirm: "Offsite", Password: chosenPass})
	if err != nil {
		t.Fatal(err)
	}
	ps := h.lastProbeSpec()
	if ps.Probe.Mode != runfile.ProbeAddKey || ps.Probe.NewPassword != chosenPass || ps.Destinations[0].Password != resticPass ||
		ps.Probe.KeyUser != keyUser || ps.Destinations[0].Env["AWS_SECRET_ACCESS_KEY"] != resticEnv {
		t.Errorf("probe = %+v dest %+v", ps.Probe, ps.Destinations[0])
	}
	if out.GeneratedPassword != "" || out.KeyId != "abc123" || !out.Destination.PasswordConfirmed {
		t.Errorf("change = %+v", out)
	}
	if !strings.Contains(out.RecoveryKit, "RESTIC_PASSWORD="+chosenPass+"\n") || !strings.Contains(out.RecoveryKit, "RESTIC_REPOSITORY=b2:bucket:repo\n") {
		t.Errorf("new kit:\n%s", out.RecoveryKit)
	}
	if got, _ := h.svc.RevealPassword(ctx, d.Id, "Offsite"); got.Password != chosenPass || got.RecoveryKit != out.RecoveryKit {
		t.Errorf("stored password = %q", got.Password)
	}

	// An empty password: the daemon generates one.
	out, err = h.svc.ChangePassword(ctx, d.Id, PasswordChangeRequest{Confirm: "Offsite"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.GeneratedPassword) < 40 || h.lastProbeSpec().Probe.NewPassword != out.GeneratedPassword ||
		h.lastProbeSpec().Destinations[0].Password != chosenPass {
		t.Errorf("generated change = %+v", out)
	}
	if got, _ := h.svc.RevealPassword(ctx, d.Id, "Offsite"); got.Password != out.GeneratedPassword {
		t.Errorf("stored password = %q, want the generated one", got.Password)
	}

	// The runner's failure keeps the stored password.
	stored := out.GeneratedPassword
	h.setProbeState(probeStateOf(runfile.ProbeResult{Status: runfile.ProbeStatusWrongPassword, Error: "Wrong password for this repository."}))
	if _, err := h.svc.ChangePassword(ctx, d.Id, PasswordChangeRequest{Confirm: "Offsite", Password: chosenPass}); invalidCode(err) != "wrong_password" {
		t.Fatalf("runner wrong password = %v", err)
	}
	h.setProbeState(probeStateOf(runfile.ProbeResult{Status: runfile.ProbeStatusUnreachable, KeyID: "k2", Error: "the new key was added but does not open the repository"}))
	if _, err := h.svc.ChangePassword(ctx, d.Id, PasswordChangeRequest{Confirm: "Offsite", Password: chosenPass}); invalidCode(err) != "destination_unreachable" {
		t.Fatalf("runner unverified = %v", err)
	}
	if got, _ := h.svc.RevealPassword(ctx, d.Id, "Offsite"); got.Password != stored {
		t.Errorf("a failed change stored %q", got.Password)
	}

	// Only restic destinations have a password.
	s3 := h.dest(s3Input("Mirror"))
	if _, err := h.svc.ChangePassword(ctx, s3.Id, PasswordChangeRequest{Confirm: "Mirror"}); invalidCode(err) != "invalid_destination" {
		t.Fatalf("s3 change = %v", err)
	}
}

func TestChangePasswordRefusedWhileBusy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	d := h.dest(resticInput("Offsite", "b2:bucket:repo", resticPass))
	h.setProbeState(probeStateOf(runfile.ProbeResult{Status: runfile.ProbeStatusOK}))
	req := PasswordChangeRequest{Confirm: "Offsite", Password: chosenPass}
	before := h.probeCount()

	// A repository check.
	h.svc.mu.Lock()
	h.svc.checking[d.Id] = true
	h.svc.mu.Unlock()
	if _, err := h.svc.ChangePassword(ctx, d.Id, req); !errors.Is(err, ErrDestinationBusy) || !strings.Contains(err.Error(), "check") {
		t.Fatalf("during a check = %v", err)
	}
	h.svc.mu.Lock()
	delete(h.svc.checking, d.Id)
	h.svc.mu.Unlock()

	// A backup copying to it.
	b, err := h.svc.Create(ctx, BackupInput{
		Name: "Nightly", Schedule: "0 4 * * *", DestinationIds: []int64{d.Id},
		Sources: []SourceInput{{Kind: SourcePath, Path: h.data}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.svc.mu.Lock()
	h.svc.running[b.Id] = 1
	h.svc.mu.Unlock()
	if _, err := h.svc.ChangePassword(ctx, d.Id, req); !errors.Is(err, ErrDestinationBusy) || !strings.Contains(err.Error(), "backup") {
		t.Fatalf("during a backup = %v", err)
	}
	h.svc.mu.Lock()
	delete(h.svc.running, b.Id)
	h.svc.mu.Unlock()

	// A restore reading from it.
	h.svc.mu.Lock()
	h.svc.restores[99] = &restoreOp{view: BackupRestoreOperation{Id: 99, DestinationId: d.Id}}
	h.svc.activeRestore = 99
	h.svc.mu.Unlock()
	if _, err := h.svc.ChangePassword(ctx, d.Id, req); !errors.Is(err, ErrDestinationBusy) || !strings.Contains(err.Error(), "restore") {
		t.Fatalf("during a restore = %v", err)
	}
	h.svc.mu.Lock()
	h.svc.activeRestore = 0
	h.svc.mu.Unlock()

	// Anything else holding the destination's lock.
	unlock, err := h.svc.lockDestinations(ctx, []int64{d.Id})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.ChangePassword(ctx, d.Id, req); !errors.Is(err, ErrDestinationBusy) {
		t.Fatalf("lock held = %v", err)
	}
	unlock()
	if h.probeCount() != before {
		t.Error("a refused change launched the runner")
	}

	// Free again: the change runs and releases the lock.
	if _, err := h.svc.ChangePassword(ctx, d.Id, req); err != nil {
		t.Fatal(err)
	}
	unlock, err = h.svc.lockDestinations(ctx, []int64{d.Id})
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

func TestChangePasswordHTTP(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	d := h.dest(resticInput("Offsite", "b2:bucket:repo", resticPass))
	h.setProbeState(probeStateOf(runfile.ProbeResult{Status: runfile.ProbeStatusOK, KeyID: "abc"}))

	body, _ := json.Marshal(PasswordChangeRequest{Confirm: "Offsite", Password: chosenPass})
	var out DestinationPasswordChanged
	if code, m := call(t, h, "POST", "/api/backup-destinations/"+strconv.FormatInt(d.Id, 10)+"/change-password", string(body), &out); code != 200 || out.KeyId != "abc" {
		t.Fatalf("POST change-password = %d %v %+v", code, m, out)
	}
	h.svc.mu.Lock()
	h.svc.checking[d.Id] = true
	h.svc.mu.Unlock()
	if code, m := call(t, h, "POST", "/api/backup-destinations/"+strconv.FormatInt(d.Id, 10)+"/change-password", string(body), nil); code != 409 || m["code"] != "destination_busy" {
		t.Fatalf("busy = %d %v", code, m)
	}
}
