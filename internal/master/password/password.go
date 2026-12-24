// Package password hashes and verifies passwords, and checks the password
// policy (DESIGN §6.3). Only the bootstrap admin has a password.
//
// A hash is argon2id with RFC 9106's second recommended option: 64 MiB of
// memory, 3 iterations and a parallelism of 4, with a 16-byte random salt
// and a 32-byte key. It's kept as a PHC string, with the salt and the key in
// unpadded standard base64:
//
//	$argon2id$v=19$m=65536,t=3,p=4$<salt>$<key>
//
// Verifying reads the parameters from the hash, so that a hash made with
// other parameters still verifies, and reports that it needs a rehash.
//
// Passwords and hashes are secret values (internal/platform/secret), which
// never print, log or serialize.
//
// An operation takes 64 MiB, so a Hasher runs at most MaxConcurrent at
// once, and the others wait for their turn or for their context to end. The
// master has one Hasher.
package password

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// The password policy: how long a password is, in Unicode code points.
const (
	MinLength = 12
	MaxLength = 128
)

// MaxConcurrent is how many hash and verify operations a Hasher runs at
// once.
const MaxConcurrent = 4

// params are the parameters of an argon2id hash.
type params struct {
	memory  uint32 // in KiB
	time    uint32
	threads uint8
	saltLen int
	keyLen  int
}

// current are the parameters of new hashes. dummyHash must have them.
var current = params{memory: 64 * 1024, time: 3, threads: 4, saltLen: 16, keyLen: 32}

// The limits on the parameters that a stored hash names, so that a damaged
// one can't make a verification take all the memory or a very long time.
const (
	maxMemory  = 256 * 1024 // KiB
	maxTime    = 16
	minSaltLen = 8
	maxSaltLen = 64
	minKeyLen  = 16
	maxKeyLen  = 64
)

// dummyHash is the hash that VerifyDummy verifies against: a hash, with the
// current parameters, of a random password that wasn't kept.
const dummyHash = "$argon2id$v=19$m=65536,t=3,p=4$+v7YGphj7NzUwf5sUZc74Q$9U5vJwDZHkrkCGP8vwnS/DGGp1uae+RiWddVqaJZ+NM"

// b64 encodes the salt and the key. Strict decoding rejects an encoding
// whose unused bits aren't zero, which would otherwise decode to the same
// bytes as the original.
var b64 = base64.RawStdEncoding.Strict()

// ErrMalformed is the error, wrapped, for a hash that isn't the PHC string
// of an argon2id hash that the Hasher can verify.
var ErrMalformed = errors.New("password: malformed hash")

// Hasher hashes and verifies passwords, at most MaxConcurrent at once.
type Hasher struct {
	params params
	// slots holds a value for each operation that runs.
	slots chan struct{}
	// derive is argon2.IDKey. Tests replace it.
	derive func(password, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte
}

// NewHasher returns a Hasher that makes hashes with the current parameters.
func NewHasher() *Hasher {
	return newHasher(current)
}

func newHasher(p params) *Hasher {
	return &Hasher{params: p, slots: make(chan struct{}, MaxConcurrent), derive: argon2.IDKey}
}

// Hash returns the PHC string of a hash of pw, with a new random salt. It
// fails only when ctx ends while it waits for its turn.
func (h *Hasher) Hash(ctx context.Context, pw secret.Value) (secret.Value, error) {
	salt := make([]byte, h.params.saltLen)
	_, _ = rand.Read(salt) // crypto/rand never fails
	key, err := h.run(ctx, pw, salt, h.params)
	if err != nil {
		return secret.Value{}, err
	}
	return secret.New(encode(h.params, salt, key)), nil
}

// Verify reports whether pw is the password of hash, a PHC string from
// Hash, and whether hash needs a rehash because its parameters aren't the
// current ones. The keys are compared in constant time.
//
// A malformed hash is an error that wraps ErrMalformed, never a match. Verify
// also fails when ctx ends while it waits for its turn.
func (h *Hasher) Verify(ctx context.Context, pw, hash secret.Value) (match, rehash bool, err error) {
	p, salt, want, err := decode(hash.Reveal())
	if err != nil {
		return false, false, err
	}
	got, err := h.run(ctx, pw, salt, p)
	if err != nil {
		return false, false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1, p != h.params, nil
}

// VerifyDummy runs one full verification of pw against a fixed hash of a
// password that nobody knows, and discards the result. A sign-in with an
// unknown email address runs it, so that it takes as long as one with a
// known address. It fails only when ctx ends while it waits for its turn.
func (h *Hasher) VerifyDummy(ctx context.Context, pw secret.Value) error {
	_, _, err := h.Verify(ctx, pw, secret.FromString(dummyHash))
	return err
}

// run derives the key of pw with salt and p, once it's the operation's
// turn.
func (h *Hasher) run(ctx context.Context, pw secret.Value, salt []byte, p params) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("password: %w", err)
	}
	select {
	case h.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("password: waiting for a turn: %w", ctx.Err())
	}
	defer func() { <-h.slots }()
	return h.derive(pw.Reveal(), salt, p.time, p.memory, p.threads, uint32(p.keyLen)), nil //nolint:gosec // G115: keyLen is at most maxKeyLen.
}

// encode returns the PHC string of a hash.
func encode(p params, salt, key []byte) []byte {
	return fmt.Appendf(nil, "$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.memory, p.time, p.threads, b64.EncodeToString(salt), b64.EncodeToString(key))
}

// decode parses a PHC string that encode could have returned, and returns
// its parameters, salt and key. Anything else is an error that wraps
// ErrMalformed: every field must be in its canonical form, so that two
// strings that differ never decode to the same hash.
func decode(hash []byte) (p params, salt, key []byte, err error) {
	malformed := func(what string) (params, []byte, []byte, error) {
		return params{}, nil, nil, fmt.Errorf("%w: %s", ErrMalformed, what)
	}
	fields := strings.Split(string(hash), "$")
	if len(fields) != 6 || fields[0] != "" {
		return malformed("not a PHC string")
	}
	if fields[1] != "argon2id" {
		return malformed("not argon2id")
	}
	if fields[2] != "v="+strconv.Itoa(argon2.Version) {
		return malformed("not version " + strconv.Itoa(argon2.Version))
	}

	names := []string{"m", "t", "p"}
	pairs := strings.Split(fields[3], ",")
	if len(pairs) != len(names) {
		return malformed("the parameters aren't m, t and p")
	}
	var values [3]uint64
	for i, pair := range pairs {
		v, ok := strings.CutPrefix(pair, names[i]+"=")
		n, err := strconv.ParseUint(v, 10, 32)
		if !ok || err != nil || strconv.FormatUint(n, 10) != v {
			return malformed("the parameters aren't m, t and p")
		}
		values[i] = n
	}
	m, t, threads := values[0], values[1], values[2]
	// argon2 raises a memory below 8 KiB per thread to that, so a lower one
	// would hash like another value.
	if threads < 1 || threads > 255 || t < 1 || t > maxTime || m < 8*threads || m > maxMemory {
		return malformed("a parameter is out of range")
	}

	if salt, err = decodeField(fields[4], minSaltLen, maxSaltLen); err != nil {
		return malformed("the salt " + err.Error())
	}
	if key, err = decodeField(fields[5], minKeyLen, maxKeyLen); err != nil {
		return malformed("the key " + err.Error())
	}
	p = params{memory: uint32(m), time: uint32(t), threads: uint8(threads), saltLen: len(salt), keyLen: len(key)}
	return p, salt, key, nil
}

// decodeField decodes the salt or the key of a PHC string, which must be
// between minLen and maxLen bytes long.
func decodeField(s string, minLen, maxLen int) ([]byte, error) {
	b, err := b64.DecodeString(s)
	// The decoder skips line breaks, so a string with one decodes to the
	// same bytes; only the canonical encoding is accepted.
	if err != nil || b64.EncodeToString(b) != s {
		return nil, errors.New("isn't unpadded standard base64")
	}
	if len(b) < minLen || len(b) > maxLen {
		return nil, fmt.Errorf("isn't %d to %d bytes long", minLen, maxLen)
	}
	return b, nil
}

// CheckPolicy returns nil when pw meets the password policy: 12 to 128
// Unicode code points, in UTF-8, and not only whitespace. Otherwise it
// returns an apperr.Validation error whose detail, at location (such as
// body.password), says what's wrong.
func CheckPolicy(pw secret.Value, location string) error {
	b := pw.Reveal()
	var problem string
	switch n := utf8.RuneCount(b); {
	case !utf8.Valid(b):
		problem = "must be valid UTF-8"
	case n < MinLength:
		problem = fmt.Sprintf("must be at least %d characters long", MinLength)
	case n > MaxLength:
		problem = fmt.Sprintf("must be at most %d characters long", MaxLength)
	case onlySpace(b):
		problem = "must not be only whitespace"
	default:
		return nil
	}
	return apperr.New(apperr.Validation, "validation_failed", "the password doesn't meet the password policy").
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// onlySpace reports whether b, valid UTF-8, holds only whitespace.
func onlySpace(b []byte) bool {
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if !unicode.IsSpace(r) {
			return false
		}
		b = b[size:]
	}
	return true
}
