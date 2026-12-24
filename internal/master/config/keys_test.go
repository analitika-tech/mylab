package config_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/config"
)

// lookup returns a Lookup of the variables in env.
func lookup(env map[string]string) config.Lookup {
	return func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
}

// privateDir returns a new directory with mode 0700, as production wants
// the data directory.
func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: a directory needs its x bit.
		t.Fatal(err)
	}
	return dir
}

// writeFile writes a file with the content and mode to dir, and returns its
// path.
func writeFile(t *testing.T, dir, name, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	// WriteFile's mode is subject to the umask.
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadKeys(t *testing.T) {
	dataDir, files := privateDir(t), t.TempDir()
	key, prevKey := bytes.Repeat([]byte{1}, config.KEKLen), bytes.Repeat([]byte{2}, config.KEKLen)
	encoded, prevEncoded := base64.StdEncoding.EncodeToString(key), base64.StdEncoding.EncodeToString(prevKey)
	short := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 16))

	kekFile := writeFile(t, files, "kek", encoded+"\n", 0o400)
	prevFile := writeFile(t, files, "prev", prevEncoded+"\n", 0o600)
	laxFile := writeFile(t, files, "lax", encoded, 0o644)
	shortFile := writeFile(t, files, "short", short, 0o400)

	tests := []struct {
		name string
		env  map[string]string
		// wantProblem starts the one problem; "" wants none.
		wantProblem string
		wantWarning string
		wantPrev    int
	}{
		{name: "value", env: map[string]string{"MYLAB_KEK": encoded}},
		{name: "file", env: map[string]string{"MYLAB_KEK_FILE": kekFile}},
		{
			name: "missing", env: map[string]string{},
			wantProblem: "MYLAB_KEK, MYLAB_KEK_FILE: required",
		},
		{
			name: "both", env: map[string]string{"MYLAB_KEK": encoded, "MYLAB_KEK_FILE": kekFile},
			wantProblem: "MYLAB_KEK, MYLAB_KEK_FILE: both are set",
		},
		{
			name: "wrong length", env: map[string]string{"MYLAB_KEK": short},
			wantProblem: "MYLAB_KEK: the value is the base64 of 16 bytes, not 32",
		},
		{
			name: "wrong length in a file", env: map[string]string{"MYLAB_KEK_FILE": shortFile},
			wantProblem: "MYLAB_KEK_FILE: the value is the base64 of 16 bytes, not 32",
		},
		{
			name: "not base64", env: map[string]string{"MYLAB_KEK": "not-base64!" + encoded},
			wantProblem: "MYLAB_KEK: the value isn't base64",
		},
		{
			name: "lax file in production", env: map[string]string{"MYLAB_KEK_FILE": laxFile},
			wantProblem: "MYLAB_KEK_FILE: " + laxFile + " has mode 0644",
		},
		{
			name: "lax file in development", env: map[string]string{"MYLAB_ENV": "development", "MYLAB_KEK_FILE": laxFile},
			wantWarning: "MYLAB_KEK_FILE: " + laxFile + " has mode 0644",
		},
		{
			name: "previous", env: map[string]string{"MYLAB_KEK": encoded, "MYLAB_KEK_PREVIOUS_FILES": prevFile + ", " + kekFile + ","},
			wantPrev: 2,
		},
		{
			name: "wrong length previous", env: map[string]string{"MYLAB_KEK": encoded, "MYLAB_KEK_PREVIOUS_FILES": shortFile},
			wantProblem: "MYLAB_KEK_PREVIOUS_FILES: " + shortFile + " is the base64 of 16 bytes, not 32",
		},
		{
			name: "lax previous in production", env: map[string]string{"MYLAB_KEK": encoded, "MYLAB_KEK_PREVIOUS_FILES": laxFile},
			wantProblem: "MYLAB_KEK_PREVIOUS_FILES: " + laxFile + " has mode 0644",
		},
		{
			name: "missing previous", env: map[string]string{"MYLAB_KEK": encoded, "MYLAB_KEK_PREVIOUS_FILES": filepath.Join(files, "none")},
			wantProblem: "MYLAB_KEK_PREVIOUS_FILES: open " + filepath.Join(files, "none"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.env["MYLAB_DATA_DIR"] = dataDir
			keys, warnings, err := config.LoadKeys(lookup(tt.env))
			if tt.wantProblem != "" {
				cerr, ok := errors.AsType[*config.Error](err)
				if !ok || len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], tt.wantProblem) {
					t.Fatalf("LoadKeys error = %v, want the one problem %q", err, tt.wantProblem)
				}
				// The problems never quote a key.
				for _, k := range []string{encoded, prevEncoded, short} {
					if strings.Contains(err.Error(), k) {
						t.Fatalf("the error quotes a key: %v", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(keys.KEK.Reveal(), key) {
				t.Error("the KEK isn't the key")
			}
			if len(keys.PreviousKEKs) != tt.wantPrev {
				t.Errorf("%d previous KEKs, want %d", len(keys.PreviousKEKs), tt.wantPrev)
			}
			if tt.wantPrev > 0 && !bytes.Equal(keys.PreviousKEKs[0].Reveal(), prevKey) {
				t.Error("the first previous KEK isn't the first file's key")
			}
			if tt.wantWarning != "" && (len(warnings) != 1 || !strings.HasPrefix(warnings[0], tt.wantWarning)) {
				t.Errorf("warnings = %q, want %q", warnings, tt.wantWarning)
			}
			if tt.wantWarning == "" && len(warnings) != 0 {
				t.Errorf("unexpected warnings: %q", warnings)
			}
		})
	}
}

// Load reads the KEKs as LoadKeys does.
func TestLoadKEK(t *testing.T) {
	env := validEnv(t)
	cfg, _, err := config.Load(lookup(env))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.KEK.Reveal()) != config.KEKLen {
		t.Errorf("the KEK is %d bytes", len(cfg.KEK.Reveal()))
	}

	env["MYLAB_KEK"] = ""
	env["MYLAB_KEK_FILE"] = writeFile(t, t.TempDir(), "kek", base64.StdEncoding.EncodeToString(make([]byte, config.KEKLen)), 0o604)
	_, _, err = config.Load(lookup(env))
	if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 || !strings.Contains(cerr.Problems[0], "has mode 0604") {
		t.Errorf("Load with a world-readable KEK file = %v, want its one problem", err)
	}
}
