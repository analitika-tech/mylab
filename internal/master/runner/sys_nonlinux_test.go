//go:build !linux

package runner

import (
	"errors"
	"testing"
)

// The kill helper refuses to run outside Linux, before anything else.
func TestKillUIDUnsupported(t *testing.T) {
	err := KillUID("/var/lib/mylab-runs/"+testRunID, func(string) (string, bool) { return "", false })
	if !errors.Is(err, errHelperUnsupported) || err.Error() != "kill-uid: drop privileges: the kill helper runs on Linux only" {
		t.Errorf("KillUID = %v, want errHelperUnsupported", err)
	}
}
