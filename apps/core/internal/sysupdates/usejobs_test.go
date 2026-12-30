package sysupdates

import (
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/jobs/jobstest"
)

// useJobs moves m to the queue j and stops its old one, the way a daemon that
// starts again has a new queue on the same store.
func (m *Module) useJobs(j *jobs.Service) {
	jobstest.Stop(m.jobs)
	m.jobs = j
	m.registerJobHandlers()
}

// waitStarts waits until the queue has started n units and returns the calls:
// a deploy is answered before its unit runs when the queue is slow.
func waitStarts(t *testing.T, f *cmdrunnertest.Fake, n int) []cmdrunner.Cmd {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		calls := f.CallsMatching("systemd-run")
		if len(calls) >= n || time.Now().After(deadline) {
			return calls
		}
		time.Sleep(time.Millisecond)
	}
}
