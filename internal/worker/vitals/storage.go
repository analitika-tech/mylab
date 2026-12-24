package vitals

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/analitika-tech/myLab/protocol"
)

// BindVolume is a stack's local volume of the bind kind: a directory of
// the host, its device, that the volume's containers mount.
type BindVolume struct {
	Name, Stack, Device string
}

// mount is a mount that the worker sees, a line of /proc/self/mountinfo.
type mount struct {
	// dev is the filesystem's device, as major:minor, which its bind
	// mounts share, and root the directory of the filesystem that's
	// mounted, / for the whole of it, and another for a bind mount's.
	dev    string
	root   string
	point  string
	fstype string
	source string
}

// readMounts returns the worker's mounts, from /proc/self/mountinfo: at
// each mount point, the last one mounted there, which hides the others.
func (c *Collector) readMounts() ([]mount, error) {
	b, err := c.read("self/mountinfo")
	if err != nil {
		return nil, err
	}
	var all []mount
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		// ID, parent ID, major:minor, root, mount point, options, optional
		// fields, "-", type, source, superblock options.
		f := strings.Fields(sc.Text())
		sep := -1
		if len(f) > 6 {
			sep = slices.Index(f[6:], "-")
		}
		if sep < 0 || len(f) < 6+sep+3 {
			return nil, fmt.Errorf("/proc/self/mountinfo: a bad line: %q", sc.Text())
		}
		sep += 6
		all = append(all, mount{dev: f[2], root: unescapeMount(f[3]), point: unescapeMount(f[4]), fstype: f[sep+1],
			source: unescapeMount(f[sep+2])})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("/proc/self/mountinfo: %w", err)
	}
	last := map[string]int{}
	for i, m := range all {
		last[m.point] = i
	}
	var out []mount
	for i, m := range all {
		if last[m.point] == i {
			out = append(out, m)
		}
	}
	return out, nil
}

// unescapeMount undoes mountinfo's octal escapes, such as \040 for a
// space.
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// within reports whether the path is dir or under it.
func within(path, dir string) bool {
	return dir == "/" || path == dir || strings.HasPrefix(path, dir+"/")
}

// mountOf returns the mount that holds the path: the one whose mount point
// is the longest that the path is within.
func mountOf(mounts []mount, path string) (mount, bool) {
	var best mount
	found := false
	for _, m := range mounts {
		if within(path, m.point) && (!found || len(m.point) > len(best.point)) {
			best, found = m, true
		}
	}
	return best, found
}

// inStorageDirs reports whether the path is one of protocol.StorageDirs or
// under one.
func inStorageDirs(path string) bool {
	return slices.ContainsFunc(protocol.StorageDirs, func(dir string) bool { return within(path, dir) })
}

// imageTypes are the filesystems of read-only images, such as a snap's or
// a CD's, which are always full: no disk to watch.
var imageTypes = map[string]bool{"squashfs": true, "iso9660": true, "udf": true, "erofs": true, "cramfs": true}

// localDisk reports whether the mount is a local disk's: a filesystem on a
// block device, or a ZFS dataset, but a read-only image's. A network or a
// FUSE filesystem isn't, whose statfs(2) may hang when its server does,
// nor is a pseudo one, such as tmpfs, proc or overlay.
func localDisk(m mount) bool {
	if strings.HasPrefix(m.fstype, "fuse") || imageTypes[m.fstype] {
		return false
	}
	return strings.HasPrefix(m.source, "/dev/") || m.fstype == "zfs"
}

// filesystems returns the vitals' filesystems (#204): the root's, Docker's
// data root's, unless dataRoot is "", and each local disk's that's mounted
// under protocol.StorageDirs, by mount point, once per device, at most
// protocol.MaxFilesystems. A device is named by the root's or the data
// root's path when it holds them, and else by its mount of the whole
// filesystem rather than a bind mount of a directory of it, the shortest. Without the
// mounts, it's the root's and the data root's, as before #204, and the
// errors say why; a filesystem whose space the worker can't read is left
// out, and the errors say why too.
func (c *Collector) filesystems(dataRoot string) ([]protocol.Filesystem, []error) {
	var errs []error
	mounts, err := c.readMounts()
	if err != nil {
		errs = append(errs, err)
	}
	type entry struct {
		path     string
		m        mount
		dataRoot bool
	}
	var entries []entry
	devices := map[string]int{}
	add := func(path string, m mount, known, isDataRoot bool) {
		if len(path) > protocol.MaxStoragePathBytes || len(m.source) > protocol.MaxStoragePathBytes {
			return
		}
		if known {
			if i, ok := devices[m.dev]; ok {
				entries[i].dataRoot = entries[i].dataRoot || isDataRoot
				return
			}
			devices[m.dev] = len(entries)
		}
		entries = append(entries, entry{path: path, m: m, dataRoot: isDataRoot})
	}
	for _, p := range []string{c.opts.Root, dataRoot} {
		if p == "" {
			continue
		}
		m, ok := mountOf(mounts, filepath.Clean(p))
		add(p, m, ok, p == dataRoot)
	}
	var disks []mount
	for _, m := range mounts {
		if localDisk(m) && inStorageDirs(m.point) {
			disks = append(disks, m)
		}
	}
	// Each device's best name first, so that add keeps it; then the
	// devices by mount point.
	slices.SortFunc(disks, func(a, b mount) int {
		return cmp.Or(cmp.Compare(a.dev, b.dev), cmp.Compare(boolInt(a.root != "/"), boolInt(b.root != "/")),
			cmp.Compare(len(a.point), len(b.point)), cmp.Compare(a.point, b.point))
	})
	disks = slices.CompactFunc(disks, func(a, b mount) bool { return a.dev == b.dev })
	slices.SortFunc(disks, func(a, b mount) int { return cmp.Compare(a.point, b.point) })
	for _, m := range disks {
		add(m.point, m, true, false)
	}

	var out []protocol.Filesystem
	for _, e := range entries {
		if len(out) == protocol.MaxFilesystems {
			break
		}
		s, err := c.opts.Statfs(e.path)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.path, err))
			continue
		}
		out = append(out, protocol.Filesystem{Path: e.path, Total: s.Total, Used: s.Used, Free: s.Free,
			Device: e.m.source, Type: e.m.fstype, DockerDataRoot: e.dataRoot})
	}
	return out, errs
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// missingVolumes returns the stacks' local bind volumes whose directory is
// under protocol.StorageDirs, and doesn't exist (#204), by name, at most
// protocol.MaxMissingVolumes. One that the worker may not look into
// counts as there; one elsewhere isn't checked, since the worker's
// sandbox hides some of the host, such as /home and /tmp.
func (c *Collector) missingVolumes(ctx context.Context) ([]protocol.MissingVolume, error) {
	vols, err := c.opts.Docker.BindVolumes(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(vols, func(a, b BindVolume) int { return cmp.Compare(a.Name, b.Name) })
	out := []protocol.MissingVolume{}
	for _, v := range vols {
		if len(out) == protocol.MaxMissingVolumes {
			break
		}
		dir := filepath.Clean(v.Device)
		if !filepath.IsAbs(v.Device) || !inStorageDirs(dir) || len(v.Device) > protocol.MaxStoragePathBytes ||
			len(v.Name) > protocol.MaxStoragePathBytes || len(v.Stack) > protocol.MaxStoragePathBytes {
			continue
		}
		if err := c.opts.Stat(dir); errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
			out = append(out, protocol.MissingVolume{Name: v.Name, Stack: v.Stack, Device: v.Device})
		}
	}
	return out, nil
}
