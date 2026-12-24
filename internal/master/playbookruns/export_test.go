package playbookruns

import (
	"time"

	"github.com/analitika-tech/myLab/internal/master/output"
)

// Wait waits until the runs that s executes have recorded how they ended.
func Wait(s *Service) {
	s.runs.Wait()
}

// SetNow makes s take the time from now.
func SetNow(s *Service, now func() time.Time) {
	s.now = now
}

// SetAppendHook makes the store of the runs' output run hook before it
// stores each chunk, and fail with its error.
func SetAppendHook(s *Service, hook func(c output.Chunk) error) {
	s.appendHook = hook
}

// SecretValues is secretValues, for its test of a variable that became
// plain between the check of a secret reference and its resolution.
var SecretValues = secretValues
