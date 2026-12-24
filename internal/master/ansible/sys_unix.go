//go:build darwin || linux

package ansible

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// lock takes the lock file at the path, or fails with ErrBusy when another
// process has it, and returns what frees it. The system frees it when the
// process ends, however it ends.
func lock(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // G304: the volume's lock file.
	if err != nil {
		return nil, fmt.Errorf("ansible: %w", err)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, fmt.Errorf("ansible: lock %s: %w", path, err)
	}
	return func() { _ = f.Close() }, nil
}

// syncDisk writes what the system holds in memory to the disks.
func syncDisk() {
	unix.Sync() //nolint:errcheck,gosec // G104: only some systems return an error, which is never one.
}
