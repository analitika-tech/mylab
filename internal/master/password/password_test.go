package password_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

var (
	right = secret.FromString("correct horse battery staple")
	wrong = secret.FromString("correct horse battery stapler")
)

func TestHashAndVerify(t *testing.T) {
	ctx := t.Context()
	h := password.NewHasher()
	hash, err := h.Hash(ctx, right)
	if err != nil {
		t.Fatal(err)
	}
	if s := fmt.Sprintf("%v %s %+v", hash, hash, hash); strings.Contains(s, "argon2") {
		t.Errorf("the hash prints as %q", s)
	}

	// The PHC string carries the RFC 9106 parameters, a 16-byte salt and a
	// 32-byte key.
	phc := string(hash.Reveal())
	const prefix = "$argon2id$v=19$m=65536,t=3,p=4$"
	salt, key, ok := strings.Cut(strings.TrimPrefix(phc, prefix), "$")
	if !strings.HasPrefix(phc, prefix) || !ok {
		t.Fatalf("hash %q, want it to start with %q", phc, prefix)
	}
	for _, f := range []struct {
		name, value string
		len         int
	}{{"salt", salt, 16}, {"key", key, 32}} {
		if b, err := base64.RawStdEncoding.DecodeString(f.value); err != nil || len(b) != f.len {
			t.Errorf("the %s %q is %d bytes (%v), want %d", f.name, f.value, len(b), err, f.len)
		}
	}

	if match, rehash, err := h.Verify(ctx, right, hash); err != nil || !match || rehash {
		t.Errorf("Verify(right) = %t, %t, %v, want a match that needs no rehash", match, rehash, err)
	}
	if match, _, err := h.Verify(ctx, wrong, hash); err != nil || match {
		t.Errorf("Verify(wrong) = %t, %v, want no match", match, err)
	}

	// A new salt each time.
	again, err := h.Hash(ctx, right)
	if err != nil {
		t.Fatal(err)
	}
	if string(again.Reveal()) == phc {
		t.Error("two hashes of a password are the same")
	}

	// Changed parameters make another hash, which the password doesn't
	// match.
	for _, change := range []struct{ old, new string }{
		{"m=65536", "m=65535"},
		{"m=65536", "m=32768"},
		{"t=3", "t=2"},
		{"p=4", "p=2"},
	} {
		changed := strings.Replace(phc, change.old, change.new, 1)
		if match, _, err := h.Verify(ctx, right, secret.FromString(changed)); err != nil || match {
			t.Errorf("Verify(right) with %s = %t, %v, want no match", change.new, match, err)
		}
	}
}

func TestVerifyFlippedBits(t *testing.T) {
	ctx := t.Context()
	h := password.NewCheapHasher(64, 1)
	hash, err := h.Hash(ctx, right)
	if err != nil {
		t.Fatal(err)
	}
	phc := hash.Reveal()
	// Every single-bit change, anywhere in the string, is either malformed
	// or another hash.
	for i := range phc {
		for bit := range 8 {
			flipped := []byte(string(phc))
			flipped[i] ^= 1 << bit
			if match, _, _ := h.Verify(ctx, right, secret.New(flipped)); match {
				t.Errorf("%q verifies with the right password", flipped)
			}
		}
	}
}

func TestVerifyRehash(t *testing.T) {
	ctx := t.Context()
	weak, err := password.NewCheapHasher(1024, 1).Hash(ctx, right)
	if err != nil {
		t.Fatal(err)
	}
	match, rehash, err := password.NewHasher().Verify(ctx, right, weak)
	if err != nil || !match || !rehash {
		t.Errorf("Verify(right) of %s = %t, %t, %v, want a match that needs a rehash", weak.Reveal(), match, rehash, err)
	}
}

func TestVerifyMalformed(t *testing.T) {
	const (
		salt = "c2FsdHNhbHRzYWx0c2FsdA"                      // 16 bytes
		key  = "a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2U" // 32 bytes
	)
	tests := []struct{ name, hash string }{
		{"empty", ""},
		{"not PHC", "argon2id"},
		{"argon2i", "$argon2i$v=19$m=64,t=1,p=1$" + salt + "$" + key},
		{"version 16", "$argon2id$v=16$m=64,t=1,p=1$" + salt + "$" + key},
		{"no version", "$argon2id$m=64,t=1,p=1$" + salt + "$" + key},
		{"parameters out of order", "$argon2id$v=19$t=1,m=64,p=1$" + salt + "$" + key},
		{"another parameter", "$argon2id$v=19$m=64,t=1,p=1,k=1$" + salt + "$" + key},
		{"leading zero", "$argon2id$v=19$m=064,t=1,p=1$" + salt + "$" + key},
		{"sign", "$argon2id$v=19$m=+64,t=1,p=1$" + salt + "$" + key},
		{"no time", "$argon2id$v=19$m=64,t=0,p=1$" + salt + "$" + key},
		{"no threads", "$argon2id$v=19$m=64,t=1,p=0$" + salt + "$" + key},
		{"256 threads", "$argon2id$v=19$m=4096,t=1,p=256$" + salt + "$" + key},
		{"memory below 8 KiB a thread", "$argon2id$v=19$m=31,t=1,p=4$" + salt + "$" + key},
		{"too much memory", "$argon2id$v=19$m=4194304,t=1,p=1$" + salt + "$" + key},
		{"too many iterations", "$argon2id$v=19$m=64,t=1000,p=1$" + salt + "$" + key},
		{"padded salt", "$argon2id$v=19$m=64,t=1,p=1$" + salt + "==$" + key},
		{"URL-safe base64", "$argon2id$v=19$m=64,t=1,p=1$" + salt + "$" + key[:42] + "-"},
		{"line break in the key", "$argon2id$v=19$m=64,t=1,p=1$" + salt + "$" + key[:20] + "\n" + key[20:]},
		{"short salt", "$argon2id$v=19$m=64,t=1,p=1$c2FsdA$" + key},
		{"short key", "$argon2id$v=19$m=64,t=1,p=1$" + salt + "$a2V5"},
		{"no key", "$argon2id$v=19$m=64,t=1,p=1$" + salt + "$"},
		{"trailing field", "$argon2id$v=19$m=64,t=1,p=1$" + salt + "$" + key + "$"},
	}
	h := password.NewHasher()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			match, rehash, err := h.Verify(t.Context(), right, secret.FromString(tt.hash))
			if !errors.Is(err, password.ErrMalformed) || match || rehash {
				t.Errorf("Verify(%q) = %t, %t, %v, want ErrMalformed", tt.hash, match, rehash, err)
			}
		})
	}
	// The well-formed version of the strings above verifies, without a
	// match.
	match, _, err := h.Verify(t.Context(), right, secret.FromString("$argon2id$v=19$m=64,t=1,p=1$"+salt+"$"+key))
	if err != nil || match {
		t.Errorf("Verify(well-formed) = %t, %v, want no match and no error", match, err)
	}
}

func TestVerifyDummy(t *testing.T) {
	ctx := t.Context()
	h := password.NewHasher()
	// The dummy hash has the current parameters, so verifying it costs as
	// much as verifying a user's hash.
	match, rehash, err := h.Verify(ctx, right, password.DummyHash())
	if err != nil || match || rehash {
		t.Fatalf("Verify(dummy hash) = %t, %t, %v, want no match, no rehash and no error", match, rehash, err)
	}

	var calls atomic.Int32
	h.SetDerive(func(pw, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte {
		calls.Add(1)
		if string(pw) != string(right.Reveal()) || time != 3 || memory != 65536 || threads != 4 || keyLen != 32 {
			t.Errorf("VerifyDummy derives with t=%d, m=%d, p=%d and a %d-byte key", time, memory, threads, keyLen)
		}
		return make([]byte, keyLen)
	})
	if err := h.VerifyDummy(ctx, right); err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("VerifyDummy derived %d keys, want 1", n)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := password.NewHasher()
		var running atomic.Int32
		release := make(chan struct{})
		h.SetDerive(func(pw, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte {
			running.Add(1)
			defer running.Add(-1)
			<-release
			return make([]byte, keyLen)
		})
		wantRunning := func(want int32) {
			t.Helper()
			synctest.Wait()
			if n := running.Load(); n != want {
				t.Fatalf("%d operations run, want %d", n, want)
			}
		}

		done := make(chan error, password.MaxConcurrent+1)
		hash := func(ctx context.Context) {
			_, err := h.Hash(ctx, right)
			done <- err
		}
		for range password.MaxConcurrent {
			go hash(t.Context())
		}
		wantRunning(4)

		// A fifth hash waits, and gives up when its caller cancels.
		ctx, cancel := context.WithCancel(t.Context())
		fifth := make(chan error, 1)
		go func() {
			_, err := h.Hash(ctx, right)
			fifth <- err
		}()
		wantRunning(4)
		cancel()
		if err := <-fifth; !errors.Is(err, context.Canceled) {
			t.Errorf("the canceled fifth hash returned %v, want context.Canceled", err)
		}

		// A verification waits too, until one of the four finishes.
		go func() {
			_, _, err := h.Verify(t.Context(), right, password.DummyHash())
			done <- err
		}()
		wantRunning(4)
		release <- struct{}{}
		if err := <-done; err != nil {
			t.Error(err)
		}
		wantRunning(4) // three hashes and the verification

		close(release)
		for range password.MaxConcurrent {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
		wantRunning(0)
	})
}

func TestCheckPolicy(t *testing.T) {
	tests := []struct {
		name     string
		password string
		problem  string // "" when the password passes
	}{
		{"empty", "", "at least 12"},
		{"11 characters", "abcdefghijk", "at least 12"},
		{"12 characters", "abcdefghijkl", ""},
		{"11 two-byte characters", strings.Repeat("ñ", 11), "at least 12"},
		{"12 two-byte characters", strings.Repeat("ñ", 12), ""},
		{"12 emoji", strings.Repeat("🔑", 12), ""},
		{"Cyrillic", "пароль-пароль", ""},
		{"128 characters", strings.Repeat("a", 128), ""},
		{"128 two-byte characters", strings.Repeat("é", 128), ""},
		{"129 characters", strings.Repeat("a", 129), "at most 128"},
		{"only spaces", strings.Repeat(" ", 12), "only whitespace"},
		{"only Unicode whitespace", "\t\n  　        ", "only whitespace"},
		{"padded", "    secret    ", ""},
		{"spaces inside", "correct horse battery staple", ""},
		{"invalid UTF-8", strings.Repeat("\xff", 12), "valid UTF-8"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := password.CheckPolicy(secret.FromString(tt.password), "body.new_password")
			if tt.problem == "" {
				if err != nil {
					t.Errorf("CheckPolicy = %v, want nil", err)
				}
				return
			}
			e, ok := errors.AsType[*apperr.Error](err)
			if !ok || e.Kind != apperr.Validation || e.Code != "validation_failed" || len(e.Details) != 1 {
				t.Fatalf("CheckPolicy = %#v, want a validation error with one detail", err)
			}
			if d := e.Details[0]; d.Location != "body.new_password" || !strings.Contains(d.Message, tt.problem) {
				t.Errorf("detail %+v, want one at body.new_password about %q", d, tt.problem)
			}
			if strings.Contains(e.Error(), tt.password) && tt.password != "" {
				t.Errorf("the error %q holds the password", e.Error())
			}
		})
	}
}
