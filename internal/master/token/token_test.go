package token_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/platform/redact"
)

var (
	tokenForm = regexp.MustCompile(`^ml[a-z]_[a-z2-7]{52}$`)
	hashForm  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func TestNew(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range token.Prefixes() {
		for range 100 {
			tok, hash := token.New(p)
			s := string(tok.Reveal())
			if !tokenForm.MatchString(s) {
				t.Fatalf("New(%s) = %q, which doesn't match %s", p, s, tokenForm)
			}
			if !strings.HasPrefix(s, string(p)) {
				t.Fatalf("New(%s) = %q, without its prefix", p, s)
			}
			if !hashForm.MatchString(hash) {
				t.Fatalf("New(%s) hash = %q, want 64 hex digits", p, hash)
			}
			if hash != token.Hash(tok.Reveal()) {
				t.Fatalf("New(%s) hash = %q, want Hash of the token %q", p, hash, token.Hash(tok.Reveal()))
			}
			if !p.Valid(tok.Reveal()) {
				t.Fatalf("%s.Valid(%q) = false", p, s)
			}
			if !token.Matches(tok.Reveal(), hash) {
				t.Fatalf("Matches(%q, its hash) = false", s)
			}
			if seen[s] {
				t.Fatalf("New(%s) returned %q twice", p, s)
			}
			seen[s] = true
		}
	}
}

func TestValid(t *testing.T) {
	tok, _ := token.New(token.Session)
	good := string(tok.Reveal())
	tests := []struct {
		token string
		want  bool
	}{
		{good, true},
		{"mls_" + strings.Repeat("a", 52), true},
		{"mls_" + strings.Repeat("a", 51) + "q", true},
		// The last character's four low bits are always zero.
		{"mls_" + strings.Repeat("a", 51) + "b", false},
		{"mll_" + good[4:], false},
		{good[:len(good)-1], false},
		{good + "a", false},
		{"mls_" + strings.Repeat("A", 52), false},
		{"mls_" + strings.Repeat("1", 52), false},
		{"mls-" + good[4:], false},
		{"", false},
	}
	for _, tt := range tests {
		if got := token.Session.Valid([]byte(tt.token)); got != tt.want {
			t.Errorf("Session.Valid(%q) = %v, want %v", tt.token, got, tt.want)
		}
	}
}

func TestMatches(t *testing.T) {
	tok, hash := token.New(token.Join)
	other, otherHash := token.New(token.Join)
	if token.Matches(tok.Reveal(), otherHash) || token.Matches(other.Reveal(), hash) {
		t.Error("a token matches another token's hash")
	}
	if token.Matches(tok.Reveal(), strings.ToUpper(hash)) {
		t.Error("a token matches its hash in uppercase")
	}
	if token.Matches(tok.Reveal(), "") || token.Matches(nil, hash) {
		t.Error("an empty token or hash matches")
	}
	if token.Hash([]byte("abc")) != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Errorf("Hash(abc) = %s, want the SHA-256 of abc", token.Hash([]byte("abc")))
	}
}

func TestEqual(t *testing.T) {
	a, _ := token.New(token.Setup)
	b, _ := token.New(token.Setup)
	if !token.Equal(a.Reveal(), []byte(string(a.Reveal()))) {
		t.Error("Equal(a, a) = false")
	}
	if token.Equal(a.Reveal(), b.Reveal()) || token.Equal(a.Reveal(), a.Reveal()[:10]) || token.Equal(a.Reveal(), nil) {
		t.Error("Equal of different tokens = true")
	}
}

// The output redactor masks every token, whatever its prefix: its pattern
// in internal/platform/redact matches what New issues.
func TestRedactorMasksTokens(t *testing.T) {
	set := redact.NewSet()
	for _, p := range token.Prefixes() {
		tok, _ := token.New(p)
		if got := set.MaskString("Bearer " + string(tok.Reveal()) + "\n"); got != "Bearer [masked:token]\n" {
			t.Errorf("the redactor masks a %s token as %q", p, got)
		}
	}
}
