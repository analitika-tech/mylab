package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/analitika-tech/myLab/internal/master/ansible"
)

// process is a run's ansible-playbook, from its start to its end.
type process struct {
	cmd *exec.Cmd
	// exited is closed once the process has exited and been waited for,
	// with waitErr set.
	exited  chan struct{}
	waitErr error
	// rd is the read end of the output's pipe. copied gets out's error, or
	// nil, once the copy of the output ends.
	rd     *os.File
	copied chan error
}

// start starts ansible-playbook for job in the workspace at ws: as uid with
// isolation, in a process group of its own, with the run's environment and
// nothing else, and with its stdout and stderr merged into out.
//
// The output goes through a pipe of the runner's own, rather than one of
// os/exec's, so that the runner decides how long to wait for its end:
// processes that outlive ansible-playbook may hold the pipe open.
func (r *Runner) start(m mode, ws string, job Job, uid int, out io.Writer) (*process, error) {
	var args []string
	if job.Mode == ModeCheck {
		args = append(args, "--check", "--diff")
	}
	if len(job.Limit) > 0 {
		args = append(args, "--limit", "@"+limitFile)
	}
	if len(job.ExtraVars.Reveal()) > 0 {
		args = append(args, "-e", "@"+extraVarsFile)
	}
	args = append(args, playbookFile)
	env, err := r.env(ws)
	if err != nil {
		return nil, err
	}

	rd, wr, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	// No context: the runner ends a run itself, with SIGTERM to its process
	// group, and then the kill helper.
	cmd := exec.Command(r.ansible, args...) //nolint:gosec,noctx // G204: the program is Ansible's, and the arguments the runner's own.
	cmd.Env = env
	cmd.Dir = ws
	cmd.Stdout, cmd.Stderr = wr, wr
	cmd.SysProcAttr = runAttr(uid, m == isolated)
	err = cmd.Start()
	// The process has its own copy of the write end, if it started.
	_ = wr.Close()
	if err != nil {
		_ = rd.Close()
		return nil, err
	}
	p := &process{cmd: cmd, exited: make(chan struct{}), rd: rd, copied: make(chan error, 1)}
	go func() {
		p.waitErr = cmd.Wait()
		close(p.exited)
	}()
	go func() { p.copied <- copyOutput(out, rd) }()
	return p, nil
}

// env returns the environment of a run that starts now, all of it: it finds
// the collections and the Python packages as they're installed now.
func (r *Runner) env(ws string) ([]string, error) {
	installed, err := r.installation.RunEnv()
	if err != nil {
		return nil, err
	}
	return append([]string{
		"PATH=" + ansible.Path,
		"HOME=" + ws,
		"LANG=C.UTF-8",
		"ANSIBLE_CONFIG=" + filepath.Join(ws, configFile),
		"ANSIBLE_LOCAL_TEMP=" + filepath.Join(ws, tmpDir),
		"ANSIBLE_NOCOLOR=1",
		"PYTHONDONTWRITEBYTECODE=1",
	}, installed...), nil
}

// pid returns the process's ID, which is its process group's too.
func (p *process) pid() int {
	return p.cmd.Process.Pid
}

// wait waits until the process exits, the timeout passes or ctx is done. In
// the latter two cases, it sends SIGTERM to the process group, and waits up
// to grace for the process to exit. It reports which of them ended the
// wait.
func (p *process) wait(ctx context.Context, timeout, grace time.Duration) (cancelled, timedOut bool) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-p.exited:
		return false, false
	case <-ctx.Done():
		cancelled = true
	case <-timer.C:
		timedOut = true
	}
	// The process may have exited as the wait ended: then it ended by
	// itself.
	select {
	case <-p.exited:
		return false, false
	default:
	}
	_ = signalGroup(p.pid(), syscall.SIGTERM)
	select {
	case <-p.exited:
	case <-time.After(grace):
	}
	return cancelled, timedOut
}

// end waits for the process to exit, which it has, or does once the
// cleanup kills it, and then for the end of its output, up to grace, after
// which it stops reading. It returns the exit code, and the error of the
// wait or of out, if any.
func (p *process) end(grace time.Duration) (int, error) {
	<-p.exited
	var outErr error
	select {
	case outErr = <-p.copied:
	case <-time.After(grace):
		_ = p.rd.Close()
		outErr = <-p.copied
	}
	_ = p.rd.Close()

	err := p.waitErr
	if _, ok := errors.AsType[*exec.ExitError](err); ok {
		err = nil
	}
	if err == nil && outErr != nil {
		err = fmt.Errorf("runner: write the output: %w", outErr)
	}
	return p.cmd.ProcessState.ExitCode(), err
}

// copyOutput copies the output from rd to out, until rd ends or is closed.
// Once a write to out fails, it reads on, and discards the rest. It returns
// out's error.
func copyOutput(out io.Writer, rd io.Reader) error {
	buf := make([]byte, 32<<10)
	var werr error
	for {
		n, err := rd.Read(buf)
		if n > 0 && werr == nil {
			_, werr = out.Write(buf[:n])
		}
		if err != nil {
			return werr
		}
	}
}

// killAll sends SIGKILL to the process's group, and to the process itself,
// in case it left the group.
func (p *process) killAll() {
	_ = signalGroup(p.pid(), syscall.SIGKILL)
	_ = p.cmd.Process.Kill()
}
