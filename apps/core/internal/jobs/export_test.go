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
