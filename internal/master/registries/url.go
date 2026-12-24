package registries

import (
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/analitika-tech/myLab/internal/master/apperr"
)

// The hosts of Docker Hub.
const (
	// DockerHub is the host of Docker Hub's registries, as images name it,
	// and as Registry.Host has it for each of Docker Hub's hosts:
	// docker.io, index.docker.io and registry-1.docker.io.
	DockerHub = "docker.io"
	// dockerHubAPI is the host of Docker Hub's registry API, which its
	// tests call, as Docker does.
	dockerHubAPI = "registry-1.docker.io"
)

// maxHostLength is the length of the longest host name: the longest DNS
// name.
const maxHostLength = 253

var (
	// dnsLabel is a label of a DNS name, in lower case.
	dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// number is a label that's a number, decimal or hexadecimal, as the
	// last label of a DNS name never is: a resolver may read a name that
	// ends with one, such as 127.1, as an IPv4 address.
	number = regexp.MustCompile(`^([0-9]+|0x[0-9a-f]*)$`)
	// port is a port, without leading zeros.
	port = regexp.MustCompile(`^[1-9][0-9]{0,4}$`)
	// pathSegment is a segment of a URL's path.
	pathSegment = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
)

// registryURL is the URL of a registry, parsed.
type registryURL struct {
	// url is the URL as the master stores it: its scheme, its host and its
	// port, in lower case, and its path, without a trailing slash.
	url string
	// scheme is https or http.
	scheme string
	// hostport is the URL's host, in lower case, and its port, if any:
	// what its requests go to, but for Docker Hub's.
	hostport string
	// host is hostport, or DockerHub for each of Docker Hub's hosts.
	host string
}

// insecure reports whether the URL is http://.
func (u registryURL) insecure() bool {
	return u.scheme == "http"
}

// base returns the URL of the root of the registry's API, without its
// trailing slash: the URL's scheme and host, or Docker Hub's API host for
// Docker Hub. The URL's path, which people give with the URL, such as
// ghcr.io/example-org, doesn't count: Docker, too, calls /v2/ at the
// root of the host.
func (u registryURL) base() string {
	if u.host == DockerHub {
		return u.scheme + "://" + dockerHubAPI
	}
	return u.scheme + "://" + u.hostport
}

// parseURL parses s, the URL of a registry: host[:port][/path], after
// https:// or http://, or with no scheme for https://, and trimmed of
// whitespace. The scheme is in any case. The host is a DNS name, an IPv4
// address, or an IPv6 address in brackets, without a zone; the port is 1
// to 65535, without leading zeros; and the path is segments of letters,
// digits, '.', '_', '~' and '-', but not . or .., whose trailing slashes
// are dropped. User info, a query and a fragment are refused. The error is
// a validation error about the location.
func parseURL(s, location string) (registryURL, error) {
	fail := func(problem string) (registryURL, error) {
		return registryURL{}, invalid("the URL is invalid", location, problem)
	}
	if len(s) > MaxURLLength {
		return fail("is longer than " + strconv.Itoa(MaxURLLength) + " bytes")
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return fail("is empty")
	}
	scheme, rest, found := strings.Cut(s, "://")
	if !found {
		scheme, rest = "https", s
	}
	scheme = lowerASCII(scheme)
	switch {
	case scheme != "https" && scheme != "http":
		return fail("has a scheme other than https:// and http://")
	case strings.Contains(rest, "@"):
		return fail("has user info: give the username and the password apart")
	case strings.Contains(rest, "?"):
		return fail("has a query")
	case strings.Contains(rest, "#"):
		return fail("has a fragment")
	}
	authority, path, _ := strings.Cut(rest, "/")
	hostport, problem := parseHostPort(authority)
	if problem != "" {
		return fail(problem)
	}
	if path = strings.TrimRight(path, "/"); path != "" {
		for segment := range strings.SplitSeq(path, "/") {
			if !pathSegment.MatchString(segment) || segment == "." || segment == ".." {
				return fail("has a path whose segments aren't each letters, digits, '.', '_', '~' and '-'")
			}
		}
		path = "/" + path
	}
	return registryURL{
		url:      scheme + "://" + hostport + path,
		scheme:   scheme,
		hostport: hostport,
		host:     hostOf(hostport),
	}, nil
}

// parseHostPort returns the host and the port of a URL, authority, in their
// canonical form: an IPv4 address and an IPv6 address as netip formats
// them, the latter in brackets, and a DNS name in lower case, then the port
// as it's given. When authority is neither, it returns the problem.
func parseHostPort(authority string) (hostport, problem string) {
	var host, portText string
	var hasPort bool
	if rest, ok := strings.CutPrefix(authority, "["); ok {
		addr, after, closed := strings.Cut(rest, "]")
		ip, err := netip.ParseAddr(addr)
		if !closed || err != nil || !ip.Is6() || ip.Zone() != "" {
			return "", "has a host in brackets that isn't an IPv6 address without a zone"
		}
		host = "[" + ip.String() + "]"
		if after != "" {
			if portText, hasPort = strings.CutPrefix(after, ":"); !hasPort {
				return "", "has something other than a port after the IPv6 address"
			}
		}
	} else {
		if strings.Count(authority, ":") > 1 {
			return "", "has an IPv6 address without brackets"
		}
		host, portText, hasPort = strings.Cut(authority, ":")
		if ip, err := netip.ParseAddr(host); err == nil {
			host = ip.String()
		} else if host = lowerASCII(host); !dnsName(host) {
			return "", "has a host that isn't a DNS name of up to " + strconv.Itoa(maxHostLength) +
				" characters, an IPv4 address or an IPv6 address in brackets"
		}
	}
	if hasPort {
		if n, err := strconv.Atoi(portText); !port.MatchString(portText) || err != nil || n > 65535 {
			return "", "has a port that isn't a number from 1 to 65535, without leading zeros"
		}
		return host + ":" + portText, ""
	}
	return host, ""
}

// dnsName reports whether name, in lower case, is a DNS name, whose last
// label isn't a number.
func dnsName(name string) bool {
	labels := strings.Split(name, ".")
	ok := len(name) <= maxHostLength && !number.MatchString(labels[len(labels)-1])
	for _, label := range labels {
		ok = ok && dnsLabel.MatchString(label)
	}
	return ok
}

// hostOf returns the host that a registry at hostport has: hostport, or
// DockerHub for each of Docker Hub's hosts, as Docker counts them as one.
func hostOf(hostport string) string {
	switch hostport {
	case DockerHub, "index.docker.io", dockerHubAPI:
		return DockerHub
	}
	return hostport
}

// NormalizeHost returns the host h, such as the domain of an image's
// reference, as Registry.Host has it: its host in lower case, an IP address
// in its canonical form, its port, if any, and docker.io for each of
// Docker Hub's hosts. It reports false when h isn't a host and a port, as a
// registry's URL has them.
func NormalizeHost(h string) (string, bool) {
	hostport, problem := parseHostPort(h)
	if problem != "" {
		return "", false
	}
	return hostOf(hostport), true
}

// lowerASCII returns s with its ASCII letters in lower case, and its other
// characters as they are. strings.ToLower would turn some letters that
// aren't ASCII into ASCII ones, such as the Kelvin sign into a k, and so
// pass them as a DNS name.
func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// invalid returns a validation error with the message, whose detail is the
// problem with the field at the location.
func invalid(message, location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", message).
		WithDetails(apperr.Detail{Location: location, Message: problem})
}
