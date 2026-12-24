package kubeconnect

import "time"

// SetTerminatingPoll makes Apply look at a terminating namespace every d,
// and returns how to undo it.
func SetTerminatingPoll(d time.Duration) func() {
	old := terminatingPoll
	terminatingPoll = d
	return func() { terminatingPoll = old }
}
