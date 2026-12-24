// Package totp computes and checks the time-based one-time passwords of RFC
// 6238, as authenticator apps make them: HMAC-SHA-1, 6 digits and 30-second
// time steps (LATER-05). It's the master's own implementation, with no
// dependency: the RFC's test vectors check it.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // G505: RFC 6238's default, which every authenticator app uses; HMAC-SHA-1 isn't broken.
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"net/url"
	"strings"
	"time"
)

const (
	// Digits is how many digits a code has.
	Digits = 6
	// Period is how long a time step lasts.
	Period = 30 * time.Second
	// SecretLen is how many random bytes a secret has: 160 bits, as RFC
	// 4226 recommends for HMAC-SHA-1.
	SecretLen = 20
	// Drift is how many time steps a code may be off, either way, for
	// clocks that aren't quite in step.
	Drift = 1
)

// encoding is the base32 of RFC 4648 without padding, in capitals, as
// authenticator apps show and take secrets.
var encoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret returns a new random secret of SecretLen bytes.
func NewSecret() []byte {
	b := make([]byte, SecretLen)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return b
}

// Encode returns the secret in base32, capitals and no padding, as a person
// types it into an authenticator app.
func Encode(secret []byte) string {
	return encoding.EncodeToString(secret)
}

// Decode returns the secret that s encodes in base32, ignoring case, white
// space and hyphens.
func Decode(s string) ([]byte, error) {
	s = strings.ToUpper(strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, s))
	b, err := encoding.DecodeString(s)
	if err != nil {
		return nil, errors.New("totp: the secret isn't base32")
	}
	return b, nil
}

// URI returns the otpauth:// URI of the secret, which an authenticator app
// reads from a QR code: labelled issuer:account, with the issuer, SHA-1, 6
// digits and 30 seconds stated.
func URI(issuer, account string, secret []byte) string {
	q := url.Values{}
	q.Set("secret", Encode(secret))
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", "6")
	q.Set("period", "30")
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// Step returns the time step of t: the number of whole periods since the
// Unix epoch.
func Step(t time.Time) int64 {
	return t.Unix() / int64(Period/time.Second)
}

// Code returns the code of the secret at the time step.
func Code(secret []byte, step int64) string {
	return hotp(secret, step, Digits)
}

// hotp returns the HOTP value of RFC 4226 of the secret and the counter, with
// the number of digits.
func hotp(secret []byte, counter int64, digits int) string {
	mac := hmac.New(sha1.New, secret)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(counter)) //nolint:gosec // G115: time steps are positive.
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	s := make([]byte, digits)
	v %= mod
	for i := digits - 1; i >= 0; i-- {
		s[i] = byte('0' + v%10)
		v /= 10
	}
	return string(s)
}

// Match checks code against the secret at now, with Drift steps either way,
// and returns the step whose code it is. Only a step after the step after
// counts, so that a code that was accepted once, or an earlier one, never
// is again. Every step is compared, in constant time, whatever matches.
func Match(secret []byte, code string, now time.Time, after int64) (int64, bool) {
	code = Normalize(code)
	if len(code) != Digits {
		return 0, false
	}
	cur := Step(now)
	var found int64
	ok := 0
	for d := -Drift; d <= Drift; d++ {
		step := cur + int64(d)
		eq := subtle.ConstantTimeCompare([]byte(Code(secret, step)), []byte(code))
		if eq == 1 && step > after && ok == 0 {
			found, ok = step, 1
		}
	}
	return found, ok == 1
}

// Normalize returns code without white space, as a person may type a code
// that an app shows in two groups of three.
func Normalize(code string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '-' {
			return -1
		}
		return r
	}, strings.TrimSpace(code))
}

// LooksLikeCode reports whether s, normalized, is Digits digits: a code
// rather than a recovery code.
func LooksLikeCode(s string) bool {
	s = Normalize(s)
	if len(s) != Digits {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
