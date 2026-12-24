package vitals_test

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/worker/vitals"
	"github.com/analitika-tech/myLab/protocol"
)

// spaces is a fake statfs: each path's space, by the path, and an error
// for another.
func spaces(by map[string]vitals.Space) func(string) (vitals.Space, error) {
	return func(path string) (vitals.Space, error) {
		if s, ok := by[path]; ok {
			return s, nil
		}
		return vitals.Space{}, fmt.Errorf("statfs %s: no such file or directory", path)
	}
}

// The filesystems are the root's, Docker's data root's, and each local
// disk's mounted under /mnt, /media or /srv, by mount point, once per
// device (#204): not a disk mounted elsewhere, a network, FUSE, pseudo or
// image filesystem, nor one that another mount hides. The data root on
// the root filesystem is the root's.
func TestStorageDisks(t *testing.T) {
	p := newProc(t)
	p.mounts(rootMount,
		"23 22 0:21 / /proc rw - proc proc rw",
		"24 22 0:5 / /dev rw - devtmpfs udev rw",
		"25 22 0:22 / /run rw - tmpfs tmpfs rw",
		"30 22 8:16 / /srv/media-cluster rw,relatime shared:9 - ext4 /dev/sdb rw",
		// A bind mount of the same disk: once.
		"31 22 8:16 /jellyfin /srv/jellyfin rw - ext4 /dev/sdb rw",
		"32 22 253:0 / /mnt/backup rw - xfs /dev/mapper/vg-backup rw",
		"33 22 0:60 / /mnt/tank tank/data rw - zfs tank/data rw",
		"34 22 11:0 / /media/cdrom ro - iso9660 /dev/sr0 ro",
		"35 22 0:55 / /mnt/nas rw - nfs4 10.0.0.5:/export rw",
		"36 22 0:56 / /srv/remote rw - fuse.sshfs user@host:/ rw",
		"37 22 0:57 / /srv/scratch rw - tmpfs tmpfs rw",
		"38 22 8:33 / /home rw - ext4 /dev/sdc1 rw",
		"39 22 7:1 / /snap/core/123 ro - squashfs /dev/loop1 ro",
		// A disk that a later mount at its mount point hides.
		"41 22 8:48 / /srv/hidden rw - ext4 /dev/sdd rw",
		"42 41 0:58 / /srv/hidden rw - tmpfs tmpfs rw",
		`43 22 8:64 / /srv/my\040disk rw - ext4 /dev/sde1 rw`,
		"44 22 8:80 / /srvdata rw - ext4 /dev/sdf rw",
		"45 22 8:96 / /mnt rw - ext4 /dev/sdg rw",
	)
	space := vitals.Space{Total: 100, Used: 40, Free: 55}
	statfs := spaces(map[string]vitals.Space{"/": space, "/srv/media-cluster": {Total: 400, Used: 300, Free: 100},
		"/mnt/backup": space, "/mnt/tank": space, "/srv/my disk": space, "/mnt": space})
	c := &clock{now: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)}
	col := newCollector(p, docker{dataRoot: "/var/lib/docker"}, c, statfs)
	r := col.Collect(t.Context())
	if len(r.Errors) != 0 {
		t.Errorf("errors: %+v", r.Errors)
	}
	want := []protocol.Filesystem{
		{Path: "/", Total: 100, Used: 40, Free: 55, Device: "/dev/sda1", Type: "ext4", DockerDataRoot: true},
		{Path: "/mnt", Total: 100, Used: 40, Free: 55, Device: "/dev/sdg", Type: "ext4"},
		{Path: "/mnt/backup", Total: 100, Used: 40, Free: 55, Device: "/dev/mapper/vg-backup", Type: "xfs"},
		{Path: "/mnt/tank", Total: 100, Used: 40, Free: 55, Device: "tank/data", Type: "zfs"},
		{Path: "/srv/media-cluster", Total: 400, Used: 300, Free: 100, Device: "/dev/sdb", Type: "ext4"},
		{Path: "/srv/my disk", Total: 100, Used: 40, Free: 55, Device: "/dev/sde1", Type: "ext4"},
	}
	if !slices.Equal(r.Filesystems, want) {
		t.Errorf("filesystems:\n%+v\nwant\n%+v", r.Filesystems, want)
	}
}

// Docker's data root on a disk of its own is listed by its path, and that
// disk once; the root of a container, overlay, is listed still, as the
// root always is.
func TestStorageDataRootDisk(t *testing.T) {
	p := newProc(t)
	p.mounts("500 400 0:90 / / rw - overlay overlay rw,lowerdir=/x",
		"501 500 254:1 /docker/volumes/v/_data /var/lib/docker rw - ext4 /dev/vda1 rw",
		"502 500 254:1 /docker/containers/c/hosts /etc/hosts rw - ext4 /dev/vda1 rw",
		"503 500 7:9 / /srv/e2e-data rw - ext4 /dev/loop9 rw")
	space := vitals.Space{Total: 100, Used: 40, Free: 55}
	statfs := spaces(map[string]vitals.Space{"/": space, "/var/lib/docker": space, "/srv/e2e-data": space})
	c := &clock{now: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)}
	r := newCollector(p, docker{dataRoot: "/var/lib/docker"}, c, statfs).Collect(t.Context())
	want := []protocol.Filesystem{
		{Path: "/", Total: 100, Used: 40, Free: 55, Device: "overlay", Type: "overlay"},
		{Path: "/var/lib/docker", Total: 100, Used: 40, Free: 55, Device: "/dev/vda1", Type: "ext4", DockerDataRoot: true},
		{Path: "/srv/e2e-data", Total: 100, Used: 40, Free: 55, Device: "/dev/loop9", Type: "ext4"},
	}
	if len(r.Errors) != 0 || !slices.Equal(r.Filesystems, want) {
		t.Errorf("filesystems %+v, errors %+v", r.Filesystems, r.Errors)
	}

	// The data root on a disk under /srv: the disk is the data root's.
	p.mounts(rootMount, "30 22 8:16 / /srv/disk rw - ext4 /dev/sdb rw")
	statfs = spaces(map[string]vitals.Space{"/": space, "/srv/disk/docker": space, "/srv/disk": space})
	r = newCollector(p, docker{dataRoot: "/srv/disk/docker"}, c, statfs).Collect(t.Context())
	want = []protocol.Filesystem{
		{Path: "/", Total: 100, Used: 40, Free: 55, Device: "/dev/sda1", Type: "ext4"},
		{Path: "/srv/disk/docker", Total: 100, Used: 40, Free: 55, Device: "/dev/sdb", Type: "ext4", DockerDataRoot: true},
	}
	if len(r.Errors) != 0 || !slices.Equal(r.Filesystems, want) {
		t.Errorf("a data root under /srv: filesystems %+v, errors %+v", r.Filesystems, r.Errors)
	}
}

// At most protocol.MaxFilesystems are listed, the root's and the data
// root's first; a disk whose space the worker can't read is left out, and
// the errors say why; a mountinfo that can't be read is an error, with the
// root's and the data root's still.
func TestStorageBounds(t *testing.T) {
	p := newProc(t)
	lines := []string{rootMount}
	for i := range protocol.MaxFilesystems + 3 {
		lines = append(lines, fmt.Sprintf("%d 22 8:%d / /srv/d%02d rw - ext4 /dev/sd%c rw", 100+i, 100+i, i, 'b'+i))
	}
	p.mounts(lines...)
	c := &clock{now: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)}
	r := newCollector(p, docker{dataRoot: "/var/lib/docker"}, c, nil).Collect(t.Context())
	if len(r.Filesystems) != protocol.MaxFilesystems || r.Filesystems[0].Path != "/" || !r.Filesystems[0].DockerDataRoot ||
		r.Filesystems[protocol.MaxFilesystems-1].Path != "/srv/d08" {
		t.Errorf("%d filesystems: %+v", len(r.Filesystems), r.Filesystems)
	}

	p.mounts(rootMount, "30 22 8:16 / /srv/a rw - ext4 /dev/sdb rw", "31 22 8:32 / /srv/b rw - ext4 /dev/sdc rw")
	statfs := spaces(map[string]vitals.Space{"/": {Total: 1}, "/srv/b": {Total: 2}})
	r = newCollector(p, nil, c, statfs).Collect(t.Context())
	if len(r.Filesystems) != 2 || r.Filesystems[1].Path != "/srv/b" || len(r.Errors) != 1 ||
		r.Errors[0].Collector != "filesystems" || r.Errors[0].Message != "/srv/a: statfs /srv/a: no such file or directory" {
		t.Errorf("filesystems %+v, errors %+v", r.Filesystems, r.Errors)
	}

	p.write("self/mountinfo", "garbage\n")
	r = newCollector(p, nil, c, nil).Collect(t.Context())
	if len(r.Filesystems) != 1 || r.Filesystems[0].Path != "/" || r.Filesystems[0].Device != "" || len(r.Errors) != 1 {
		t.Errorf("a bad mountinfo: filesystems %+v, errors %+v", r.Filesystems, r.Errors)
	}
}

// The stacks' bind volumes whose directory is under /mnt, /media or /srv,
// and doesn't exist, are missing (#204), by name: not one that the worker
// may not look into, nor one elsewhere, which its sandbox may hide.
func TestMissingVolumes(t *testing.T) {
	p := newProc(t)
	c := &clock{now: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)}
	d := docker{volumes: []vitals.BindVolume{
		{Name: "media_config", Stack: "media", Device: "/srv/media-cluster/config"},
		{Name: "media_cache", Stack: "media", Device: "/srv/media-cluster/cache/"},
		{Name: "media_locked", Stack: "media", Device: "/srv/media-cluster/locked/data"},
		{Name: "media_file", Stack: "media", Device: "/srv/media-cluster/file/data"},
		{Name: "media_home", Stack: "media", Device: "/home/media/data"},
		{Name: "media_tmp", Stack: "media", Device: "/tmp/media"},
		{Name: "media_relative", Stack: "media", Device: "srv/media"},
		{Name: "backup_dumps", Stack: "backup", Device: "/mnt/backup/dumps"},
	}}
	errs := map[string]error{
		"/srv/media-cluster/cache":       fs.ErrNotExist,
		"/srv/media-cluster/locked/data": fs.ErrPermission,
		"/srv/media-cluster/file/data":   &fs.PathError{Op: "stat", Path: "/srv/media-cluster/file/data", Err: syscall.ENOTDIR},
		"/home/media/data":               fs.ErrNotExist,
		"/tmp/media":                     fs.ErrNotExist,
		"/mnt/backup/dumps":              &fs.PathError{Op: "stat", Path: "/mnt/backup/dumps", Err: syscall.ENOENT},
	}
	col := vitals.New(vitals.Options{Proc: p.dir, Docker: d, Now: c.Now,
		Statfs: func(string) (vitals.Space, error) { return vitals.Space{Total: 1}, nil },
		Stat:   func(path string) error { return errs[path] },
		Interfaces: func() ([]vitals.NetInterface, error) {
			return nil, nil
		}})
	r := col.Collect(t.Context())
	want := []protocol.MissingVolume{
		{Name: "backup_dumps", Stack: "backup", Device: "/mnt/backup/dumps"},
		{Name: "media_cache", Stack: "media", Device: "/srv/media-cluster/cache/"},
		{Name: "media_file", Stack: "media", Device: "/srv/media-cluster/file/data"},
	}
	if len(r.Errors) != 0 || !slices.Equal(r.MissingVolumes, want) {
		t.Errorf("missing volumes %+v, errors %+v", r.MissingVolumes, r.Errors)
	}

	// At most protocol.MaxMissingVolumes, the first by name.
	d.volumes = nil
	for i := range protocol.MaxMissingVolumes + 2 {
		d.volumes = append(d.volumes, vitals.BindVolume{Name: fmt.Sprintf("v%02d", i), Stack: "s",
			Device: fmt.Sprintf("/srv/gone/%02d", i)})
	}
	col = vitals.New(vitals.Options{Proc: p.dir, Docker: d, Now: c.Now,
		Statfs: func(string) (vitals.Space, error) { return vitals.Space{Total: 1}, nil },
		Stat:   func(string) error { return fs.ErrNotExist },
		Interfaces: func() ([]vitals.NetInterface, error) {
			return nil, nil
		}})
	r = col.Collect(t.Context())
	if len(r.MissingVolumes) != protocol.MaxMissingVolumes || r.MissingVolumes[0].Name != "v00" {
		t.Errorf("missing volumes %+v", r.MissingVolumes)
	}

	// An engine that doesn't list its volumes: null, and why.
	d.volErr = errors.New("docker: the engine doesn't answer")
	col = vitals.New(vitals.Options{Proc: p.dir, Docker: d, Now: c.Now,
		Statfs: func(string) (vitals.Space, error) { return vitals.Space{Total: 1}, nil },
		Interfaces: func() ([]vitals.NetInterface, error) {
			return nil, nil
		}})
	r = col.Collect(t.Context())
	if r.MissingVolumes != nil || len(r.Errors) != 1 || r.Errors[0].Collector != "volumes" {
		t.Errorf("missing volumes %+v, errors %+v", r.MissingVolumes, r.Errors)
	}
}
