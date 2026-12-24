package config

import (
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"strings"

	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// KEKLen is the length of a key-encryption key in bytes (DESIGN §6.2).
const KEKLen = 32

// Keys is what keys rotate reads: the data directory and the KEKs.
type Keys struct {
	// DataDir is the directory that holds the database (MYLAB_DATA_DIR).
	DataDir string
	// KEK is the current key-encryption key (MYLAB_KEK), and PreviousKEKs
	// the keys it replaced (MYLAB_KEK_PREVIOUS_FILES).
	KEK          secret.Value
	PreviousKEKs []secret.Value
}

// LoadKeys reads and checks only MYLAB_ENV, MYLAB_DATA_DIR, MYLAB_KEK and
// MYLAB_KEK_PREVIOUS_FILES, for keys rotate. It returns warnings and errors
// as Load does.
func LoadKeys(lookup Lookup) (*Keys, []string, error) {
	r := NewReader(lookup)
	dev := readEnv(r) == Development
	k := &Keys{DataDir: readDataDir(r, dev)}
	k.KEK, k.PreviousKEKs = readKEKs(r, dev)
	if err := r.Err(); err != nil {
		return nil, nil, err
	}
	return k, r.Warnings(), nil
}

// readKEKs reads the current KEK from MYLAB_KEK, which is required, and the
// previous ones from the files that MYLAB_KEK_PREVIOUS_FILES lists. Each is
// the base64 of KEKLen bytes. A KEK file must be readable by its owner
// only, except that development only warns about it.
//
// The problems never quote the values, which are secrets.
func readKEKs(r *Reader, dev bool) (secret.Value, []secret.Value) {
	const name = "MYLAB_KEK"
	if !r.IsSet(name) {
		r.Problemf(name+", "+name+"_FILE",
			"required: the base64 of a %d-byte key-encryption key, such as openssl rand -base64 %d prints", KEKLen, KEKLen)
	}
	var kek secret.Value
	if path := r.get(name + "_FILE"); path != "" && r.get(name) == "" {
		checkSecretFile(r, name+"_FILE", path, dev)
	}
	if v, ok := r.value(name); ok {
		source := name
		if r.get(name) == "" {
			source = name + "_FILE"
		}
		kek = decodeKEK(r, source, "the value", v)
	}

	const prevName = "MYLAB_KEK_PREVIOUS_FILES"
	list, ok := r.value(prevName)
	if !ok {
		return kek, nil
	}
	var previous []secret.Value
	for path := range strings.SplitSeq(list, ",") {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		b, err := os.ReadFile(path) //nolint:gosec // G304: the operator chooses the file.
		if err != nil {
			r.Problemf(prevName, "%v", err)
			continue
		}
		checkSecretFile(r, prevName, path, dev)
		v := strings.TrimRight(string(b), "\r\n")
		clear(b)
		if prev := decodeKEK(r, prevName, path, v); prev.Reveal() != nil {
			previous = append(previous, prev)
		}
	}
	return kek, previous
}

// decodeKEK decodes v, the base64 of a KEK, from what names, the source of
// the variable name. It records a problem, and returns the zero Value, when
// v isn't the base64 of KEKLen bytes.
func decodeKEK(r *Reader, name, what, v string) secret.Value {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v))
	switch {
	case err != nil:
		r.Problemf(name, "%s isn't base64: want the base64 of a %d-byte key, such as openssl rand -base64 %d prints",
			what, KEKLen, KEKLen)
		return secret.Value{}
	case len(b) != KEKLen:
		clear(b)
		r.Problemf(name, "%s is the base64 of %d bytes, not %d: generate a key with openssl rand -base64 %d",
			what, len(b), KEKLen, KEKLen)
		return secret.Value{}
	}
	return secret.New(b)
}

// checkSecretFile checks that neither the group nor others of path, a file
// that holds a key, can access it. In development, that's only a warning.
func checkSecretFile(r *Reader, name, path string, dev bool) {
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return // reading it reports that
	case err != nil:
		r.Problemf(name, "%v", err)
	case fi.Mode().Perm()&0o077 != 0:
		report := r.Problemf
		if dev {
			report = r.Warnf
		}
		report(name, "%s has mode %#o, so its group or others can access it; run chmod 0400 %s",
			path, uint32(fi.Mode().Perm()), path)
	}
}
