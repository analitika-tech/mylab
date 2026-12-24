package password_test

import (
	"math"
	"regexp"
	"testing"
	"testing/cryptotest"

	"github.com/analitika-tech/mylab/internal/master/password"
)

// A generated password has GeneratedLength letters and digits, each of the
// 62 as likely as the others, and no two passwords are the same.
func TestGenerate(t *testing.T) {
	// A fixed seed, so that the counts are the same at each run.
	cryptotest.SetGlobalRandom(t, 1)
	const n = 10000
	valid := regexp.MustCompile(`^[A-Za-z0-9]{24}$`)
	counts := map[rune]int{}
	seen := map[string]bool{}
	for range n {
		pw := password.Generate()
		s := string(pw.Reveal())
		pw.Wipe()
		if !valid.MatchString(s) || seen[s] {
			t.Fatalf("Generate = %q, want 24 letters and digits that it didn't return before", s)
		}
		seen[s] = true
		for _, c := range s {
			counts[c]++
		}
	}
	if len(counts) != 62 {
		t.Fatalf("the passwords have %d different characters, want 62", len(counts))
	}
	// Each character is expected 3871 times, give or take 62. A bias as
	// small as that of b % 62 for every byte b would put eight of them a
	// quarter, 13 standard deviations, above that.
	want := float64(n*password.GeneratedLength) / 62
	for c, got := range counts {
		if math.Abs(float64(got)-want) > 0.08*want {
			t.Errorf("%q is in the passwords %d times, want about %.0f", c, got, want)
		}
	}
}
