//go:build linux

package runner

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// procsOf finds the uid's processes that are alive: not the helper itself,
// nor a zombie, which kill(-1, SIGKILL) can't kill.
func TestLinuxProcsOf(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	pid, uid := cmd.Process.Pid, os.Getuid()
	pids, err := linuxSys{}.procsOf(uid)
	if err != nil || !slices.Contains(pids, pid) || slices.Contains(pids, os.Getpid()) {
		t.Fatalf("procsOf = %v, %v; want the child %d, and not the test's own process %d", pids, err, pid, os.Getpid())
	}

	// The child is a zombie until the test waits for it.
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); slices.Contains(pids, pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("procsOf still finds the child %d after it was killed", pid)
		}
		if pids, err = (linuxSys{}).procsOf(uid); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatal(err)
	}
	if state := statusFields(string(b))["State"]; state != "Z (zombie)" {
		t.Errorf("the child's state is %q, want a zombie", state)
	}
}

// threadStatuses reads the status of each of the process's threads.
func TestLinuxThreadStatuses(t *testing.T) {
	// Threads that last until the test ends, besides those of Go's runtime.
	const n = 3
	tids := make(chan int, n)
	done := make(chan struct{})
	defer close(done)
	for range n {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			tids <- syscall.Gettid()
			<-done
		}()
	}
	want := make([]int, 0, n)
	for range n {
		want = append(want, <-tids)
	}

	statuses, err := linuxSys{}.threadStatuses()
	if err != nil || len(statuses) == 0 {
		t.Fatalf("threadStatuses = %d statuses, %v", len(statuses), err)
	}
	uid := os.Getuid()
	var got []int
	for _, s := range statuses {
		f := statusFields(s)
		if ids, err := statusIDs(f, "Uid"); err != nil || ids[0] != uid {
			t.Errorf("a thread has the uids %v, %v; want %d", ids, err, uid)
		}
		if f["Tgid"] != fmt.Sprint(os.Getpid()) {
			t.Errorf("a thread of process %s, want %d", f["Tgid"], os.Getpid())
		}
		// A thread's Pid is its thread ID.
		tid, err := strconv.Atoi(f["Pid"])
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, tid)
	}
	for _, tid := range want {
		if !slices.Contains(got, tid) {
			t.Errorf("threadStatuses has the threads %v, not %d", got, tid)
		}
	}
	if _, err := missingCapabilities(); err != nil {
		t.Errorf("missingCapabilities = %v", err)
	}
}

// A run's process has a process group of its own, dies with the master,
// and with isolation, has the run's uid as its uid and gid, and no
// supplementary group: a nil Groups makes Go clear them. The kill helper's
// has the master's gid as its only one.
func TestLinuxAttributes(t *testing.T) {
	attr := runAttr(20001, true)
	if !attr.Setpgid || attr.Pdeathsig != syscall.SIGKILL || attr.Credential == nil ||
		attr.Credential.Uid != 20001 || attr.Credential.Gid != 20001 || attr.Credential.Groups != nil ||
		attr.Credential.NoSetGroups {
		t.Errorf("runAttr(20001, true) = %+v, with the credential %+v", attr, attr.Credential)
	}
	if attr := runAttr(20001, false); !attr.Setpgid || attr.Pdeathsig != syscall.SIGKILL || attr.Credential != nil {
		t.Errorf("runAttr(20001, false) = %+v", attr)
	}
	attr = helperAttr(20001, 10001)
	if !attr.Setpgid || attr.Pdeathsig != syscall.SIGKILL || attr.Credential == nil ||
		attr.Credential.Uid != 20001 || attr.Credential.Gid != 20001 ||
		!slices.Equal(attr.Credential.Groups, []uint32{10001}) || attr.Credential.NoSetGroups {
		t.Errorf("helperAttr(20001, 10001) = %+v, with the credential %+v", attr, attr.Credential)
	}
}
