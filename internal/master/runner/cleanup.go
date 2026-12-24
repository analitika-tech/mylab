package runner

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/ids"
)

// helperOutputMax is how much of the kill helper's output the runner keeps
// for its log: its error, when it fails.
const helperOutputMax = 4 << 10

// cleanUp kills what's left of a run, whose process is p, or nil when it
// didn't start, and removes its workspace at ws.
//
// With isolation, the kill helper kills every process of the run's uid and
// deletes what the uid left, and the master then removes the empty
// workspace, which it may as the owner of the runs dir. When the helper
// fails, the master kills the run's process group at least, and leaves the
// rest to the next start of the master.
//
// Without isolation, the run's process group is all that the master can
// find of the run.
func (r *Runner) cleanUp(m mode, ws string, uid int, p *process) error {
	if m == isolated {
		if err := r.runHelper(ws, uid); err != nil {
			if p != nil {
				p.killAll()
			}
			return err
		}
		return os.Remove(ws)
	}
	if p != nil {
		p.killAll()
	}
	return removeTree(ws)
}

// runHelper runs the kill helper, "mylab-master internal kill-uid", as uid,
// for the workspace at ws, and waits for it to finish, up to
// helperTimeout.
//
// The helper runs with the uid as its uid and gid, and the master's gid as
// its only supplementary group, which lets it execute the master's binary
// (DESIGN §6.7). The binary's file capabilities come back as it does, and
// the helper drops them, and the group, before anything else.
func (r *Runner) runHelper(ws string, uid int) error {
	ctx, cancel := context.WithTimeout(context.Background(), r.helperTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.self, "internal", "kill-uid", "--workspace", ws) //nolint:gosec // G204: the master's own binary, and arguments of its own.
	cmd.Env = []string{
		"MYLAB_RUNS_DIR=" + r.cfg.RunsDir,
		"MYLAB_RUNNER_UIDS=" + formatUIDs(r.cfg.UIDs),
	}
	cmd.Dir = "/"
	out := &limitedBuffer{max: helperOutputMax}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = helperAttr(uid, r.gid)
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("the kill helper for uid %d didn't finish within %s", uid, r.helperTimeout)
	case err != nil:
		return fmt.Errorf("the kill helper for uid %d failed: %w: %s", uid, err, strings.TrimSpace(out.String()))
	}
	return nil
}

// formatUIDs returns uids as MYLAB_RUNNER_UIDS lists them.
func formatUIDs(uids []int) string {
	s := make([]string, len(uids))
	for i, uid := range uids {
		s[i] = strconv.Itoa(uid)
	}
	return strings.Join(s, ",")
}

// limitedBuffer keeps the first max bytes written to it, and discards the
// rest. Its buffer isn't embedded: io.Copy, which os/exec copies a
// command's output with, would call the buffer's ReadFrom, which keeps
// everything.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}

// cleanLeftovers cleans up the workspaces in the runs dir as the runner
// starts, before any run: those that the runs of an earlier start left, as
// the master stopped before their cleanup, or their cleanup failed.
//
//   - Without isolation, every workspace is the master's, and goes.
//   - A workspace that the master owns is one whose run never started: the
//     master takes back what it gave the run's uid, and deletes it.
//   - A run uid owns the workspace of a run that started: the kill helper
//     cleans up after the uid, and the master removes the workspace. When
//     that fails, the uid is out of service.
//   - The runner leaves a workspace of another uid, and logs an error: no
//     run of the master's made it.
//
// It returns an error when it can't list the runs dir: then no uid is known
// to be clean.
func (r *Runner) cleanLeftovers(m mode) error {
	entries, err := os.ReadDir(r.cfg.RunsDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		ws := filepath.Join(r.cfg.RunsDir, e.Name())
		fi, err := os.Lstat(ws)
		if !ids.Valid(e.Name()) || err != nil || !fi.IsDir() {
			continue
		}
		owner, _ := ownerOf(fi)
		switch {
		case m == fallback:
			err = removeTree(ws)
		case owner == r.uid:
			err = r.reclaim(ws)
		case r.pool.has(owner):
			if err = r.runHelper(ws, owner); err == nil {
				err = os.Remove(ws)
			}
			if err != nil {
				r.pool.retire(owner)
				err = fmt.Errorf("uid %d is out of service until the master restarts: %w", owner, err)
			}
		default:
			err = fmt.Errorf("uid %d owns it, which isn't a run uid: the runner leaves it", owner)
		}
		if err != nil {
			r.log.Error("can't clean up a workspace that a run left", "workspace", ws, "error", err.Error())
			continue
		}
		r.log.Info("cleaned up a workspace that a run left", "workspace", ws)
	}
	return nil
}
