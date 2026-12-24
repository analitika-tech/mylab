package orchestrator

import "time"

// SetQueryTimeout shortens the queries' timeout, for a test.
func SetQueryTimeout(s *Swarm, d time.Duration) {
	s.queryTimeout = d
}

// SetNow sets the clock of the queries' sharing, for a test.
func SetNow(s *Swarm, now func() time.Time) {
	s.now = now
}
