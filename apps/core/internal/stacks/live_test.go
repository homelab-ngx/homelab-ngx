package stacks

import (
	"context"
	"testing"
)

// The list reads each container's state once, however many stacks there are
// and however they are linked: a view that asks about every other stack
// makes the list quadratic in systemctl calls.
func TestListReadsEachContainerStateOnce(t *testing.T) {
	t.Parallel()
	svc, fs, h := newRuntime(t)
	ctx := context.Background()
	for _, name := range []string{"media", "books"} {
		fs.set("mmmmmmm1", `{"version":7,"name":"`+name+`","nixpkgs":"nixos-unstable","routes":[{"host":"`+name+`.example.com","port":8096}]}`)
		if _, err := svc.Add(ctx, "github:o/"+name, name); err != nil {
			t.Fatal(err)
		}
	}
	fs.set("aaaaaaa1", immichManifest)
	finished(t, svc, svc.Start)
	if _, err := svc.AddLink(ctx, "immich", StackLinkAdd{Target: "media", TwoWay: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddLink(ctx, "books", StackLinkAdd{Target: "media"}); err != nil {
		t.Fatal(err)
	}
	svc.Units(ctx) // the units' own reads are cached; keep them out of the count

	before := len(h.CallsMatching("systemctl", "is-active"))
	list, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("stacks = %d, want 3", len(list))
	}
	if got := len(h.CallsMatching("systemctl", "is-active")) - before; got != 3 {
		t.Errorf("systemctl is-active ran %d times for 3 stacks, want 3", got)
	}
	// The harness's one answer serves every unit, so all three run; each
	// link shows its peer's state.
	for _, s := range list {
		if !s.Running {
			t.Errorf("%s: not running", s.Name)
		}
		for _, l := range s.Links {
			if !l.Running || l.Idle {
				t.Errorf("%s: link to %s = %+v", s.Name, l.Target, l)
			}
		}
	}
	if n := len(list[1].Links); list[1].Name != "immich" || n != 1 {
		t.Errorf("immich links = %d, want 1", n)
	}
	if n := len(list[2].Links); list[2].Name != "media" || n != 2 {
		t.Errorf("media links = %d, want 2", n)
	}
}
