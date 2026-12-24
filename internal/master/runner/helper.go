package runner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/analitika-tech/myLab/internal/master/config"
	"github.com/analitika-tech/myLab/internal/master/ids"
)

// The kill helper's rounds of kill(-1, SIGKILL): a process may fork as the
// signals go out, so the helper signals again until the uid has no process
// left, at most killRounds times, killInterval apart.
const (
	killRounds   = 50
	killInterval = 100 * time.Millisecond
)

// helperSys is what the kill helper asks of the system, which tests fake:
// unit tests never drop a privilege, nor signal a process.
type helperSys interface {
	// dropPrivileges drops the supplementary groups, and clears every
	// capability set of every thread.
	dropPrivileges() error
	// threadStatuses returns the /proc status of each of the helper's
	// threads.
	threadStatuses() ([]string, error)
	// kill sends sig to pid, as kill(2) does.
	kill(pid int, sig syscall.Signal) error
	// procsOf returns the processes besides the helper whose real or saved
	// uid is uid, and that aren't zombies.
	procsOf(uid int) ([]int, error)
	sleep(d time.Duration)
	// ownerOf returns the uid that owns a file, and false when it can't
	// tell.
	ownerOf(fi fs.FileInfo) (int, bool)
	// tempDirs returns the directories that any uid may write to.
	tempDirs() []string
}

// KillUID is the kill helper, "mylab-master internal kill-uid": the master
// runs it as a run's uid after the run, with the run's workspace, and the
// variables MYLAB_RUNS_DIR and MYLAB_RUNNER_UIDS, which lookup reads.
//
// First it drops every privilege, and refuses to go on with one left, as
// uid 0, or as a uid that MYLAB_RUNNER_UIDS doesn't list. Then it kills
// every process of its uid, and deletes what the uid left: the workspace's
// content, and its files in the directories that any uid may write to
// (DESIGN §6.7). The master removes the empty workspace.
func KillUID(workspace string, lookup config.Lookup) error {
	return killUID(helperSystem, lookup, workspace)
}

func killUID(sys helperSys, lookup config.Lookup, ws string) error {
	// Before anything else: with a capability left, kill(-1, SIGKILL)
	// would kill every process of the container.
	if err := sys.dropPrivileges(); err != nil {
		return fmt.Errorf("kill-uid: drop privileges: %w", err)
	}
	runsDir, pool, err := config.LoadRunnerPool(lookup)
	if err != nil {
		return fmt.Errorf("kill-uid: %w", err)
	}
	uid, err := checkIdentity(sys, pool)
	if err != nil {
		return fmt.Errorf("kill-uid: %w", err)
	}
	if !ids.Valid(filepath.Base(ws)) || ws != filepath.Join(runsDir, filepath.Base(ws)) {
		return fmt.Errorf("kill-uid: %q isn't a workspace in MYLAB_RUNS_DIR, %s", ws, runsDir)
	}
	if err := killProcesses(sys, uid); err != nil {
		return fmt.Errorf("kill-uid: %w", err)
	}
	if err := removeContents(sys, ws, uid); err != nil {
		return fmt.Errorf("kill-uid: delete the workspace's content: %w", err)
	}
	if err := removeTempFiles(sys, uid); err != nil {
		return fmt.Errorf("kill-uid: delete uid %d's files in the temporary directories: %w", uid, err)
	}
	return nil
}

// The capability sets that the kill helper checks: all of them but the
// bounding set, which only limits what a process may gain, and which only
// CAP_SETPCAP could clear.
var helperCapSets = []string{"CapInh", "CapPrm", "CapEff", "CapAmb"}

// checkIdentity checks that the helper holds no privilege but its uid's,
// and that the uid is a run uid of pool: every thread has the uid as each
// of its uids and gids, no supplementary group, and no capability. It
// returns the uid.
func checkIdentity(sys helperSys, pool []int) (int, error) {
	statuses, err := sys.threadStatuses()
	if err != nil {
		return 0, fmt.Errorf("read the threads' status: %w", err)
	}
	if len(statuses) == 0 {
		return 0, errors.New("read the threads' status: no thread")
	}
	uid := -1
	for _, text := range statuses {
		f := statusFields(text)
		for _, set := range helperCapSets {
			caps, err := statusCaps(f, set)
			if err != nil {
				return 0, err
			}
			if caps != 0 {
				return 0, fmt.Errorf("refuses to run with a capability: %s is %016x after the helper cleared it", set, caps)
			}
		}
		uids, err := statusIDs(f, "Uid")
		if err != nil {
			return 0, err
		}
		gids, err := statusIDs(f, "Gid")
		if err != nil {
			return 0, err
		}
		if uid == -1 {
			uid = uids[0]
		}
		if want := [4]int{uid, uid, uid, uid}; uids != want || gids != want {
			return 0, fmt.Errorf("refuses to run with uids %v and gids %v: the master runs it with the run's uid "+
				"as each of them", uids, gids)
		}
		groups, ok := f["Groups"]
		switch {
		case !ok:
			return 0, errors.New("invalid thread status: no Groups field")
		case groups != "":
			return 0, fmt.Errorf("refuses to run with the supplementary groups %s after it dropped them", groups)
		}
	}
	switch {
	case uid == 0:
		return 0, errors.New("refuses to run as uid 0, root")
	case !slices.Contains(pool, uid):
		return 0, fmt.Errorf("refuses to run as uid %d, which MYLAB_RUNNER_UIDS doesn't list", uid)
	}
	return uid, nil
}

// killProcesses kills every process of uid. kill(-1, SIGKILL) signals every
// process that the helper may signal, which are its uid's: those whose real
// or saved uid is the helper's.
//
// kill(-1, 0) would report ESRCH only once no other process is left in the
// container, so the helper reads /proc instead to tell when the uid has
// none: zombies don't count, as they're dead, and their parents, the
// master or init, reap them.
func killProcesses(sys helperSys, uid int) error {
	for round := 1; ; round++ {
		if err := sys.kill(-1, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("kill(-1, SIGKILL): %w", err)
		}
		pids, err := sys.procsOf(uid)
		switch {
		case err != nil:
			return fmt.Errorf("find uid %d's processes: %w", uid, err)
		case len(pids) == 0:
			return nil
		case round == killRounds:
			return fmt.Errorf("uid %d still has processes after %d rounds of kill(-1, SIGKILL): %v", uid, killRounds, pids)
		}
		sys.sleep(killInterval)
	}
}

// removeContents deletes everything in the workspace at ws, which must be a
// directory that uid owns. The master removes ws itself.
func removeContents(sys helperSys, ws string, uid int) error {
	fi, err := os.Lstat(ws) //nolint:gosec // G703: killUID checked that ws is a workspace in MYLAB_RUNS_DIR.
	if err != nil {
		return err
	}
	if owner, ok := sys.ownerOf(fi); !fi.IsDir() || !ok || owner != uid {
		return fmt.Errorf("%s isn't a directory of uid %d", ws, uid)
	}
	// The run may have taken its owner's permissions away.
	if err := os.Chmod(ws, 0o700); err != nil { //nolint:gosec // G302: a directory, which its owner must search.
		return err
	}
	entries, err := os.ReadDir(ws)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		errs = append(errs, removeTree(filepath.Join(ws, e.Name())))
	}
	return errors.Join(errs...)
}

// removeTempFiles deletes the files and directories that uid has in the
// directories that any uid may write to. It leaves what the uid has in
// other uids' directories there, which their own cleanup deletes.
func removeTempFiles(sys helperSys, uid int) error {
	var errs []error
	for _, dir := range sys.tempDirs() {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, e := range entries {
			path := filepath.Join(dir, e.Name())
			fi, err := os.Lstat(path)
			switch {
			case errors.Is(err, fs.ErrNotExist):
			case err != nil:
				errs = append(errs, err)
			default:
				if owner, ok := sys.ownerOf(fi); ok && owner == uid {
					errs = append(errs, removeTree(path))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// removeTree removes path, and everything in it when it's a directory. The
// run's uid, which owns it, may have made a directory of it unreadable or
// unwritable: when the removal fails, every directory of the tree that the
// uid owns gets mode 0700, and the removal tries again. It never follows a
// symbolic link.
//
// The path is a workspace in the runs dir, or an entry of a workspace or of
// a temporary directory: no request names it (G703).
func removeTree(path string) error {
	if os.RemoveAll(path) == nil { //nolint:gosec // G703: see above.
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error { //nolint:gosec // G703: see above.
		// WalkDir calls this for a directory before it reads it.
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700) //nolint:gosec // G302: a directory, which its owner must search.
		}
		return nil
	})
	return os.RemoveAll(path) //nolint:gosec // G703: see above.
}
