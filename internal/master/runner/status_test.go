package runner

import (
	"slices"
	"strings"
	"testing"
)

// procStatus is a /proc/<pid>/status of a thread of the kill helper, as
// Linux 6.12 writes it, whose name is a newline, escaped.
const procStatus = `Name:	a\nUid:	0	0	0	0
Umask:	0022
State:	S (sleeping)
Tgid:	512
Ngid:	0
Pid:	512
PPid:	498
TracerPid:	0
Uid:	20001	20001	20001	20001
Gid:	20001	20001	20001	20001
FDSize:	64
Groups:	
NStgid:	512
NSpid:	512
NSpgid:	512
NSsid:	498
Kthread:	0
VmPeak:	 1233424 kB
Threads:	5
SigQ:	0/31277
CapInh:	0000000000000000
CapPrm:	0000000000000000
CapEff:	0000000000000000
CapBnd:	00000000000000e1
CapAmb:	0000000000000000
NoNewPrivs:	0
Seccomp:	2
`

// withField returns procStatus with the field name's line replaced by line,
// or deleted when line is "".
func withField(name, line string) string {
	var b strings.Builder
	for l := range strings.Lines(procStatus) {
		if strings.HasPrefix(l, name+":") {
			if line != "" {
				b.WriteString(line + "\n")
			}
			continue
		}
		b.WriteString(l)
	}
	return b.String()
}

func TestStatusFields(t *testing.T) {
	f := statusFields(procStatus)
	ids, err := statusIDs(f, "Uid")
	if err != nil || ids != [4]int{20001, 20001, 20001, 20001} {
		t.Errorf(`statusIDs("Uid") = %v, %v; want the Uid line's, not the name's`, ids, err)
	}
	if ids, err := statusIDs(f, "Gid"); err != nil || ids != [4]int{20001, 20001, 20001, 20001} {
		t.Errorf(`statusIDs("Gid") = %v, %v`, ids, err)
	}
	if caps, err := statusCaps(f, "CapBnd"); err != nil || caps != 0xe1 {
		t.Errorf(`statusCaps("CapBnd") = %#x, %v; want 0xe1`, caps, err)
	}
	if g, ok := f["Groups"]; !ok || g != "" {
		t.Errorf("Groups = %q, %t; want an empty field", g, ok)
	}
	if f["VmPeak"] != "1233424 kB" || f["Name"] != `a\nUid:	0	0	0	0` {
		t.Errorf("VmPeak = %q and Name = %q", f["VmPeak"], f["Name"])
	}
	// The first of two lines counts.
	if f := statusFields("Uid:\t1 1 1 1\nUid:\t0 0 0 0\n"); f["Uid"] != "1 1 1 1" {
		t.Errorf("Uid = %q, want the first line's", f["Uid"])
	}
}

func TestStatusErrors(t *testing.T) {
	tests := []struct {
		name, status, field, want string
	}{
		{"no CapEff", withField("CapEff", ""), "CapEff", "invalid status: no CapEff field"},
		{"CapEff not hex", withField("CapEff", "CapEff:\t00000000000000g1"), "CapEff", `invalid CapEff field "00000000000000g1"`},
		{"CapEff too long", withField("CapEff", "CapEff:\t10000000000000000"), "CapEff", "invalid CapEff field"},
		{"no Uid", withField("Uid", ""), "Uid", `invalid status: invalid Uid field ""`},
		{"three uids", withField("Uid", "Uid:\t1\t1\t1"), "Uid", `invalid Uid field "1\t1\t1"`},
		{"five uids", withField("Uid", "Uid:\t1\t1\t1\t1\t1"), "Uid", "invalid Uid field"},
		{"a negative uid", withField("Uid", "Uid:\t-1\t1\t1\t1"), "Uid", "invalid Uid field"},
		{"a uid above 2^32-1", withField("Uid", "Uid:\t4294967296\t1\t1\t1"), "Uid", "invalid Uid field"},
	}
	for _, tt := range tests {
		f := statusFields(tt.status)
		var err error
		if strings.HasPrefix(tt.field, "Cap") {
			_, err = statusCaps(f, tt.field)
		} else {
			_, err = statusIDs(f, tt.field)
		}
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: the error is %v, want one with %q", tt.name, err, tt.want)
		}
	}
}

func TestSignalledBy(t *testing.T) {
	tests := []struct {
		name, status string
		uid          int
		want         bool
	}{
		{"the uid's process", procStatus, 20001, true},
		{"another uid's", procStatus, 20002, false},
		{"real uid", withField("Uid", "Uid:\t20001\t10001\t10001\t10001"), 20001, true},
		{"saved uid", withField("Uid", "Uid:\t10001\t10001\t20001\t10001"), 20001, true},
		// kill(2) doesn't look at the effective or the filesystem uid.
		{"effective uid", withField("Uid", "Uid:\t10001\t20001\t10001\t10001"), 20001, false},
		{"filesystem uid", withField("Uid", "Uid:\t10001\t10001\t10001\t20001"), 20001, false},
		{"a zombie", withField("State", "State:\tZ (zombie)"), 20001, false},
		{"a process being reaped", withField("State", "State:\tX (dead)"), 20001, false},
		{"a stopped process", withField("State", "State:\tT (stopped)"), 20001, true},
	}
	for _, tt := range tests {
		if got, err := signalledBy(tt.status, tt.uid); err != nil || got != tt.want {
			t.Errorf("%s: signalledBy = %t, %v; want %t", tt.name, got, err, tt.want)
		}
	}
	for _, status := range []string{withField("State", ""), withField("State", "State:"), withField("Uid", "")} {
		if _, err := signalledBy(status, 20001); err == nil {
			t.Errorf("signalledBy(%q) = nil, want an error", status)
		}
	}
}

func TestMissingCaps(t *testing.T) {
	tests := []struct {
		eff  uint64
		want []string
	}{
		{0, []string{"CAP_CHOWN", "CAP_KILL", "CAP_SETGID", "CAP_SETUID"}},
		{0xe1, nil},
		{0x1ffffffffff, nil},
		{0x21, []string{"CAP_SETGID", "CAP_SETUID"}},
		{0xc0, []string{"CAP_CHOWN", "CAP_KILL"}},
		{0xe0, []string{"CAP_CHOWN"}},
		{0xc1, []string{"CAP_KILL"}},
		{0xa1, []string{"CAP_SETGID"}},
		{0x61, []string{"CAP_SETUID"}},
		{0x1e, []string{"CAP_CHOWN", "CAP_KILL", "CAP_SETGID", "CAP_SETUID"}},
	}
	for _, tt := range tests {
		if got := missingCaps(tt.eff); !slices.Equal(got, tt.want) {
			t.Errorf("missingCaps(%#x) = %q, want %q", tt.eff, got, tt.want)
		}
	}
}
