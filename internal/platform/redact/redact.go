// Package redact masks secret values in output streams (DESIGN §6.6): the
// output of playbook runs and deployments, and service logs. The master and
// the workers both use it, so that a secret is masked before anything is
// stored, streamed or logged.
//
// A Set holds the values to mask, each with a label, in the forms that
// they're likely to take in output. A Writer masks a stream with a Set, and
// Set.Mask masks a whole string at once. A match becomes [masked:<label>].
// Whatever the Set, a token of the master (DESIGN §6.1), which matches
// ml[a-z]_[a-z2-7]{52}, becomes [masked:token].
//
// # Matching
//
// Matches are leftmost-longest. Scanning from the left, at the first
// position where some pattern matches, the longest pattern that matches
// there is replaced, and the scan goes on after it. So a pattern that
// starts inside a replaced match isn't matched.
//
// A Writer writes the same output as Set.Mask of everything written to it,
// however the writes chunk the stream. To do that, it holds back the
// longest suffix of its input that's a proper prefix of a pattern or of a
// token, which more input could complete into a match, and writes
// everything else at once: output that can't start a secret isn't delayed.
// Flush and Close write the rest.
//
// # Base64
//
// A value in base64 is masked too, standard or URL-safe, padded or not,
// alone or inside a longer encoded string, such as a Basic auth header's
// user:password or a Kubernetes Secret's data. Inside a longer string, the
// value starts 0, 1 or 2 bytes into a group of 3, and the characters that
// encode its bytes alone are the same wherever it is: NewSet adds those for
// each of the three offsets. On either side of such a form, at most one
// character stays, which holds up to 4 bits of the value's first or last
// byte, and bits of its neighbour's. At the end of the encoded string, none
// does: NewSet adds the forms up to the end too.
//
// A value of at most MaxFullBase64Len bytes is also masked:
//   - printed alone in standard base64 broken into lines of 76 or 64
//     characters, as base64 and openssl base64 print it, when the Set masks
//     it as a stream: a value inside a longer input broken into lines is
//     masked only where no line break falls inside its form, and a stream
//     masked line by line, as service logs are, doesn't catch it;
//   - in standard base64 again, inside a longer string, in its JSON-escaped
//     forms and its encodings up to the end: as a docker-registry Secret's
//     .dockerconfigjson holds a password, in its password field, and in
//     base64 in its auth field, which a Secret's data encodes again.
//
// A longer value has only its forms inside a string, broken into lines
// too, so that a set's memory stays bounded: printed alone, its last
// character and the padding stay.
//
// # Limits
//
// Masking catches only the forms of a value that NewSet lists. It doesn't
// catch:
//   - values in another encoding, such as hex, or encoded again otherwise,
//     such as URL-escaped base64;
//   - parts of values, except the lines of at least MinLineLen bytes of a
//     multi-line value, which apply to its raw bytes, not to its base64;
//   - values that a program transforms: re-cases, hashes, splits or
//     re-encodes, such as a key's line ends changed to CRLF.
//
// It ignores values shorter than MinLen bytes, and base64 forms shorter
// than MinBase64Len characters, as masking them would mangle ordinary
// output. Tasks that handle secrets should still not print them, as with
// Ansible's no_log.
package redact

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"slices"
	"sync"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/analitika-tech/myLab/internal/platform/secret"
)

const (
	// MinLen is the length in bytes below which values are ignored.
	MinLen = 4
	// MinLineLen is the length in bytes from which a line of a multi-line
	// value is a pattern of its own, so that part of a private key is
	// masked too.
	MinLineLen = 16
	// MinBase64Len is the length in characters, padding not counted, below
	// which a base64 form of a value isn't a pattern. A value of 7 bytes to
	// MaxFullBase64Len has every form; one of 6 bytes, those at offset 0, and
	// at offsets 1 and 2 only those up to the end; a shorter one, none.
	MinBase64Len = 8
	// MaxFullBase64Len is the length in bytes above which a value has only
	// its base64 forms inside a string: none up to the string's end, and no
	// nested forms. It bounds a set's memory, which a project's values of
	// up to 64 KiB would make large.
	MaxFullBase64Len = 4 << 10

	// tokenLen is the length of a token: a 4-byte prefix and 52 base32
	// characters.
	tokenLen = 56
)

// tokenReplacement replaces tokens.
var tokenReplacement = []byte("[masked:token]")

// wrapWidths are the widths at which base64 is broken into lines: GNU's
// and BusyBox's base64, and openssl base64 and PEM.
var wrapWidths = [...]int{76, 64}

// Secret is a value to mask, and its label.
type Secret struct {
	// Label names the value in its replacement, [masked:<label>]: a
	// variable's name, registry or ssh_key.
	Label string
	// Value is the value. NewSet copies it, so the caller may wipe it.
	Value secret.Value
}

// pattern is a byte string to mask, and its replacement.
type pattern struct {
	value       []byte
	replacement []byte
}

// Set is a set of values to mask, in all their forms. It's immutable, and
// safe to share between goroutines and Writers.
type Set struct {
	patterns []pattern
	// index has the patterns, by their first two bytes, longest first, but
	// for those with a newline at 64 or 76, as base64 broken into lines has
	// them, which wrapped has: only input with a newline there, or input
	// too short to tell, can start them.
	index, wrapped map[uint16][]int32
	// pairs is a bitmap of the first two bytes of the patterns and of
	// tokens, and firsts the same of their first bytes.
	pairs  [1 << 16 / 64]uint64
	firsts [256 / 64]uint64
	// triples is a bitmap of a hash of the first three bytes of the
	// patterns, which are at least MinLen bytes long, and of tokens, by
	// which mask skips: base64 forms make many pairs common in output, and
	// few triples.
	triples [1 << tripleBits / 64]uint64
}

// NewSet returns the set of the secrets' values. For each value, without
// the white space around it, it has these patterns:
//   - the raw bytes;
//   - the JSON-escaped forms, without quotes: minimally escaped, as Go's
//     encoding/json escapes (also <, > and &), and with every non-ASCII
//     character escaped, as Python's json.dumps does by default;
//   - the URL query-escaped and path-escaped forms;
//   - for a value of several lines, each line of at least MinLineLen
//     bytes, except the BEGIN and END lines of PEM;
//   - the base64 forms, in the standard and the URL-safe alphabets: for
//     each offset of 0, 1 and 2 bytes at which the value can start in an
//     encoded string, the characters that encode its bytes alone, and those
//     up to the string's end, padded and not, as when the value ends it.
//     At offset 0, that's the encoding of the whole value;
//   - the standard forms at offset 0 broken into lines of 76 and of 64
//     characters, when they're longer;
//   - the standard forms inside a string, at each offset, of the
//     JSON-escaped forms that differ from the raw bytes and of the padded
//     standard forms up to the end.
//
// A value of more than MaxFullBase64Len bytes has only the base64 forms
// inside a string, and those broken into lines. A base64 form shorter than
// MinBase64Len characters, padding not counted, isn't added.
//
// It ignores values shorter than MinLen bytes. When values from several
// secrets have the same pattern, the first secret's label replaces it.
func NewSet(secrets ...Secret) *Set {
	var patterns []pattern
	for _, s := range secrets {
		replacement := []byte("[masked:" + s.Label + "]")
		for _, v := range forms(s.Value.Reveal()) {
			patterns = append(patterns, pattern{value: v, replacement: replacement})
		}
	}
	return newSet(patterns)
}

// Merge returns the set of the values of all the sets, which it leaves as
// they are. When sets have the same pattern, the first set's label replaces
// it. It skips nil sets.
func Merge(sets ...*Set) *Set {
	var patterns []pattern
	for _, s := range sets {
		if s != nil {
			patterns = append(patterns, s.patterns...)
		}
	}
	return newSet(patterns)
}

// Len returns the number of patterns in s, every form of every value.
func (s *Set) Len() int {
	return len(s.patterns)
}

// newSet returns the set of the patterns, without duplicates: of the
// patterns with the same value, the first one stays.
func newSet(patterns []pattern) *Set {
	// A stable sort keeps the first of equal values first.
	sorted := slices.Clone(patterns)
	slices.SortStableFunc(sorted, func(a, b pattern) int { return bytes.Compare(a.value, b.value) })
	sorted = slices.CompactFunc(sorted, func(a, b pattern) bool { return bytes.Equal(a.value, b.value) })

	s := &Set{patterns: sorted, index: map[uint16][]int32{}, wrapped: map[uint16][]int32{}}
	for i, p := range s.patterns {
		key := pair(p.value[0], p.value[1])
		index := s.index
		if newlineAt(p.value, 64) || newlineAt(p.value, 76) {
			index = s.wrapped
		}
		index[key] = append(index[key], int32(i)) //nolint:gosec // G115: a set has far fewer than 2^31 patterns.
		s.pairs[key/64] |= 1 << (key % 64)
		s.firsts[p.value[0]/64] |= 1 << (p.value[0] % 64)
		s.addTriple(p.value[0], p.value[1], p.value[2])
	}
	for _, index := range []map[uint16][]int32{s.index, s.wrapped} {
		for _, list := range index {
			slices.SortStableFunc(list, func(a, b int32) int {
				return cmp.Compare(len(s.patterns[b].value), len(s.patterns[a].value))
			})
		}
	}
	// Every token starts with ml and a lowercase letter.
	key := pair('m', 'l')
	s.pairs[key/64] |= 1 << (key % 64)
	s.firsts['m'/64] |= 1 << ('m' % 64)
	for c := byte('a'); c <= 'z'; c++ {
		s.addTriple('m', 'l', c)
	}
	return s
}

// forms returns the patterns of the value v, as NewSet lists them. They
// don't share memory with v.
func forms(v []byte) [][]byte {
	v = bytes.Clone(bytes.TrimSpace(v))
	if len(v) < MinLen {
		return nil
	}
	forms := [][]byte{
		v,
		jsonEscape(v, false),
		jsonEscape(v, true),
		goJSONEscape(v),
		[]byte(url.QueryEscape(string(v))),
		[]byte(url.PathEscape(string(v))),
	}
	if bytes.IndexByte(v, '\n') >= 0 {
		for line := range bytes.Lines(v) {
			line = bytes.TrimSpace(line)
			if len(line) >= MinLineLen && !bytes.HasPrefix(line, []byte("-----BEGIN ")) && !bytes.HasPrefix(line, []byte("-----END ")) {
				forms = append(forms, line)
			}
		}
	}
	return append(forms, base64Forms(v, forms[1:4])...)
}

// base64Forms returns the base64 forms of the value v, as NewSet lists
// them; escaped are its JSON-escaped forms.
//
// Each character of base64 holds 6 bits. Encoded after k bytes, the value
// of n bytes has the bits from 8k to 8(k+n), exclusive: the characters from
// ceil(8k/6) to floor(8(k+n)/6), exclusive, hold its bits alone, the form
// inside a string. The one before them holds bits of the byte before the
// value too, and the one after them, if any, bits of the byte after it, or
// zeros at the end of the string, which the forms up to the end have.
func base64Forms(v []byte, escaped [][]byte) [][]byte {
	full := len(v) <= MaxFullBase64Len
	var forms, nested, alone [][]byte
	add := func(form []byte) {
		if len(bytes.TrimRight(form, "=")) >= MinBase64Len {
			forms = append(forms, form)
		}
	}
	for k := range 3 {
		raw, padded, start, end := encodeAt(v, k)
		add(raw[start:end])
		if full {
			add(raw[start:])
			add(padded[start:])
			nested = append(nested, padded[start:])
		}
		if k == 0 {
			// The value encoded alone, inside and up to the end.
			alone = [][]byte{raw[:end]}
			if full {
				alone = append(alone, raw, padded)
			}
		}
	}
	// The URL-safe forms of those with + or /: the range is over the
	// standard ones alone.
	for _, form := range forms {
		if bytes.ContainsAny(form, "+/") {
			url := bytes.Clone(form)
			for i, c := range url {
				switch c {
				case '+':
					url[i] = '-'
				case '/':
					url[i] = '_'
				}
			}
			forms = append(forms, url)
		}
	}
	// Broken into lines, as base64 and openssl base64 print a value alone.
	for _, e := range alone {
		for _, width := range wrapWidths {
			if len(e) > width {
				add(wrap(e, width))
			}
		}
	}
	if full {
		// The padded forms' encodings inside a string, as a docker config's
		// auth is in its .dockerconfigjson.
		for _, src := range nested {
			for k := range 3 {
				raw, _, start, end := encodeAt(src, k)
				add(raw[start:end])
			}
		}
		// The JSON-escaped forms', and up to the end too: one that starts
		// with \ can start a match a character before the value's own
		// forms, which mustn't leave the string's last character.
		for i, e := range escaped {
			if bytes.Equal(e, v) || slices.ContainsFunc(escaped[:i], func(f []byte) bool { return bytes.Equal(e, f) }) {
				continue
			}
			for k := range 3 {
				raw, padded, start, end := encodeAt(e, k)
				add(raw[start:end])
				add(raw[start:])
				add(padded[start:])
			}
		}
	}
	return forms
}

// encodeAt returns the standard base64 of v after k zero bytes, unpadded
// and padded, which share their memory, and where the characters of v's
// bits alone start and end.
func encodeAt(v []byte, k int) (raw, padded []byte, start, end int) {
	shifted := make([]byte, k+len(v))
	copy(shifted[k:], v)
	padded = base64.StdEncoding.AppendEncode(nil, shifted)
	raw = padded[:base64.RawStdEncoding.EncodedLen(len(shifted))]
	clear(shifted)
	return raw, padded, (8*k + 5) / 6, 8 * len(shifted) / 6
}

// wrap returns e with a newline after every width characters, but the
// last ones.
func wrap(e []byte, width int) []byte {
	out := make([]byte, 0, len(e)+len(e)/width)
	for len(e) > width {
		out = append(append(out, e[:width]...), '\n')
		e = e[width:]
	}
	return append(out, e...)
}

// jsonEscape returns v escaped as the content of a JSON string: quotes,
// backslashes and control characters, with the short escapes where JSON
// has them. With ascii, it also escapes DEL and every non-ASCII character
// as \uXXXX, with lowercase hex digits and surrogate pairs, as Python's
// json.dumps does by default. Bytes that aren't UTF-8 stay as they are.
func jsonEscape(v []byte, ascii bool) []byte {
	const hex = "0123456789abcdef"
	out := make([]byte, 0, len(v))
	u := func(r rune) {
		out = append(out, '\\', 'u', hex[r>>12&0xf], hex[r>>8&0xf], hex[r>>4&0xf], hex[r&0xf])
	}
	for i := 0; i < len(v); {
		c := v[i]
		if c < utf8.RuneSelf {
			switch {
			case c == '"' || c == '\\':
				out = append(out, '\\', c)
			case c == '\n':
				out = append(out, '\\', 'n')
			case c == '\r':
				out = append(out, '\\', 'r')
			case c == '\t':
				out = append(out, '\\', 't')
			case c == '\b':
				out = append(out, '\\', 'b')
			case c == '\f':
				out = append(out, '\\', 'f')
			case c < 0x20 || ascii && c == 0x7f:
				u(rune(c))
			default:
				out = append(out, c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(v[i:])
		switch {
		case !ascii || r == utf8.RuneError && size == 1:
			out = append(out, v[i:i+size]...)
		case r > 0xffff:
			r1, r2 := utf16.EncodeRune(r)
			u(r1)
			u(r2)
		default:
			u(r)
		}
		i += size
	}
	return out
}

// goJSONEscape returns v as encoding/json escapes the content of a string,
// which escapes <, > and & too.
func goJSONEscape(v []byte) []byte {
	b, err := json.Marshal(string(v))
	if err != nil {
		// A string always marshals; this keeps the raw form.
		return v
	}
	return b[1 : len(b)-1]
}

// pair returns the index of the two bytes a and b in Set.pairs.
func pair(a, b byte) uint16 {
	return uint16(a)<<8 | uint16(b)
}

// hasPair reports whether a pattern or a token starts with a and b.
func (s *Set) hasPair(a, b byte) bool {
	key := pair(a, b)
	return s.pairs[key/64]&(1<<(key%64)) != 0
}

// tripleBits is the size of Set.triples' hash in bits: 32 KiB, so that the
// tens of thousands of patterns of a project with many secrets, each with
// its base64 forms, leave few false positives.
const tripleBits = 18

// triple returns the index of the three bytes a, b and c in Set.triples:
// a multiplicative hash, which other triples may share.
func triple(a, b, c byte) uint32 {
	return (uint32(a)<<16 | uint32(b)<<8 | uint32(c)) * 0x9e3779b1 >> (32 - tripleBits)
}

func (s *Set) addTriple(a, b, c byte) {
	key := triple(a, b, c)
	s.triples[key/64] |= 1 << (key % 64)
}

// hasTriple reports whether a pattern or a token may start with a, b and c.
// It's false only when none does.
func (s *Set) hasTriple(a, b, c byte) bool {
	key := triple(a, b, c)
	return s.triples[key/64]&(1<<(key%64)) != 0
}

// Mask returns b with the values of s masked.
func (s *Set) Mask(b []byte) []byte {
	out, _ := s.mask(make([]byte, 0, len(b)), b, true)
	return out
}

// MaskString returns str with the values of s masked.
func (s *Set) MaskString(str string) string {
	return string(s.Mask([]byte(str)))
}

// mask appends b, masked, to dst. Unless final, it stops at the first
// position where b's rest is a proper prefix of a pattern, which more
// input could make match. It returns dst and the number of bytes of b that
// it consumed: all of them when final.
func (s *Set) mask(dst, b []byte, final bool) ([]byte, int) {
	start, i := 0, 0
	for i < len(b) {
		// Skip, fast, the positions where neither a pattern nor a token
		// starts, by a hash of their first three bytes, while three are
		// left. A pattern is at least MinLen bytes long, so one that
		// matches at i, or that b[i:] is a proper prefix of, starts with
		// b[i:i+3], as a token does. match checks the last two positions
		// itself.
		for i+2 < len(b) && !s.hasTriple(b[i], b[i+1], b[i+2]) {
			i++
		}
		n, replacement, wait := s.match(b[i:], final)
		switch {
		case wait:
			return append(dst, b[start:i]...), i
		case n > 0:
			dst = append(dst, b[start:i]...)
			dst = append(dst, replacement...)
			i += n
			start = i
		default:
			i++
		}
	}
	return append(dst, b[start:]...), len(b)
}

// match returns the length and replacement of the longest pattern or token
// that b starts with, or 0. Unless final, it reports wait instead when b is
// a proper prefix of a pattern or a token, as more input could make a
// longer match.
func (s *Set) match(b []byte, final bool) (n int, replacement []byte, wait bool) {
	if len(b) < 2 {
		// Patterns are at least MinLen bytes long: one byte can only start
		// one.
		return 0, nil, !final && len(b) == 1 && s.firsts[b[0]/64]&(1<<(b[0]%64)) != 0
	}
	if !s.hasPair(b[0], b[1]) {
		return 0, nil, false
	}
	key := pair(b[0], b[1])
	n, replacement, wait = s.scan(s.index[key], b, final)
	// A pattern with a newline at 64 or 76 can start here only if b has
	// one there too, or is too short to tell.
	if !wait && (len(b) <= 76 || b[64] == '\n' || b[76] == '\n') {
		if m, r, w := s.scan(s.wrapped[key], b, final); w {
			wait = true
		} else if m > n {
			n, replacement = m, r
		}
	}
	if wait {
		return 0, nil, true
	}
	if b[0] == 'm' && b[1] == 'l' {
		switch matchToken(b) {
		case tokenMatch:
			// A literal pattern of the same length keeps its label.
			if tokenLen > n {
				n, replacement = tokenLen, tokenReplacement
			}
		case tokenPrefix:
			if !final {
				return 0, nil, true
			}
		}
	}
	return n, replacement, false
}

// scan returns the length and replacement of the longest pattern of list,
// which is longest first, that b starts with, or 0; or, unless final, wait
// when b is a proper prefix of one of them.
func (s *Set) scan(list []int32, b []byte, final bool) (n int, replacement []byte, wait bool) {
	// The patterns are longest first: those that b could be a proper
	// prefix of come before those that could match.
	for _, i := range list {
		p := &s.patterns[i]
		if len(p.value) > len(b) {
			if !final && bytes.HasPrefix(p.value, b) {
				return 0, nil, true
			}
			continue
		}
		// Reject cheaply first, as many patterns share a prefix: by the
		// last byte, and by the bytes where base64 breaks its lines.
		if l := len(p.value); b[l-1] != p.value[l-1] || l > 64 && b[64] != p.value[64] || l > 76 && b[76] != p.value[76] {
			continue
		}
		if bytes.HasPrefix(b, p.value) {
			return len(p.value), p.replacement, false
		}
	}
	return 0, nil, false
}

// newlineAt reports whether v has a newline at i.
func newlineAt(v []byte, i int) bool {
	return len(v) > i && v[i] == '\n'
}

// The results of matchToken.
const (
	noToken = iota
	tokenPrefix
	tokenMatch
)

// matchToken reports whether b, which starts with ml, starts with a token,
// or is a proper prefix of one.
func matchToken(b []byte) int {
	for i := 2; i < min(len(b), tokenLen); i++ {
		c := b[i]
		var ok bool
		switch i {
		case 2:
			ok = 'a' <= c && c <= 'z'
		case 3:
			ok = c == '_'
		default:
			ok = 'a' <= c && c <= 'z' || '2' <= c && c <= '7'
		}
		if !ok {
			return noToken
		}
	}
	if len(b) < tokenLen {
		return tokenPrefix
	}
	return tokenMatch
}

// ErrClosed is the error of writing to a closed Writer.
var ErrClosed = errors.New("redact: write to a closed writer")

// Writer masks what's written to it with a Set, and writes the result to
// another writer. It holds back as little as it can, as the package
// documentation explains; Flush and Close write the rest.
//
// A Writer is safe for concurrent use, but writes from several goroutines
// interleave unpredictably: give each stream a Writer of its own.
type Writer struct {
	mu  sync.Mutex
	w   io.Writer
	set *Set
	// held is the input held back, and out the output's buffer.
	held, out []byte
	// err is the first error of w, which every later call returns.
	err    error
	closed bool
}

// NewWriter returns a Writer that masks with set what's written to it, and
// writes the result to w. A nil set masks tokens only.
func NewWriter(w io.Writer, set *Set) *Writer {
	if set == nil {
		set = NewSet()
	}
	return &Writer{w: w, set: set}
}

// Write masks p and writes the result, except what it holds back. It
// returns len(p), or an error of the underlying writer, which every later
// call returns too.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.check(); err != nil {
		return 0, err
	}
	in := p
	if len(w.held) > 0 {
		w.held = append(w.held, p...)
		in = w.held
	}
	out, n := w.set.mask(w.out[:0], in, false)
	// in may be held itself; append copies the way copy does.
	w.held = append(w.held[:0], in[n:]...)
	if err := w.emit(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Flush writes what the Writer holds back, masked as the end of the
// stream: a value split across a Flush isn't masked.
func (w *Writer) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.check(); err != nil {
		return err
	}
	return w.flush()
}

// Close flushes the Writer, and makes it refuse later writes. It doesn't
// close the underlying writer. Closing it again does nothing.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return w.err
	}
	w.closed = true
	if w.err != nil {
		return w.err
	}
	err := w.flush()
	// The buffers have held secrets.
	clear(w.held[:cap(w.held)])
	clear(w.out[:cap(w.out)])
	w.held, w.out = nil, nil
	return err
}

// check returns the error that a call on w must return, if any.
func (w *Writer) check() error {
	switch {
	case w.err != nil:
		return w.err
	case w.closed:
		return ErrClosed
	}
	return nil
}

func (w *Writer) flush() error {
	out, _ := w.set.mask(w.out[:0], w.held, true)
	clear(w.held)
	w.held = w.held[:0]
	return w.emit(out)
}

// emit writes out, the output, to the underlying writer, and keeps its
// buffer.
func (w *Writer) emit(out []byte) error {
	w.out = out[:0]
	if len(out) == 0 {
		return nil
	}
	n, err := w.w.Write(out)
	if err == nil && n < len(out) {
		err = io.ErrShortWrite
	}
	if err != nil {
		w.err = err
	}
	return err
}
