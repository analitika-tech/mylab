//go:build !unix

package runner

import (
	"errors"
	"io/fs"
	"syscall"
)

// errUnsupported is why runs can't execute outside Unix: the runner needs
// process groups and signals.
var errUnsupported = errors.New("playbook runs need Linux, or another Unix in development")

func missingCapabilities() ([]string, error) {
	return nil, errUnsupported
}

func runAttr(int, bool) *syscall.SysProcAttr {
	return nil
}

func helperAttr(int, int) *syscall.SysProcAttr {
	return nil
}

func ownerOf(fs.FileInfo) (int, bool) {
	return 0, false
}

func signalGroup(int, syscall.Signal) error {
	return errUnsupported
}
