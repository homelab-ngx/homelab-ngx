package sysupdates

import (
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
