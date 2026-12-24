//go:build !darwin && !linux

package ansible

import "errors"

// lock fails: the master installs nothing on this system.
func lock(string) (unlock func(), err error) {
	return nil, errors.New("ansible: installing needs Linux")
}

func syncDisk() {}
