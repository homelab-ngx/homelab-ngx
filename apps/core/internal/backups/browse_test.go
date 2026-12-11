package backups

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"homelab-ngx.com/core/backup-runner/runfile"
)

func TestBrowseDestinationHTTPAndSandbox(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	var resticDest DestinationCreated
	if code, m := call(t, h, "POST", "/api/backup-destinations", body(t, resticInput("Offsite", "/mnt/usb/repo", "pw")), &resticDest); code != 201 {
		t.Fatalf("create restic destination = %d %v", code, m)
	}
	var s3Dest DestinationCreated
	if code, m := call(t, h, "POST", "/api/backup-destinations", body(t, s3Input("Mirror")), &s3Dest); code != 201 {
		t.Fatalf("create s3 destination = %d %v", code, m)
	}

	now := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	h.setState(func(spec *runfile.Spec) *runfile.State {
		st := &runfile.State{Version: runfile.Version, StartedAt: now, UpdatedAt: now, Result: runfile.ResultSuccess, Items: []runfile.Item{}}
		if spec.Browse == nil {
			return st
		}
		switch spec.Browse.Mode {
		case runfile.BrowseModeServers:
			st.Browse = &runfile.BrowseResult{
				Status: runfile.BrowseStatusOK,
				Servers: []runfile.BrowseServer{{
					ServerID:        "srv-1",
					ServerName:      "homelab",
					CoreVersion:     "0.7.10",
					LastBackup:      now,
					StackCount:      2,
					PathCount:       1,
					ServerSnapshots: 1,
					TotalSnapshots:  5,
				}},
			}
		case runfile.BrowseModeServer:
			if spec.Browse.ServerID != "srv-1" {
				st.Browse = &runfile.BrowseResult{Status: runfile.BrowseStatusNotFound, Error: "server not found"}
				st.Result = runfile.ResultFailure
				return st
			}
			st.Browse = &runfile.BrowseResult{
				Status: runfile.BrowseStatusOK,
				Server: &runfile.BrowseServerDetail{
					ServerID:    "srv-1",
					ServerName:  "homelab",
					CoreVersion: "0.7.10",
					LastBackup:  now,
					Stacks: []runfile.BrowseStack{{
						Stack:            "photos",
						Label:            "Photos",
						Commit:           "1234567890abcdef",
						CoreVersion:      "0.7.10",
						Nixpkgs:          "nixos-26.05",
						LastBackup:       now,
						Size:             64000,
						SnapshotCount:    2,
						LatestSnapshotID: "bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222",
					}},
					ServerSnapshots: []runfile.BrowseSnapshot{{
						ID: "cccc3333", ShortID: "cccc3333", Time: now, Backup: "nightly", Size: 4096, Files: 1,
					}},
					Paths: []runfile.BrowseCustomPath{{
						Path: "/pool/docs", LastBackup: now, Size: 12000, SnapshotCount: 1, LatestSnapshotID: "dddd4444",
						Snapshots: []runfile.BrowseSnapshot{{ID: "dddd4444", ShortID: "dddd4444", Time: now, Backup: "docs", Size: 12000, Files: 3}},
					}},
				},
			}
		case runfile.BrowseModeStack:
			if spec.Browse.Stack != "photos" {
				st.Browse = &runfile.BrowseResult{Status: runfile.BrowseStatusNotFound, Error: "stack not found"}
				st.Result = runfile.ResultFailure
				return st
			}
			st.Browse = &runfile.BrowseResult{
				Status: runfile.BrowseStatusOK,
				Stack: &runfile.BrowseStackDetail{
					ServerID:   "srv-1",
					ServerName: "homelab",
					Stack:      "photos",
					Label:      "Photos",
					Snapshots: []runfile.BrowseSnapshot{
						{ID: "bbbb2222", ShortID: "bbbb2222", Time: now, Backup: "nightly", Size: 64000, Files: 15},
						{ID: "aaaa1111", ShortID: "aaaa1111", Time: now.Add(-24 * time.Hour), Backup: "nightly", Size: 50000, Files: 12},
					},
				},
			}
		case runfile.BrowseModeSnapshot:
			if spec.Browse.Snapshot != "bbbb2222" {
				st.Browse = &runfile.BrowseResult{Status: runfile.BrowseStatusNotFound, Error: "snapshot not found"}
				st.Result = runfile.ResultFailure
				return st
			}
			st.Browse = &runfile.BrowseResult{
				Status: runfile.BrowseStatusOK,
				Snapshot: &runfile.BrowseSnapshotDetail{
					ID:          "bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222",
					ShortID:     "bbbb2222",
					Kind:        runfile.BrowseKindStack,
					Time:        now,
					Backup:      "nightly",
					ServerID:    "srv-1",
					ServerName:  "homelab",
					CoreVersion: "0.7.10",
					Format:      1,
					Size:        64000,
					Files:       15,
					Stack:       "photos",
					Label:       "Photos",
					Commit:      "1234567890abcdef",
					Folders: []runfile.BrowseSnapshotFolder{
						{Key: "state", Label: "App data", Kind: FolderKindState, HostPath: "/cache/photos", SnapshotPath: "/stack/state", Size: 5000, Files: 2},
						{Key: "library", Label: "Library", Kind: FolderKindPathVariable, HostPath: "/pool/photos", Variable: "UPLOAD_DIR", SnapshotPath: "/stack/library", Size: 59000, Files: 13},
					},
				},
			}
		}
		return st
	})

	base := fmt.Sprintf("/api/backup-destinations/%d/browse", resticDest.Destination.Id)

	// 1. List servers.
	var servers DestinationBrowse
	if code, m := call(t, h, "GET", base, "", &servers); code != 200 || len(servers.Servers) != 1 || servers.Servers[0].ServerName != "homelab" {
		t.Fatalf("GET browse = %d %v %+v", code, m, servers)
	}
	// Verify sandbox launch flags: --browse passed, ProtectSystem=strict, NO ReadWritePaths for /mnt/usb/repo.
	launch := h.lastLaunch()
	if !slices.Contains(launch.Args, "--browse") {
		t.Fatalf("expected --browse in launch args: %v", launch.Args)
	}
	if !slices.Contains(launch.Args, "ProtectSystem=strict") {
		t.Fatalf("expected ProtectSystem=strict in launch args: %v", launch.Args)
	}
	for _, a := range launch.Args {
		if strings.Contains(a, "ReadWritePaths") && strings.Contains(a, "/mnt/usb/repo") {
			t.Fatalf("browse must not grant ReadWritePaths to local repository: %v", launch.Args)
		}
	}

	// 2. List server stacks, server snapshots, and custom paths.
	var srv BrowseServerDetail
	if code, m := call(t, h, "GET", base+"/servers/srv-1", "", &srv); code != 200 || len(srv.Stacks) != 1 || len(srv.ServerSnapshots) != 1 || len(srv.Paths) != 1 {
		t.Fatalf("GET browse server = %d %v %+v", code, m, srv)
	}
	if code, m := call(t, h, "GET", base+"/servers/missing", "", nil); code != 404 || m["code"] != "unknown_server" {
		t.Fatalf("GET missing server = %d %v, want 404 unknown_server", code, m)
	}

	// 3. List stack snapshots.
	var sk BrowseStackDetail
	if code, m := call(t, h, "GET", base+"/servers/srv-1/stacks/photos", "", &sk); code != 200 || len(sk.Snapshots) != 2 {
		t.Fatalf("GET browse stack = %d %v %+v", code, m, sk)
	}
	if code, m := call(t, h, "GET", base+"/servers/srv-1/stacks/nope", "", nil); code != 404 || m["code"] != "unknown_stack" {
		t.Fatalf("GET missing stack = %d %v, want 404 unknown_stack", code, m)
	}

	// 4. Inspect snapshot folders with sizes.
	var snap BrowseSnapshotDetail
	if code, m := call(t, h, "GET", base+"/snapshots/bbbb2222", "", &snap); code != 200 || len(snap.Folders) != 2 || snap.Folders[1].Size != 59000 {
		t.Fatalf("GET browse snapshot = %d %v %+v", code, m, snap)
	}
	if code, m := call(t, h, "GET", base+"/snapshots/deadbeef", "", nil); code != 404 || m["code"] != "unknown_snapshot" {
		t.Fatalf("GET missing snapshot = %d %v, want 404 unknown_snapshot", code, m)
	}
	if code, m := call(t, h, "GET", base+"/snapshots/--flag", "", nil); code != 400 || m["code"] != "invalid_snapshot" {
		t.Fatalf("GET invalid snapshot = %d %v, want 400 invalid_snapshot", code, m)
	}

	// 5. S3 destination and unknown destination errors.
	s3Base := fmt.Sprintf("/api/backup-destinations/%d/browse", s3Dest.Destination.Id)
	if code, m := call(t, h, "GET", s3Base, "", nil); code != 400 || m["code"] != "invalid_destination" {
		t.Fatalf("GET s3 browse = %d %v, want 400 invalid_destination", code, m)
	}
	if code, m := call(t, h, "GET", "/api/backup-destinations/999/browse", "", nil); code != 404 || m["code"] != "unknown_destination" {
		t.Fatalf("GET unknown dest browse = %d %v, want 404 unknown_destination", code, m)
	}
}

func TestBrowseStatusErrors(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var resticDest DestinationCreated
	if code, m := call(t, h, "POST", "/api/backup-destinations", body(t, resticInput("Offsite", "/mnt/usb/repo", "pw")), &resticDest); code != 201 {
		t.Fatalf("create restic destination = %d %v", code, m)
	}
	base := fmt.Sprintf("/api/backup-destinations/%d/browse", resticDest.Destination.Id)

	cases := []struct {
		status   string
		wantHTTP int
		wantCode string
	}{
		{runfile.BrowseStatusRepoNotFound, 400, "repository_not_found"},
		{runfile.BrowseStatusWrongPass, 400, "wrong_password"},
		{runfile.BrowseStatusOldFormat, 400, "unsupported_repository_format"},
		{runfile.BrowseStatusUnreachable, 502, "destination_unreachable"},
	}
	for _, tc := range cases {
		h.setState(func(_ *runfile.Spec) *runfile.State {
			return &runfile.State{
				Version: runfile.Version,
				Result:  runfile.ResultFailure,
				Error:   "boom",
				Browse:  &runfile.BrowseResult{Status: tc.status, Error: "boom"},
				Items:   []runfile.Item{},
			}
		})
		code, m := call(t, h, "GET", base, "", nil)
		if code != tc.wantHTTP || m["code"] != tc.wantCode {
			t.Errorf("status %s -> %d %v, want %d %s", tc.status, code, m, tc.wantHTTP, tc.wantCode)
		}
	}
}
