package jobs

import "time"

// SetTestFault registers a fault-injection hook for tests.
func SetTestFault(s *Service, fn func(op string) error) {
	s.qMu.Lock()
	s.testFault = fn
	s.qMu.Unlock()
}

// SetTestRetryDelay configures fast retry backoff delays for tests.
func SetTestRetryDelay(s *Service, base, maxDelay time.Duration) {
	s.qMu.Lock()
	s.retryBase = base
	s.retryMax = maxDelay
	s.qMu.Unlock()
}

// SetAfterCreateCommit registers a hook called immediately after Create's
// SQLite transaction commits, before response assembly.
func SetAfterCreateCommit(s *Service, fn func(jobID int64)) {
	s.qMu.Lock()
	s.afterCreateCommit = fn
	s.qMu.Unlock()
}

// SetTestHeartbeat overrides the SSE heartbeat interval for tests.
func SetTestHeartbeat(h *HTTP, d time.Duration) {
	h.heartbeat = d
}
