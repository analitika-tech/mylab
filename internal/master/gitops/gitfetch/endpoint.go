package gitfetch

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode"
)

// The schemes of a repository's URL.
const (
	SchemeSSH   = "ssh"
	SchemeHTTPS = "https"
	SchemeHTTP  = "http"
)

// MaxURLLength is the length of the longest URL, in bytes.
const MaxURLLength = 1024

// DefaultSSHUser is the user of an ssh:// URL that names none: the forges'.
const DefaultSSHUser = "git"

// Endpoint is where a repository is: a parsed URL.
type Endpoint struct {
	// Scheme is SchemeSSH, SchemeHTTPS or SchemeHTTP.
	Scheme string
	// User is the SSH user, DefaultSSHUser when the URL names none; "" for
	// HTTP.
	User string
	// Host is the host in lower case: a DNS name, or an IP address, an
	// IPv6 one without its brackets.
	Host string
	// Port is the port, the scheme's default when the URL names none.
	Port int
	// Path is the repository's path on the host, as the URL has it: from
	// its "/", or, in SCP's form, user@host:org/repo.git, without one,
	// which an SSH server reads from the user's home directory.
	Path string
	// scp is whether the URL was in SCP's form, which String keeps.
	scp bool
}

// String returns the URL of the endpoint, with the host in lower case: in
// SCP's form when it was given so, else with the scheme, and the port only
// when it isn't the scheme's default.
func (e Endpoint) String() string {
	host := e.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if e.scp {
		return e.User + "@" + host + ":" + e.Path
	}
	if e.Port != defaultPort(e.Scheme) {
		host += ":" + strconv.Itoa(e.Port)
	}
	if e.Scheme == SchemeSSH {
		return "ssh://" + e.User + "@" + host + e.Path
	}
	return e.Scheme + "://" + host + e.Path
}

// Address returns the host and the port, as net.Dial takes them.
func (e Endpoint) Address() string {
	return net.JoinHostPort(e.Host, strconv.Itoa(e.Port))
}

// Insecure reports whether the endpoint is http://, over which a token goes
// in the clear.
func (e Endpoint) Insecure() bool {
	return e.Scheme == SchemeHTTP
}

// Name returns the repository's name as its path ends: the last segment,
// without ".git", such as "infra" for ssh://git@forgejo:2222/e2e/infra.git.
func (e Endpoint) Name() string {
	return strings.TrimSuffix(path.Base(strings.TrimSuffix(e.Path, "/")), ".git")
}

func defaultPort(scheme string) int {
	switch scheme {
	case SchemeSSH:
		return 22
	case SchemeHTTP:
		return 80
	default:
		return 443
	}
}

// ParseURL parses a repository's URL: ssh://[user@]host[:port]/path, SCP's
// form [user@]host:path, https://host[:port]/path or http://host[:port]/path.
// A URL has no password, query or fragment, nor an HTTP user: credentials
// are given apart. The error says what's wrong, for people.
func ParseURL(raw string) (Endpoint, error) {
	switch {
	case raw == "":
		return Endpoint{}, errors.New("is empty")
	case len(raw) > MaxURLLength:
		return Endpoint{}, errors.New("is longer than " + strconv.Itoa(MaxURLLength) + " bytes")
	case strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return Endpoint{}, errors.New("has whitespace or control characters")
	}
	if !strings.Contains(raw, "://") {
		return parseSCP(raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Endpoint{}, errors.New("isn't a URL")
	}
	e := Endpoint{Scheme: strings.ToLower(u.Scheme)}
	switch e.Scheme {
	case SchemeSSH:
	case SchemeHTTPS, SchemeHTTP:
		if u.User != nil {
			return Endpoint{}, errors.New("has a user: give an HTTPS user and token as the credentials")
		}
	default:
		return Endpoint{}, errors.New("isn't ssh://, https:// or http://, nor SCP's user@host:path")
	}
	switch {
	case u.Opaque != "":
		return Endpoint{}, errors.New("isn't a URL")
	case u.RawQuery != "" || u.ForceQuery:
		return Endpoint{}, errors.New("has a query")
	case u.Fragment != "":
		return Endpoint{}, errors.New("has a fragment")
	}
	if u.User != nil {
		if _, has := u.User.Password(); has {
			return Endpoint{}, errors.New("has a password: use an SSH key")
		}
		e.User = u.User.Username()
	}
	if e.Scheme == SchemeSSH && e.User == "" {
		e.User = DefaultSSHUser
	}
	if err := e.setHost(u.Hostname(), u.Port()); err != nil {
		return Endpoint{}, err
	}
	e.Path = u.Path
	if err := checkPath(e.Path); err != nil {
		return Endpoint{}, err
	}
	return e, nil
}

// parseSCP parses SCP's form, [user@]host:path, as git reads it: a colon
// before any slash.
func parseSCP(raw string) (Endpoint, error) {
	e := Endpoint{Scheme: SchemeSSH, User: DefaultSSHUser, scp: true}
	rest := raw
	if at := strings.LastIndex(rest, "@"); at >= 0 && at < strings.IndexByte(rest, ':') {
		e.User, rest = rest[:at], rest[at+1:]
		if e.User == "" {
			return Endpoint{}, errors.New("has an empty user")
		}
	}
	var host string
	if strings.HasPrefix(rest, "[") {
		end := strings.Index(rest, "]:")
		if end < 0 {
			return Endpoint{}, errors.New("isn't ssh://, https:// or http://, nor SCP's user@host:path")
		}
		host, rest = rest[1:end], rest[end+2:]
	} else {
		colon := strings.IndexByte(rest, ':')
		if colon <= 0 || strings.Contains(rest[:colon], "/") {
			return Endpoint{}, errors.New("isn't ssh://, https:// or http://, nor SCP's user@host:path")
		}
		host, rest = rest[:colon], rest[colon+1:]
	}
	if err := e.setHost(host, ""); err != nil {
		return Endpoint{}, err
	}
	e.Path = rest
	if err := checkPath(e.Path); err != nil {
		return Endpoint{}, err
	}
	return e, nil
}

// setHost sets the host, in lower case, and the port, the scheme's default
// for "".
func (e *Endpoint) setHost(host, port string) error {
	if host == "" {
		return errors.New("has no host")
	}
	if a, err := netip.ParseAddr(host); err == nil {
		host = a.WithZone("").String()
	} else if !validDNSName(host) {
		return errors.New("has a host that isn't a DNS name or an IP address")
	}
	e.Host = strings.ToLower(host)
	e.Port = defaultPort(e.Scheme)
	if port != "" {
		p, err := strconv.Atoi(port)
		if err != nil || p < 1 || p > 65535 {
			return errors.New("has a port that isn't 1 to 65535")
		}
		e.Port = p
	}
	return nil
}

// validDNSName reports whether name is a DNS name: labels of letters,
// digits, hyphens and underscores, of up to 63 characters each, and 253 in
// all.
func validDNSName(name string) bool {
	if len(name) > 253 {
		return false
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(name, "."), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
				return false
			}
		}
	}
	return true
}

// checkPath checks a repository's path: not empty, nor only "/".
func checkPath(p string) error {
	if strings.Trim(p, "/") == "" {
		return errors.New("has no repository path")
	}
	return nil
}
