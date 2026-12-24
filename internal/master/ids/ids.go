// Package ids makes and checks the master's IDs: UUIDv7 strings in the
// canonical form, such as 019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8d (DESIGN §5,
// §8). An ID starts with its creation time, so IDs sort in creation order.
package ids

import "github.com/google/uuid"

// New returns a new ID. The IDs that one process makes increase strictly,
// even within a millisecond.
func New() string {
	// NewV7 fails only when reading random bytes does, and crypto/rand
	// never returns an error.
	return uuid.Must(uuid.NewV7()).String()
}

// Valid reports whether s is an ID: a UUIDv7 in the canonical form, with
// hyphens and lowercase hex digits.
func Valid(s string) bool {
	if len(s) != 36 {
		return false
	}
	u, err := uuid.Parse(s)
	return err == nil && u.Version() == 7 && u.Variant() == uuid.RFC4122 && u.String() == s
}
