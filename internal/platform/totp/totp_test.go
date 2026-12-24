package totp

import (
	"bytes"
	"net/url"
	"strings"
	"testing"
	"time"
)

// rfcSecret is the SHA-1 secret of RFC 6238's test vectors.
var rfcSecret = []byte("12345678901234567890")

// TestRFC6238Vectors checks the SHA-1 test vectors of RFC 6238's appendix B,
// with 8 digits as the RFC gives them, and the codes of 6 digits, their last
// six.
func TestRFC6238Vectors(t *testing.T) {
	for _, tc := range []struct {
		unix int64
		want string
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	} {
		step := Step(time.Unix(tc.unix, 0))
		if got := hotp(rfcSecret, step, 8); got != tc.want {
			t.Errorf("at %d: hotp = %s, want %s", tc.unix, got, tc.want)
		}
		if got := Code(rfcSecret, step); got != tc.want[2:] {
			t.Errorf("at %d: Code = %s, want %s", tc.unix, got, tc.want[2:])
		}
	}
}

// TestRFC4226Vectors checks HOTP's test vectors of RFC 4226's appendix D.
func TestRFC4226Vectors(t *testing.T) {
	want := []string{"755224", "287082", "359152", "969429", "338314", "254676", "287922", "162583", "399871", "520489"}
	for i, w := range want {
		if got := hotp(rfcSecret, int64(i), 6); got != w {
			t.Errorf("counter %d: %s, want %s", i, got, w)
		}
	}
}

func TestMatch(t *testing.T) {
	now := time.Unix(1111111111, 0)
	cur := Step(now)
	for _, tc := range []struct {
		name  string
		code  string
		after int64
		step  int64
		ok    bool
	}{
		{"the current step", Code(rfcSecret, cur), 0, cur, true},
		{"one step behind", Code(rfcSecret, cur-1), 0, cur - 1, true},
		{"one step ahead", Code(rfcSecret, cur+1), 0, cur + 1, true},
		{"two steps behind", Code(rfcSecret, cur-2), 0, 0, false},
		{"two steps ahead", Code(rfcSecret, cur+2), 0, 0, false},
		{"accepted already", Code(rfcSecret, cur), cur, 0, false},
		{"older than the last accepted", Code(rfcSecret, cur-1), cur, 0, false},
		{"after the last accepted", Code(rfcSecret, cur+1), cur, cur + 1, true},
		{"with a space", Code(rfcSecret, cur)[:3] + " " + Code(rfcSecret, cur)[3:], 0, cur, true},
		{"too short", "12345", 0, 0, false},
		{"empty", "", 0, 0, false},
		{"letters", "abcdef", 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step, ok := Match(rfcSecret, tc.code, now, tc.after)
			if ok != tc.ok || step != tc.step {
				t.Errorf("Match = %d, %t, want %d, %t", step, ok, tc.step, tc.ok)
			}
		})
	}
}

func TestEncodeDecode(t *testing.T) {
	s := NewSecret()
	if len(s) != SecretLen {
		t.Fatalf("NewSecret: %d bytes, want %d", len(s), SecretLen)
	}
	enc := Encode(s)
	if strings.ContainsAny(enc, "=abcdefghijklmnopqrstuvwxyz") {
		t.Errorf("Encode = %q: padded, or not in capitals", enc)
	}
	for _, in := range []string{enc, strings.ToLower(enc), enc[:4] + " " + enc[4:8] + "-" + enc[8:]} {
		got, err := Decode(in)
		if err != nil || !bytes.Equal(got, s) {
			t.Errorf("Decode(%q) = %x, %v, want %x", in, got, err, s)
		}
	}
	if _, err := Decode("not base32!"); err == nil {
		t.Error("Decode of a string that isn't base32: no error")
	}
}

func TestURI(t *testing.T) {
	u, err := url.Parse(URI("my-lab", "ada@example.com", rfcSecret))
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "otpauth" || u.Host != "totp" || u.Path != "/my-lab:ada@example.com" {
		t.Errorf("URI = %s: scheme, type or label", u)
	}
	q := u.Query()
	for k, want := range map[string]string{"secret": Encode(rfcSecret), "issuer": "my-lab", "algorithm": "SHA1", "digits": "6", "period": "30"} {
		if q.Get(k) != want {
			t.Errorf("URI's %s = %q, want %q", k, q.Get(k), want)
		}
	}
}

func TestLooksLikeCode(t *testing.T) {
	for s, want := range map[string]bool{"123456": true, "123 456": true, "12345": false, "abcd-efgh-ijkl-mnop": false, "1234567": false} {
		if got := LooksLikeCode(s); got != want {
			t.Errorf("LooksLikeCode(%q) = %t, want %t", s, got, want)
		}
	}
}
