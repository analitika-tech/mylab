package config_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/labctl/config"
)

// The file is the user's alone, keeps what was saved, and is refused once
// others may read it. A token never prints.
func TestFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "labctl", "config.json")
	f, err := config.Load(path)
	if err != nil || len(f.Contexts) != 0 {
		t.Fatalf("Load without a file = %+v, %v", f, err)
	}
	const token = "mls_secret"
	f.Contexts["lab"] = &config.Context{URL: "https://lab.example.com", Token: token, ProjectID: "p1"}
	f.Current = "lab"
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := config.Load(path)
	if err != nil || got.Current != "lab" || *got.Contexts["lab"] != *f.Contexts["lab"] || got.Contexts["lab"].Token.Reveal() != token {
		t.Fatalf("Load = %+v, %v", got, err)
	}
	for _, s := range []string{fmt.Sprint(got.Contexts["lab"]), fmt.Sprintf("%+v %#v", *got.Contexts["lab"], *got.Contexts["lab"])} {
		if strings.Contains(s, token) {
			t.Errorf("the context prints as %s, with its token", s)
		}
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Errorf("the directory holds %v, %v; want only the file", entries, err)
	}
	if runtime.GOOS != "windows" {
		for p, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
			if st, err := os.Stat(p); err != nil || st.Mode().Perm() != want {
				t.Errorf("%s has the mode %v, %v; want %v", p, st.Mode().Perm(), err, want)
			}
		}
		if err := os.Chmod(path, 0o640); err != nil { //nolint:gosec // G302: what the test is about.
			t.Fatal(err)
		}
		if _, err := config.Load(path); err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("Load of a file that others may read: %v", err)
		}
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"contexts": `+token), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err == nil || strings.Contains(err.Error(), token) {
		t.Errorf("Load of a broken file: %v", err)
	}
}

// http:// is for this machine's own addresses, or for who allows it.
func TestParseURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://lab.example.com":         "https://lab.example.com",
		" https://Lab.Example.com/ ":      "https://lab.example.com",
		"https://example.com/mylab/":      "https://example.com/mylab",
		"http://localhost:8080":           "http://localhost:8080",
		"http://ui33.localhost:8091/":     "http://ui33.localhost:8091",
		"http://127.0.0.1:8080":           "http://127.0.0.1:8080",
		"http://127.1.2.3":                "http://127.1.2.3",
		"http://[::1]:8080":               "http://[::1]:8080",
		"http://lab.example.com":          "",
		"http://10.0.0.1":                 "",
		"http://localhost.example.com":    "",
		"http://127.0.0.1.example.com":    "",
		"ftp://lab.example.com":           "",
		"lab.example.com":                 "",
		"":                                "",
		"https://ada:pw@lab.example.com":  "",
		"https://lab.example.com?x=1":     "",
		"https://lab.example.com#token=x": "",
	} {
		u, err := config.ParseURL(in, false)
		if (err == nil) != (want != "") || err == nil && u.String() != want {
			t.Errorf("ParseURL(%q) = %v, %v; want %q", in, u, err, want)
		}
	}
	if u, err := config.ParseURL("http://lab.example.com", true); err != nil || u.String() != "http://lab.example.com" {
		t.Errorf("ParseURL with allowInsecure = %v, %v", u, err)
	}
}
