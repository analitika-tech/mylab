//go:build unix

package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeSys is a kill helper's system, which records what the helper asks of
// it, and never drops a privilege, nor signals a process.
type fakeSys struct {
	dropErr   error
	statuses  []string
	statusErr error
	killErr   error
	// procs are what procsOf returns, a call each: the last one repeats.
	procs    [][]int
	procsErr error
	// owners are the uids that own files, by their names: the others are
	// the test's.
	owners map[string]int
	temp   []string

	calls []string
}

func (s *fakeSys) dropPrivileges() error {
	s.calls = append(s.calls, "drop")
	return s.dropErr
}

func (s *fakeSys) threadStatuses() ([]string, error) {
	s.calls = append(s.calls, "statuses")
	return s.statuses, s.statusErr
}

func (s *fakeSys) kill(pid int, sig syscall.Signal) error {
	s.calls = append(s.calls, fmt.Sprintf("kill %d %d", pid, sig))
	return s.killErr
}

func (s *fakeSys) procsOf(uid int) ([]int, error) {
	s.calls = append(s.calls, fmt.Sprintf("procs %d", uid))
	if s.procsErr != nil {
		return nil, s.procsErr
	}
	if len(s.procs) == 0 {
		return nil, nil
	}
	pids := s.procs[0]
	if len(s.procs) > 1 {
		s.procs = s.procs[1:]
	}
	return pids, nil
}

func (s *fakeSys) sleep(d time.Duration) {
	s.calls = append(s.calls, "sleep "+d.String())
}

func (s *fakeSys) ownerOf(fi fs.FileInfo) (int, bool) {
	if uid, ok := s.owners[fi.Name()]; ok {
		return uid, true
	}
	return ownerOf(fi)
}

func (s *fakeSys) tempDirs() []string {
	return s.temp
}

// helperStatus is a /proc status of a kill helper's thread, as uid 20001
// after it dropped its privileges.
var helperStatus = withField("Name", "Name:\tmylab-master")

// The environment of a kill helper, which the runner passes it.
func helperEnv(runsDir string) func(string) (string, bool) {
	env := map[string]string{"MYLAB_RUNS_DIR": runsDir, "MYLAB_RUNNER_UIDS": "20001-20002"}
	return func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
}

// helperWorkspace returns a runs dir in which uid 20001, as fakeSys tells,
// owns the workspace of testRunID, which a run left with files that it made
// hard to remove.
func helperWorkspace(t *testing.T) (runsDir, ws string, sys *fakeSys) {
	t.Helper()
	runsDir = tempDir(t)
	ws = filepath.Join(runsDir, testRunID)
	if err := os.Mkdir(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"tmp", "keys"} {
		if err := os.Mkdir(filepath.Join(ws, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := lockDir(filepath.Join(ws, "tmp", "locked")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "keys", "key"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	// The run took its own permissions away.
	if err := os.Chmod(ws, 0); err != nil {
		t.Fatal(err)
	}
	return runsDir, ws, &fakeSys{statuses: []string{helperStatus, helperStatus}, owners: map[string]int{testRunID: 20001}}
}

// The kill helper drops its privileges first, checks them, kills the uid's
// processes until none is left, and deletes the workspace's content, and
// the uid's files in the temporary directories.
func TestKillUID(t *testing.T) {
	runsDir, ws, sys := helperWorkspace(t)
	sys.procs = [][]int{{100, 101}, {101}, nil}

	// Two temporary directories, and one that doesn't exist.
	tmp, shm := tempDir(t), tempDir(t)
	sys.temp = []string{tmp, filepath.Join(t.TempDir(), "missing"), shm}
	for _, name := range []string{"uid-file", "other-file"} {
		if err := os.WriteFile(filepath.Join(tmp, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := lockDir(filepath.Join(shm, "uid-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tmp, filepath.Join(shm, "uid-link")); err != nil {
		t.Fatal(err)
	}
	sys.owners["uid-file"], sys.owners["uid-dir"], sys.owners["uid-link"] = 20001, 20001, 20001
	sys.owners["other-file"] = 20002

	if err := killUID(sys, helperEnv(runsDir), ws); err != nil {
		t.Fatalf("killUID = %v", err)
	}
	want := "drop statuses kill -1 9 procs 20001 sleep 100ms kill -1 9 procs 20001 sleep 100ms kill -1 9 procs 20001"
	if got := strings.Join(sys.calls, " "); got != want {
		t.Errorf("the helper asked %q, want %q", got, want)
	}
	// The workspace is empty, and the master's to remove.
	if entries, err := os.ReadDir(ws); err != nil || len(entries) > 0 {
		t.Errorf("the workspace has %v, %v; want nothing", entries, err)
	}
	if err := os.Remove(ws); err != nil {
		t.Error(err)
	}
	for dir, want := range map[string]string{tmp: "other-file", shm: ""} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if got := strings.Join(names, " "); got != want {
			t.Errorf("%s has %q, want %q", dir, got, want)
		}
	}
	// The symbolic link went, not what it points to.
	if _, err := os.Stat(filepath.Join(tmp, "other-file")); err != nil {
		t.Error(err)
	}
}

// kill(-1, SIGKILL) fails with ESRCH when the container has no process
// left but init and the helper: the uid has none, which is no error.
func TestKillUIDNoProcessLeft(t *testing.T) {
	runsDir, ws, sys := helperWorkspace(t)
	sys.killErr = syscall.ESRCH
	if err := killUID(sys, helperEnv(runsDir), ws); err != nil {
		t.Fatalf("killUID = %v", err)
	}
	if got, want := strings.Join(sys.calls, " "), "drop statuses kill -1 9 procs 20001"; got != want {
		t.Errorf("the helper asked %q, want %q", got, want)
	}
	if entries, err := os.ReadDir(ws); err != nil || len(entries) > 0 {
		t.Errorf("the workspace has %v, %v; want nothing", entries, err)
	}
}

// The kill helper refuses to go on, before it signals anything, with a
// privilege left, as uid 0, or as a uid that isn't a run uid.
func TestKillUIDRefuses(t *testing.T) {
	tests := []struct {
		name     string
		statuses []string
		want     string
	}{
		{"an effective capability", []string{withField("CapEff", "CapEff:\t0000000000000020")},
			"refuses to run with a capability: CapEff is 0000000000000020 after the helper cleared it"},
		{"a permitted capability", []string{withField("CapPrm", "CapPrm:\t00000000000000c0")}, "CapPrm is 00000000000000c0"},
		{"an inheritable capability", []string{withField("CapInh", "CapInh:\t0000000000000001")}, "CapInh is"},
		{"an ambient capability", []string{withField("CapAmb", "CapAmb:\t0000000000000080")}, "CapAmb is"},
		{"a capability on another thread", []string{helperStatus, withField("CapEff", "CapEff:\t0000000000000080")}, "CapEff is"},
		{"no CapPrm", []string{withField("CapPrm", "")}, "invalid status: no CapPrm field"},
		{"uid 0", []string{uidStatus(0)}, "refuses to run as uid 0, root"},
		{"a uid that isn't a run uid", []string{uidStatus(10001)}, "refuses to run as uid 10001, which MYLAB_RUNNER_UIDS doesn't list"},
		{"threads of two uids", []string{helperStatus, uidStatus(20002)}, "refuses to run with uids [20002 20002 20002 20002]"},
		{"a saved uid of root", []string{withField("Uid", "Uid:\t20001\t20001\t0\t20001")}, "refuses to run with uids [20001 20001 0 20001]"},
		{"another effective uid", []string{withField("Uid", "Uid:\t20001\t20002\t20001\t20001")}, "refuses to run with uids"},
		{"another filesystem uid", []string{withField("Uid", "Uid:\t20001\t20001\t20001\t0")}, "refuses to run with uids"},
		{"the master's gid", []string{withField("Gid", "Gid:\t20001\t10001\t20001\t20001")}, "gids [20001 10001 20001 20001]"},
		{"supplementary groups", []string{withField("Groups", "Groups:\t10001 ")}, "refuses to run with the supplementary groups 10001"},
		{"no Groups field", []string{withField("Groups", "")}, "invalid thread status: no Groups field"},
		{"no Gid field", []string{withField("Gid", "")}, `invalid status: invalid Gid field ""`},
		{"no thread", nil, "read the threads' status: no thread"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runsDir, ws, sys := helperWorkspace(t)
			sys.statuses = tt.statuses
			err := killUID(sys, helperEnv(runsDir), ws)
			if err == nil || !strings.HasPrefix(err.Error(), "kill-uid: ") || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("killUID = %v, want an error with %q", err, tt.want)
			}
			if got := strings.Join(sys.calls, " "); got != "drop statuses" {
				t.Errorf("the helper asked %q, want it to stop after its status", got)
			}
		})
	}
}

// uidStatus returns helperStatus with uid as each uid and gid.
func uidStatus(uid int) string {
	ids := fmt.Sprintf("\t%d\t%d\t%d\t%d", uid, uid, uid, uid)
	s := strings.Replace(helperStatus, "Uid:\t20001\t20001\t20001\t20001", "Uid:"+ids, 1)
	return strings.Replace(s, "Gid:\t20001\t20001\t20001\t20001", "Gid:"+ids, 1)
}

// The kill helper fails, and stops, at the step that fails.
func TestKillUIDFails(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, sys *fakeSys, env map[string]string, ws *string)
		want   string
		// calls are what the helper asked, up to the step that failed.
		calls string
	}{
		{"drop", func(_ *testing.T, sys *fakeSys, _ map[string]string, _ *string) { sys.dropErr = syscall.EPERM },
			"kill-uid: drop privileges: operation not permitted", "drop"},
		{"status", func(_ *testing.T, sys *fakeSys, _ map[string]string, _ *string) {
			sys.statusErr = errors.New("no /proc")
		},
			"kill-uid: read the threads' status: no /proc", "drop statuses"},
		{"MYLAB_RUNNER_UIDS", func(_ *testing.T, _ *fakeSys, env map[string]string, _ *string) { env["MYLAB_RUNNER_UIDS"] = "0" },
			"kill-uid: invalid configuration:\n  - MYLAB_RUNNER_UIDS: ", "drop"},
		{"MYLAB_RUNS_DIR", func(_ *testing.T, _ *fakeSys, env map[string]string, _ *string) { env["MYLAB_RUNS_DIR"] = "runs" },
			"kill-uid: invalid configuration:\n  - MYLAB_RUNS_DIR: invalid path \"runs\"", "drop"},
		{"a workspace outside the runs dir", func(_ *testing.T, _ *fakeSys, _ map[string]string, ws *string) {
			*ws = filepath.Join("/var/lib/mylab", testRunID)
		}, `isn't a workspace in MYLAB_RUNS_DIR`, "drop statuses"},
		{"the runs dir", func(_ *testing.T, _ *fakeSys, env map[string]string, ws *string) { *ws = env["MYLAB_RUNS_DIR"] },
			"isn't a workspace in MYLAB_RUNS_DIR", "drop statuses"},
		{"a workspace that isn't a run's", func(_ *testing.T, _ *fakeSys, env map[string]string, ws *string) {
			*ws = filepath.Join(env["MYLAB_RUNS_DIR"], "x")
		}, "isn't a workspace in MYLAB_RUNS_DIR", "drop statuses"},
		{"a workspace path that isn't clean", func(_ *testing.T, _ *fakeSys, env map[string]string, ws *string) {
			*ws = env["MYLAB_RUNS_DIR"] + "/x/../" + testRunID
		}, "isn't a workspace in MYLAB_RUNS_DIR", "drop statuses"},
		{"kill", func(_ *testing.T, sys *fakeSys, _ map[string]string, _ *string) { sys.killErr = syscall.EPERM },
			"kill-uid: kill(-1, SIGKILL): operation not permitted", "drop statuses kill -1 9"},
		{"procs", func(_ *testing.T, sys *fakeSys, _ map[string]string, _ *string) {
			sys.procsErr = errors.New("no /proc")
		},
			"kill-uid: find uid 20001's processes: no /proc", "drop statuses kill -1 9 procs 20001"},
		{"a process that never dies", func(_ *testing.T, sys *fakeSys, _ map[string]string, _ *string) { sys.procs = [][]int{{100}} },
			"kill-uid: uid 20001 still has processes after 50 rounds of kill(-1, SIGKILL): [100]",
			"drop statuses " + strings.Repeat("kill -1 9 procs 20001 sleep 100ms ", killRounds-1) + "kill -1 9 procs 20001"},
		{"a workspace of another uid", func(_ *testing.T, sys *fakeSys, _ map[string]string, _ *string) { sys.owners[testRunID] = 20002 },
			"isn't a directory of uid 20001", "drop statuses kill -1 9 procs 20001"},
		{"a missing workspace", func(_ *testing.T, _ *fakeSys, env map[string]string, ws *string) {
			*ws = filepath.Join(env["MYLAB_RUNS_DIR"], "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8e")
		}, "kill-uid: delete the workspace's content: lstat ", "drop statuses kill -1 9 procs 20001"},
		{"a workspace that's a symbolic link", func(t *testing.T, sys *fakeSys, env map[string]string, ws *string) {
			// The uid's own link, to its workspace.
			*ws = filepath.Join(env["MYLAB_RUNS_DIR"], "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8e")
			if err := os.Symlink(filepath.Join(env["MYLAB_RUNS_DIR"], testRunID), *ws); err != nil {
				t.Fatal(err)
			}
			sys.owners[filepath.Base(*ws)] = 20001
		}, "isn't a directory of uid 20001", "drop statuses kill -1 9 procs 20001"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runsDir, ws, sys := helperWorkspace(t)
			env := map[string]string{"MYLAB_RUNS_DIR": runsDir, "MYLAB_RUNNER_UIDS": "20001-20002"}
			tt.change(t, sys, env, &ws)
			lookup := func(name string) (string, bool) {
				v, ok := env[name]
				return v, ok
			}
			err := killUID(sys, lookup, ws)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("killUID = %v, want an error with %q", err, tt.want)
			}
			if got := strings.Join(sys.calls, " "); got != strings.TrimSpace(tt.calls) {
				t.Errorf("the helper asked %q, want %q", got, tt.calls)
			}
		})
	}
}

// A temporary directory that can't be listed fails the helper, which still
// cleans up the others.
func TestKillUIDUnreadableTempDir(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root lists any directory")
	}
	runsDir, ws, sys := helperWorkspace(t)
	locked, tmp := t.TempDir(), t.TempDir()
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // G302: a directory.
	if err := os.WriteFile(filepath.Join(tmp, "uid-file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sys.temp = []string{locked, tmp}
	sys.owners["uid-file"] = 20001
	err := killUID(sys, helperEnv(runsDir), ws)
	if err == nil || !strings.Contains(err.Error(), "kill-uid: delete uid 20001's files in the temporary directories: ") ||
		!errors.Is(err, fs.ErrPermission) {
		t.Errorf("killUID = %v, want an error about %s", err, locked)
	}
	if _, err := os.Lstat(filepath.Join(tmp, "uid-file")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the uid's file in %s is still there: %v", tmp, err)
	}
}
