package registries_test

import (
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/registries"
)

func TestParseURL(t *testing.T) {
	long := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." +
		strings.Repeat("d", 61)
	// The longest URL, as given, whitespace and all.
	longest := strings.Repeat("a", registries.MaxURLLength-len(" https://ghcr.io/ "))
	for _, tc := range []struct {
		in   string
		want registries.URL
	}{
		{"ghcr.io", registries.URL{URL: "https://ghcr.io", Host: "ghcr.io", Base: "https://ghcr.io"}},
		// The path is for people: it stays, in its case, without its
		// trailing slashes, but the API is at the root of the host.
		{" \tGHCR.io/Example-Org// \n", registries.URL{
			URL: "https://ghcr.io/Example-Org", Host: "ghcr.io", Base: "https://ghcr.io"}},
		{"HTTPS://Registry.Example.COM:443/", registries.URL{
			URL: "https://registry.example.com:443", Host: "registry.example.com:443",
			Base: "https://registry.example.com:443"}},
		{"Http://registry:5000", registries.URL{
			URL: "http://registry:5000", Host: "registry:5000", Base: "http://registry:5000", Insecure: true}},
		// A to Z, the two ends too.
		{"MYLAB.AZURECR.IO", registries.URL{
			URL: "https://mylab.azurecr.io", Host: "mylab.azurecr.io", Base: "https://mylab.azurecr.io"}},
		{"https://a.b-c.d/x_y/z~w.v/1-2", registries.URL{
			URL: "https://a.b-c.d/x_y/z~w.v/1-2", Host: "a.b-c.d", Base: "https://a.b-c.d"}},
		{"https://" + long, registries.URL{URL: "https://" + long, Host: long, Base: "https://" + long}},
		{" https://ghcr.io/" + longest + " ", registries.URL{
			URL: "https://ghcr.io/" + longest, Host: "ghcr.io", Base: "https://ghcr.io"}},
		{"10.0.0.5:5000", registries.URL{
			URL: "https://10.0.0.5:5000", Host: "10.0.0.5:5000", Base: "https://10.0.0.5:5000"}},
		{"http://[2001:DB8:0::1]:65535/x", registries.URL{
			URL: "http://[2001:db8::1]:65535/x", Host: "[2001:db8::1]:65535", Base: "http://[2001:db8::1]:65535",
			Insecure: true}},
		{"[2001:db8::1]", registries.URL{
			URL: "https://[2001:db8::1]", Host: "[2001:db8::1]", Base: "https://[2001:db8::1]"}},
		{"1.2.3.4:1", registries.URL{URL: "https://1.2.3.4:1", Host: "1.2.3.4:1", Base: "https://1.2.3.4:1"}},
		// Docker Hub's hosts are one, whose API is at registry-1.docker.io,
		// with the URL's own scheme.
		{"docker.io", registries.URL{
			URL: "https://docker.io", Host: "docker.io", Base: "https://registry-1.docker.io"}},
		{"https://Index.Docker.IO/v1/", registries.URL{
			URL: "https://index.docker.io/v1", Host: "docker.io", Base: "https://registry-1.docker.io"}},
		{"registry-1.docker.io", registries.URL{
			URL: "https://registry-1.docker.io", Host: "docker.io", Base: "https://registry-1.docker.io"}},
		{"http://docker.io", registries.URL{
			URL: "http://docker.io", Host: "docker.io", Base: "http://registry-1.docker.io", Insecure: true}},
		// With a port, it's another host, as Docker counts it.
		{"docker.io:443", registries.URL{
			URL: "https://docker.io:443", Host: "docker.io:443", Base: "https://docker.io:443"}},
		{"hub.docker.io", registries.URL{
			URL: "https://hub.docker.io", Host: "hub.docker.io", Base: "https://hub.docker.io"}},
	} {
		got, err := registries.ParseURL(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseURL(%q) = %+v, %v, want %+v", tc.in, got, err, tc.want)
		}
	}
}

func TestParseURLRefuses(t *testing.T) {
	const (
		host = "has a host that isn't a DNS name of up to 253 characters, an IPv4 address or an IPv6 address in brackets"
		port = "has a port that isn't a number from 1 to 65535, without leading zeros"
		path = "has a path whose segments aren't each letters, digits, '.', '_', '~' and '-'"
		ipv6 = "has a host in brackets that isn't an IPv6 address without a zone"
	)
	long := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." +
		strings.Repeat("d", 62)
	for _, tc := range []struct{ in, problem string }{
		{"", "is empty"},
		{" \t\n", "is empty"},
		{"https://ghcr.io/" + strings.Repeat("a", registries.MaxURLLength-len("https://ghcr.io/")+1),
			"is longer than 1024 bytes"},
		{"ftp://ghcr.io", "has a scheme other than https:// and http://"},
		{"://ghcr.io", "has a scheme other than https:// and http://"},
		{"https//ghcr.io", path},
		{"https://user:password@ghcr.io", "has user info: give the username and the password apart"},
		{"ghcr.io@evil.example", "has user info: give the username and the password apart"},
		{"ghcr.io?x=1", "has a query"},
		{"ghcr.io/x?", "has a query"},
		{"ghcr.io#x", "has a fragment"},
		{"https://", host},
		{"https://:443", host},
		{"-ghcr.io", host},
		{"ghcr-.io", host},
		{"ghcr..io", host},
		{"ghcr.io.", host},
		{"ghcr_io", host},
		{"ghcr.io /x", host},
		{long, host},
		{strings.Repeat("a", 64) + ".io", host},
		// A resolver may read these as IPv4 addresses.
		{"127.1", host},
		{"1.2.3.256", host},
		{"registry.0x10", host},
		{"registry.0x", host},
		// Letters that strings.ToLower would turn into ASCII ones.
		{"\u212Aube.io", host}, // The Kelvin sign.
		{"\uFF47hcr.io", host}, // A fullwidth g.
		{"2001:db8::1", "has an IPv6 address without brackets"},
		{"[2001:db8::1", ipv6},
		{"[10.0.0.1]", ipv6},
		{"[fe80::1%25en0]", ipv6},
		{"[ghcr.io]", ipv6},
		{"[::1]x", "has something other than a port after the IPv6 address"},
		{"[::1]:0", port},
		{"ghcr.io:", port},
		{"ghcr.io:0", port},
		{"ghcr.io:0443", port},
		{"ghcr.io:65536", port},
		{"ghcr.io:100000", port},
		{"ghcr.io:+443", port},
		{"ghcr.io:abc", port},
		{"ghcr.io/..", path},
		{"ghcr.io/x/./y", path},
		{"ghcr.io//x", path},
		{"ghcr.io/a b", path},
		{"ghcr.io/%41", path},
		{"ghcr.io/é", path},
	} {
		_, err := registries.ParseURL(tc.in)
		checkError(t, "ParseURL("+tc.in+")", err, apperr.Validation, "validation_failed", "body.url: "+tc.problem)
	}
}

func TestNormalizeHost(t *testing.T) {
	for in, want := range map[string]string{
		"docker.io":            "docker.io",
		"Docker.IO":            "docker.io",
		"index.docker.io":      "docker.io",
		"registry-1.docker.io": "docker.io",
		"docker.io:443":        "docker.io:443",
		"ghcr.io":              "ghcr.io",
		"Registry:5000":        "registry:5000",
		"[2001:DB8::1]:5000":   "[2001:db8::1]:5000",
		"10.0.0.5":             "10.0.0.5",
	} {
		if got, ok := registries.NormalizeHost(in); !ok || got != want {
			t.Errorf("NormalizeHost(%q) = %q, %t, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "ghcr.io/x", "https://ghcr.io", "registry:05000", "2001:db8::1", "127.1"} {
		if got, ok := registries.NormalizeHost(in); ok {
			t.Errorf("NormalizeHost(%q) = %q, want no host", in, got)
		}
	}
}
