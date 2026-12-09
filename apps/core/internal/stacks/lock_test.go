package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/agefile"
	"homelab-ngx.com/core/internal/notifications"
)

func readLockFile(t *testing.T, svc *Service) Lock {
	t.Helper()
	b, err := os.ReadFile(svc.lockPath())
	if err != nil {
		t.Fatal(err)
	}
	var l Lock
	if err := json.Unmarshal(b, &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestRestoreOntoAnEmptyStackTableBringsTheStackBack(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	ctx := context.Background()
	before := finished(t, svc, svc.Start)
	if _, err := svc.SetVariable(ctx, "immich", "OWN", StackVariableSet{Value: "kept"}); err != nil {
		t.Fatal(err)
	}
	svc.monitorOnce(ctx, map[string]int{}) // want_running reaches the lock
	l := readLockFile(t, svc)
	if len(l.Stacks) != 1 || l.Stacks[0].Rev != "aaaaaaa1" || !l.Stacks[0].WantRunning || l.Stacks[0].Subnet != "10.99.0.0/24" {
		t.Fatalf("lock = %+v", l)
	}

	// The daemon's database is lost; the state directory is not.
	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
	q := svc.st.Queries()
	if err := q.DeleteStackGenerations(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.DeleteStack(ctx, "immich"); err != nil {
		t.Fatal(err)
	}

	res, err := svc.Restore(ctx, l, "", nil)
	if err != nil || len(res.Restored) != 1 || len(res.Skipped) != 0 {
		t.Fatalf("restore = %+v, %v", res, err)
	}
	if !slices.Equal(res.Starting, []string{"immich"}) {
		t.Fatalf("starting = %v", res.Starting)
	}
	svc.restoreStarts.Wait()
	after, err := svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if after.Approved == nil || after.Approved.Rev != "aaaaaaa1" ||
		after.Address != before.Address || !after.Running || after.Generation == 0 || len(after.NewGrants) != 0 {
		t.Errorf("restored stack = %+v", after)
	}
	// The values come back with the state directory.
	if v := varByName(t, after, "OWN"); v.Value != "kept" {
		t.Errorf("restored variables = %+v", after.Variables)
	}

	again, err := svc.Restore(ctx, l, "", nil)
	if err != nil || len(again.Restored) != 0 || !strings.Contains(again.Skipped["immich"], "already installed") ||
		len(again.Skips) != 1 || again.Skips[0] != (StackRestoreSkip{Stack: "immich", Code: SkipInstalled}) {
		t.Errorf("second restore = %+v, %v", again, err)
	}
}

// A restore puts back whether each stack starts at boot, and starts the
// stacks it is asked to whether or not they do.
func TestRestoreKeepsStartAtBootAndStartsTheChosenStacks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		autostart bool
		start     []string
		running   bool
	}{
		{"start at boot off, started", false, nil, true},
		{"start at boot on, started", true, []string{"immich"}, true},
		{"start at boot on, left stopped", true, []string{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, _, h := newRuntime(t)
			ctx := context.Background()
			finished(t, svc, svc.Start)
			if _, err := svc.SetAutostart(ctx, "immich", tc.autostart); err != nil {
				t.Fatal(err)
			}
			l, err := svc.CurrentLock(ctx)
			if err != nil {
				t.Fatal(err)
			}
			h.mu.Lock()
			h.running = false
			h.mu.Unlock()
			q := svc.st.Queries()
			if err := q.DeleteStackGenerations(ctx, "immich"); err != nil {
				t.Fatal(err)
			}
			if _, err := q.DeleteStack(ctx, "immich"); err != nil {
				t.Fatal(err)
			}

			res, err := svc.Restore(ctx, l, "", tc.start)
			if err != nil || !slices.Equal(res.Restored, []string{"immich"}) || len(res.Skips) != 0 {
				t.Fatalf("restore = %+v, %v", res, err)
			}
			if got := slices.Contains(res.Starting, "immich"); got != tc.running {
				t.Fatalf("starting = %v", res.Starting)
			}
			svc.restoreStarts.Wait()
			after, err := svc.Get(ctx, "immich")
			if err != nil {
				t.Fatal(err)
			}
			if after.Autostart != tc.autostart || after.Running != tc.running {
				t.Errorf("restored: autostart %v running %v, want %v %v", after.Autostart, after.Running, tc.autostart, tc.running)
			}
			r, err := svc.row(ctx, "immich")
			if err != nil || (r.WantRunning != 0) != tc.running {
				t.Errorf("want_running = %d, %v", r.WantRunning, err)
			}
		})
	}
}

func TestRestoreRefusesABadLock(t *testing.T) {
	t.Parallel()
	svc, _ := newService(t)
	ctx := context.Background()
	_, err := svc.Restore(ctx, Lock{Version: 9}, "", nil)
	wantCode(t, err, 422, "invalid_lock")

	res, err := svc.Restore(ctx, Lock{Version: LockVersion, Stacks: []LockedStack{
		{Name: "Media", Source: "github:o/media", Rev: "r", URL: "github:o/media/r", Manifest: json.RawMessage(immichManifest)},
	}}, "", nil)
	if err != nil || !strings.Contains(res.Skipped["Media"], "is not a stack name") ||
		len(res.Skips) != 1 || res.Skips[0].Code != SkipFailed {
		t.Errorf("restore = %+v, %v", res, err)
	}
}

func TestUnapprovedStacksAreNotLocked(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	fs.set("aaaaaaa1", immichManifest)
	if _, err := svc.Add(context.Background(), src, ""); err != nil {
		t.Fatal(err)
	}
	if l := readLockFile(t, svc); len(l.Stacks) != 0 {
		t.Errorf("lock = %+v", l)
	}
}

func TestCheckNotifiesOncePerStackWithCommitsWaiting(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()
	finished(t, svc, svc.Start)

	if _, err := svc.CheckUpdates(ctx); err != nil || len(h.problems) != 0 || len(updateNotifications(h)) != 0 {
		t.Fatalf("up to date: problems %v, notes %+v, %v", h.problems, updateNotifications(h), err)
	}

	fs.set("bbbbbbb2", immichManifest) // same grants: approved by the check
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _ := svc.Get(ctx, "immich"); !slices.Equal(s.UpdateReasons, []StackUpdateReason{UpdateReasonDefinition}) {
		t.Errorf("approved update reasons = %v", s.UpdateReasons)
	}
	if len(h.problems) != 0 {
		t.Fatalf("problems = %v", h.problems)
	}
	notes := updateNotifications(h)
	if len(notes) != 1 || notes[0].Severity != notifications.Info || notes[0].Key != "stack-update:immich" ||
		notes[0].Path != "/stacks/immich" || notes[0].Title != "Stack immich has a stack definition update" ||
		!strings.Contains(notes[0].Body, "homelab stacks update immich") {
		t.Errorf("approved update notifications = %+v", notes)
	}

	// Repeating CheckUpdates or monitorOnce does not send a duplicate notice.
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	svc.monitorOnce(ctx, map[string]int{})
	if got := updateNotifications(h); len(got) != 1 {
		t.Fatalf("repeated checks sent duplicates: %+v", got)
	}

	fs.set("ccccccc3", strings.Replace(immichManifest, `"egress": [{"to": "host", "port": 25}]`, `"egress": [{"to": "host", "port": 25}, {"to": "192.168.1.102/32", "port": 1883}]`, 1))
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _ := svc.Get(ctx, "immich"); !slices.Equal(s.UpdateReasons, []StackUpdateReason{UpdateReasonDefinition}) {
		t.Errorf("approval update reasons = %v", s.UpdateReasons)
	}
	if len(h.problems) != 0 {
		t.Fatalf("problems = %v", h.problems)
	}
	notes = updateNotifications(h)
	if len(notes) != 2 || notes[1].Severity != notifications.Info || notes[1].Key != "stack-update:immich" ||
		notes[1].Path != "/stacks/immich" || !strings.Contains(notes[1].Title, "has a stack definition update that needs approval") ||
		!strings.Contains(notes[1].Body, "egress 192.168.1.102/32 (port=1883/tcp)") {
		t.Errorf("update with new grants = %+v", notes)
	}

	// Approving the commit keeps the same signature and does not send another notice.
	if _, err := svc.Approve(ctx, "immich", "ccccccc3"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	svc.monitorOnce(ctx, map[string]int{})
	if got := updateNotifications(h); len(got) != 2 {
		t.Errorf("after approve notifications = %+v", got)
	}

	finished(t, svc, svc.Update)
	svc.monitorOnce(ctx, map[string]int{})
	if len(h.problems) != 0 || len(updateNotifications(h)) != 2 {
		t.Errorf("after the update: problems=%v notes=%+v", h.problems, updateNotifications(h))
	}
}

type multiSource map[string]Fetched

func (m multiSource) Fetch(_ context.Context, source string) (Fetched, error) {
	return m[source], nil
}

func TestCheckGroupsMultipleStackUpdatesAndDedupsNixpkgsChurn(t *testing.T) {
	t.Parallel()
	svc, _, h := newServiceOn(t)
	h.On("systemctl", "--machine=alpha", "is-active").Reply("active\n")
	h.On("systemctl", "--machine=beta", "is-active").Reply("active\n")
	ms := multiSource{}
	svc.src = ms
	ctx := context.Background()

	alphaManifest := `{
  "version": "1.0",
  "name": "alpha",
  "nixpkgs": "nixos-unstable",
  "grants": {"routes": [{"host": "alpha.example.com", "port": 2283}]},
  "health": {"units": ["alpha.service"]}
}`
	betaManifest := `{
  "version": "1.0",
  "name": "beta",
  "nixpkgs": "nixos-unstable",
  "grants": {"routes": [{"host": "beta.example.com", "port": 2284}]},
  "health": {"units": ["beta.service"]}
}`
	ms["github:example/stack-alpha"] = Fetched{Rev: "aaaaaaa1", URL: "github:example/stack-alpha/aaaaaaa1", Manifest: []byte(alphaManifest)}
	ms["github:example/stack-beta"] = Fetched{Rev: "aaaaaaa1", URL: "github:example/stack-beta/aaaaaaa1", Manifest: []byte(betaManifest)}

	for _, s := range []struct{ src, name string }{
		{"github:example/stack-alpha", "alpha"},
		{"github:example/stack-beta", "beta"},
	} {
		if _, err := svc.Add(ctx, s.src, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Approve(ctx, s.name, "aaaaaaa1"); err != nil {
			t.Fatal(err)
		}
		finishedOn(t, svc, s.name, svc.Start)
	}

	// Moving nixpkgs notifies once, grouped across both stacks.
	moved1 := strings.Repeat("b", 40)
	svc.resolveNixpkgs = func(context.Context, string) (string, error) { return moved1, nil }
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.problems) != 0 {
		t.Fatalf("problems = %v", h.problems)
	}
	notes := updateNotifications(h)
	if len(notes) != 1 {
		t.Fatalf("notifications = %+v, want 1", notes)
	}
	if notes[0].Severity != notifications.Info || notes[0].Title != "2 stacks have package updates" ||
		notes[0].Path != "/stacks" || notes[0].Key != "" {
		t.Fatalf("grouped notification = %+v", notes[0])
	}
	if !strings.Contains(notes[0].Body, "Stack alpha has a package update") || !strings.Contains(notes[0].Body, "Stack beta has a package update") {
		t.Fatalf("grouped body = %q", notes[0].Body)
	}

	// Moving nixpkgs again while neither stack updated is deduplicated.
	moved2 := strings.Repeat("c", 40)
	svc.resolveNixpkgs = func(context.Context, string) (string, error) { return moved2, nil }
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := updateNotifications(h); len(got) != 1 {
		t.Fatalf("after second nixpkgs move: %+v, want 1", got)
	}

	// Updating alpha to generation 2 clears its previous signature, so the next
	// nixpkgs move notifies for alpha only while beta stays deduplicated on gen 1.
	ms["github:example/stack-alpha"] = Fetched{Rev: "aaaaaaa2", URL: "github:example/stack-alpha/aaaaaaa2", Manifest: []byte(alphaManifest)}
	if _, err := svc.Fetch(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	finishedOn(t, svc, "alpha", svc.Update)

	moved3 := strings.Repeat("d", 40)
	svc.resolveNixpkgs = func(context.Context, string) (string, error) { return moved3, nil }
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	notes = updateNotifications(h)
	if len(notes) != 2 {
		t.Fatalf("after updating alpha: %+v, want 2", notes)
	}
	if notes[1].Severity != notifications.Info || notes[1].Title != "Stack alpha has a package update" ||
		notes[1].Path != "/stacks/alpha" || notes[1].Key != "stack-update:alpha" {
		t.Fatalf("single-stack notification = %+v", notes[1])
	}
}

func TestRollbackDoesNotRenotifyAlreadyNotifiedUpdate(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()
	finished(t, svc, svc.Start)

	fs.set("bbbbbbb2", immichManifest)
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := updateNotifications(h); len(got) != 1 {
		t.Fatalf("notifications = %+v, want 1", got)
	}

	finished(t, svc, svc.Update)
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}

	finishedOn(t, svc, "immich", func(ctx context.Context, name string) (Stack, error) {
		return svc.Rollback(ctx, name, 1)
	})
	if _, err := svc.CheckUpdates(ctx); err != nil {
		t.Fatal(err)
	}
	svc.monitorOnce(ctx, map[string]int{})
	if got := updateNotifications(h); len(got) != 1 {
		t.Fatalf("after rollback notifications = %+v, want 1", got)
	}
}

func TestRestoreResealsVariablesSealedToAnotherHostKey(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	ctx := context.Background()
	if _, err := svc.SetVariable(ctx, "immich", "OWN", StackVariableSet{Value: "kept"}); err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := svc.SetVariable(ctx, "immich", "TOKEN", StackVariableSet{Value: "s3cret", Secret: &yes}); err != nil {
		t.Fatal(err)
	}
	finished(t, svc, svc.Start)
	svc.monitorOnce(ctx, map[string]int{})
	l := readLockFile(t, svc)

	oldKeyBytes, err := os.ReadFile(svc.host.AgeKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	oldKeyFile := svc.host.AgeKeyFile

	// Simulate reinstall: new DB, new host key, old variables.age still on disk.
	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
	q := svc.st.Queries()
	if err := q.DeleteStackGenerations(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.DeleteStack(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(svc.varsDir("immich"))
	newKeyFile := hostKey(t, t.TempDir())
	svc.host.AgeKeyFile = newKeyFile

	res, err := svc.Restore(ctx, l, string(oldKeyBytes), nil)
	if err != nil || !slices.Equal(res.Restored, []string{"immich"}) || !slices.Equal(res.Resealed, []string{"immich"}) || len(res.Skipped) != 0 {
		t.Fatalf("restore = %+v, %v", res, err)
	}
	svc.restoreStarts.Wait()

	after, err := svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if !after.Running || !after.VariablesReady || after.VariablesKeyMismatch || after.VariablesError != "" {
		t.Fatalf("restored stack = %+v", after)
	}
	if v := varByName(t, after, "OWN"); v.Value != "kept" {
		t.Errorf("OWN = %+v", v)
	}
	if v := varByName(t, after, "TOKEN"); !v.Secret || !v.Set {
		t.Errorf("TOKEN = %+v", v)
	}
	if b, _ := os.ReadFile(filepath.Join(svc.varsDir("immich"), "TOKEN")); string(b) != "s3cret" {
		t.Errorf("delivered TOKEN = %q", b)
	}
	raw, err := os.ReadFile(svc.varsFile("immich"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agefile.Open(newKeyFile, raw); err != nil {
		t.Errorf("resealed variables.age does not open with new key: %v", err)
	}
	if _, err := agefile.Open(oldKeyFile, raw); !agefile.IsWrongKey(err) {
		t.Errorf("resealed variables.age still opens with old key: %v", err)
	}
}

func TestRestoreWithoutOldKeyReportsUnreadableVariablesAndSecondRestoreHealsIt(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	ctx := context.Background()
	yes := true
	if _, err := svc.SetVariable(ctx, "immich", "OWN", StackVariableSet{Value: "kept"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetVariable(ctx, "immich", "TOKEN", StackVariableSet{Value: "s3cret", Secret: &yes}); err != nil {
		t.Fatal(err)
	}
	finished(t, svc, svc.Start)
	svc.monitorOnce(ctx, map[string]int{})
	l := readLockFile(t, svc)

	oldKeyBytes, err := os.ReadFile(svc.host.AgeKeyFile)
	if err != nil {
		t.Fatal(err)
	}

	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
	q := svc.st.Queries()
	if err := q.DeleteStackGenerations(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.DeleteStack(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(svc.varsDir("immich"))
	svc.host.AgeKeyFile = hostKey(t, t.TempDir())

	res, err := svc.Restore(ctx, l, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Restored, []string{"immich"}) || len(res.Resealed) != 0 || !strings.Contains(res.Skipped["immich"], "another host's age key") ||
		len(res.Skips) != 1 || res.Skips[0].Code != SkipNotStarted || !strings.Contains(res.Skips[0].Error, "another host's age key") {
		t.Fatalf("first restore = %+v", res)
	}

	s, err := svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if s.VariablesReady || !s.VariablesKeyMismatch || s.VariablesError == "" {
		t.Fatalf("unreadable view = ready:%v mismatch:%v err:%q", s.VariablesReady, s.VariablesKeyMismatch, s.VariablesError)
	}

	res2, err := svc.Restore(ctx, l, string(oldKeyBytes), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Restored) != 0 || !slices.Equal(res2.Resealed, []string{"immich"}) || len(res2.Skipped) != 0 {
		t.Fatalf("second restore = %+v", res2)
	}
	svc.restoreStarts.Wait()
	after, err := svc.Get(ctx, "immich")
	if err != nil {
		t.Fatal(err)
	}
	if !after.Running || !after.VariablesReady || after.VariablesKeyMismatch || after.VariablesError != "" {
		t.Fatalf("healed stack = %+v", after)
	}
	if v := varByName(t, after, "OWN"); v.Value != "kept" {
		t.Errorf("OWN = %+v", v)
	}
}

func TestRestoreRejectsInvalidAndWrongAgeKey(t *testing.T) {
	t.Parallel()
	svc, _, h := newRuntime(t)
	ctx := context.Background()
	if _, err := svc.SetVariable(ctx, "immich", "OWN", StackVariableSet{Value: "kept"}); err != nil {
		t.Fatal(err)
	}
	finished(t, svc, svc.Start)
	svc.monitorOnce(ctx, map[string]int{})
	l := readLockFile(t, svc)

	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
	q := svc.st.Queries()
	if err := q.DeleteStackGenerations(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.DeleteStack(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	svc.host.AgeKeyFile = hostKey(t, t.TempDir())
	beforeCipher, err := os.ReadFile(svc.varsFile("immich"))
	if err != nil {
		t.Fatal(err)
	}

	_, err = svc.Restore(ctx, l, "not-an-age-key-MARKER", nil)
	wantCode(t, err, 422, "invalid_age_key")
	if strings.Contains(err.Error(), "MARKER") {
		t.Errorf("invalid_age_key leaked input: %v", err)
	}

	wrongKey, err := os.ReadFile(hostKey(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.Restore(ctx, l, string(wrongKey), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Restored) != 0 || len(res.Resealed) != 0 || !strings.Contains(res.Skipped["immich"], "does not unlock") {
		t.Fatalf("wrong key restore = %+v", res)
	}
	_, err = svc.Get(ctx, "immich")
	wantCode(t, err, 404, "unknown_stack")

	afterCipher, err := os.ReadFile(svc.varsFile("immich"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeCipher, afterCipher) {
		t.Error("wrong key modified variables.age")
	}
}

func TestRestoreLockFileUsesHostLock(t *testing.T) {
	t.Parallel()
	svc0, _ := newService(t)
	_, err := svc0.RestoreLockFile(context.Background(), "", nil)
	wantCode(t, err, 404, "no_host_lock")

	svc, _, h := newRuntime(t)
	ctx := context.Background()
	if _, err := svc.SetVariable(ctx, "immich", "OWN", StackVariableSet{Value: "kept"}); err != nil {
		t.Fatal(err)
	}
	finished(t, svc, svc.Start)
	svc.monitorOnce(ctx, map[string]int{})

	oldKeyBytes, err := os.ReadFile(svc.host.AgeKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.running = false
	h.mu.Unlock()
	q := svc.st.Queries()
	if err := q.DeleteStackGenerations(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.DeleteStack(ctx, "immich"); err != nil {
		t.Fatal(err)
	}
	svc.host.AgeKeyFile = hostKey(t, t.TempDir())

	res, err := svc.RestoreLockFile(ctx, string(oldKeyBytes), nil)
	if err != nil || !slices.Equal(res.Restored, []string{"immich"}) || !slices.Equal(res.Resealed, []string{"immich"}) || len(res.Skipped) != 0 {
		t.Fatalf("RestoreLockFile = %+v, %v", res, err)
	}
	svc.restoreStarts.Wait()
}
