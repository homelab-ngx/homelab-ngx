package storage

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestStorageSettingsDefaultsSaveAndValidate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newHealthWorld(t)
	if got := w.svc.Settings(ctx); got != (StorageSettings{CheckEveryHours: 6, ErrorHoldHours: 24}) {
		t.Fatalf("defaults = %+v", got)
	}
	for _, bad := range []struct {
		in   StorageSettings
		want error
	}{
		{StorageSettings{CheckEveryHours: 0, ErrorHoldHours: 24}, ErrCheckEvery},
		{StorageSettings{CheckEveryHours: 25, ErrorHoldHours: 24}, ErrCheckEvery},
		{StorageSettings{CheckEveryHours: 6, ErrorHoldHours: 0}, ErrErrorHold},
		{StorageSettings{CheckEveryHours: 6, ErrorHoldHours: 721}, ErrErrorHold},
	} {
		if _, err := w.svc.SetSettings(ctx, bad.in); !errors.Is(err, bad.want) {
			t.Errorf("%+v: err = %v, want %v", bad.in, err, bad.want)
		}
	}
	next := StorageSettings{CheckEveryHours: 1, ErrorHoldHours: 168}
	if got, err := w.svc.SetSettings(ctx, next); err != nil || got != next {
		t.Fatalf("SetSettings = %+v, %v", got, err)
	}
	if got := w.svc.Settings(ctx); got != next {
		t.Fatalf("after a save = %+v", got)
	}
	if got := w.svc.checkEvery(ctx); got != time.Hour {
		t.Errorf("checkEvery = %s", got)
	}

	// A restart reads them back; a stored value out of range takes its default.
	w2 := newHealthWorld(t)
	w2.svc.UseStore(w.meta)
	if got := w2.svc.Settings(ctx); got != next {
		t.Fatalf("after a restart = %+v", got)
	}
	w.meta.m[settingsKey] = `{"check_every_hours":99,"error_hold_hours":48}`
	w3 := newHealthWorld(t)
	w3.svc.UseStore(w.meta)
	if got := w3.svc.Settings(ctx); got != (StorageSettings{CheckEveryHours: 6, ErrorHoldHours: 48}) {
		t.Fatalf("out of range stored = %+v", got)
	}
}

func TestStorageSettingsErrorHoldAppliesAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newHealthWorld(t)
	w.check(t) // the baseline
	w.set(func() { w.fsErrors = "errors_v2 (size 24):\n  journal_entry_bad   1 Tue Nov 25 10:01:02 2026\n" })
	if got := w.check(t); !slices.Equal(got, []string{"storage-errors:var/mnt/pool"}) {
		t.Fatalf("a rise: %v", got)
	}
	w.now = w.now.Add(2 * time.Hour)
	if got := w.check(t); len(got) != 1 {
		t.Fatalf("2 hours on, with the default hold: %v", got)
	}
	if _, err := w.svc.SetSettings(ctx, StorageSettings{CheckEveryHours: 6, ErrorHoldHours: 1}); err != nil {
		t.Fatal(err)
	}
	if got := w.check(t); len(got) != 0 {
		t.Fatalf("2 hours on, with a 1-hour hold: %v", got)
	}
}

func TestStorageProblemLoopWakesOnASettingsChange(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := newHealthWorld(t)
	writeMountInfo(t, w.svc.mountinfo, "55 29 0:44 / /var/mnt/pool rw,relatime - bcachefs /dev/sdb rw\n")
	done := make(chan struct{})
	go func() { w.svc.runProblems(ctx); close(done) }()
	calls := func() int {
		w.sink.mu.Lock()
		defer w.sink.mu.Unlock()
		return w.sink.calls
	}
	waitFor := func(n int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for calls() < n {
			if time.Now().After(deadline) {
				t.Fatalf("reconciles = %d, want %d", calls(), n)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor(1) // the first check, then a 6-hour wait
	if _, err := w.svc.SetSettings(ctx, StorageSettings{CheckEveryHours: 12, ErrorHoldHours: 24}); err != nil {
		t.Fatal(err)
	}
	waitFor(2)
	cancel()
	<-done
}
