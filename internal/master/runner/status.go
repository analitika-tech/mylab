package runner

import (
	"fmt"
	"strconv"
	"strings"
)

// isolationCaps are the capabilities that isolate runs, with their bits
// (linux/capability.h), in the order that the log lists them.
var isolationCaps = []struct {
	name string
	bit  uint
}{
	{"CAP_CHOWN", 0},
	{"CAP_KILL", 5},
	{"CAP_SETGID", 6},
	{"CAP_SETUID", 7},
}

// missingCaps returns the names of the capabilities of isolationCaps that
// the set eff lacks.
func missingCaps(eff uint64) []string {
	var missing []string
	for _, c := range isolationCaps {
		if eff&(1<<c.bit) == 0 {
			missing = append(missing, c.name)
		}
	}
	return missing
}

// statusFields returns the fields of a /proc status file by name. A name
// that shows twice keeps its first value. The kernel escapes a newline in a
// process's name, the one field that a process sets, so no process can add
// a line.
func statusFields(text string) map[string]string {
	fields := make(map[string]string)
	for line := range strings.Lines(text) {
		name, value, ok := strings.Cut(line, ":")
		if _, dup := fields[name]; ok && !dup {
			fields[name] = strings.TrimSpace(value)
		}
	}
	return fields
}

// statusCaps returns a capability set of a status file's fields, such as
// CapEff.
func statusCaps(fields map[string]string, name string) (uint64, error) {
	v, ok := fields[name]
	if !ok {
		return 0, fmt.Errorf("invalid status: no %s field", name)
	}
	caps, err := strconv.ParseUint(v, 16, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid status: invalid %s field %q", name, v)
	}
	return caps, nil
}

// statusIDs returns the IDs of a status file's Uid or Gid field: the real,
// effective, saved and filesystem ones.
func statusIDs(fields map[string]string, name string) ([4]int, error) {
	var ids [4]int
	v := strings.Fields(fields[name])
	if len(v) != len(ids) {
		return ids, fmt.Errorf("invalid status: invalid %s field %q", name, fields[name])
	}
	for i, s := range v {
		id, err := strconv.ParseUint(s, 10, 32)
		if err != nil {
			return ids, fmt.Errorf("invalid status: invalid %s field %q", name, fields[name])
		}
		ids[i] = int(id)
	}
	return ids, nil
}

// signalledBy reports whether the process of a status file is one that
// kill(-1, SIGKILL) from uid kills, and that is still alive: its real or
// saved uid is uid, and it isn't a zombie.
func signalledBy(text string, uid int) (bool, error) {
	fields := statusFields(text)
	uids, err := statusIDs(fields, "Uid")
	if err != nil {
		return false, err
	}
	state := fields["State"]
	if state == "" {
		return false, fmt.Errorf("invalid status: no State field")
	}
	// Z is a zombie, and X a process that's being reaped.
	return (uids[0] == uid || uids[2] == uid) && state[0] != 'Z' && state[0] != 'X', nil
}
