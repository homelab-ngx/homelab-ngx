package backups

import (
	"context"
	"strings"
	"testing"
)

func TestCoreBackupUsesStackVarsResolver(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.svc.cfg.StackVars = func(context.Context) ([]StackVarsLocation, error) {
		return []StackVarsLocation{
			{Stack: "legacy", BaseDir: h.svc.cfg.StacksDir, RelFile: "/legacy/variables.age", Exists: true},
			{Stack: "immich", BaseDir: "/cache/appdata", RelFile: "/immich/variables.age", Exists: true},
			{Stack: "novars", BaseDir: "/cache/appdata", RelFile: "/novars/variables.age", Exists: false},
			{Stack: "waiting", UnavailableArray: "Cache 2", UnavailablePath: "/cache2/appdata"},
		}, nil
	}
	d := h.dest(s3Input("Bucket"))
	b, err := h.svc.Create(ctx, BackupInput{
		Name: "Core", Schedule: "0 4 * * *", DestinationIds: []int64{d.Id},
		Sources: []SourceInput{{Kind: SourceCore}},
	})
	if err != nil {
		t.Fatal(err)
	}
	row, err := h.svc.backupRow(ctx, b.Id)
	if err != nil {
		t.Fatal(err)
	}
	p, err := h.svc.buildPlan(ctx, row)
	if err != nil {
		t.Fatal(err)
	}

	var foundVar, foundCache, foundFail bool
	for _, f := range p.spec.Folders {
		switch f.Path {
		case h.svc.cfg.StacksDir:
			foundVar = true
			for _, file := range f.Files {
				if file == "/*/variables.age" {
					t.Errorf("wildcard /*/variables.age should not be used when StackVars is set (would match .old)")
				}
			}
			if !strings.Contains(strings.Join(f.Files, ","), "/legacy/variables.age") {
				t.Errorf("StacksDir files = %v, want /legacy/variables.age", f.Files)
			}
		case "/cache/appdata":
			foundCache = true
			if len(f.Files) != 1 || f.Files[0] != "/immich/variables.age" {
				t.Errorf("cache appdata files = %v, want [/immich/variables.age]", f.Files)
			}
		case "/cache2/appdata":
			foundFail = true
			if !strings.Contains(f.Fail, "Cache 2") || !strings.Contains(f.Fail, "waiting") {
				t.Errorf("unavailable folder fail = %q, want mention of Cache 2 and waiting", f.Fail)
			}
		}
	}
	if !foundVar || !foundCache || !foundFail {
		t.Errorf("foundVar=%v foundCache=%v foundFail=%v; folders=%+v", foundVar, foundCache, foundFail, p.spec.Folders)
	}
}
