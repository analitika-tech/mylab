package buildinfo

import "testing"

func TestAtLeast(t *testing.T) {
	tests := []struct {
		v, minimum string
		want       bool
	}{
		{"1.2.3", "1.2.3", true},
		{"1.2.4", "1.2.3", true},
		{"1.3.0", "1.2.9", true},
		{"2.0.0", "1.99.99", true},
		{"1.2.2", "1.2.3", false},
		{"0.9.9", "1.0.0", false},

		// Numbers compare numerically, at any size.
		{"1.10.0", "1.9.0", true},
		{"1.2.99999999999999999999", "1.2.3", true},
		{"1.2.3", "1.2.99999999999999999999", false},

		// A leading "v", as in git tags, on either side.
		{"v1.2.3", "1.2.3", true},
		{"1.2.3", "v1.2.4", false},

		// Pre-releases sort before their release.
		{"1.0.0-rc.1", "1.0.0", false},
		{"1.0.0", "1.0.0-rc.1", true},
		{DevVersion, "0.0.1", false},
		{DevVersion, "0.0.0", false},
		{DevVersion, DevVersion, true},

		// Hyphens inside a pre-release, as git describe gives between tags.
		{"v1.2.3-4-gabc1234", "1.2.3", false},
		{"v1.2.3-4-gabc1234-dirty", "1.2.2", true},

		// Build metadata is ignored.
		{"1.0.0+build.1", "1.0.0", true},
		{"1.0.0", "1.0.0+build.9", true},
		{"1.0.0-rc.1+build.1", "1.0.0-rc.1+build.2", true},
	}
	for _, tt := range tests {
		got, err := AtLeast(tt.v, tt.minimum)
		if err != nil {
			t.Errorf("AtLeast(%q, %q): unexpected error %v", tt.v, tt.minimum, err)
			continue
		}
		if got != tt.want {
			t.Errorf("AtLeast(%q, %q) = %v, want %v", tt.v, tt.minimum, got, tt.want)
		}
	}
}

// TestAtLeastPrecedence checks the precedence example from SemVer 2.0.0 §11:
// 1.0.0-alpha < 1.0.0-alpha.1 < 1.0.0-alpha.beta < 1.0.0-beta <
// 1.0.0-beta.2 < 1.0.0-beta.11 < 1.0.0-rc.1 < 1.0.0.
func TestAtLeastPrecedence(t *testing.T) {
	checkOrder(t, []string{
		"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta",
		"1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0",
	})
}

// TestAtLeastBuilds checks that the versions of build/version.sh are ordered
// as the builds and the releases go (REL-02), and are at least a minimum
// worker version of the release that they lead to.
func TestAtLeastBuilds(t *testing.T) {
	checkOrder(t, []string{
		"0.1.0-0",
		"0.1.0-dev.99", "0.1.0-dev.312", "0.1.0-dev.312.dirty", "0.1.0-dev.313",
		"0.1.0-rc.1", "0.1.0-rc.1.dev.3", "0.1.0-rc.1.dev.10", "0.1.0-rc.2", "0.1.0",
		"0.1.1-dev.0.dirty", "0.1.1-dev.5", "0.1.1",
	})
}

// checkOrder checks AtLeast on each pair of the versions, which are in
// ascending order.
func checkOrder(t *testing.T, ordered []string) {
	t.Helper()
	for i, lower := range ordered {
		for _, higher := range ordered[i+1:] {
			if ok, err := AtLeast(higher, lower); err != nil || !ok {
				t.Errorf("AtLeast(%q, %q) = %v, %v; want true", higher, lower, ok, err)
			}
			if ok, err := AtLeast(lower, higher); err != nil || ok {
				t.Errorf("AtLeast(%q, %q) = %v, %v; want false", lower, higher, ok, err)
			}
		}
	}
}

func TestAtLeastInvalid(t *testing.T) {
	invalid := []string{
		"",
		"v",
		"1",
		"1.2",
		"1.2.3.4",
		"01.2.3",     // leading zero
		"1.02.3",     // leading zero
		"1.2.03",     // leading zero
		"-1.2.3",     // sign
		"1.2.3-",     // empty pre-release
		"1.2.3-01",   // numeric pre-release identifier with a leading zero
		"1.2.3-a..b", // empty identifier
		"1.2.3-a_b",  // character outside [0-9A-Za-z-]
		"1.2.3+",     // empty build metadata
		"1.2.3+a+b",  // "+" inside build metadata
		"V1.2.3",     // only a lowercase "v" prefix
		"vv1.2.3",    // only one "v" prefix
		"abc1234",    // a bare commit hash
		"1.2.x",
		" 1.2.3",
		"1.2.3.dirty", // why build/version.sh gives 1.2.4-dev.0.dirty
	}
	for _, v := range invalid {
		if _, err := AtLeast(v, "1.0.0"); err == nil {
			t.Errorf("AtLeast(%q, \"1.0.0\"): want an error", v)
		}
		if _, err := AtLeast("1.0.0", v); err == nil {
			t.Errorf("AtLeast(\"1.0.0\", %q): want an error", v)
		}
	}

	// Valid edge cases, for contrast.
	for _, v := range []string{"0.0.0", "1.2.3-0a", "1.2.3-a-b", "1.2.3--", "1.2.3+001", "1.2.3+a-b.c"} {
		if _, err := AtLeast(v, "0.0.0"); err != nil {
			t.Errorf("AtLeast(%q, \"0.0.0\"): unexpected error %v", v, err)
		}
	}
}
