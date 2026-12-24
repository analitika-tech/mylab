package password

import (
	"crypto/rand"

	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// GeneratedLength is how many characters a password from Generate has.
const GeneratedLength = 24

// alphabet is the characters of generated passwords: letters and digits,
// which a double click selects whole.
const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// unbiased is 248, the largest multiple of len(alphabet) up to 256: a
// random byte below it picks each character equally often.
const unbiased = 256 / len(alphabet) * len(alphabet)

// Generate returns a random password of GeneratedLength letters and digits,
// with about 143 bits of entropy, for mylab-master admin reset-password.
func Generate() secret.Value {
	pw := make([]byte, 0, GeneratedLength)
	var random [64]byte
	for len(pw) < GeneratedLength {
		_, _ = rand.Read(random[:]) // crypto/rand never fails
		for _, b := range random {
			if int(b) < unbiased && len(pw) < GeneratedLength {
				pw = append(pw, alphabet[int(b)%len(alphabet)])
			}
		}
	}
	clear(random[:])
	return secret.New(pw)
}
