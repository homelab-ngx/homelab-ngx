// Package jobstest gives tests the real job queue on their temporary store,
// so a feature runs its operations in a test the way the daemon does.
package jobstest

import (
	"context"
	"log/slog"
	"sync"
	"testing"

	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/store"
)

type queue struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// running holds the queue of every running *jobs.Service.
var running sync.Map

// New returns a queue on st that isn't running, for a test that registers
// handlers or leaves jobs behind before the queue starts.
func New(t testing.TB, st *store.Store) *jobs.Service {
	t.Helper()
	return jobs.New(st, slog.New(slog.DiscardHandler))
}

// Run runs j until Stop or the end of the test.
func Run(t testing.TB, j *jobs.Service) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := j.Run(ctx); err != nil {
			t.Errorf("jobstest: run the queue: %v", err)
		}
	}()
	running.Store(j, queue{cancel, done})
	t.Cleanup(func() { Stop(j) })
}

// Start returns a running queue on st.
func Start(t testing.TB, st *store.Store) *jobs.Service {
	t.Helper()
	j := New(t, st)
	Run(t, j)
	return j
}

// Stop stops a queue that Run or Start started, the way a daemon that shuts
// down does: running jobs see their context end and stay Running in the store.
func Stop(j *jobs.Service) { Interrupt(j)() }

// Interrupt tells the queue to stop, like Stop, and returns a function that
// waits until its running jobs have returned.
func Interrupt(j *jobs.Service) (wait func()) {
	r, ok := running.LoadAndDelete(j)
	if !ok {
		return func() {}
	}
	q := r.(queue)
	q.cancel()
	return func() { <-q.done }
}
