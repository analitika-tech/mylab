package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// healthcheck exits 0 when /readyz answers 200, over HTTP or HTTPS, and 1
// when it answers another status or nothing.
func TestHealthcheck(t *testing.T) {
	status := http.StatusOK
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
	})
	plain := httptest.NewServer(h)
	t.Cleanup(plain.Close)
	tlsSrv := httptest.NewTLSServer(h)
	t.Cleanup(tlsSrv.Close)

	_, port, _ := net.SplitHostPort(strings.TrimPrefix(plain.URL, "http://"))
	if code, out, errOut := runCommand(t, map[string]string{"MYLAB_LISTEN_ADDR": ":" + port}, "healthcheck"); code != 0 ||
		out != "ready\n" {
		t.Errorf("healthcheck = %d %q %q", code, out, errOut)
	}
	_, tport, _ := net.SplitHostPort(strings.TrimPrefix(tlsSrv.URL, "https://"))
	if code, _, errOut := runCommand(t, map[string]string{"MYLAB_LISTEN_ADDR": "127.0.0.1:" + tport,
		"MYLAB_TLS_CERT_FILE": "/run/secrets/cert.pem"}, "healthcheck"); code != 0 {
		t.Errorf("healthcheck over TLS = %d %q", code, errOut)
	}
	status = http.StatusServiceUnavailable
	if code, _, errOut := runCommand(t, nil, "healthcheck", "--url", plain.URL+"/readyz"); code != 1 ||
		!strings.Contains(errOut, "503") {
		t.Errorf("a 503 = %d %q", code, errOut)
	}
	plain.Close()
	if code, _, _ := runCommand(t, nil, "healthcheck", "--url", plain.URL+"/readyz"); code != 1 {
		t.Errorf("no answer = %d", code)
	}
}

func TestReadyzURL(t *testing.T) {
	for _, tt := range []struct {
		vars map[string]string
		want string
	}{
		{nil, "http://127.0.0.1:8080/readyz"},
		{map[string]string{"MYLAB_LISTEN_ADDR": "0.0.0.0:9000"}, "http://127.0.0.1:9000/readyz"},
		{map[string]string{"MYLAB_LISTEN_ADDR": "[::]:8443", "MYLAB_TLS_CERT_FILE": "c"}, "https://[::1]:8443/readyz"},
		{map[string]string{"MYLAB_LISTEN_ADDR": "10.0.0.5:8080", "MYLAB_TLS_CERT_FILE_FILE": "f"}, "https://10.0.0.5:8080/readyz"},
	} {
		got := readyzURL(func(name string) (string, bool) {
			v, ok := tt.vars[name]
			return v, ok
		})
		if got != tt.want {
			t.Errorf("readyzURL(%v) = %s, want %s", tt.vars, got, tt.want)
		}
	}
}
