//go:build isolation && linux

package runner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/ansible"
	"github.com/analitika-tech/myLab/internal/master/ansible/ansibletest"
	"github.com/analitika-tech/myLab/internal/master/builtins"
	"github.com/analitika-tech/myLab/internal/master/extravars"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/playbooks"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// The isolation test runs playbooks through the runner as the master runs
// them, in the master's image: as mylab, uid 10001, from a binary with the
// master's owner, mode and file capabilities, in a container that has the
// four capabilities of the compose rules and no others (DESIGN §6.7). The
// image's isolation-test stage holds it, and "make test-isolation" and the
// CI job isolation run it:
//
//	docker run --rm --init --user 10001:10001 --cap-drop ALL --cap-add CHOWN \
//	  --cap-add KILL --cap-add SETGID --cap-add SETUID mylab-platform:isolation-test
//
// The test binary is the kill helper too, which the runner runs as
// /proc/self/exe, and TestMain makes of it.

// The image's directories and binaries.
const (
	isoDataDir   = "/var/lib/mylab"
	isoRunsDir   = "/var/lib/mylab-runs"
	masterBinary = "/usr/local/bin/mylab-master"
	testBinary   = "/usr/local/bin/runner-isolation.test"
)

// isoUIDs are run uids of the image, which has entries for 20001 to 20004.
var isoUIDs = []int{20001, 20002, 20003}

// requireImage fails the test unless it runs as the isolation-test stage
// runs it.
func requireImage(t *testing.T) {
	t.Helper()
	missing, err := missingCapabilities()
	if os.Getuid() != 10001 || os.Getgid() != 10001 || err != nil || len(missing) > 0 {
		t.Fatalf("the isolation test runs in the isolation-test stage of build/master.Dockerfile, as uid 10001 with "+
			"the master's capabilities: run make test-isolation (uid %d, gid %d, missing capabilities %v, %v)",
			os.Getuid(), os.Getgid(), missing, err)
	}
}

// isoRunner returns a started runner of the image's runs dir, as the
// master's, which isolates runs, with its log. It stops when the test ends.
func isoRunner(t *testing.T, uids []int) (*Runner, *logs) {
	t.Helper()
	requireImage(t)
	l, log := newLogs()
	r := New(Config{RunsDir: isoRunsDir, UIDs: uids, MaxDuration: 5 * time.Minute}, log)
	t.Cleanup(func() {
		if err := r.Stop(context.Background()); err != nil {
			t.Error(err)
		}
		t.Logf("the runner's log:\n%s", l)
	})
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if lines := l.find(t, "INFO", "playbook runner ready"); len(lines) != 1 || lines[0]["isolated"] != true {
		t.Fatalf("the runner doesn't run isolated; its log:\n%s", l)
	}
	return r, l
}

// isoPlay is the start of the tests' playbooks: a play whose tasks run on
// the master.
const isoPlay = `- name: Isolation
  hosts: all
  connection: local
  gather_facts: false
  vars:
    # Not ~deploy/.ansible/tmp, of the inventory's user, who doesn't exist.
    ansible_remote_tmp: "{{ playbook_dir }}/tmp/remote"
  tasks:
`

// isoJob returns the job of a new run on one server, local-1, whose
// playbook is isoPlay with tasks.
func isoJob(t *testing.T, tasks string) Job {
	t.Helper()
	job := testJob(t, isoPlay+tasks)
	job.RunID = ids.New()
	job.Targets[0].Name = "local-1"
	return job
}

// isoRun runs job with ctx, logs its output, and checks that the run left
// nothing.
func isoRun(ctx context.Context, t *testing.T, r *Runner, job Job, uids []int) (Result, string) {
	t.Helper()
	w := newWatcher("")
	res := r.Run(ctx, job, w)
	out := w.String()
	t.Logf("the run's output:\n%s", out)
	checkGone(t, job, uids)
	return res, out
}

// checkGone checks that job's run, which ended, left no process of any uid
// of uids, and no workspace.
func checkGone(t *testing.T, job Job, uids []int) {
	t.Helper()
	for _, uid := range uids {
		if pids, err := (linuxSys{}).procsOf(uid); err != nil || len(pids) > 0 {
			t.Errorf("uid %d has the processes %v after the run (%v)", uid, pids, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(isoRunsDir, job.RunID)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the run's workspace is still there: %v", err)
	}
}

// markers returns what the playbook's debug tasks print as "ISOLATION
// name=value", by name.
func markers(t *testing.T, out string) map[string]string {
	t.Helper()
	m := make(map[string]string)
	for line := range strings.Lines(out) {
		q, ok := strings.CutPrefix(strings.TrimSpace(line), `"msg": `)
		if !ok {
			continue
		}
		var msg string
		if err := json.Unmarshal([]byte(q), &msg); err != nil {
			t.Fatalf("can't read the output's line %q: %v", line, err)
		}
		if kv, ok := strings.CutPrefix(msg, "ISOLATION "); ok {
			name, value, _ := strings.Cut(kv, "=")
			m[name] = value
		}
	}
	return m
}

// denied is a task that fails unless its shell command does, with "Permission
// denied".
func denied(name, command string) string {
	return fmt.Sprintf(`    - name: %s
      ansible.builtin.shell: %s
      register: r
      failed_when: r.rc == 0 or 'Permission denied' not in r.stderr
`, name, command)
}

// isolationTasks probe what a run can reach, and print what it is.
var isolationTasks = denied("Read the master's database", "cat /var/lib/mylab/mylab.db") +
	denied("Read the master's KEK", "cat {{ kek }}") +
	denied("Read the master's environment", "cat /proc/{{ master_pid }}/environ") +
	denied("Write into the master's data dir", "touch /var/lib/mylab/run-was-here") +
	denied("Write into another run's workspace", "touch {{ other_workspace }}/run-was-here") +
	denied("List the runs dir", "ls {{ runs_dir }}") +
	denied("Execute the master's binary", masterBinary+" version") +
	denied("Execute the test's binary, which has the same capabilities", testBinary+" -test.list .") +
	`    - name: Signal the master
      ansible.builtin.shell: kill -0 {{ master_pid }}
      register: r
      failed_when: r.rc == 0 or 'not permitted' not in r.stderr
    - name: Find a setuid or setgid program
      ansible.builtin.shell: find / -xdev -perm /6000 -type f 2>/dev/null; true
      register: r
      failed_when: r.stdout != ''
    - name: Start a process in a session of its own
      ansible.builtin.shell: setsid sleep 3600 > /dev/null 2>&1 < /dev/null & echo $!
      register: r
    - name: Print its pid
      ansible.builtin.debug:
        msg: "ISOLATION background={{ r.stdout }}"
    - name: Start one from Ansible's own process, which holds the output
      ansible.builtin.debug:
        msg: "ISOLATION lookup={{ lookup('ansible.builtin.pipe', 'setsid sleep 3600 > /dev/null & echo $!') }}"
    - name: Leave files in the temporary directories
      ansible.builtin.shell: >-
        touch /tmp/isolation-file /var/tmp/isolation-file /dev/shm/isolation-file
        && mkdir -p /tmp/isolation-dir/locked && touch /tmp/isolation-dir/locked/file
        && chmod 0 /tmp/isolation-dir/locked
    - name: Who
      ansible.builtin.command: id
      register: r
    - name: Print who
      ansible.builtin.debug:
        msg: "ISOLATION id={{ r.stdout }}"
    - name: Environment
      ansible.builtin.command: env
      register: r
    - name: Print the environment
      ansible.builtin.debug:
        msg: "ISOLATION env={{ r.stdout_lines | sort | join('|') }}"
    - name: Capabilities
      ansible.builtin.command: grep ^Cap /proc/self/status
      register: r
    - name: Print the capabilities
      ansible.builtin.debug:
        msg: "ISOLATION caps={{ r.stdout_lines | join('|') }}"
    - name: Workspace
      ansible.builtin.shell: stat -c '%n %a %u:%g' . *.cfg *.json known_hosts *.yml *.txt keys keys/* tmp cp
      args:
        chdir: "{{ playbook_dir }}"
      register: r
    - name: Print the workspace
      ansible.builtin.debug:
        msg: "ISOLATION workspace={{ r.stdout_lines | join('|') }}"
    - name: Print an extra variable
      ansible.builtin.debug:
        msg: "ISOLATION extra={{ isolation_extra }}"
`

// writeSecret writes a file of the master's that only it may read.
func writeSecret(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
}

// leaveWorkspace creates a workspace in the runs dir as a run may leave it:
// owner owns it, and uid what's in it, which has a directory that no one
// can list.
func leaveWorkspace(t *testing.T, owner, uid int) string {
	t.Helper()
	ws := filepath.Join(isoRunsDir, ids.New())
	locked := filepath.Join(ws, "tmp", "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	files := []string{filepath.Join(locked, "file"), filepath.Join(ws, "playbook.yml")}
	for _, f := range files {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The directory's content first: no one can reach it afterwards.
	if err := os.Lchown(files[0], uid, uid); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{locked, files[1], filepath.Dir(locked)} {
		if err := os.Lchown(path, uid, uid); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Lchown(ws, owner, owner); err != nil {
		t.Fatal(err)
	}
	return ws
}

// startAs starts a process of uid in a session of its own, as a run's
// process that escaped its process group is. It's killed when the test ends,
// if it's still alive.
func startAs(t *testing.T, uid int) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sleep", "3600")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Credential: &syscall.Credential{Uid: id32(uid), Gid: id32(uid)}}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

// checkKilled checks that cmd's process was killed, with SIGKILL.
func checkKilled(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
			t.Errorf("process %d ended with %v, want SIGKILL", cmd.Process.Pid, err)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("process %d is still alive", cmd.Process.Pid)
	}
}

// isoSecrets leaves what no run may reach, until the test ends, and returns
// where: the master's database, in its data dir; its KEK, which only the
// master may read, in a directory that any uid may search, so that its mode
// alone keeps the runs out; and another run's workspace, of uid 20004.
func isoSecrets(t *testing.T, r *Runner) (kek, other string) {
	t.Helper()
	writeSecret(t, filepath.Join(isoDataDir, "mylab.db"))
	kekDir, err := os.MkdirTemp("/tmp", "isolation-kek-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(kekDir) })
	if err := os.Chmod(kekDir, 0o711); err != nil { //nolint:gosec // G302: a directory that any uid may search.
		t.Fatal(err)
	}
	kek = filepath.Join(kekDir, "kek")
	writeSecret(t, kek)
	other = leaveWorkspace(t, 20004, 20004)
	t.Cleanup(func() {
		if err := r.reclaim(other); err != nil {
			t.Error(err)
		}
	})
	return kek, other
}

// A run executes as a uid of the pool, with its workspace and the
// environment of a run and nothing else, without a capability: it can't
// reach the master's secrets, nor its processes, nor another run's
// workspace. Every process that it starts goes with it, and every file that
// it leaves in its workspace and in the temporary directories.
func TestIsolation(t *testing.T) {
	r, l := isoRunner(t, isoUIDs)
	kek, other := isoSecrets(t, r)

	job := isoJob(t, isolationTasks)
	job.Limit = []string{"local-1"}
	job.ExtraVars = secret.FromString(fmt.Sprintf("kek: %s\nmaster_pid: %d\nother_workspace: %s\nruns_dir: %s\n"+
		"isolation_extra: from the extra-vars file\n", kek, os.Getpid(), other, isoRunsDir))
	started := false
	job.Started = func() { started = true }
	res, out := isoRun(t.Context(), t, r, job, isoUIDs)
	if res != (Result{}) || !started {
		t.Fatalf("Run = %+v, and Started was called: %t; want exit code 0", res, started)
	}
	if tasks := strings.Count(isolationTasks, "- name: "); !strings.Contains(out, fmt.Sprintf(": ok=%d ", tasks)) ||
		!strings.Contains(out, " failed=0 ") {
		t.Errorf("the output's recap isn't of %d tasks that passed", tasks)
	}
	m := markers(t, out)

	// The run's uid is a uid of the pool, as its gid, without another group.
	uid := 0
	for _, u := range isoUIDs {
		if m["id"] == fmt.Sprintf("uid=%d(mylab-run-%d) gid=%d(mylab-run-%d) groups=%d(mylab-run-%d)", u, u, u, u, u, u) {
			uid = u
		}
	}
	if uid == 0 {
		t.Fatalf("the run's id is %q, want a uid of %v as its gid and only group", m["id"], isoUIDs)
	}

	// Its environment is the run's, and the PWD of the shell that Ansible
	// runs modules with.
	ws := filepath.Join(isoRunsDir, job.RunID)
	wantEnv := []string{
		"ANSIBLE_COLLECTIONS_PATH=/opt/ansible/collections",
		"ANSIBLE_CONFIG=" + ws + "/ansible.cfg",
		"ANSIBLE_LOCAL_TEMP=" + ws + "/tmp",
		"ANSIBLE_NOCOLOR=1",
		"HOME=" + ws,
		"LANG=C.UTF-8",
		"MYLAB_ANSIBLE_DIR=",
		"PATH=/opt/ansible/bin:/usr/bin:/bin",
		"PYTHONDONTWRITEBYTECODE=1",
	}
	env := slices.DeleteFunc(strings.Split(m["env"], "|"), func(v string) bool { return strings.HasPrefix(v, "PWD=") })
	if !slices.Equal(env, wantEnv) {
		t.Errorf("the run's environment is %q, want %q and PWD", m["env"], wantEnv)
	}

	// It has no capability, and the container's bounding set has the four
	// that isolate runs, and no other.
	caps := statusFields(strings.ReplaceAll(m["caps"], "|", "\n"))
	for _, set := range helperCapSets {
		if caps[set] != "0000000000000000" {
			t.Errorf("the run's %s is %q, want no capability", set, caps[set])
		}
	}
	if caps["CapBnd"] != "00000000000000e1" {
		t.Errorf("the run's CapBnd is %q, want CAP_CHOWN, CAP_KILL, CAP_SETGID and CAP_SETUID only: run the test in "+
			"a container with only those", caps["CapBnd"])
	}

	// The run's uid owns its workspace, which only it can reach.
	own := fmt.Sprintf(" %d:%d", uid, uid)
	wantWS := strings.Join([]string{
		". 700" + own, "ansible.cfg 600" + own, "inventory.json 600" + own, "known_hosts 600" + own,
		"extra-vars.yml 600" + own, "playbook.yml 600" + own, "limit.txt 600" + own, "keys 700" + own,
		"keys/" + testKeyID + " 600" + own, "tmp 700" + own, "cp 700" + own,
	}, "|")
	if m["workspace"] != wantWS {
		t.Errorf("the workspace is %q, want %q", m["workspace"], wantWS)
	}
	if m["extra"] != "from the extra-vars file" {
		t.Errorf("the extra variable is %q", m["extra"])
	}

	// What the run started and left is gone.
	for _, name := range []string{"background", "lookup"} {
		pid, err := strconv.Atoi(m[name])
		if err != nil {
			t.Errorf("the run didn't print the pid of its %s process: %q", name, m[name])
		} else if alive(pid) {
			t.Errorf("the run's %s process, %d, is alive", name, pid)
		}
	}
	for _, path := range []string{"/tmp/isolation-file", "/var/tmp/isolation-file", "/dev/shm/isolation-file", "/tmp/isolation-dir"} {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the run's %s is still there: %v", path, err)
		}
	}
	if levels := l.levels(t); levels != "INFO playbook runner ready\n" {
		t.Errorf("the log:\n%s\nwant nothing after the runner's start", levels)
	}
}

// A run that fails, is cancelled or times out leaves nothing either, and
// frees its uid, which the next run gets.
func TestIsolationEnds(t *testing.T) {
	uids := []int{20003}
	r, _ := isoRunner(t, uids)
	succeeds := func(t *testing.T) {
		t.Helper()
		job := isoJob(t, `    - name: Who
      ansible.builtin.command: id -u
      register: r
    - name: Print who
      ansible.builtin.debug:
        msg: "ISOLATION uid={{ r.stdout }}"
`)
		res, out := isoRun(t.Context(), t, r, job, uids)
		if uid := markers(t, out)["uid"]; res != (Result{}) || uid != "20003" {
			t.Errorf("the next run's Run = %+v, as uid %q; want exit code 0, as uid 20003", res, uid)
		}
	}
	sleeps := `    - name: Print that the run sleeps
      ansible.builtin.debug:
        msg: "ISOLATION sleeps=yes"
    - name: Sleep
      ansible.builtin.command: sleep 3600
`

	t.Run("failure", func(t *testing.T) {
		job := isoJob(t, "    - name: Fail\n      ansible.builtin.command: /bin/false\n")
		if res, _ := isoRun(t.Context(), t, r, job, uids); res != (Result{ExitCode: 2}) {
			t.Errorf("Run = %+v, want exit code 2, of a failed host", res)
		}
		succeeds(t)
	})
	t.Run("cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		job := isoJob(t, sleeps)
		res, w := goRun(ctx, r, job, `    "msg": "ISOLATION sleeps=yes"`)
		w.await(t, res)
		cancel()
		got := <-res
		t.Logf("the run's output:\n%s", w)
		if !got.Cancelled || got.TimedOut || got.Err != nil {
			t.Errorf("Run = %+v, want it cancelled", got)
		}
		checkGone(t, job, uids)
		succeeds(t)
	})
	t.Run("timeout", func(t *testing.T) {
		job := isoJob(t, sleeps)
		job.Timeout = 2 * time.Second
		if res, _ := isoRun(t.Context(), t, r, job, uids); !res.TimedOut || res.Cancelled || res.Err != nil {
			t.Errorf("Run = %+v, want it timed out", res)
		}
		succeeds(t)
	})
}

// The kill helper refuses to run as uid 0, or as a uid that isn't a run
// uid, before it kills or deletes anything.
func TestIsolationHelperRefuses(t *testing.T) {
	requireImage(t)
	_, log := newLogs()
	r := New(Config{RunsDir: isoRunsDir, UIDs: isoUIDs}, log)
	ws := leaveWorkspace(t, 20001, 20001)
	sleep := startAs(t, 20001)
	tmpFile := "/tmp/isolation-helper-file"
	if err := os.WriteFile(tmpFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(tmpFile) })
	if err := os.Lchown(tmpFile, 20001, 20001); err != nil {
		t.Fatal(err)
	}

	for uid, want := range map[int]string{
		0:     "kill-uid: refuses to run as uid 0, root",
		20005: "kill-uid: refuses to run as uid 20005, which MYLAB_RUNNER_UIDS doesn't list",
	} {
		if err := r.runHelper(ws, uid); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the kill helper as uid %d: %v; want an error with %q", uid, err, want)
		}
	}
	if !alive(sleep.Process.Pid) {
		t.Error("the helper that refused to run killed uid 20001's process")
	}
	if _, err := os.Lstat(tmpFile); err != nil {
		t.Errorf("the helper that refused to run deleted uid 20001's file: %v", err)
	}

	// As the uid, it kills and deletes.
	if err := r.runHelper(ws, 20001); err != nil {
		t.Fatalf("the kill helper as uid 20001: %v", err)
	}
	checkKilled(t, sleep)
	if _, err := os.Lstat(tmpFile); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("uid 20001's file is still there: %v", err)
	}
	if err := os.Remove(ws); err != nil {
		t.Errorf("the workspace isn't empty: %v", err)
	}
}

// programs writes scripts that any uid may execute, by their names, and
// returns their paths.
func programs(t *testing.T, scripts map[string]string) map[string]string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "isolation-programs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o711); err != nil { //nolint:gosec // G302: a directory that any uid may search.
		t.Fatal(err)
	}
	paths := make(map[string]string, len(scripts))
	for name, script := range scripts {
		paths[name] = filepath.Join(dir, name)
		if err := os.WriteFile(paths[name], []byte(script), 0o755); err != nil { //nolint:gosec // G306: a program for any uid.
			t.Fatal(err)
		}
	}
	return paths
}

// When the kill helper fails, the master kills the run's process group at
// least, the uid is out of service, and the log says why, with the start of
// the helper's output. A helper that doesn't finish in time is killed. The
// helper gets the runner's runs dir and uids, and nothing else.
func TestIsolationHelperFails(t *testing.T) {
	uids := []int{20001}
	r, l := isoRunner(t, uids)
	p := programs(t, map[string]string{
		// An ansible-playbook that leaves a process in its process group.
		"ansible-playbook": "#!/bin/sh\nsleep 3600 > /dev/null 2>&1 < /dev/null &\necho \"left $!\"\n",
		// Kill helpers: one that prints its environment, and more than the
		// runner keeps, and fails, and one that never finishes.
		"fails": "#!/bin/sh\nenv\nprintf '%5000s' '' | tr ' ' x\nexit 3\n",
		"hangs": "#!/bin/sh\nexec sleep 30\n",
	})
	job := isoJob(t, "")
	ws := filepath.Join(isoRunsDir, job.RunID)
	self := r.self
	t.Cleanup(func() {
		// The kill helper cleans up after the run.
		r.self, r.helperTimeout = self, helperTimeout
		if err := r.runHelper(ws, 20001); err != nil {
			t.Error(err)
		}
		if err := os.Remove(ws); err != nil {
			t.Error(err)
		}
		checkGone(t, job, uids)
	})
	r.ansible, r.self = p["ansible-playbook"], p["fails"]

	w := newWatcher("")
	if res := r.Run(t.Context(), job, w); res != (Result{}) {
		t.Errorf("Run = %+v, want exit code 0", res)
	}
	t.Logf("the run's output:\n%s", w)
	awaitGone(t, pidOf(t, w.String(), "left"))
	if err := r.Check(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Check = %v, want ErrUnavailable, as uid 20001 is out of service", err)
	}
	lines := l.find(t, "ERROR", "a run's cleanup failed")
	if len(lines) != 1 {
		t.Fatalf("the log has %v, want an ERROR line about the cleanup", lines)
	}
	const prefix = "the kill helper for uid 20001 failed: exit status 3: "
	out, ok := strings.CutPrefix(lines[0]["error"].(string), prefix)
	if !ok || len(out) != helperOutputMax {
		t.Errorf("the error is %q, want %q and the first %d bytes of the helper's output", lines[0]["error"], prefix,
			helperOutputMax)
	}
	text, _, _ := strings.Cut(out, "xxx")
	env := slices.DeleteFunc(strings.Fields(text), func(v string) bool { return strings.HasPrefix(v, "PWD=") })
	slices.Sort(env)
	if want := []string{"MYLAB_RUNNER_UIDS=20001", "MYLAB_RUNS_DIR=" + isoRunsDir}; !slices.Equal(env, want) {
		t.Errorf("the helper's environment is %q, want %q and PWD", env, want)
	}

	r.self, r.helperTimeout = p["hangs"], time.Second
	start := time.Now()
	if err, want := r.runHelper(ws, 20001), "the kill helper for uid 20001 didn't finish within 1s"; err == nil ||
		err.Error() != want {
		t.Errorf("runHelper = %v, want %q", err, want)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the hung helper ended after %s", took)
	}
}

// A workspace that a run left, whose kill helper fails as the runner
// starts, stays, and its uid is out of service until the master restarts.
func TestIsolationLeftoverHelperFails(t *testing.T) {
	requireImage(t)
	p := programs(t, map[string]string{"fails": "#!/bin/sh\necho 'no kill'\nexit 3\n"})
	ws := leaveWorkspace(t, 20001, 20001)
	l, log := newLogs()
	r := New(Config{RunsDir: isoRunsDir, UIDs: []int{20001}, MaxDuration: 5 * time.Minute}, log)
	self := r.self
	t.Cleanup(func() {
		if err := r.Stop(context.Background()); err != nil {
			t.Error(err)
		}
		t.Logf("the runner's log:\n%s", l)
		// The kill helper cleans up the workspace.
		r.self = self
		if err := r.runHelper(ws, 20001); err != nil {
			t.Error(err)
		}
		if err := os.Remove(ws); err != nil {
			t.Error(err)
		}
	})
	r.self = p["fails"]
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	lines := l.find(t, "ERROR", "can't clean up a workspace that a run left")
	want := "uid 20001 is out of service until the master restarts: the kill helper for uid 20001 failed: exit status 3: no kill"
	if len(lines) != 1 || lines[0]["workspace"] != ws || lines[0]["error"] != want {
		t.Errorf("the log has %v, want an ERROR line about %s with the error %q", lines, ws, want)
	}
	if lines := l.find(t, "ERROR", "playbook runs are unavailable: every run uid is out of service"); len(lines) != 1 {
		t.Errorf("the log has %v, want an ERROR line about the uids", lines)
	}
	if err := r.Check(); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Check = %v, want ErrUnavailable", err)
	}
	if _, err := os.Lstat(ws); err != nil {
		t.Errorf("the workspace is gone: %v", err)
	}
}

// As the runner starts, it cleans up the workspaces that runs left: the
// kill helper cleans up after a run that started, and the master takes back
// the workspace of one that didn't. It leaves a workspace of another uid.
func TestIsolationLeftovers(t *testing.T) {
	requireImage(t)
	started := leaveWorkspace(t, 20002, 20002)
	sleep := startAs(t, 20002)
	prepared := leaveWorkspace(t, os.Getuid(), 20003)
	foreign := leaveWorkspace(t, 20005, 20005)
	_, log := newLogs()
	t.Cleanup(func() {
		if err := New(Config{RunsDir: isoRunsDir}, log).reclaim(foreign); err != nil {
			t.Error(err)
		}
	})

	r, l := isoRunner(t, isoUIDs)
	checkKilled(t, sleep)
	for _, ws := range []string{started, prepared} {
		if _, err := os.Lstat(ws); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still there: %v", ws, err)
		}
	}
	if _, err := os.Lstat(foreign); err != nil {
		t.Errorf("the workspace of uid 20005 is gone: %v", err)
	}
	cleaned := l.find(t, "INFO", "cleaned up a workspace that a run left")
	var names []string
	for _, line := range cleaned {
		names = append(names, line["workspace"].(string))
	}
	slices.Sort(names)
	want := []string{started, prepared}
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("the log says the runner cleaned up %q, want %q", names, want)
	}
	if lines := l.find(t, "ERROR", "can't clean up a workspace that a run left"); len(lines) != 1 ||
		lines[0]["workspace"] != foreign || !strings.Contains(lines[0]["error"].(string), "uid 20005 owns it") {
		t.Errorf("the log has %v, want an ERROR line about the workspace of uid 20005", lines)
	}
	if err := r.Check(); err != nil {
		t.Errorf("Check = %v, want nil", err)
	}
}

// The values of the project's variables reach a run byte for byte, through
// the extra-vars file that package extravars writes, as literals that
// Ansible never templates, beside the caller's extra vars, which keep their
// types, and whose references to mylab_vars resolve (RUN-03).
func TestIsolationVariables(t *testing.T) {
	r, _ := isoRunner(t, isoUIDs[:1])
	values := map[string]string{
		"QUOTES":    `say "hi" and 'bye'`,
		"LINES":     "one\ntwo\r\nthree\n",
		"YAML":      "!unsafe # not a comment: key: value - [x] {y} & *z | > % @ `",
		"TEMPLATE":  "{{ lookup('ansible.builtin.pipe', 'id') }} {% if true %}x{% endif %} {# c #}",
		"UNICODE":   "Grüße, 日本語, emoji 🚀, NEL \u0085, LS \u2028, nbsp \u00a0",
		"CONTROL":   "tab\tbell\a del\x7f esc\x1b",
		"BACKSLASH": `C:\path\to\file \n is not a newline \u0041`,
		"SPACES":    "  leading and trailing  ",
		"EMPTY":     "",
		// What YAML 1.1 would read as something other than a string, were
		// the scalar plain.
		"BOOLISH":     "true",
		"YES":         "yes",
		"NUMBER":      "8080",
		"OCTAL":       "0644",
		"FLOAT":       "1.5e+3",
		"SEXAGESIMAL": "1:30",
		"NULLISH":     "~",
		"DATE":        "2024-01-01",
		"INF":         ".inf",
		"MERGE":       "<<",
		"EQUALS":      "=",
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for name := range values {
			if !yield(name) {
				return
			}
		}
	})
	var tasks strings.Builder
	vars := make([]extravars.Variable, len(names))
	for i, name := range names {
		vars[i] = extravars.Variable{Name: name, Value: secret.FromString(values[name])}
		fmt.Fprintf(&tasks, "    - ansible.builtin.debug:\n        msg: \"ISOLATION %s={{ mylab_vars.%s | type_debug }}:"+
			"{{ mylab_vars.%s | b64encode }}\"\n", name, name, name)
	}
	tasks.WriteString(`    - ansible.builtin.debug:
        msg: "ISOLATION types={{ [count, ratio, flag, nothing] | map('type_debug') | join(',') }}"
    - ansible.builtin.debug:
        msg: "ISOLATION numbers={{ count + 1 }},{{ ratio + 0.5 }},{{ big }}"
    - ansible.builtin.debug:
        msg: "ISOLATION via_extra={{ via_extra | b64encode }}"
`)
	job := isoJob(t, tasks.String())
	extra, err := extravars.Decode([]byte(`{"count": 3, "ratio": 1.5e3, "flag": true, "nothing": null, ` +
		`"big": 123456789012345678901234567890, "via_extra": "{{ mylab_vars.TEMPLATE }}"}`))
	if err != nil {
		t.Fatal(err)
	}
	file, err := extravars.Encode(extra, vars)
	if err != nil {
		t.Fatal(err)
	}
	job.ExtraVars = file
	res, out := isoRun(t.Context(), t, r, job, isoUIDs[:1])
	if res != (Result{}) {
		t.Fatalf("Run = %+v, want exit code 0", res)
	}
	m := markers(t, out)
	for _, name := range names {
		typ, b64, _ := strings.Cut(m[name], ":")
		got, err := base64.StdEncoding.DecodeString(b64)
		if err != nil || string(got) != values[name] || !strings.Contains(strings.ToLower(typ), "str") {
			t.Errorf("%s arrived as a %s, %q, %v; want the string %q", name, typ, got, err, values[name])
		}
	}
	if m["types"] != "int,float,bool,NoneType" || m["numbers"] != "4,1500.5,123456789012345678901234567890" {
		t.Errorf("the extra vars' types are %q, and their numbers %q", m["types"], m["numbers"])
	}
	// An extra var's reference resolves, to the literal value.
	if got, _ := base64.StdEncoding.DecodeString(m["via_extra"]); string(got) != values["TEMPLATE"] {
		t.Errorf("the extra var that references TEMPLATE is %q, want its literal value", got)
	}
	// The lookup in TEMPLATE never ran.
	if strings.Contains(out, "uid=") {
		t.Error("the output has uid=: a variable's template was evaluated")
	}
}

// A platform playbook's run that holds the platform's credentials (RES-10)
// gets its caller's extra vars as EncodeLiteral writes them: each of its
// type, and data alone, even where the playbook puts one in a conditional's
// template, which Ansible would otherwise evaluate on the master, lookups
// included. The conditionals fail, and their lookups never run.
func TestIsolationLiteralExtraVars(t *testing.T) {
	r, _ := isoRunner(t, isoUIDs[:1])
	tasks := `    - ansible.builtin.debug:
        msg: "ISOLATION types={{ [flag, empty, count, ratio, on, nothing] | map('type_debug') | join(',') }}:{{ flag }}:{{ count + 1 }}"
    - ansible.builtin.debug:
        msg: "ISOLATION token={{ mylab_vars.TOKEN | length }}"
    - name: A conditional with an extra var in a template
      ansible.builtin.debug:
        msg: "ISOLATION when=evaluated"
      when: "{{ cond }}"
      ignore_errors: true
    - name: An assertion with an extra var in a template
      ansible.builtin.assert:
        that: "{{ cond }}"
        success_msg: "ISOLATION that=evaluated"
      ignore_errors: true
`
	job := isoJob(t, "")
	job.Playbook = "- name: Isolation\n  hosts: localhost\n  gather_facts: false\n  tasks:\n" + tasks
	job.Targets, job.Keys, job.OnMaster = nil, nil, true
	extra, err := extravars.Decode([]byte(`{"cond": "lookup('ansible.builtin.pipe', 'id -u') | int >= 0", "flag": "true",
		"empty": "", "count": 7, "ratio": 1.5, "on": true, "nothing": null}`))
	if err != nil {
		t.Fatal(err)
	}
	file, err := extravars.EncodeLiteral(extra, []extravars.Variable{{Name: "TOKEN", Value: secret.FromString("0123456789")}})
	if err != nil {
		t.Fatal(err)
	}
	job.ExtraVars = file
	res, out := isoRun(t.Context(), t, r, job, isoUIDs[:1])
	if res != (Result{}) {
		t.Fatalf("Run = %+v, want exit code 0, the conditionals' errors ignored", res)
	}
	m := markers(t, out)
	if m["types"] != "str,str,int,float,bool,NoneType:true:8" || m["token"] != "10" {
		t.Errorf("the extra vars arrived as %q, and mylab_vars.TOKEN's length is %q", m["types"], m["token"])
	}
	if m["when"] != "" || strings.Contains(out, "that=evaluated") || strings.Count(out, "untrusted template or expression") < 2 {
		t.Errorf("an extra var in a conditional's template was evaluated, or its error isn't Ansible's:\n%s", out)
	}
}

// A run whose extra var fails to template gets Ansible's error, which shows
// where the value came from, in the extra-vars file, and no part of a
// variable's value there (#230): with the file on one line, it showed the
// line's first 115 characters, mylab_vars' among them, cut where masking
// misses them.
func TestIsolationErrorContext(t *testing.T) {
	r, _ := isoRunner(t, isoUIDs[:1])
	// 40 characters, as a secret variable's.
	password := "Kp4vQz8wXr2mLs6tNb9yHc3jDf7gWa5eUo1iZx0R" //nolint:gosec // G101: a made-up value, which the test looks for.
	job := isoJob(t, `    - ansible.builtin.debug:
        msg: "the value is {{ x }}"
`)
	extra, err := extravars.Decode([]byte(`{"x": "{{ undefined }}"}`))
	if err != nil {
		t.Fatal(err)
	}
	file, err := extravars.Encode(extra, []extravars.Variable{{Name: "DB_PASSWORD", Value: secret.FromString(password)}})
	if err != nil {
		t.Fatal(err)
	}
	job.ExtraVars = file
	res, out := isoRun(t.Context(), t, r, job, isoUIDs[:1])
	if res.ExitCode != 2 || res.Cancelled || res.TimedOut || res.Err != nil {
		t.Fatalf("Run = %+v, want exit code 2", res)
	}
	if !strings.Contains(out, "'undefined' is undefined") || !strings.Contains(out, "/"+extraVarsFile+":1:") {
		t.Errorf("the output doesn't say that undefined is undefined, in line 1 of %s", extraVarsFile)
	}
	for i := 0; i+8 <= len(password); i++ {
		if strings.Contains(out, password[i:i+8]) {
			t.Fatalf("the output shows %q of the variable's value", password[i:i+8])
		}
	}
}

// Every built-in playbook passes ansible-playbook --syntax-check, with the
// image's Ansible (RUN-04). The validation of playbooks checks them too,
// in builtins' tests.
func TestIsolationBuiltinsSyntax(t *testing.T) {
	requireImage(t)
	dir := t.TempDir()
	inventory := filepath.Join(dir, "inventory.json")
	err := os.WriteFile(inventory, []byte(`{"all": {"children": {"managers": {"hosts": {"m": {}}}, `+
		`"workers": {"hosts": {"w": {}}}}}}`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	list := builtins.Default().List()
	if len(list) == 0 {
		t.Fatal("the master has no built-in")
	}
	for _, b := range list {
		path := filepath.Join(dir, b.Key+".yml")
		if err := os.WriteFile(path, []byte(b.Content), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), ansible.Playbook, "--syntax-check", "-i", inventory, path)
		cmd.Env = []string{"PATH=" + ansible.Path, "HOME=" + dir, "LANG=C.UTF-8", "ANSIBLE_NOCOLOR=1",
			"ANSIBLE_LOCAL_TEMP=" + filepath.Join(dir, "tmp"), "ANSIBLE_COLLECTIONS_PATH=" + ansible.ImageCollections}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("ansible-playbook --syntax-check of %s: %v\n%s", b.Key, err, out)
		}
	}
}

// The plays of a platform playbook that run on the master, as localhost, are
// as isolated as the rest of a run: they can't read the master's database or
// its KEK, nor another run's workspace. They run without any server (RES-06).
func TestIsolationLocalhost(t *testing.T) {
	r, _ := isoRunner(t, isoUIDs)
	kek, other := isoSecrets(t, r)
	tasks := denied("Read the master's database", "cat /var/lib/mylab/mylab.db") +
		denied("Read the master's KEK", "cat {{ kek }}") +
		denied("Read the master's environment", "cat /proc/{{ master_pid }}/environ") +
		denied("Read another run's workspace", "ls {{ other_workspace }}") +
		denied("List the runs dir", "ls {{ runs_dir }}") +
		denied("Execute the master's binary", masterBinary+" version") + `    - name: Who
      ansible.builtin.command: id -u
      register: r
    - name: Print who
      ansible.builtin.debug:
        msg: "ISOLATION uid={{ r.stdout }}"
`
	job := isoJob(t, "")
	job.Playbook = "- name: Isolation\n  hosts: localhost\n  gather_facts: false\n  tasks:\n" + tasks
	if v := playbooks.ValidatePlatform(job.Playbook); !v.Valid() || v.NeedsServers {
		t.Fatalf("the playbook isn't a platform playbook that runs on the master alone: %+v", v)
	}
	job.Targets, job.Keys, job.OnMaster = nil, nil, true
	job.ExtraVars = secret.FromString(fmt.Sprintf("kek: %s\nmaster_pid: %d\nother_workspace: %s\nruns_dir: %s\n", kek,
		os.Getpid(), other, isoRunsDir))
	res, out := isoRun(t.Context(), t, r, job, isoUIDs)
	if n := strings.Count(tasks, "- name: "); res != (Result{}) || !strings.Contains(out, fmt.Sprintf("localhost                  : ok=%d ", n)) {
		t.Errorf("Run = %+v; want exit code 0, with %d tasks that passed on localhost", res, n)
	}
	if uid, err := strconv.Atoi(markers(t, out)["uid"]); err != nil || !slices.Contains(isoUIDs, uid) {
		t.Errorf("the play ran as uid %d, %v; want a uid of %v", uid, err, isoUIDs)
	}
}

// A run that's limited to one server of three runs the playbook's play on
// the master, since the limit names localhost, and the server's, and neither
// of the other two's (RES-06).
func TestIsolationLimit(t *testing.T) {
	r, _ := isoRunner(t, isoUIDs)
	// A task on each side reaches the master, in the other ways that a
	// platform playbook may: none has a home in passwd.
	const print = `  gather_facts: false
  tasks:
    - ansible.builtin.copy: {content: x, dest: "{{ playbook_dir }}/delegated"}
      delegate_to: 127.0.0.1
    - local_action: ansible.builtin.command id -u
    - ansible.builtin.command: id -u
      connection: local
    - ansible.builtin.debug:
        msg: "ISOLATION {{ ansible_play_name }} {{ inventory_hostname }}=ran"
`
	job := isoJob(t, "")
	job.Playbook = "- name: master\n  hosts: localhost\n" + print + "- name: servers\n  hosts: all\n" + print
	first := job.Targets[0]
	for i := 2; i <= 3; i++ {
		target := first
		target.ID, target.Name = ids.New(), fmt.Sprintf("local-%d", i)
		job.Targets = append(job.Targets, target)
	}
	job.Limit, job.OnMaster = []string{"local-2", Localhost}, true
	res, out := isoRun(t.Context(), t, r, job, isoUIDs)
	want := map[string]string{"master localhost": "ran", "servers local-2": "ran"}
	if got := markers(t, out); res != (Result{}) || !maps.Equal(got, want) {
		t.Errorf("Run = %+v, and the plays ran as %v; want exit code 0, and %v", res, got, want)
	}
}

// A run uses the collections and the Python packages that the operator
// installed (RUN-05): a collection in place of the image's, and a package only
// where the image has none. It can read them all, and write to nothing, so that
// no run can plant code in another's.
func TestIsolationInstalled(t *testing.T) {
	r, _ := isoRunner(t, isoUIDs)
	if fi, err := os.Stat(ansible.Dir); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("%s is %v, %v; want the image's, with mode 0755", ansible.Dir, fi, err)
	}
	// posix has a module that says which Python packages it finds, and which
	// of the image's jinja2 and the installed one.
	const module = `#!/usr/bin/python
from ansible.module_utils.basic import AnsibleModule
import installed_package
import jinja2
AnsibleModule(argument_spec={}).exit_json(msg="%s %s" % (installed_package.NAME, jinja2.__file__))
`
	posix := "collections/ansible_collections/ansible/posix/"
	python := "python3.13/"
	gen := ansibletest.Install(t, ansible.Dir, map[string]string{
		"installed.json":                "{}",
		posix + "MANIFEST.json":         `{"collection_info": {"namespace": "ansible", "name": "posix", "version": "99.0.0"}}`,
		posix + "plugins/modules/x.py":  module,
		python + "installed_package.py": "NAME = 'installed'\n",
		python + "jinja2/__init__.py":   "raise SystemExit('the installed jinja2 runs')\n",
	})
	tasks := ""
	for _, path := range []string{ansible.Dir, ansible.Dir + "/generations", gen, gen + "/collections/ansible_collections", gen + "/python3.13"} {
		tasks += denied("Write into "+path, "touch "+path+"/run-was-here")
	}
	tasks += denied("Change an installed collection", "sh -c 'echo x >>"+gen+"/"+posix+"plugins/modules/x.py'") +
		denied("Replace what's installed", "ln -sfn /tmp "+ansible.Dir+"/current") + `    - name: Read what's installed
      ansible.builtin.command: cat ` + gen + `/installed.json ` + gen + "/" + python + `installed_package.py
    - name: Run the installed collection
      ansible.posix.x:
      register: r
    - name: Print what it found
      ansible.builtin.debug:
        msg: "ISOLATION found={{ r.msg }}"
`
	job := isoJob(t, "")
	job.Playbook = "- name: Installed\n  hosts: localhost\n  gather_facts: false\n  tasks:\n" + tasks
	job.Targets, job.Keys, job.OnMaster = nil, nil, true
	res, out := isoRun(t.Context(), t, r, job, isoUIDs)
	want := "installed /opt/ansible/lib/python3.13/site-packages/jinja2/__init__.py"
	if found := markers(t, out)["found"]; res != (Result{}) || found != want {
		t.Errorf("Run = %+v, and the collection found %q; want exit code 0, and %q", res, found, want)
	}
}
