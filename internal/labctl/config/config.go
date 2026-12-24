// Package config keeps labctl's contexts: the masters that the user logged in
// to, each with its URL, its session's token and its default project, in one
// file of the user's config directory, which only the user may read.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Token is a session's token. It prints as [token], so that it can't end up
// in an output or a log by accident. Reveal returns it.
type Token string

// String returns [token], or "" for no token.
func (t Token) String() string {
	if t == "" {
		return ""
	}
	return "[token]"
}

// GoString is String.
func (t Token) GoString() string { return t.String() }

// Reveal returns the token itself.
func (t Token) Reveal() string { return string(t) }

// Context is a master that the user logged in to.
type Context struct {
	// URL is the master's, without a slash at its end.
	URL string `json:"url"`
	// AllowInsecure is whether the user allowed an http:// URL that isn't a
	// loopback address's.
	AllowInsecure bool `json:"allow_insecure,omitempty"`
	// Token is the session's that the master at URL issued, or "" once the
	// user logged out. It's only ever sent there.
	Token Token `json:"token,omitempty"`
	// User is the email address of the session's user.
	User string `json:"user,omitempty"`
	// ProjectID and ProjectName are the default project's.
	ProjectID   string `json:"project_id,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
}

// File is the file of contexts.
type File struct {
	// Current names the context that commands use without --context.
	Current  string              `json:"current,omitempty"`
	Contexts map[string]*Context `json:"contexts"`

	path string
}

// DefaultPath returns the path of the file, in the user's config directory.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find your config directory: %w", err)
	}
	return filepath.Join(dir, "labctl", "config.json"), nil
}

// Load reads the file at path. One that doesn't exist has no contexts. A file
// that others may read is refused, since it holds tokens.
func Load(path string) (*File, error) {
	f := &File{Contexts: map[string]*Context{}, path: path}
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	// Windows has no such modes: the user's profile is theirs already.
	if runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s holds your tokens, and others may read it: run chmod 600 on it", path)
	}
	b, err := os.ReadFile(path) //nolint:gosec // G304: labctl's own file.
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, f); err != nil {
		// The error may quote the file, which holds tokens.
		return nil, fmt.Errorf("%s isn't a valid file of contexts: fix it, or delete it and log in again", path)
	}
	if f.Contexts == nil {
		f.Contexts = map[string]*Context{}
	}
	for name, c := range f.Contexts {
		if c == nil {
			delete(f.Contexts, name)
		}
	}
	return f, nil
}

// Path returns the file's path.
func (f *File) Path() string { return f.path }

// Save writes the file, with mode 0600, in a directory of mode 0700. It
// replaces the old file at once, so that a command that reads it meanwhile
// gets the old or the new one.
func (f *File) Save() error {
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	// CreateTemp creates it with mode 0600.
	tmp, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), f.path)
}

var contextName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,99}$`)

// CheckName returns an error unless name can name a context.
func CheckName(name string) error {
	if !contextName.MatchString(name) {
		return fmt.Errorf("%q can't name a context: use up to 100 letters, digits, dots, colons, hyphens and underscores", name)
	}
	return nil
}

// NameOf returns the name of a new context of the master at the URL: its
// host, with its port.
func NameOf(u *url.URL) string {
	return strings.NewReplacer("[", "", "]", "").Replace(u.Host)
}

// ParseURL returns the URL of a master, such as https://lab.example.com,
// without a slash at its end. An http:// URL sends the session's token in the
// clear, so it's refused, unless its host is a loopback address or
// allowInsecure is set.
func ParseURL(s string, allowInsecure bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("the master's URL must be like https://lab.example.com")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("the master's URL has no user, query or fragment: use one like https://lab.example.com")
	}
	if u.Scheme == "http" && !allowInsecure && !isLoopback(u.Hostname()) {
		return nil, fmt.Errorf("refusing %s://%s: it would send your session's token in the clear. Use https://, or --allow-insecure if you accept that", u.Scheme, u.Host)
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

// isLoopback reports whether the host is this machine's: localhost, a name
// below it, or a loopback address.
func isLoopback(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().IsLoopback()
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
