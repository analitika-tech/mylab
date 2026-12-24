package api

import (
	"errors"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// Secret is a string field of a request body that holds a secret, such as a
// private key. Its JSON string is decoded straight into a secret value
// (FND-01), in memory that the value owns, rather than into a Go string,
// which nothing can wipe. The API wipes it when the request ends, whether
// or not the operation's handler ran: huma decodes a request's body even
// when it then refuses the request for failing validation. A handler that
// needs the secret beyond its request keeps a copy of its bytes. A JSON
// null leaves it empty. The OpenAPI document shows it as a string, with its
// field's tags, such as doc and maxLength.
//
// What huma itself keeps of the body isn't wiped: the buffer that it reads
// the body into, which it reuses for later requests, and the JSON values
// that it decodes the body into to validate it.
//
// The decoder checks a request body's syntax before it decodes a field, so
// the field is always a well-formed JSON string by then. Its text must be
// valid UTF-8: where encoding/json would replace the bytes that aren't, which
// would change the secret, a request whose Secret holds any fails
// validation, with an error about the body.
type Secret struct {
	secret.Value
}

// Resolve hands the secret over to its request, for huma, which calls it
// once it has decoded the request's body, valid or not: the API wipes the
// secret when the request ends.
func (s *Secret) Resolve(ctx huma.Context) []error {
	if s.Reveal() != nil {
		st := stateOf(ctx.Context())
		st.secrets = append(st.secrets, s.Value)
	}
	return nil
}

var (
	errSecretNotString = errors.New("must be a string")
	// errSecretEncoding is a Secret whose text isn't valid UTF-8. huma
	// gives the errors of decoding a body the location body, whichever
	// field failed, and drops the rest of them, such as a status.
	errSecretEncoding = errors.New("holds a secret that isn't valid UTF-8")
)

// UnmarshalJSON decodes data, a JSON string or null, into the secret,
// wiping what it held before.
func (s *Secret) UnmarshalJSON(data []byte) error {
	s.Wipe()
	s.Value = secret.Value{}
	if string(data) == "null" {
		return nil
	}
	b, err := unquote(data)
	if err != nil {
		return err
	}
	s.Value = secret.New(b)
	return nil
}

// Schema returns the schema of a Secret, for huma: a string, to which its
// field's tags apply.
func (*Secret) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString}
}

// unquote returns the text of data, a JSON string with its quotes, in new
// memory, as encoding/json decodes it: each escape is decoded, and an
// unpaired surrogate becomes U+FFFD. Text that isn't valid UTF-8 is an
// error, which encoding/json would have replaced. When it fails, it wipes
// what it decoded.
func unquote(data []byte) ([]byte, error) {
	if len(data) < 2 || data[0] != '"' || data[len(data)-1] != '"' {
		return nil, errSecretNotString
	}
	in := data[1 : len(data)-1]
	// The text is never longer than the JSON string, so out never grows,
	// which would leave a copy of what it held behind.
	out := make([]byte, 0, len(in))
	fail := func(err error) ([]byte, error) {
		clear(out)
		return nil, err
	}
	for i := 0; i < len(in); i++ {
		c := in[i]
		if c != '\\' {
			out = append(out, c)
			continue
		}
		i++
		if i == len(in) {
			return fail(errSecretNotString)
		}
		switch in[i] {
		case '"', '\\', '/':
			out = append(out, in[i])
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			r, ok := hex4(in[i+1:])
			if !ok {
				return fail(errSecretNotString)
			}
			i += 4
			if utf16.IsSurrogate(r) {
				// A high surrogate makes a rune with the low surrogate
				// of the next escape, and any other surrogate stands
				// for itself, which is invalid.
				high := r
				r = unicode.ReplacementChar
				if next := in[i+1:]; len(next) >= 6 && next[0] == '\\' && next[1] == 'u' {
					if low, ok := hex4(next[2:]); ok {
						if dec := utf16.DecodeRune(high, low); dec != unicode.ReplacementChar {
							r = dec
							i += 6
						}
					}
				}
			}
			out = utf8.AppendRune(out, r)
		default:
			return fail(errSecretNotString)
		}
	}
	if !utf8.Valid(out) {
		return fail(errSecretEncoding)
	}
	return out, nil
}

// hex4 returns the number that the first 4 bytes of b write in hexadecimal,
// and whether they do.
func hex4(b []byte) (rune, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var r rune
	for _, c := range b[:4] {
		switch {
		case '0' <= c && c <= '9':
			c -= '0'
		case 'a' <= c && c <= 'f':
			c -= 'a' - 10
		case 'A' <= c && c <= 'F':
			c -= 'A' - 10
		default:
			return 0, false
		}
		r = r<<4 | rune(c)
	}
	return r, true
}
