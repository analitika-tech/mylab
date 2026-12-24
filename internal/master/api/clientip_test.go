package api_test

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/ids"
)

var trustedProxies = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("fd00::/8"),
}

func TestClientIP(t *testing.T) {
	ta := newAPI(t, api.Config{TrustedProxies: trustedProxies})
	registerWhoami(ta, "/api/v1/whoami", api.Public)
	tests := []struct {
		name string
		peer string
		xff  []string
		want string
	}{
		{"peer", "203.0.113.9:1234", nil, "203.0.113.9"},
		{"X-Forwarded-For from an untrusted peer", "203.0.113.9:1234", []string{"198.51.100.1"}, "203.0.113.9"},
		{"trusted proxy without X-Forwarded-For", "10.0.0.1:1234", nil, "10.0.0.1"},
		{"X-Forwarded-For from a trusted proxy", "10.0.0.1:1234", []string{"198.51.100.1"}, "198.51.100.1"},
		{"the client's own entries", "10.0.0.1:1234", []string{"192.0.2.66, 198.51.100.1"}, "198.51.100.1"},
		{"a chain of trusted proxies", "10.0.0.1:1234", []string{"198.51.100.1,10.0.0.2"}, "198.51.100.1"},
		{"several headers", "10.0.0.1:1234", []string{"192.0.2.66", "198.51.100.1, 10.0.0.2"}, "198.51.100.1"},
		{"only trusted proxies", "10.0.0.1:1234", []string{"10.0.0.3, 10.0.0.2"}, "10.0.0.3"},
		{"an invalid entry from a proxy", "10.0.0.1:1234", []string{"198.51.100.1, unknown"}, "10.0.0.1"},
		{"an invalid entry from the client", "10.0.0.1:1234", []string{"unknown, 198.51.100.1"}, "198.51.100.1"},
		{"IPv6 peer", "[2001:db8::1]:1234", nil, "2001:db8::1"},
		{"IPv6 proxy", "[fd00::1]:1234", []string{"2001:db8::1"}, "2001:db8::1"},
		{"IPv4-mapped proxy", "[::ffff:10.0.0.1]:1234", []string{"198.51.100.1"}, "198.51.100.1"},
		{"IPv4-mapped client", "10.0.0.1:1234", []string{"::ffff:198.51.100.1"}, "198.51.100.1"},
		{"invalid peer", "pipe", []string{"198.51.100.1"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := newRequest(t, http.MethodGet, "/api/v1/whoami", "")
			req.RemoteAddr = tt.peer
			for _, v := range tt.xff {
				req.Header.Add("X-Forwarded-For", v)
			}
			rec := ta.serve(req)
			checkStatus(t, rec, http.StatusOK)
			if got := decode[whoami](t, rec).ClientIP; got != tt.want {
				t.Errorf("the handler saw the client IP %q, want %q", got, tt.want)
			}
			logged := ta.logs.records(t, "api request")
			if got := logged[len(logged)-1]["client_ip"]; got != tt.want {
				t.Errorf("the access log has the client IP %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRequestID(t *testing.T) {
	ta := newAPI(t, api.Config{TrustedProxies: trustedProxies})
	registerWhoami(ta, "/api/v1/whoami", api.Public)
	tests := []struct {
		name   string
		peer   string
		ids    []string
		wantID string // "" for a new ID
	}{
		{"none", "10.0.0.1:1234", nil, ""},
		{"from a trusted proxy", "10.0.0.1:1234", []string{"proxy-id-1"}, "proxy-id-1"},
		{"from an untrusted peer", "203.0.113.9:1234", []string{"client-id-1"}, ""},
		{"with a space", "10.0.0.1:1234", []string{"proxy id"}, ""},
		{"not ASCII", "10.0.0.1:1234", []string{"proxy-id-é"}, ""},
		{"empty", "10.0.0.1:1234", []string{""}, ""},
		{"128 characters", "10.0.0.1:1234", []string{strings.Repeat("a", 128)}, strings.Repeat("a", 128)},
		{"129 characters", "10.0.0.1:1234", []string{strings.Repeat("a", 129)}, ""},
		{"two headers", "10.0.0.1:1234", []string{"proxy-id-1", "proxy-id-2"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := newRequest(t, http.MethodGet, "/api/v1/whoami", "")
			req.RemoteAddr = tt.peer
			req.Header.Set("User-Agent", "mylab-test/1.0")
			for _, v := range tt.ids {
				req.Header.Add("X-Request-ID", v)
			}
			rec := ta.serve(req)
			checkStatus(t, rec, http.StatusOK)
			id := rec.Header().Get("X-Request-ID")
			switch {
			case tt.wantID == "" && !ids.Valid(id):
				t.Errorf("X-Request-ID = %q, want a new ID", id)
			case tt.wantID != "" && id != tt.wantID:
				t.Errorf("X-Request-ID = %q, want %q", id, tt.wantID)
			}
			got := decode[whoami](t, rec)
			if got.RequestID != id || got.UserAgent != "mylab-test/1.0" {
				t.Errorf("the handler saw the request ID %q and the user agent %q, want %q and mylab-test/1.0",
					got.RequestID, got.UserAgent, id)
			}
		})
	}
}
