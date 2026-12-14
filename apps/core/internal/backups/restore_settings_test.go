package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
	"homelab-ngx.com/core/internal/notifications"
	"homelab-ngx.com/core/internal/stackbackup"
)

// settingsRecorder is a fake SettingsTargets that records what it was given.
type settingsRecorder struct {
	mu       sync.Mutex
	order    []BrowseServerSectionKind
	arrays   []ServerSnapshotArray
	keys     stackbackup.SSHKeys
	hosts    []ServerSnapshotHostSetting
	channels []ServerSnapshotChannel
	chanErr  error
}

func (r *settingsRecorder) targets() SettingsTargets {
	return SettingsTargets{
		Arrays: func(_ context.Context, in []ServerSnapshotArray) []ServerSettingsArray {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.order, r.arrays = append(r.order, BrowseSectionArrays), in
			out := []ServerSettingsArray{}
			for _, a := range in {
				out = append(out, ServerSettingsArray{Uuid: a.UUID, Label: a.Label, Outcome: ArrayRelabelled})
			}
			return out
		},
		SSHKeys: func(_ context.Context, in stackbackup.SSHKeys) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.order, r.keys = append(r.order, BrowseSectionSSHKeys), in
			return nil
		},
		HostSettings: func(_ context.Context, in []ServerSnapshotHostSetting) ([]string, []string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.order, r.hosts = append(r.order, BrowseSectionHostSettings), in
			return []string{"domain"}, []string{"network"}, nil
		},
		Notifications: func(_ context.Context, in []ServerSnapshotChannel) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.order, r.channels = append(r.order, BrowseSectionNotifications), in
			return r.chanErr
		},
	}
}

// serveServerSnapshot makes the fake runner answer a server.json read with
// raw, and records the restore specs it was given.
func serveServerSnapshot(h *harness, raw []byte) *[]runfile.RestoreSpec {
	var mu sync.Mutex
	got := &[]runfile.RestoreSpec{}
	h.setState(func(spec *runfile.Spec) *runfile.State {
		now := h.clock()
		st := &runfile.State{Version: runfile.Version, StartedAt: now, UpdatedAt: now, Result: runfile.ResultSuccess, Items: []runfile.Item{}}
		if spec.Restore != nil {
			mu.Lock()
			*got = append(*got, *spec.Restore)
			mu.Unlock()
			if spec.Restore.MetaPath != "" {
				_ = os.WriteFile(spec.Restore.MetaPath, raw, 0o600)
			}
			st.Restore = &runfile.RestoreResult{Status: runfile.RestoreStatusOK}
		}
		return st
	})
	return got
}

func oldServerSnapshot() ServerSnapshot {
	return ServerSnapshot{
		Format: ServerSnapshotFormat, CoreVersion: "0.7.9", ServerID: "old-server", ServerName: "homelab",
		TakenAt: time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC),
		Backups: ServerSnapshotBackups{
			Settings: BackupSettings{Priority: PriorityNormal, WarnUncovered: false, TimeLimitHours: 12},
			Destinations: []ServerSnapshotDestination{
				{Name: "Home repo", Kind: KindRestic, Keep: Keep{Daily: 14}, PasswordConfirmed: true,
					Restic: &ServerSnapshotRestic{Repository: "/mnt/usb/repo", Password: "pw", Env: map[string]string{"X": "1"}}},
				{Name: "Cloud", Kind: KindRestic, Keep: Keep{Daily: 7}, PasswordConfirmed: true,
					Restic: &ServerSnapshotRestic{Repository: "b2:bucket:homelab", Password: "pw2"}},
				{Name: "Offsite", Kind: KindS3, DeleteRemoved: true,
					S3: &ServerSnapshotS3{Endpoint: "https://s3.other.example.com", Bucket: "media", AccessKeyID: "AK", SecretAccessKey: "SK"}},
			},
			Jobs: []ServerSnapshotJob{{
				Name: "Nightly", Enabled: true, Schedule: "0 3 * * *", Destinations: []string{"Home repo", "Cloud"},
				Sources: []SourceInput{{Kind: SourceStack, Stack: "photos"}, {Kind: SourceServer}},
			}, {
				Name: "Media", Enabled: true, Destinations: []string{"Offsite"},
				Sources: []SourceInput{{Kind: SourcePath, Path: "/pool/not-here-yet"}},
			}},
			IgnoredStacks: []string{"scratch"},
		},
		Notifications: []ServerSnapshotChannel{{Name: "Phone", Kind: notifications.KindNtfy, Enabled: true, Topic: "t", Token: "tk"}},
		HostSettings:  []ServerSnapshotHostSetting{{Section: "domain", Value: json.RawMessage(`{"domain":"example.com"}`)}},
		Arrays:        []ServerSnapshotArray{{UUID: "u1", Mountpoint: "/pool", Role: "pool", Label: "Media"}},
		SSHKeys:       stackbackup.SSHKeys{Keys: []stackbackup.SSHKey{{Name: "gh-1", PrivateKey: "k"}}},
	}
}

// Every picked section replaces what is on the server, in order; the
// destination the restore reads from is updated in place and keeps its id;
// a name another destination holds gets "-restored"; restored restic
// destinations keep their recovery kit confirmed (D15).
func TestRestoreServerSettings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ctx := context.Background()
	rec := &settingsRecorder{}
	h.svc.SetSettingsTargets(rec.targets())

	here := h.dest(resticInput("Here", "/mnt/usb/repo", "pw"))
	other := h.dest(s3Input("Offsite"))
	old := h.backup("Local")
	if err := h.svc.IgnoreStack(ctx, "old-ignored"); err != nil {
		t.Fatal(err)
	}

	raw, err := EncodeServerSnapshot(oldServerSnapshot())
	if err != nil {
		t.Fatal(err)
	}
	specs := serveServerSnapshot(h, raw)

	var out ServerSettingsRestore
	reqBody := `{"snapshot":"cccc3333","sections":["backups","notifications","host_settings","arrays","ssh_keys"]}`
	if code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore-settings", here.Id), reqBody, &out); code != 200 {
		t.Fatalf("restore-settings = %d %v", code, m)
	}
	if len(*specs) != 1 || (*specs)[0].MetaFile != runfile.MetaServerFile || (*specs)[0].Snapshot != "cccc3333" || len((*specs)[0].Folders) != 0 {
		t.Fatalf("runner specs = %+v", *specs)
	}
	if out.Result != SettingsRestored || out.ServerName != "homelab" || out.CoreVersion != "0.7.9" || len(out.Sections) != 5 {
		t.Fatalf("result = %+v", out)
	}
	wantOrder := []BrowseServerSectionKind{BrowseSectionArrays, BrowseSectionSSHKeys, BrowseSectionHostSettings, BrowseSectionNotifications}
	if !slices.Equal(rec.order, wantOrder) {
		t.Fatalf("order = %v, want %v then backups", rec.order, wantOrder)
	}
	for i, sec := range out.Sections {
		if want := append(wantOrder, BrowseSectionBackups)[i]; sec.Kind != want || sec.Result != SettingsRestored {
			t.Fatalf("section %d = %+v, want %s restored", i, sec, want)
		}
	}
	if hs := out.Sections[2]; hs.Count != 1 || !slices.Equal(hs.Kept, []string{"network"}) {
		t.Fatalf("host settings = %+v", hs)
	}
	if rec.channels[0].Token != "tk" || rec.keys.Keys[0].PrivateKey != "k" || rec.arrays[0].Label != "Media" {
		t.Fatalf("targets got %+v %+v %+v", rec.channels, rec.keys, rec.arrays)
	}

	// Backups: the old job is gone, the snapshot's are here.
	list, _ := h.svc.List(ctx)
	var names []string
	for _, b := range list {
		names = append(names, b.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"Media", "Nightly"}) {
		t.Fatalf("backups = %v", names)
	}
	if _, err := h.svc.Get(ctx, old.Id); !errors.Is(err, ErrUnknownBackup) {
		t.Fatalf("the old backup is still here: %v", err)
	}
	dests, _ := h.svc.Destinations(ctx)
	byName := map[string]Destination{}
	for _, d := range dests {
		byName[d.Name] = d
	}
	if d, ok := byName["Home repo"]; !ok || d.Id != here.Id || d.Keep.Daily != 14 || !d.PasswordConfirmed {
		t.Fatalf("the destination read from = %+v (want id %d kept, renamed, confirmed)", d, here.Id)
	}
	if d, ok := byName["Cloud"]; !ok || !d.PasswordConfirmed {
		t.Fatalf("a restored restic destination's kit is not confirmed: %+v", d)
	}
	if d, ok := byName["Offsite-restored"]; !ok || d.S3 == nil || d.S3.Bucket != "media" {
		t.Fatalf("the s3 destination whose name was taken = %+v (have %v)", d, byName)
	}
	if d := byName["Offsite"]; d.Id != other.Id || d.S3.Bucket != "bucket" {
		t.Fatalf("the destination not in the snapshot changed: %+v", d)
	}
	for _, b := range list {
		switch b.Name {
		case "Nightly":
			if b.Schedule != "0 3 * * *" || len(b.Destinations) != 2 || b.Destinations[0].Id != here.Id || len(b.Sources) != 2 {
				t.Fatalf("Nightly = %+v", b)
			}
		case "Media":
			if len(b.Sources) != 1 || b.Sources[0].Path != "/pool/not-here-yet" || b.Destinations[0].Id != byName["Offsite-restored"].Id {
				t.Fatalf("Media = %+v", b)
			}
		}
	}
	row, _ := h.q.GetBackupDestination(ctx, byName["Cloud"].Id)
	if sec, err := h.svc.open(row); err != nil || sec.Password != "pw2" {
		t.Fatalf("the restored password = %+v %v", sec, err)
	}
	ignored, _ := h.svc.ignoredSet(ctx)
	if !ignored["scratch"] || ignored["old-ignored"] {
		t.Fatalf("ignored = %v", ignored)
	}
	if st, _ := h.svc.Settings(ctx); st.Priority != PriorityNormal || st.TimeLimitHours != 12 || st.WarnUncovered {
		t.Fatalf("settings = %+v", st)
	}
}

// A section the snapshot does not hold is reported missing and left alone;
// a failing section leaves the others restored.
func TestRestoreServerSettingsMissingAndPartial(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := &settingsRecorder{chanErr: errors.New("boom")}
	h.svc.SetSettingsTargets(rec.targets())
	here := h.dest(resticInput("Here", "/mnt/usb/repo", "pw"))

	raw, _ := EncodeServerSnapshot(oldServerSnapshot())
	var doc map[string]json.RawMessage
	_ = json.Unmarshal(raw, &doc)
	delete(doc, "ssh_keys")
	raw, _ = json.Marshal(doc)
	serveServerSnapshot(h, raw)

	out, err := h.svc.RestoreServerSettings(context.Background(), here.Id, ServerSettingsRestoreRequest{
		Snapshot: "cccc3333", Sections: []BrowseServerSectionKind{BrowseSectionSSHKeys, BrowseSectionNotifications, BrowseSectionArrays},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Result != SettingsPartial || len(out.Sections) != 3 {
		t.Fatalf("result = %+v", out)
	}
	if s := out.Sections[1]; s.Kind != BrowseSectionSSHKeys || s.Result != SettingsMissing {
		t.Fatalf("ssh keys = %+v", s)
	}
	if s := out.Sections[2]; s.Kind != BrowseSectionNotifications || s.Result != SettingsFailed || s.Error != "boom" {
		t.Fatalf("notifications = %+v", s)
	}
	if slices.Contains(rec.order, BrowseSectionSSHKeys) {
		t.Fatal("a missing section was written")
	}

	if _, err := h.svc.RestoreServerSettings(context.Background(), here.Id, ServerSettingsRestoreRequest{
		Snapshot: "cccc3333", Sections: []BrowseServerSectionKind{"stacks"},
	}); invalidCode(err) != "invalid_section" {
		t.Fatalf("an unknown section: %v", err)
	}
}

// A server.json from a newer core is refused with the update message, and
// nothing is written (D17).
func TestRestoreServerSettingsNewerFormat(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := &settingsRecorder{}
	h.svc.SetSettingsTargets(rec.targets())
	here := h.dest(resticInput("Here", "/mnt/usb/repo", "pw"))
	serveServerSnapshot(h, []byte(fmt.Sprintf(`{"format":%d,"core_version":"9.1.0"}`, ServerSnapshotFormat+1)))

	var m map[string]any
	code, m := call(t, h, "POST", fmt.Sprintf("/api/backup-destinations/%d/restore-settings", here.Id),
		`{"snapshot":"cccc3333","sections":["notifications"]}`, &m)
	if code != 400 || m["code"] != "unsupported_snapshot_format" || !strings.Contains(fmt.Sprint(m["detail"]), "core 9.1.0 or later") {
		t.Fatalf("newer format = %d %v", code, m)
	}
	if len(rec.order) != 0 {
		t.Fatalf("sections were written: %v", rec.order)
	}
}

// Older formats are migrated forward one step at a time; a format with no
// step is refused rather than read wrong (D17).
func TestMigrateServerSnapshot(t *testing.T) {
	t.Parallel()
	steps := map[int]func(map[string]json.RawMessage) error{
		1: func(doc map[string]json.RawMessage) error {
			doc["notifications"] = doc["channels"]
			delete(doc, "channels")
			return nil
		},
		2: func(doc map[string]json.RawMessage) error {
			doc["ssh_keys"] = json.RawMessage(`{"keys":[]}`)
			return nil
		},
	}
	doc := map[string]json.RawMessage{"format": json.RawMessage("1"), "channels": json.RawMessage(`[{"name":"a"}]`)}
	if err := migrateServerSnapshot(doc, 1, 3, steps); err != nil {
		t.Fatal(err)
	}
	if string(doc["format"]) != "3" || string(doc["notifications"]) != `[{"name":"a"}]` || doc["channels"] != nil || doc["ssh_keys"] == nil {
		t.Fatalf("migrated = %v", doc)
	}
	if err := migrateServerSnapshot(map[string]json.RawMessage{}, 1, 4, steps); err == nil {
		t.Fatal("a format with no step was taken")
	}
	// Every format before the current one has a step.
	for f := 1; f < ServerSnapshotFormat; f++ {
		if serverSnapshotSteps[f] == nil {
			t.Fatalf("no migration from server.json format %d", f)
		}
	}
}
