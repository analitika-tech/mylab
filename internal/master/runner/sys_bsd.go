//go:build unix && !linux

package runner

import "syscall"

// missingCapabilities returns every capability of isolationCaps: only
// Linux has them, so runs execute without isolation, which only
// development allows.
func missingCapabilities() ([]string, error) {
	return missingCaps(0), nil
}

// runAttr returns the attributes of a run's process: a process group of its
// own. Runs never execute isolated here.
func runAttr(int, bool) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// helperAttr returns nil: the kill helper never runs here.
func helperAttr(int, int) *syscall.SysProcAttr {
	return nil
}
