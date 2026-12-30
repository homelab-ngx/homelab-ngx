package backups

import (
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/jobs/jobstest"
)

// useJobs moves s to the queue j and stops its old one, the way a daemon that
// starts again has a new queue on the same store.
func (s *Service) useJobs(j *jobs.Service) {
	jobstest.Stop(s.jobs)
	s.jobs = j
	s.registerJobHandlers()
}
