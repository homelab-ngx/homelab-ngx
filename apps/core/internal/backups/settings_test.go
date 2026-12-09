package backups

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)

	got, err := h.svc.Settings(ctx)
	if err != nil || got != DefaultSettings() {
		t.Fatalf("defaults = %+v, %v", got, err)
	}
	for _, bad := range []BackupSettings{
		{Priority: "high", WarnUncovered: true, TimeLimitHours: 72},
		{Priority: PriorityLow, TimeLimitHours: -1},
		{Priority: PriorityLow, TimeLimitHours: maxTimeLimitHours + 1},
	} {
		var inv *InvalidError
		if _, err := h.svc.SetSettings(ctx, bad); !errors.As(err, &inv) {
			t.Errorf("SetSettings(%+v) = %v, want invalid", bad, err)
		}
	}
	want := BackupSettings{Priority: PriorityNormal, WarnUncovered: false, TimeLimitHours: 0}
	if _, err := h.svc.SetSettings(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got, err := h.svc.Settings(ctx); err != nil || got != want {
		t.Fatalf("saved = %+v, %v", got, err)
	}
}

// The priority and the time limit reach the unit; KillMode=mixed stays.
func TestSettingsUnitProperties(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	h.setState(succeed)
	b := h.backup("Nightly")

	h.run(b.Id)
	if _, err := h.svc.SetSettings(ctx, BackupSettings{Priority: PriorityNormal, TimeLimitHours: 0}); err != nil {
		t.Fatal(err)
	}
	h.run(b.Id)
	if _, err := h.svc.SetSettings(ctx, BackupSettings{Priority: PriorityLow, TimeLimitHours: 240}); err != nil {
		t.Fatal(err)
	}
	h.run(b.Id)

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.launches) != 3 {
		t.Fatalf("launches = %d", len(h.launches))
	}
	for i, tc := range []struct{ want, not []string }{
		{
			want: []string{"Nice=10", "IOSchedulingClass=idle", "CPUWeight=20", "IOWeight=20", "RuntimeMaxSec=72h", "KillMode=mixed"},
			not:  []string{"Nice=0", "RuntimeMaxSec=infinity"},
		},
		{
			want: []string{"Nice=0", "IOSchedulingClass=best-effort", "CPUWeight=100", "IOWeight=100", "RuntimeMaxSec=infinity", "KillMode=mixed"},
			not:  []string{"Nice=10", "IOSchedulingClass=idle", "RuntimeMaxSec=72h"},
		},
		{
			want: []string{"Nice=10", "IOSchedulingClass=idle", "RuntimeMaxSec=240h", "KillMode=mixed"},
			not:  []string{"RuntimeMaxSec=72h"},
		},
	} {
		args := h.launches[i].Args
		for _, w := range tc.want {
			if !slices.Contains(args, w) {
				t.Errorf("launch %d lacks %s: %v", i, w, args)
			}
		}
		for _, n := range tc.not {
			if slices.Contains(args, n) {
				t.Errorf("launch %d has %s: %v", i, n, args)
			}
		}
	}
}

// With the warning off, coverage says so and a new folder sends nothing.
func TestSettingsWarnUncovered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHarness(t)
	titles := h.withNotifier()
	stackFixture(h)

	cov, err := h.svc.Coverage(ctx)
	if err != nil || !cov.Warn {
		t.Fatalf("coverage warn = %v, %v; want true by default", cov.Warn, err)
	}
	if _, err := h.svc.SetSettings(ctx, BackupSettings{Priority: PriorityLow, TimeLimitHours: 72}); err != nil {
		t.Fatal(err)
	}
	cov, err = h.svc.Coverage(ctx)
	if err != nil || cov.Warn || cov.Uncovered == 0 {
		t.Fatalf("coverage = warn %v, uncovered %d, %v; want no warning and the count kept", cov.Warn, cov.Uncovered, err)
	}
	h.svc.FoldersAdded(ctx, "immich", []string{"UPLOAD_DIR"})
	if got := titles(); len(got) != 0 {
		t.Fatalf("notified with the warning off: %v", got)
	}
}
