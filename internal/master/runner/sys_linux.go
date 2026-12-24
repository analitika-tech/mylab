//go:build linux

package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

// helperSystem is the system that the kill helper runs on.
var helperSystem helperSys = linuxSys{}

// tempDirs are the directories of the image that any uid may write to. The
// kill helper deletes what the run's uid has in them.
var tempDirs = []string{"/tmp", "/var/tmp", "/run/lock", "/dev/shm", "/dev/mqueue"}

// missingCapabilities returns the names of the capabilities of
// isolationCaps that the master's effective set lacks.
func missingCapabilities() ([]string, error) {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return nil, err
	}
	eff, err := statusCaps(statusFields(string(b)), "CapEff")
	if err != nil {
		return nil, err
	}
	return missingCaps(eff), nil
}

// id32 returns a uid or gid as the kernel takes it. The runner's are from 0
// to 2^31-1 (config.parseRunnerUIDs, os.Getgid).
func id32(id int) uint32 {
	return uint32(id) //nolint:gosec // G115: see above.
}

// runAttr returns the attributes of a run's process: a process group of its
// own, SIGKILL when the master's thread that started it dies, which Go
// never ends while the master runs, and with isolation, the run's uid as
// its uid and gid, and no supplementary group.
func runAttr(uid int, isolate bool) *syscall.SysProcAttr {
	attr := &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if isolate {
		attr.Credential = &syscall.Credential{Uid: id32(uid), Gid: id32(uid)}
	}
	return attr
}

// helperAttr returns the attributes of the kill helper's process: the
// run's uid as its uid and gid, the master's gid as its only supplementary
// group, and a process group of its own. Executing the master's binary
// resets the parent-death signal, as for any binary with file
// capabilities.
func helperAttr(uid, gid int) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: id32(uid), Gid: id32(uid), Groups: []uint32{id32(gid)}},
		Setpgid:    true,
		Pdeathsig:  syscall.SIGKILL,
	}
}

// The ABI of capset(2) and prctl(2) (linux/capability.h, linux/prctl.h).
const (
	linuxCapabilityVersion3 = 0x20080522
	prCapAmbient            = 47
	prCapAmbientClearAll    = 4
)

// capHeader and capData are capset(2)'s structures. Version 3 takes two
// capData, for the capabilities 0 to 31 and 32 to 63.
type capHeader struct {
	version uint32
	pid     int32
}

type capData struct {
	// The helper clears every set, so it never sets a field: capset(2)
	// reads them.
	effective, permitted, inheritable uint32 //nolint:unused // See above.
}

// linuxSys is the kill helper's system on Linux.
type linuxSys struct{}

// dropPrivileges drops the supplementary groups, and clears the ambient,
// effective, permitted and inheritable capability sets, of every thread.
// AllThreadsSyscall fails when cgo is on, which the master's builds turn
// off.
func (linuxSys) dropPrivileges() error {
	// Setgroups changes every thread's groups.
	if err := syscall.Setgroups(nil); err != nil {
		return fmt.Errorf("setgroups: %w", err)
	}
	if _, _, errno := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, prCapAmbient, prCapAmbientClearAll, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("prctl(PR_CAP_AMBIENT_CLEAR_ALL): %w", errno)
	}
	// pid 0 is the calling thread: AllThreadsSyscall makes each thread
	// clear its own sets.
	header := capHeader{version: linuxCapabilityVersion3}
	var data [2]capData
	if _, _, errno := syscall.AllThreadsSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&header)), uintptr(unsafe.Pointer(&data)), 0); errno != 0 { //nolint:gosec // G103: capset takes pointers to its structures, which AllThreadsSyscall keeps alive.
		return fmt.Errorf("capset: %w", errno)
	}
	return nil
}

func (linuxSys) threadStatuses() ([]string, error) {
	const dir = "/proc/self/task"
	tasks, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	statuses := make([]string, 0, len(tasks))
	for _, t := range tasks {
		b, err := os.ReadFile(filepath.Join(dir, t.Name(), "status")) //nolint:gosec // G304: a thread's status.
		if errors.Is(err, fs.ErrNotExist) {
			continue // the thread ended
		}
		if err != nil {
			return nil, err
		}
		statuses = append(statuses, string(b))
	}
	return statuses, nil
}

func (linuxSys) kill(pid int, sig syscall.Signal) error {
	return syscall.Kill(pid, sig)
}

func (linuxSys) procsOf(uid int) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	self := os.Getpid()
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "status")) //nolint:gosec // G304: a process's status.
		switch {
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH):
			continue // the process ended
		case err != nil:
			return nil, err
		}
		alive, err := signalledBy(string(b), uid)
		if err != nil {
			return nil, fmt.Errorf("/proc/%d/status: %w", pid, err)
		}
		if alive {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func (linuxSys) sleep(d time.Duration) {
	time.Sleep(d)
}

func (linuxSys) ownerOf(fi fs.FileInfo) (int, bool) {
	return ownerOf(fi)
}

func (linuxSys) tempDirs() []string {
	return tempDirs
}
