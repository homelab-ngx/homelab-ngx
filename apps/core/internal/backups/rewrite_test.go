package backups

import (
	"context"
	"testing"

	"homelab-ngx.com/core/internal/store"
)

func TestRewritePaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.stacks.folders = []StackFolders{{
		Stack: "immich",
		Folders: []StackFolder{
			{Key: "library", Label: "Library", HostPath: "/var/mnt/tank/immich"},
			{Key: "thumbs", Label: "Thumbs", HostPath: "/var/mnt/tank/immich-thumbs"},
		},
	}}
	d := h.dest(s3Input("Bucket"))
	b, err := h.svc.Create(ctx, BackupInput{
		Name:           "Nightly",
		DestinationIds: []int64{d.Id},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Warm the folder cache so we verify RewritePaths clears it.
	if got := h.svc.stackFolders(ctx); len(got) != 1 || got[0].Folders[0].HostPath != "/var/mnt/tank/immich" {
		t.Fatalf("cached folders = %+v", got)
	}

	seed := []store.InsertBackupSourceParams{
		{BackupID: b.Id, Kind: string(SourcePath), Path: "/var/mnt/tank/photos", SkipFolders: "[]", Excludes: "[]", Position: 0},
		{BackupID: b.Id, Kind: string(SourcePath), Path: "/var/mnt/tank/docs", RemotePath: sptr("custom/docs"), SkipFolders: "[]", Excludes: "[]", Position: 1},
		{BackupID: b.Id, Kind: string(SourcePath), Path: "/var/mnt/tank/root", RemotePath: sptr(""), SkipFolders: "[]", Excludes: "[]", Position: 2},
		{BackupID: b.Id, Kind: string(SourcePath), Path: "/var/mnt/tank2/other", SkipFolders: "[]", Excludes: "[]", Position: 3},
		{BackupID: b.Id, Kind: string(SourceStack), Stack: "immich", SkipFolders: "[]", Excludes: "[]", Position: 4},
		{BackupID: b.Id, Kind: string(SourceServer), SkipFolders: "[]", Excludes: "[]", Position: 5},
	}
	for _, row := range seed {
		if err := h.q.InsertBackupSource(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	if err := h.svc.RewritePaths(ctx, "/var/mnt/tank", "/pool"); err != nil {
		t.Fatal(err)
	}
	// Idempotent on a second call.
	if err := h.svc.RewritePaths(ctx, "/var/mnt/tank", "/pool"); err != nil {
		t.Fatal(err)
	}

	rows, err := h.q.ListBackupSourcesOf(ctx, b.Id)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(seed) {
		t.Fatalf("rows = %d, want %d", len(rows), len(seed))
	}
	wantPath := []string{"/pool/photos", "/pool/docs", "/pool/root", "/var/mnt/tank2/other", "", ""}
	wantRemote := []*string{nil, sptr("custom/docs"), sptr(""), nil, nil, nil}
	for i, row := range rows {
		if row.Path != wantPath[i] {
			t.Errorf("row %d path = %q, want %q", i, row.Path, wantPath[i])
		}
		switch {
		case wantRemote[i] == nil && row.RemotePath != nil:
			t.Errorf("row %d remote_path = %q, want nil", i, *row.RemotePath)
		case wantRemote[i] != nil && (row.RemotePath == nil || *row.RemotePath != *wantRemote[i]):
			t.Errorf("row %d remote_path = %v, want %q", i, row.RemotePath, *wantRemote[i])
		}
	}

	// After the stack rewrites its own path variables, buildPlan uses the new
	// host path and places stack folders under <stack>/<folder-key> on s3.
	h.stacks.folders[0].Folders[0].HostPath = "/pool/immich"
	h.stacks.folders[0].Folders[1].HostPath = "/pool/immich-thumbs"
	row, err := h.q.GetBackup(ctx, b.Id)
	if err != nil {
		t.Fatal(err)
	}
	p, err := h.svc.buildPlan(ctx, row)
	if err != nil {
		t.Fatal(err)
	}
	gotByPath := map[string]string{}
	for _, f := range p.spec.Folders {
		gotByPath[f.Path] = f.RemotePath
	}
	for _, sk := range p.spec.Stacks {
		for _, sf := range sk.Folders {
			gotByPath[sf.Path] = sf.RemotePath
		}
	}
	for path, want := range map[string]string{
		"/pool/photos":         "pool/photos",
		"/pool/docs":           "custom/docs",
		"/pool/root":           "",
		"/var/mnt/tank2/other": "var/mnt/tank2/other",
		"/pool/immich":         "immich/library",
		"/pool/immich-thumbs":  "immich/thumbs",
	} {
		if got := gotByPath[path]; got != want {
			t.Errorf("plan remote path for %q = %q, want %q", path, got, want)
		}
	}
}
