package stacks

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/store"
)

// loopImmich is immich with a port grant from loopback: a manifest the rules
// refuse now, as one approved before a rule was tightened would be.
var loopImmich = strings.Replace(immichManifest, `"gpu": true,`, `"gpu": true, "ports": [{"port": 8080, "from": ["127.0.0.1/32"]}],`, 1)

// plantStored stores manifest as the stack's fetched and approved commit at
// rev with minVersion, past manifest validation, as a row the host wrote
// under other rules would hold it.
func plantStored(t *testing.T, svc *Service, name, rev, manifest, minVersion string) {
	t.Helper()
	ctx := context.Background()
	q := svc.st.Queries()
	if err := q.SetStackFetched(ctx, store.SetStackFetchedParams{
		Name: name, Rev: rev, Url: "github:o/r/" + rev, Manifest: manifest, MinVersion: minVersion, Now: svc.now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := q.ApproveStackFetched(ctx, store.ApproveStackFetchedParams{Name: name, Rev: rev, Now: svc.now().UnixMilli()}); err != nil || n != 1 {
		t.Fatalf("approve %s: %d rows, %v", name, n, err)
	}
}

func TestStoredReadTrustsAcceptedManifests(t *testing.T) {
	t.Parallel()
	loop := manifestAt("1.0", loopbackFrom)
	for _, min := range []string{"1.0", "", "1.2", "x"} {
		m, err := readStored(loop, min, "example.com", "")
		if err != nil || m.Name != "app" {
			t.Errorf("min version %q: %+v, %v", min, m, err)
		}
	}
	// A newer min version whose manifest passes this host's rules is read.
	if _, err := readStored(manifestAt("1.5", ""), "1.5", "example.com", ""); err != nil {
		t.Errorf("a newer manifest that passes: %v", err)
	}
}

func TestStoredReadOfANewerManifestThatFailsIsTooNew(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ raw, min, declared string }{
		{manifestAt("1.0", loopbackFrom), "1.5", "1.5"},
		{manifestAt("1.6", loopbackFrom), "1.5", "1.6"}, // the higher of the two
	} {
		m, err := readStored(tt.raw, tt.min, "example.com", "")
		wantCode(t, err, 409, string(CodeManifestTooNew))
		var p *httpx.Problem
		errors.As(err, &p)
		if p.Ext["declared_version"] != tt.declared || p.Ext["readable_version"] != "1.4" || !strings.Contains(p.Detail, "overlaps loopback") {
			t.Errorf("problem = %+v", p)
		}
		if m.Name != "app" {
			t.Errorf("the decoded manifest does not come back with the error: %+v", m)
		}
		if v := invalidView(err); v == nil || v.Code != CodeManifestTooNew || v.DeclaredVersion != tt.declared || v.ReadableVersion != "1.4" {
			t.Errorf("invalid view = %+v", v)
		}
	}
}

func TestStoredReadOfGarbageIsUnreadable(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"not json", `{"version":"2.0","name":"a","nixpkgs":"nixos-unstable"}`, manifestAt("1.0", "") + "{}"} {
		_, err := readStored(raw, "1.0", "example.com", "")
		wantCode(t, err, 409, string(CodeManifestUnreadable))
		if v := invalidView(err); v == nil || v.Code != CodeManifestUnreadable || v.DeclaredVersion != "" {
			t.Errorf("%s: invalid view = %+v", raw, v)
		}
	}
}

// A stack approved under rules tightened since keeps working; only the next
// manifest it fetches meets the new rules.
func TestStoredManifestApprovedUnderOlderRulesStillRuns(t *testing.T) {
	t.Parallel()
	svc, fs, _ := newRuntime(t)
	ctx := context.Background()
	plantStored(t, svc, "immich", "bbbbbbb2", loopImmich, "1.0")

	l, err := svc.List(ctx)
	if err != nil || len(l) != 1 || l[0].Invalid != nil {
		t.Fatalf("list = %+v, %v", l, err)
	}
	s, err := svc.Get(ctx, "immich")
	if err != nil || s.Invalid != nil || s.Approved == nil || s.Approved.Rev != "bbbbbbb2" {
		t.Fatalf("get = %+v, %v", s, err)
	}
	s = finished(t, svc, svc.Start)
	if s.Operation.Error != "" || !s.Running || s.Generation == 0 {
		t.Fatalf("start: running=%v generation=%d operation=%+v", s.Running, s.Generation, s.Operation)
	}

	// The next commit still asks for loopback: the fetch refuses it.
	fs.set("ccccccc3", loopImmich)
	_, err = svc.Fetch(ctx, "immich")
	wantCode(t, err, 422, "invalid_manifest")
	// One that passes is fetched.
	fs.set("ddddddd4", immichManifest)
	if s, err := svc.Fetch(ctx, "immich"); err != nil || s.Fetched.Rev != "ddddddd4" {
		t.Fatalf("fetch = %+v, %v", s.Fetched, err)
	}
}

// A stack whose stored manifest needs a newer host, and fails this one's
// rules, is listed and removable but not started, updated or approved.
func TestStoredManifestTooNewMakesTheStackInvalid(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()
	other := strings.ReplaceAll(immichManifest, "immich", "other")
	fs.set("eeeeeee1", other)
	if _, err := svc.Add(ctx, "github:example/stack-other", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, "other", "eeeeeee1"); err != nil {
		t.Fatal(err)
	}
	plantStored(t, svc, "other", "eeeeeee2", strings.ReplaceAll(loopImmich, "immich", "other"), "1.5")
	q := svc.st.Queries()
	for _, n := range []string{"immich", "other"} {
		if err := q.SetStackWantRunning(ctx, store.SetStackWantRunningParams{Name: n, Want: 1}); err != nil {
			t.Fatal(err)
		}
	}

	l, err := svc.List(ctx)
	if err != nil || len(l) != 2 {
		t.Fatalf("list = %+v, %v", l, err)
	}
	for _, s := range l {
		switch s.Name {
		case "immich":
			if s.Invalid != nil {
				t.Errorf("immich is invalid: %+v", s.Invalid)
			}
		case "other":
			if s.Invalid == nil || s.Invalid.Code != CodeManifestTooNew || s.Invalid.DeclaredVersion != "1.5" || s.Invalid.ReadableVersion != "1.4" {
				t.Errorf("other's invalid = %+v", s.Invalid)
			}
			if s.Approved == nil || s.Approved.Rev != "eeeeeee2" || s.Fetched.Rev != "eeeeeee2" {
				t.Errorf("other's revisions = %+v, %+v", s.Approved, s.Fetched)
			}
		}
	}
	if s, err := svc.Get(ctx, "other"); err != nil || s.Invalid == nil {
		t.Fatalf("get = %+v, %v", s, err)
	}

	_, err = svc.Start(ctx, "other")
	wantCode(t, err, 409, string(CodeManifestTooNew))
	_, err = svc.Update(ctx, "other")
	wantCode(t, err, 409, string(CodeManifestTooNew))
	_, err = svc.Approve(ctx, "other", "eeeeeee2")
	wantCode(t, err, 409, string(CodeManifestTooNew))

	// Boot starts the stack the host reads and skips the other.
	svc.StartWanted(ctx)
	if s, _ := svc.Get(ctx, "immich"); !s.Running || s.Generation == 0 {
		t.Errorf("immich after boot: running=%v generation=%d operation=%+v", s.Running, s.Generation, s.Operation)
	}
	if s, _ := svc.Get(ctx, "other"); s.Generation != 0 || len(s.Generations) != 0 {
		t.Errorf("other was built at boot: %+v", s.Generations)
	}
	for _, c := range h.Calls() {
		if strings.Contains(argv(c), "github:o/r/eeeeeee") {
			t.Errorf("other was built: %s", argv(c))
		}
	}

	// The fake host runs one container for both; stop immich so other reads
	// stopped.
	finished(t, svc, svc.Stop)
	if err := svc.Remove(ctx, "other"); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Get(ctx, "other")
	wantCode(t, err, 404, "unknown_stack")
}

func TestStoredLockEntryRestoresUpToTheHostsVersion(t *testing.T) {
	t.Parallel()
	svc, _ := newService(t)
	ctx := context.Background()
	entry := func(name, minVersion string) LockedStack {
		return LockedStack{
			Name: name, Source: "github:example/stack-" + name, Rev: "aaaaaaa1", URL: "github:o/r/aaaaaaa1",
			Manifest: json.RawMessage(strings.ReplaceAll(loopImmich, "immich", name)), MinVersion: minVersion,
		}
	}
	res, err := svc.Restore(ctx, Lock{Version: LockVersion, Stacks: []LockedStack{entry("older", ""), entry("newer", "1.5")}}, "", []string{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Restored) != 1 || res.Restored[0] != "older" || !strings.Contains(res.Skipped["newer"], "1.5") {
		t.Fatalf("restore = %+v", res)
	}
	r, err := svc.st.Queries().GetStack(ctx, "older")
	if err != nil {
		t.Fatal(err)
	}
	if r.ApprovedMinVersion != "1.0" || r.FetchedMinVersion != "1.0" {
		t.Errorf("restored min versions = %q, %q; want 1.0", r.FetchedMinVersion, r.ApprovedMinVersion)
	}
}

func TestStoredMinVersionFollowsTheManifest(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", `{"version":"1.0","name":"dns","nixpkgs":"nixos-unstable"`+dnsPort+`,"health":{"units":["dns.service"]}}`)
	if _, err := svc.Add(ctx, "github:example/stack-dns", ""); err != nil {
		t.Fatal(err)
	}
	q := svc.st.Queries()
	r, err := q.GetStack(ctx, "dns")
	if err != nil || r.FetchedMinVersion != "1.2" {
		t.Fatalf("fetched min version = %q, %v", r.FetchedMinVersion, err)
	}
	if _, err := svc.Approve(ctx, "dns", "aaaaaaa1"); err != nil {
		t.Fatal(err)
	}
	if r, err = q.GetStack(ctx, "dns"); err != nil || r.ApprovedMinVersion != "1.2" {
		t.Fatalf("approved min version = %q, %v", r.ApprovedMinVersion, err)
	}
	l, err := svc.CurrentLock(ctx)
	if err != nil || len(l.Stacks) != 1 || l.Stacks[0].MinVersion != "1.2" {
		t.Fatalf("lock = %+v, %v", l, err)
	}
}
