//go:build !linux

package runner

import (
	"errors"
	"io/fs"
	"syscall"
	"time"
)

// helperSystem is the system that the kill helper runs on: none outside
// Linux, where runs never execute isolated.
var helperSystem helperSys = unsupportedSys{}

// errHelperUnsupported is the kill helper's error where it can't run.
var errHelperUnsupported = errors.New("the kill helper runs on Linux only")

// unsupportedSys fails the kill helper at its first step.
type unsupportedSys struct{}

func (unsupportedSys) dropPrivileges() error             { return errHelperUnsupported }
func (unsupportedSys) threadStatuses() ([]string, error) { return nil, errHelperUnsupported }
func (unsupportedSys) kill(int, syscall.Signal) error    { return errHelperUnsupported }
func (unsupportedSys) procsOf(int) ([]int, error)        { return nil, errHelperUnsupported }
func (unsupportedSys) sleep(time.Duration)               {}
func (unsupportedSys) ownerOf(fs.FileInfo) (int, bool)   { return 0, false }
func (unsupportedSys) tempDirs() []string                { return nil }
