package password

import "github.com/analitika-tech/myLab/internal/platform/secret"

// DummyHash returns the hash that VerifyDummy verifies against.
func DummyHash() secret.Value {
	return secret.FromString(dummyHash)
}

// NewCheapHasher returns a Hasher whose hashes take memory KiB and time
// iterations on one thread, for tests that verify many times.
func NewCheapHasher(memory, time uint32) *Hasher {
	return newHasher(params{memory: memory, time: time, threads: 1, saltLen: current.saltLen, keyLen: current.keyLen})
}

// SetDerive replaces h's key derivation.
func (h *Hasher) SetDerive(f func(password, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte) {
	h.derive = f
}
