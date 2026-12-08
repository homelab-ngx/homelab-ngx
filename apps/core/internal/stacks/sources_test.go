package stacks

import (
	"context"
	"path/filepath"
	"testing"

	"homelab-ngx.com/core/internal/source"
)

func TestAPastedSourceIsStoredInItsStoredFormAndCounted(t *testing.T) {
	t.Parallel()
	svc, fs := newService(t)
	ctx := context.Background()
	fs.set("aaaaaaa1", immichManifest)

	s, err := svc.Add(ctx, " https://github.com/Example/stack-immich/tree/dev ", "photos")
	if err != nil {
		t.Fatal(err)
	}
	if s.Source != "github:Example/stack-immich/dev" {
		t.Errorf("source = %q, want github:Example/stack-immich/dev", s.Source)
	}
	want := source.Parts{Name: "Example/stack-immich", Owner: "Example", Branch: "dev",
		WebURL: "https://github.com/Example/stack-immich/tree/dev"}
	if s.SourceParts != want {
		t.Errorf("parts = %+v, want %+v", s.SourceParts, want)
	}
	// The same repo under another name and form; both wait for approval.
	if _, err := svc.Add(ctx, "git@github.com:example/stack-immich.git", "photos-2"); err != nil {
		t.Fatal(err)
	}
	counts, err := svc.SourceCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := counts.Of(mustSource(t, "github:example/STACK-IMMICH")); n != 2 {
		t.Errorf("count = %d, want 2", n)
	}
	if n := counts.Of(mustSource(t, "github:example/other")); n != 0 {
		t.Errorf("count of another repo = %d, want 0", n)
	}
}

func TestAStackFromADraftNamesIt(t *testing.T) {
	t.Parallel()
	dir := "/var/lib/homelab-daemon/drafts"
	for stored, want := range map[string]string{
		"git+file://" + dir + "/site":          "site",
		"git+file://" + dir + "/site?ref=HEAD": "site",
		"git+file://" + dir + "/Site":          "",
		"git+file://" + dir + "/a/site":        "",
		"git+file:///home/me/site":             "",
		"github:o/site":                        "",
		"not a source":                         "",
	} {
		if got := DraftOf(dir, stored); got != want {
			t.Errorf("DraftOf(%q) = %q, want %q", stored, got, want)
		}
	}
	if got := DraftOf("", "git+file://"+filepath.Join(dir, "site")); got != "" {
		t.Errorf("DraftOf without a drafts folder = %q", got)
	}
}

func mustSource(t *testing.T, s string) source.Source {
	t.Helper()
	src, err := source.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return src
}
