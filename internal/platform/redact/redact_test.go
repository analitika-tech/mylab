package redact_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/platform/redact"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// set returns the set of the values, each labeled by its key.
func set(values map[string]string) *redact.Set {
	var secrets []redact.Secret
	for label, v := range values {
		secrets = append(secrets, redact.Secret{Label: label, Value: secret.FromString(v)})
	}
	return redact.NewSet(secrets...)
}

// token is a well-formed session token.
var token = "mls_" + strings.Repeat("abcdefghijklmnopqrstuvwxyz234567", 2)[:52]

const sshKey = `-----BEGIN OPENSSH PRIVATE KEY-----
b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW
QyNTUxOQAAACBt3pHZbWj6aRdd0bLmDzLNa0MwUeK8+5cNkR5WtZ9TsQAAAJjc1YdV3NWH
-----END OPENSSH PRIVATE KEY-----
`

func TestMask(t *testing.T) {
	tests := []struct {
		name   string
		values map[string]string
		in     string
		want   string
	}{
		{
			name:   "raw",
			values: map[string]string{"db_password": "hunter2hunter2"},
			in:     "password=hunter2hunter2\n",
			want:   "password=[masked:db_password]\n",
		},
		{
			name:   "white space around the value",
			values: map[string]string{"db_password": "  hunter2hunter2\n"},
			in:     "password=hunter2hunter2 \n",
			want:   "password=[masked:db_password] \n",
		},
		{
			name:   "JSON-escaped",
			values: map[string]string{"v": `pa"ss\wo` + "\trd"},
			in:     `{"v": "pa\"ss\\wo\trd"}`,
			want:   `{"v": "[masked:v]"}`,
		},
		{
			name:   "JSON-escaped as Python does by default",
			values: map[string]string{"v": "pässwörd😀"},
			in:     `{"v": "pässwörd😀"} and pässwörd😀`,
			want:   `{"v": "[masked:v]"} and [masked:v]`,
		},
		{
			name:   "JSON-escaped as Go does",
			values: map[string]string{"v": "a<b>&cdef"},
			in:     `{"v":"a<b>&cdef"}`,
			want:   `{"v":"[masked:v]"}`,
		},
		{
			name:   "URL query-escaped",
			values: map[string]string{"registry": "p@ss w/rd&x"},
			in:     "GET /login?password=p%40ss+w%2Frd%26x HTTP/1.1",
			want:   "GET /login?password=[masked:registry] HTTP/1.1",
		},
		{
			name:   "URL path-escaped",
			values: map[string]string{"registry": "p@ss w/rd&x"},
			in:     "https://user:p@ss%20w%2Frd&x@registry.example.com",
			want:   "https://user:[masked:registry]@registry.example.com",
		},
		{
			name:   "adjacent values",
			values: map[string]string{"a": "secretAA", "b": "secretBB"},
			in:     "secretAAsecretBBsecretAA",
			want:   "[masked:a][masked:b][masked:a]",
		},
		{
			name:   "overlapping values: the leftmost wins",
			values: map[string]string{"a": "abcdefgh", "b": "efghijkl"},
			in:     "xabcdefghijklx",
			want:   "x[masked:a]ijklx",
		},
		{
			name:   "overlapping values: the longest wins",
			values: map[string]string{"short": "abcd1234", "long": "abcd1234wxyz"},
			in:     "abcd1234wxyz abcd1234wxy",
			want:   "[masked:long] [masked:short]wxy",
		},
		{
			name:   "a line of a multi-line key",
			values: map[string]string{"ssh_key": sshKey},
			in:     "fatal: QyNTUxOQAAACBt3pHZbWj6aRdd0bLmDzLNa0MwUeK8+5cNkR5WtZ9TsQAAAJjc1YdV3NWH\n",
			want:   "fatal: [masked:ssh_key]\n",
		},
		{
			name:   "a whole multi-line key",
			values: map[string]string{"ssh_key": sshKey},
			in:     "key: " + sshKey,
			want:   "key: [masked:ssh_key]\n",
		},
		{
			name:   "the PEM lines aren't secret",
			values: map[string]string{"ssh_key": sshKey},
			in:     "-----BEGIN OPENSSH PRIVATE KEY-----",
			want:   "-----BEGIN OPENSSH PRIVATE KEY-----",
		},
		{
			name:   "a token",
			values: nil,
			in:     "Authorization: Bearer " + token + "\n",
			want:   "Authorization: Bearer [masked:token]\n",
		},
		{
			name:   "not a token",
			values: nil,
			in:     "mls_" + strings.ToUpper(token[4:]) + " " + token[:55] + " mlS_" + token[4:],
			want:   "mls_" + strings.ToUpper(token[4:]) + " " + token[:55] + " mlS_" + token[4:],
		},
		{
			name:   "a token that is a value keeps the value's label",
			values: map[string]string{"api_token": token},
			in:     token,
			want:   "[masked:api_token]",
		},
		{
			name:   "values shorter than 4 bytes are ignored",
			values: map[string]string{"short": "abc", "spaces": "  ab  ", "ok": "abcd"},
			in:     "abc ab abcd",
			want:   "abc ab [masked:ok]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := set(tt.values)
			if got := s.MaskString(tt.in); got != tt.want {
				t.Errorf("MaskString(%q)\n got %q\nwant %q", tt.in, got, tt.want)
			}
			// However the input is chunked, a Writer agrees.
			checkChunkings(t, s, []byte(tt.in))
		})
	}
}

// checkChunkings checks that a Writer masks in as Mask does, however it's
// split into 1, 2, 3 or N chunks.
func checkChunkings(t *testing.T, s *redact.Set, in []byte) {
	t.Helper()
	want := s.Mask(in)
	check := func(chunks [][]byte) {
		t.Helper()
		if got := writeChunks(t, s, chunks); !bytes.Equal(got, want) {
			t.Fatalf("a Writer, given %q\n got %q\nwant %q", chunks, got, want)
		}
	}
	check([][]byte{in})
	for i := range len(in) + 1 {
		check([][]byte{in[:i], in[i:]})
		for j := i; j <= len(in); j++ {
			check([][]byte{in[:i], in[i:j], in[j:]})
		}
	}
	for size := 1; size < len(in); size++ {
		var chunks [][]byte
		for rest := in; len(rest) > 0; {
			n := min(size, len(rest))
			chunks, rest = append(chunks, rest[:n]), rest[n:]
		}
		check(chunks)
	}
}

// writeChunks writes the chunks to a Writer with s, closes it, and returns
// what it wrote.
func writeChunks(t *testing.T, s *redact.Set, chunks [][]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := redact.NewWriter(&out, s)
	for _, c := range chunks {
		if n, err := w.Write(c); n != len(c) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// The base64 encodings: both alphabets, padded and not.
var base64Encodings = []struct {
	name string
	enc  *base64.Encoding
}{
	{"standard", base64.StdEncoding},
	{"standard, unpadded", base64.RawStdEncoding},
	{"URL-safe", base64.URLEncoding},
	{"URL-safe, unpadded", base64.RawURLEncoding},
}

// b64 returns s in standard base64.
func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// maskedBase64 returns the encoding of before+value+after with the value
// masked: the characters from the first that holds bits of the value alone
// replaced, up to the last such character, or to the end of the encoding,
// padding included, when nothing comes after the value. A base64 character
// holds 6 bits, and the value's are the bits from 8*len(before) to
// 8*len(before+value).
//
// A character that holds the value's last bits and after's first ones is
// replaced too when those are zeros, as a newline's are: it's then the
// character that ends the value's encoding up to the end.
func maskedBase64(enc *base64.Encoding, before, value, after, replacement string) string {
	e := enc.EncodeToString([]byte(before + value + after))
	first := (8*len(before) + 5) / 6
	last := len(e)
	if after != "" {
		bits := 8 * len(before+value)
		last = bits / 6
		if r := bits % 6; r != 0 && after[0]>>(2+r) == 0 {
			last++
		}
	}
	return e[:first] + replacement + e[last:]
}

// A value in base64 is masked at each offset of a longer encoded string,
// in both alphabets, padded and not, at the string's end or inside it.
func TestMaskBase64(t *testing.T) {
	// 24, 25 and 26 bytes, whose encodings have + and / at every offset.
	values := []string{
		"s3cr3t~~~???>>>pa55w0rd!",
		"s3cr3t~~~???>>>pa55w0rd!!",
		"s3cr3t~~~???>>>pa55w0rd!!!",
	}
	// Bytes before the value, from offset 0 to 2 of a group, with whole
	// groups before or not, as a Basic auth header's user: has.
	befores := []string{"", "u", "us", "usr", "user", "user:", "admin:"}
	afters := []string{"", "\n", "@db.example.test:5432/app"}
	for _, e := range base64Encodings {
		for _, v := range values {
			for _, before := range befores {
				for _, after := range afters {
					name := fmt.Sprintf("%s/%d bytes/%d before/%d after", e.name, len(v), len(before), len(after))
					t.Run(name, func(t *testing.T) {
						s := set(map[string]string{"pw": v})
						encoded := e.enc.EncodeToString([]byte(before + v + after))
						if e.enc == base64.URLEncoding && !strings.ContainsAny(encoded, "-_") {
							t.Fatalf("%q has no character of the URL-safe alphabet: the case means nothing", encoded)
						}
						in := "data: " + encoded + "\n"
						want := "data: " + maskedBase64(e.enc, before, v, after, "[masked:pw]") + "\n"
						if got := s.MaskString(in); got != want {
							t.Errorf("MaskString(%q)\n got %q\nwant %q", in, got, want)
						}
						// The 26-byte value, at the end of a string, in a
						// Writer, however the stream is chunked.
						if len(v) == 26 && after == "" {
							checkChunkings(t, s, []byte(in))
						}
					})
				}
			}
		}
	}
}

func TestMaskBase64Examples(t *testing.T) {
	const pw = "correct-horse-battery" // 21 bytes.
	tests := []struct {
		name   string
		values map[string]string
		in     string
		want   string
	}{
		{
			name:   "a Basic auth header",
			values: map[string]string{"pw": pw},
			in:     "Authorization: Basic " + b64("admin:"+pw) + "\n",
			want:   "Authorization: Basic " + b64("admin:")[:8] + "[masked:pw]\n",
		},
		{
			name:   "a Kubernetes Secret's data",
			values: map[string]string{"DB_PASSWORD": pw},
			in:     "data:\n  password: " + b64(pw) + "\n  url: " + b64("postgres://app:"+pw+"@db:5432/app") + "\n",
			want: "data:\n  password: [masked:DB_PASSWORD]\n  url: " +
				maskedBase64(base64.StdEncoding, "postgres://app:", pw, "@db:5432/app", "[masked:DB_PASSWORD]") + "\n",
		},
		{
			name:   "a Docker config's auth",
			values: map[string]string{"registry": pw},
			in:     `{"auths": {"registry.example.test": {"auth": "` + b64("deploy:"+pw) + `"}}}`,
			want: `{"auths": {"registry.example.test": {"auth": "` +
				maskedBase64(base64.StdEncoding, "deploy:", pw, "", "[masked:registry]") + `"}}}`,
		},
		{
			name:   "echo | base64, with the newline",
			values: map[string]string{"pw": pw + "abc"},
			in:     b64(pw+"abc\n") + "\n",
			want:   "[masked:pw]" + b64("\n") + "\n",
		},
		{
			name:   "the plain value beside its base64",
			values: map[string]string{"pw": pw},
			in:     pw + " " + b64(pw),
			want:   "[masked:pw] [masked:pw]",
		},
		{
			name:   "two values' base64",
			values: map[string]string{"a": "first-secret", "b": "second-secret"},
			in:     b64("first-secret") + " " + b64("x:second-secret"),
			want:   "[masked:a] " + maskedBase64(base64.StdEncoding, "x:", "second-secret", "", "[masked:b]"),
		},
		{
			name:   "a value of 5 bytes: its base64 is too short to mask",
			values: map[string]string{"short": "abcde"},
			in:     "abcde " + b64("abcde") + " " + b64("x:abcde") + " " + b64("xy:abcde"),
			want:   "[masked:short] " + b64("abcde") + " " + b64("x:abcde") + " " + b64("xy:abcde"),
		},
		{
			// At offsets 1 and 2, the characters of 6 bytes alone are 7:
			// only the forms up to the end are long enough. At offset 0,
			// they're 8.
			name:   "a value of 6 bytes: its base64 whole, at the end, and inside at offset 0",
			values: map[string]string{"six": "abcdef"},
			in: b64("abcdef") + " " + b64("x:abcdef") + " " + b64("xyz:abcdef") + " " +
				b64("x:abcdef@") + " " + b64("xyz:abcdef@") + " " + b64("xyzabcdef@"),
			want: "[masked:six] " + maskedBase64(base64.StdEncoding, "x:", "abcdef", "", "[masked:six]") + " " +
				maskedBase64(base64.StdEncoding, "xyz:", "abcdef", "", "[masked:six]") + " " +
				b64("x:abcdef@") + " " + b64("xyz:abcdef@") + " " +
				maskedBase64(base64.StdEncoding, "xyz", "abcdef", "@", "[masked:six]"),
		},
		{
			name:   "a value of 7 bytes: its base64 inside at every offset",
			values: map[string]string{"seven": "abcdefg"},
			in:     b64("xyzabcdefg@") + " " + b64("xyz:abcdefg@") + " " + b64("xy:abcdefg@"),
			want: maskedBase64(base64.StdEncoding, "xyz", "abcdefg", "@", "[masked:seven]") + " " +
				maskedBase64(base64.StdEncoding, "xyz:", "abcdefg", "@", "[masked:seven]") + " " +
				maskedBase64(base64.StdEncoding, "xy:", "abcdefg", "@", "[masked:seven]"),
		},
		{
			// The value's last bits share a character with the newline's
			// first ones, which are zeros.
			name:   "echo x$VALUE | base64",
			values: map[string]string{"pw": pw},
			in:     b64("x"+pw+"\n") + "\n",
			want:   maskedBase64(base64.StdEncoding, "x", pw, "\n", "[masked:pw]") + "\n",
		},
		{
			name:   "base64 broken into lines of another width than 76 or 64 isn't masked",
			values: map[string]string{"pw": pw},
			in:     b64(pw)[:10] + "\n" + b64(pw)[10:],
			want:   b64(pw)[:10] + "\n" + b64(pw)[10:],
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := set(tt.values)
			if got := s.MaskString(tt.in); got != tt.want {
				t.Errorf("MaskString(%q)\n got %q\nwant %q", tt.in, got, tt.want)
			}
			checkChunkings(t, s, []byte(tt.in))
		})
	}
}

// wrapLines returns e broken into lines of width characters, each with
// its newline, as base64 and openssl base64 print it.
func wrapLines(e string, width int) string {
	var b strings.Builder
	for len(e) > width {
		b.WriteString(e[:width] + "\n")
		e = e[width:]
	}
	b.WriteString(e + "\n")
	return b.String()
}

// maskedWrapped returns what masking leaves of value+after printed alone in
// base64 broken into lines of width characters: [masked:<label>] from the
// start, up to the end when nothing comes after the value and it has the
// forms up to the end, and else up to the last character that holds bits of
// the value alone, or the one after it, as maskedBase64 says, when it has
// the forms up to the end.
func maskedWrapped(value, after string, width int, label string, toEnd bool) string {
	w := wrapLines(b64(value+after), width)
	if after == "" && toEnd {
		return "[masked:" + label + "]\n"
	}
	bits := 8 * len(value)
	end := bits / 6
	if r := bits % 6; toEnd && r != 0 && after != "" && after[0]>>(2+r) == 0 {
		end++
	}
	return "[masked:" + label + "]" + w[end+(end-1)/width:]
}

// printf %s "$TOKEN" | base64, and echo's, which GNU's and BusyBox's base64
// break every 76 characters and openssl base64 every 64: a value printed
// alone is masked, on every line.
func TestMaskWrappedBase64(t *testing.T) {
	r := rand.New(rand.NewPCG(13, 14)) //nolint:gosec // G404: a seeded generator, so that a failure can be replayed.
	token := func(n int) string {
		const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_~?>"
		b := make([]byte, n)
		for i := range b {
			b[i] = chars[r.IntN(len(chars))]
		}
		return string(b)
	}
	for _, n := range []int{48, 57, 58, 64, 100, 2000, redact.MaxFullBase64Len, redact.MaxFullBase64Len + 1, 6000} {
		v := token(n)
		s := set(map[string]string{"TOKEN": v})
		for _, width := range []int{76, 64} {
			full := n <= redact.MaxFullBase64Len
			for _, after := range []string{"", "\n"} {
				in := wrapLines(b64(v+after), width)
				want := maskedWrapped(v, after, width, "TOKEN", full)
				if got := s.MaskString(in); got != want {
					t.Errorf("%d bytes, width %d, after %q:\n got %q\nwant %q", n, width, after, got, want)
				}
			}
		}
	}
	// A short one, as a Writer gets it in pieces.
	v := token(58)
	checkChunkings(t, set(map[string]string{"TOKEN": v}), []byte(wrapLines(b64(v), 76)))
}

// A value inside a longer input that base64 breaks into lines, such as
// base64 config.env, isn't masked when a line break falls inside its form,
// as the package documentation says, and is when none does.
func TestMaskWrappedBase64InsideNotCaught(t *testing.T) {
	const v = "correct-horse-battery-staple" // 28 bytes.
	s := set(map[string]string{"pw": v})
	// 45 bytes before it: its characters start on the first line, at 60,
	// and end on the second.
	in := wrapLines(b64(strings.Repeat("x", 45)+v+"\nmore=config\n"), 76)
	if got := s.MaskString(in); got != in {
		t.Errorf("MaskString(%q) = %q: the limit changed, and the docs with it", in, got)
	}
	// 70 bytes before it: they're all on the second line, and masked.
	in = wrapLines(b64(strings.Repeat("x", 70)+v+"\nmore=config\n"), 76)
	if got := s.MaskString(in); !strings.Contains(got, "[masked:pw]") {
		t.Errorf("MaskString(%q) = %q, unmasked", in, got)
	}
}

// b64Run is a run of base64 characters.
var b64Run = regexp.MustCompile(`[A-Za-z0-9+/]{4,}`)

// decodings returns what a reader of out could decode from it: every run
// of base64 characters, at each alignment, decoded, and decoded again.
func decodings(out string) []string {
	var all []string
	var decode func(text string, depth int)
	decode = func(text string, depth int) {
		for _, run := range b64Run.FindAllString(text, -1) {
			for k := range 4 {
				if len(run)-k < 4 {
					continue
				}
				x := run[k:]
				d, err := base64.StdEncoding.DecodeString(x[:len(x)/4*4])
				if err != nil {
					continue
				}
				all = append(all, string(d))
				if depth < 2 {
					decode(string(d), depth+1)
				}
			}
		}
	}
	decode(out, 1)
	return all
}

// A docker-registry Secret's .dockerconfigjson, as kubectl create secret
// docker-registry and Helm's toJson write it, with Go's JSON escapes, or
// Python's, shown in base64 by kubectl get secret -o yaml: the password is
// masked in its password field, JSON-escaped, and in auth, where it's in
// base64 twice.
func TestMaskDockerConfigJSON(t *testing.T) {
	pyEscape := strings.NewReplacer("ä", `\u00e4`, "ö", `\u00f6`)
	for _, tt := range []struct {
		pw     string
		escape func(string) string
	}{
		{"s3cretPassw0rd", nil},
		{"p&ssw0rd<long>1", nil},
		{`pa"ss\w0rdlong`, nil},
		{"pässwördlänger", func(s string) string { return pyEscape.Replace(s) }},
	} {
		t.Run(tt.pw, func(t *testing.T) {
			s := set(map[string]string{"registry": tt.pw})
			for _, user := range []string{"robot", "ci", "deploy"} {
				pw, _ := json.Marshal(tt.pw)
				if tt.escape != nil {
					pw = []byte(tt.escape(string(pw)))
				}
				config := fmt.Sprintf(`{"auths":{"reg.example.test":{"username":%q,"password":%s,"auth":%q}}}`,
					user, pw, b64(user+":"+tt.pw))
				out := s.MaskString("  .dockerconfigjson: " + b64(config) + "\n")
				if strings.Count(out, "[masked:registry]") != 2 {
					t.Errorf("user %s: the output masks %d places, want 2: %s", user, strings.Count(out, "[masked:registry]"), out)
				}
				for _, d := range decodings(out) {
					if strings.Contains(d, tt.pw) || strings.Contains(d, string(pw[1:len(pw)-1])) {
						t.Errorf("user %s: %q decodes from the output %s", user, d, out)
					}
				}
			}
		})
	}
	// Over MaxFullBase64Len, a value has no nested forms.
	long := strings.Repeat("p&ss", redact.MaxFullBase64Len/4+1)
	pw, _ := json.Marshal(long)
	out := set(map[string]string{"registry": long}).MaskString(b64(`{"password":` + string(pw) + `}`))
	if strings.Contains(out, "[masked:registry]") {
		t.Errorf("a value of %d bytes has nested forms: %s", len(long), out)
	}
}

// A value that starts with \ has a JSON-escaped form that starts with \\,
// whose encoding can start a match a character before the value's own
// forms, when the byte before the value shares \'s low bits: it masks up
// to the string's end too, so that no character of the value's stays there
// (from the security review of #249).
func TestMaskBase64EscapedStart(t *testing.T) {
	for _, tt := range []struct {
		value, before string
		enc           *base64.Encoding
		want          string
	}{
		{`\{Q5!B[NDMA%r<bM'n0!UH7EVZ@A;Ymq;`, "F|", base64.RawURLEncoding, "Rn[masked:X]"},
		{`\b6EQ;0K`, "\f\x94\xb8\xb3\xcc", base64.StdEncoding, "DJS4s8[masked:X]"},
	} {
		s := set(map[string]string{"X": tt.value})
		in := tt.enc.EncodeToString([]byte(tt.before + tt.value))
		if got := s.MaskString(in); got != tt.want {
			t.Errorf("MaskString(%q), %q after %q:\n got %q\nwant %q", in, tt.value, tt.before, got, tt.want)
		}
	}
}

// A Writer masks a value's base64 that two writes split, as it does the
// value, and holds back only what could start it.
func TestWriterBase64Split(t *testing.T) {
	const pw = "correct-horse-battery"
	var out bytes.Buffer
	w := redact.NewWriter(&out, set(map[string]string{"pw": pw}))
	encoded := b64("admin:" + pw)
	if _, err := w.Write([]byte("Authorization: Basic " + encoded[:14])); err != nil {
		t.Fatal(err)
	}
	// The first 8 characters hold admin: alone; what follows could start
	// the value's form at offset 0.
	if got, want := out.String(), "Authorization: Basic "+encoded[:8]; got != want {
		t.Fatalf("after the first write, the output is %q, want %q", got, want)
	}
	if _, err := w.Write([]byte(encoded[14:] + "\nHost: example.test\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "Authorization: Basic "+encoded[:8]+"[masked:pw]\nHost: example.test\n"; got != want {
		t.Errorf("the output is %q, want %q", got, want)
	}
}

// Ordinary output, base64 of other data included, isn't masked: neither
// by the base64 forms of the values nor by anything else.
func TestBase64NoFalseMasking(t *testing.T) {
	s, values := benchmarkValues()
	r := rand.New(rand.NewPCG(5, 6)) //nolint:gosec // G404: a seeded generator, so that a failure can be replayed.
	var out bytes.Buffer
	for out.Len() < 1<<20 {
		fmt.Fprintf(&out, "TASK [deploy : template the configuration of web%d] ****************************\n", r.IntN(100))
		fmt.Fprintf(&out, "changed: [web%d] => {\"changed\": true, \"checksum\": \"%x\", \"dest\": \"/etc/app/app.yml\"}\n",
			r.IntN(100), r.Uint64())
		blob := make([]byte, 16+r.IntN(256))
		for i := range blob {
			blob[i] = byte(r.Uint32()) //nolint:gosec // G115: the random number's low byte.
		}
		fmt.Fprintf(&out, "  tls.crt: %s\n  ca: %s\n", base64.StdEncoding.EncodeToString(blob), base64.RawURLEncoding.EncodeToString(blob))
		// A short prefix of a value, encoded: fewer than 8 characters of
		// its forms.
		v := values[r.IntN(len(values))]
		fmt.Fprintf(&out, "  user: %s\n", base64.StdEncoding.EncodeToString([]byte(v[:5])))
	}
	if got := s.Mask(out.Bytes()); !bytes.Equal(got, out.Bytes()) {
		for i := range got {
			if got[i] != out.Bytes()[i] {
				t.Fatalf("Mask changed ordinary output at byte %d: %q", i, got[max(0, i-40):min(len(got), i+80)])
			}
		}
		t.Fatalf("Mask changed ordinary output's length: %d bytes, then %d", out.Len(), len(got))
	}
}

func TestMerge(t *testing.T) {
	a := set(map[string]string{"a": "secretAA", "shared": "sharedvalue"})
	b := set(map[string]string{"b": "secretBB", "other": "sharedvalue"})
	m := redact.Merge(a, b)
	if got, want := m.MaskString("secretAA secretBB sharedvalue"), "[masked:a] [masked:b] [masked:shared]"; got != want {
		t.Errorf("merged MaskString = %q, want %q", got, want)
	}
	// The shared value's patterns are in the merged set once.
	shared := set(map[string]string{"shared": "sharedvalue"}).Len()
	if want := a.Len() + b.Len() - shared; m.Len() != want {
		t.Errorf("merged Len = %d, want %d", m.Len(), want)
	}
	// The sets stay as they were.
	if got := a.MaskString("secretBB"); got != "secretBB" {
		t.Errorf("Merge changed a set: %q", got)
	}
}

// The writer doesn't delay output that can't start a secret, and holds
// back only what can.
func TestWriterHoldsBackOnlyPrefixes(t *testing.T) {
	var out bytes.Buffer
	w := redact.NewWriter(&out, set(map[string]string{"db_password": "hunter2hunter2"}))
	write := func(s, want string) {
		t.Helper()
		if _, err := w.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
		if out.String() != want {
			t.Fatalf("after Write(%q), the output is %q, want %q", s, out.String(), want)
		}
	}
	write("TASK [deploy] ********\n", "TASK [deploy] ********\n")
	write("changed: [web1]\n", "TASK [deploy] ********\nchanged: [web1]\n")
	out.Reset()
	write("password: hunt", "password: ")
	write("er2hun", "password: ")
	write("ter2hunter2 ok\n", "password: [masked:db_password]hunter2 ok\n")
	out.Reset()
	// The start of a token is held back too.
	write("see the yaml", "see the ya")
	write(" file\n", "see the yaml file\n")
	out.Reset()
	write("almost hunter2hunte", "almost ")
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if out.String() != "almost hunter2hunte" {
		t.Fatalf("after Flush, the output is %q", out.String())
	}
}

func TestWriterClose(t *testing.T) {
	var out bytes.Buffer
	w := redact.NewWriter(&out, set(map[string]string{"v": "secret-value"}))
	if _, err := w.Write([]byte("secret-val")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if out.String() != "secret-val" {
		t.Errorf("after Close, the output is %q", out.String())
	}
	if err := w.Close(); err != nil {
		t.Errorf("Close again: %v", err)
	}
	if _, err := w.Write([]byte("x")); !errors.Is(err, redact.ErrClosed) {
		t.Errorf("Write after Close: %v", err)
	}
	if err := w.Flush(); !errors.Is(err, redact.ErrClosed) {
		t.Errorf("Flush after Close: %v", err)
	}
}

type failingWriter struct{ err error }

func (f failingWriter) Write([]byte) (int, error) { return 0, f.err }

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

// An error of the underlying writer sticks.
func TestWriterErrors(t *testing.T) {
	errBroken := errors.New("broken pipe")
	for _, tt := range []struct {
		w    io.Writer
		want error
	}{
		{failingWriter{errBroken}, errBroken},
		{shortWriter{}, io.ErrShortWrite},
	} {
		w := redact.NewWriter(tt.w, nil)
		if _, err := w.Write([]byte("hello\n")); !errors.Is(err, tt.want) {
			t.Errorf("Write: %v, want %v", err, tt.want)
		}
		if _, err := w.Write([]byte("hello\n")); !errors.Is(err, tt.want) {
			t.Errorf("Write again: %v, want %v", err, tt.want)
		}
		if err := w.Close(); !errors.Is(err, tt.want) {
			t.Errorf("Close: %v, want %v", err, tt.want)
		}
	}
}

// The values of the property test and the fuzz test: from a small alphabet,
// so that random input often contains them, parts of them, and overlaps.
var propertySet = set(map[string]string{
	"a":       "abca",
	"b":       "bcab",
	"c":       "abcabcab",
	"d":       "cabbac",
	"q":       `ab"c\ab`,
	"ssh_key": "aaaa\nbcabcabcabcabcabcabc\ncccc",
	"token":   token,
})

// propertyBase64 holds the base64 encodings of propertySet's values that
// are long enough to have forms, after 0, 1 and 2 bytes, at the end of a
// string and inside one.
var propertyBase64 = func() []string {
	var encoded []string
	for _, v := range []string{"abcabcab", "cabbac"} {
		for _, before := range []string{"", "a", "ab"} {
			encoded = append(encoded, b64(before+v), b64(before+v+"bc"),
				base64.RawURLEncoding.EncodeToString([]byte(before+v)))
		}
	}
	return encoded
}()

// The property of requirement 6, over random inputs and chunkings, with
// tokens and values' base64 in them, whole and cut short.
func TestChunkingProperty(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: a seeded generator, so that a failure can be replayed.
	const alphabet = "abc\n\"\\ml_s2YWJj"
	for range 3000 {
		var in []byte
		for range r.IntN(120) {
			switch r.IntN(20) {
			case 0:
				in = append(in, token[:r.IntN(len(token)+1)]...)
				continue
			case 1:
				e := propertyBase64[r.IntN(len(propertyBase64))]
				in = append(in, e[:r.IntN(len(e)+1)]...)
				continue
			}
			in = append(in, alphabet[r.IntN(len(alphabet))])
		}
		chunks := randomChunks(r, in)
		if got, want := writeChunks(t, propertySet, chunks), propertySet.Mask(in); !bytes.Equal(got, want) {
			t.Fatalf("a Writer, given %q\n got %q\nwant %q", chunks, got, want)
		}
	}
}

// randomChunks splits in at random.
func randomChunks(r *rand.Rand, in []byte) [][]byte {
	var chunks [][]byte
	for len(in) > 0 {
		n := r.IntN(len(in) + 1)
		chunks, in = append(chunks, in[:n]), in[n:]
	}
	return chunks
}

func FuzzChunking(f *testing.F) {
	f.Add([]byte("abcabcab bcab"), uint64(1))
	f.Add([]byte("xx abcabcabca bcabcabcabcabcabcabc\nyy "+token+"!"), uint64(2))
	f.Add([]byte(`"ab\"c\\ab" ml mls_ `+token[:30]), uint64(3))
	f.Add([]byte(strings.Join(propertyBase64, " ")+" "+propertyBase64[4][:7]), uint64(4))
	f.Fuzz(func(t *testing.T, in []byte, seed uint64) {
		r := rand.New(rand.NewPCG(seed, seed>>32)) //nolint:gosec // G404: a seeded generator, so that a failure can be replayed.
		chunks := randomChunks(r, in)
		if got, want := writeChunks(t, propertySet, chunks), propertySet.Mask(in); !bytes.Equal(got, want) {
			t.Fatalf("a Writer, given %q\n got %q\nwant %q", chunks, got, want)
		}
	})
}

// benchmarkValues returns the set of 200 random values, of 12 to 40 bytes,
// and the values.
func benchmarkValues() (*redact.Set, []string) {
	r := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // G404: a seeded generator, so that a failure can be replayed.
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!@#$%^&*-_=+/ "
	secrets := make([]redact.Secret, 200)
	values := make([]string, 200)
	for i := range secrets {
		v := make([]byte, 12+r.IntN(29))
		for j := range v {
			v[j] = chars[r.IntN(len(chars))]
		}
		values[i] = string(v)
		secrets[i] = redact.Secret{Label: fmt.Sprintf("var_%d", i), Value: secret.FromString(values[i])}
	}
	return redact.NewSet(secrets...), values
}

// benchmarkSet returns a set of 200 random values, and 4 MiB of Ansible's
// output with some of them in it.
func benchmarkSet(b *testing.B) (*redact.Set, []byte) {
	b.Helper()
	s, values := benchmarkValues()
	r := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // G404: a seeded generator, so that a failure can be replayed.
	var out bytes.Buffer
	for out.Len() < 4<<20 {
		fmt.Fprintf(&out, "TASK [deploy : template the configuration of web%d] ****************************\n", r.IntN(100))
		fmt.Fprintf(&out, "changed: [web%d] => {\"changed\": true, \"checksum\": \"%x\", \"dest\": \"/etc/app/app.yml\", \"mode\": \"0644\"}\n",
			r.IntN(100), r.Uint64())
		if r.IntN(50) == 0 {
			fmt.Fprintf(&out, "ok: [web1] => {\"msg\": \"password is %s\"}\n", values[r.IntN(len(values))])
		}
	}
	return s, out.Bytes()
}

// benchmarkBase64Set returns the set of benchmarkSet, and 4 MiB of output
// that's mostly base64, as kubectl get secret -o yaml prints, with some of
// the values in it, encoded at each offset.
func benchmarkBase64Set(b *testing.B) (*redact.Set, []byte) {
	b.Helper()
	s, values := benchmarkValues()
	r := rand.New(rand.NewPCG(7, 8)) //nolint:gosec // G404: a seeded generator, so that a failure can be replayed.
	var out bytes.Buffer
	for out.Len() < 4<<20 {
		blob := make([]byte, 32+r.IntN(1024))
		for i := range blob {
			blob[i] = byte(r.Uint32()) //nolint:gosec // G115: the random number's low byte.
		}
		fmt.Fprintf(&out, "  tls.crt: %s\n", base64.StdEncoding.EncodeToString(blob))
		if r.IntN(50) == 0 {
			prefix := []string{"", "u:", "ab:"}[r.IntN(3)]
			fmt.Fprintf(&out, "  password: %s\n", b64(prefix+values[r.IntN(len(values))]))
		}
	}
	return s, out.Bytes()
}

func BenchmarkWriter(b *testing.B) {
	s, in := benchmarkSet(b)
	b.Logf("%d values, %d patterns", 200, s.Len())
	b.SetBytes(int64(len(in)))
	for b.Loop() {
		w := redact.NewWriter(io.Discard, s)
		for chunk := range slicesChunk(in, 4096) {
			if _, err := w.Write(chunk); err != nil {
				b.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMask(b *testing.B) {
	s, in := benchmarkSet(b)
	b.SetBytes(int64(len(in)))
	for b.Loop() {
		s.Mask(in)
	}
}

func BenchmarkWriterBase64Output(b *testing.B) {
	s, in := benchmarkBase64Set(b)
	b.SetBytes(int64(len(in)))
	for b.Loop() {
		w := redact.NewWriter(io.Discard, s)
		for chunk := range slicesChunk(in, 4096) {
			if _, err := w.Write(chunk); err != nil {
				b.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkNewSet(b *testing.B) {
	_, values := benchmarkValues()
	secrets := make([]redact.Secret, len(values))
	for i, v := range values {
		secrets[i] = redact.Secret{Label: fmt.Sprintf("var_%d", i), Value: secret.FromString(v)}
	}
	for b.Loop() {
		redact.NewSet(secrets...)
	}
}

// slicesChunk yields in in chunks of n bytes.
func slicesChunk(in []byte, n int) func(func([]byte) bool) {
	return func(yield func([]byte) bool) {
		for len(in) > 0 {
			c := min(n, len(in))
			if !yield(in[:c]) {
				return
			}
			in = in[c:]
		}
	}
}
