// Package token issues and checks the master's random tokens (DESIGN §6.1):
// session tokens, sign-in link tokens, the device codes of device logins,
// the state and the attempt token of single sign-ons, invite tokens, the setup token, join tokens, worker credentials and service
// webhook tokens.
//
// A token is a prefix that names its kind, such as mls_ for a session,
// followed by 32 random bytes in lowercase base32 without padding: 56
// characters in all, which match ^ml[a-z]_[a-z2-7]{52}$. The prefixes make a
// leaked token easy to recognize, for people, for the output redactor and for
// secret scanners.
//
// The master stores only a token's hash, its hex SHA-256, and looks a
// presented token up by that hash. A token is shown to its holder once, when
// it's issued.
package token

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"

	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// Prefix is the prefix of a kind of token, such as mls_.
type Prefix string

// The prefixes of the kinds of tokens.
const (
	// Session is a user's session token (AUTH-03).
	Session Prefix = "mls_"
	// SignInLink is the token of a sign-in link (AUTH-05).
	SignInLink Prefix = "mll_"
	// DeviceCode is the device code of a device login, which only its client
	// holds (AUTH-08).
	DeviceCode Prefix = "mld_"
	// Invite is the token of an invite (RBAC-04).
	Invite Prefix = "mli_"
	// Setup is the setup token that bootstraps the first admin (AUTH-02).
	Setup Prefix = "mlb_"
	// Join is a join token, which registers workers (WRK-01).
	Join Prefix = "mlj_"
	// Worker is a worker's credential (WRK-01).
	Worker Prefix = "mlw_"
	// Webhook is a service webhook's token, which its URL holds (DEP-07).
	Webhook Prefix = "mlh_"
	// PAT is a personal access token (LATER-01).
	PAT Prefix = "mlp_"
	// Challenge is the token of a sign-in's second step, which a user with
	// MFA gets in place of a session, and sends with their code
	// (LATER-05).
	Challenge Prefix = "mlc_"
	// OIDCState is the state of a single sign-on, which goes through the
	// provider and comes back with its code (LATER-06).
	OIDCState Prefix = "mlo_"
	// OIDCAttempt is the token of a single sign-on that only the browser
	// that started it holds (LATER-06).
	OIDCAttempt Prefix = "mla_"
)

// Prefixes returns every prefix.
func Prefixes() []Prefix {
	return []Prefix{Session, SignInLink, DeviceCode, Invite, Setup, Join, Worker, Webhook, PAT, Challenge, OIDCState, OIDCAttempt}
}

const (
	// randomBytes is the number of random bytes in a token.
	randomBytes = 32
	// prefixLen is the length of a prefix.
	prefixLen = 4
	// Len is the length of a token, its prefix included.
	Len = prefixLen + (randomBytes*8+4)/5
	// HashLen is the length of a token's hash.
	HashLen = 2 * sha256.Size
)

// alphabet is lowercase RFC 4648 base32.
const alphabet = "abcdefghijklmnopqrstuvwxyz234567"

var encoding = base32.NewEncoding(alphabet).WithPadding(base32.NoPadding)

// New returns a new token with the prefix, and its hash. The token is a
// secret.Value, so that it can't be logged by accident; reveal it only to
// show it to its holder.
func New(p Prefix) (tok secret.Value, hash string) {
	var raw [randomBytes]byte
	_, _ = rand.Read(raw[:]) // crypto/rand.Read never returns an error
	b := make([]byte, Len)
	copy(b, p)
	encoding.Encode(b[prefixLen:], raw[:])
	clear(raw[:])
	return secret.New(b), Hash(b)
}

// Hash returns the hash of token that the master stores: its SHA-256 in
// lowercase hex, HashLen characters.
func Hash(token []byte) string {
	sum := sha256.Sum256(token)
	return hex.EncodeToString(sum[:])
}

// Valid reports whether token has the form of a token with the prefix p:
// the prefix, then the base32 of 32 bytes.
func (p Prefix) Valid(token []byte) bool {
	if len(token) != Len || string(token[:prefixLen]) != string(p) {
		return false
	}
	for _, c := range token[prefixLen:] {
		if (c < 'a' || c > 'z') && (c < '2' || c > '7') {
			return false
		}
	}
	// The last character holds the last bit of the 32 bytes, and four
	// bits that are always zero.
	last := token[Len-1]
	idx := int(last - 'a')
	if last <= '7' {
		idx = int(last-'2') + 26
	}
	return idx&0x0f == 0
}

// Matches reports whether hash is the hash of token, comparing the hashes in
// constant time.
func Matches(token []byte, hash string) bool {
	return subtle.ConstantTimeCompare([]byte(Hash(token)), []byte(hash)) == 1
}

// Equal reports whether the tokens a and b are equal, in a time that depends
// on neither, as for the setup token, which the master holds rather than its
// hash.
func Equal(a, b []byte) bool {
	ha, hb := sha256.Sum256(a), sha256.Sum256(b)
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}
