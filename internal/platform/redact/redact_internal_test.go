package redact

import (
	"bytes"
	"encoding/base64"
	"math/rand/v2"
	"regexp"
	"slices"
	"testing"

	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// tokenRE matches a token at the start of a string.
var tokenRE = regexp.MustCompile(`^ml[a-z]_[a-z2-7]{52}`)

// naiveMask masks b as the package documentation says, the slow way: from
// the left, at each position, the longest pattern or token that starts
// there, with a literal pattern of a token's length keeping its label.
func naiveMask(s *Set, b []byte) []byte {
	var out []byte
	for i := 0; i < len(b); {
		n, replacement := 0, []byte(nil)
		for _, p := range s.patterns {
			if len(p.value) > n && bytes.HasPrefix(b[i:], p.value) {
				n, replacement = len(p.value), p.replacement
			}
		}
		if tokenRE.Match(b[i:]) && tokenLen > n {
			n, replacement = tokenLen, tokenReplacement
		}
		if n == 0 {
			out = append(out, b[i])
			i++
			continue
		}
		out = append(out, replacement...)
		i += n
	}
	return out
}

// Mask agrees with naiveMask: the fast skips of the positions where no
// pattern starts skip none where one does.
func TestMaskAgreesWithNaiveMask(t *testing.T) {
	values := []string{"s3cr3t~~~???>>>pa55w0rd!", "abcdef", "abcdefg", "ab\"c\\abcd", "pässwörd😀",
		"-----BEGIN KEY-----\nQyNTUxOQAAACBt3pHZbWj6aRdd0bLmDzLNa0MwUeK8\n-----END KEY-----",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef&<>"}
	var secrets []Secret
	for i, v := range values {
		secrets = append(secrets, Secret{Label: string(rune('a' + i)), Value: secret.FromString(v)})
	}
	s := NewSet(secrets...)
	token := "mls_" + "abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrst"

	// The pieces of the inputs: the values, their other forms, their base64
	// at each offset in each alphabet, tokens, and ordinary text.
	var pieces [][]byte
	for _, v := range values {
		pieces = append(pieces, forms([]byte(v))...)
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			for _, before := range []string{"", "u", "us", "usr:"} {
				for _, after := range []string{"", "\n", "@x"} {
					e := enc.AppendEncode(nil, []byte(before+v+after))
					pieces = append(pieces, e)
					for _, width := range wrapWidths {
						pieces = append(pieces, wrap(e, width))
					}
				}
			}
		}
	}
	// A docker config's auth, and the config in base64.
	auth := base64.StdEncoding.EncodeToString([]byte("robot:" + values[0]))
	config := `{"auths":{"r":{"password":"` + string(jsonEscape([]byte(values[3]), false)) + `","auth":"` + auth + `"}}}`
	pieces = append(pieces, []byte(auth), base64.StdEncoding.AppendEncode(nil, []byte(config)))
	pieces = append(pieces, []byte(token), []byte("TASK [deploy] ****\n"), []byte("changed: [web1]\n"))
	const chars = "abcdefYWJjZGVmczNjcjN0+/-_=\n \"\\ml_s2"

	r := rand.New(rand.NewPCG(9, 10)) //nolint:gosec // G404: a seeded generator, so that a failure can be replayed.
	for range 5000 {
		var in []byte
		for range r.IntN(12) {
			switch r.IntN(3) {
			case 0:
				p := pieces[r.IntN(len(pieces))]
				// Whole, or cut at either end.
				from, to := 0, len(p)
				if r.IntN(2) == 0 {
					a, b := r.IntN(len(p)+1), r.IntN(len(p)+1)
					from, to = min(a, b), max(a, b)
				}
				in = append(in, p[from:to]...)
			default:
				for range r.IntN(8) {
					in = append(in, chars[r.IntN(len(chars))])
				}
			}
		}
		if got, want := s.Mask(in), naiveMask(s, in); !bytes.Equal(got, want) {
			t.Fatalf("Mask(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// Every pattern is at least MinLen bytes long, which the skips of mask
// rely on, and no base64 form is shorter than MinBase64Len characters,
// padding not counted.
func TestFormLengths(t *testing.T) {
	for n := MinLen; n <= 40; n++ {
		v := bytes.Repeat([]byte("q~?"), n)[:n]
		for _, f := range forms(v) {
			if len(f) < MinLen {
				t.Errorf("a form of a value of %d bytes has %d: %q", n, len(f), f)
			}
		}
		for _, f := range base64Forms(v, forms(v)[1:4]) {
			if l := len(bytes.TrimRight(f, "=")); l < MinBase64Len {
				t.Errorf("a base64 form of a value of %d bytes has %d characters: %q", n, l, f)
			}
		}
	}
}

// Mask and a Writer agree with naiveMask on two values' base64 at any
// offset, in any alphabet, between other bytes, and the characters of a
// value's bits alone don't survive, when it has every form (from the
// security review of #249).
func FuzzMaskAgreesWithNaiveMask(f *testing.F) {
	f.Add([]byte("abcdefgh"), []byte("abcdefghij"), []byte("u:"), []byte("@x"), []byte("mlx_ YWJj"), uint8(3))
	f.Add([]byte("s3cr3t~?"), []byte("\xff\xfe\xfd\xfc\xfb\xfa\xf9"), []byte(""), []byte(""), []byte("=="), uint8(1))
	encodings := []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding}
	f.Fuzz(func(t *testing.T, a, b, before, after, between []byte, k uint8) {
		if len(a) > 64 || len(b) > 64 || len(before) > 8 || len(after) > 8 || len(between) > 64 {
			return
		}
		s := NewSet(Secret{Label: "A", Value: secret.New(bytes.Clone(a))}, Secret{Label: "B", Value: secret.New(bytes.Clone(b))})
		enc := encodings[int(k)%len(encodings)]
		encode := func(v []byte) []byte { return enc.AppendEncode(nil, slices.Concat(before, v, after)) }
		in := slices.Concat(between, encode(a), between, encode(b), a, between)
		want := naiveMask(s, in)
		if got := s.Mask(in); !bytes.Equal(got, want) {
			t.Fatalf("Mask(%q)\n got %q\nwant %q", in, got, want)
		}
		step := 1 + int(k)%7
		var out bytes.Buffer
		w := NewWriter(&out, s)
		for i := 0; i < len(in); i += step {
			_, _ = w.Write(in[i:min(len(in), i+step)])
		}
		_ = w.Close()
		if !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("a Writer, %d bytes at a time, of %q\n got %q\nwant %q", step, in, out.Bytes(), want)
		}
		if len(a) >= 7 && bytes.Equal(bytes.TrimSpace(a), a) {
			e := encode(a)
			inner := e[(8*len(before)+5)/6 : 8*(len(before)+len(a))/6]
			if len(inner) >= MinBase64Len && bytes.Contains(s.Mask(e), inner) {
				t.Fatalf("the characters %q of %q's bits alone survive in %q", inner, a, s.Mask(e))
			}
		}
	})
}
