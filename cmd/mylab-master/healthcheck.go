package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/analitika-tech/myLab/internal/master/config"
)

// healthcheckTimeout bounds the healthcheck's request.
const healthcheckTimeout = 3 * time.Second

// healthcheckCommand is the image's HEALTHCHECK (REL-01): the image has no
// curl or wget.
func healthcheckCommand() *command {
	var url string
	return &command{
		name:    "healthcheck",
		args:    "[--url URL]",
		summary: "Check that the master is ready: exit 0 when /readyz answers 200.",
		doc: `GET /readyz, within 3s, and exit 0 when it answers 200, or 1 otherwise. By
default, the address is MYLAB_LISTEN_ADDR's, on loopback when it listens on
every address; when the master serves TLS itself (MYLAB_TLS_CERT_FILE), the
request goes over HTTPS without verifying the certificate, since it only
talks to the master's own address.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&url, "url", "", "GET `URL` instead of the master's own /readyz")
		},
		run: func(ctx context.Context, env environment, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			if url == "" {
				url = readyzURL(env.lookup)
			}
			ctx, cancel := context.WithTimeout(ctx, healthcheckTimeout)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return usagef("--url: %v", err)
			}
			client := &http.Client{Transport: &http.Transport{
				// The master's own address, whose certificate names its
				// public host.
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // G402: the master's own address, as the doc says.
			}}
			resp, err := client.Do(req)
			if err != nil {
				_, _ = fmt.Fprintf(env.stderr, "%s: not ready: %v\n", name, err)
				return exitCode(exitError)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				_, _ = fmt.Fprintf(env.stderr, "%s: not ready: GET %s answered %s\n", name, url, resp.Status)
				return exitCode(exitError)
			}
			_, err = fmt.Fprintln(env.stdout, "ready")
			return err
		},
	}
}

// readyzURL returns the URL of the master's /readyz, from MYLAB_LISTEN_ADDR
// and whether it serves TLS.
func readyzURL(lookup config.Lookup) string {
	addr := ":8080"
	if v, ok := lookup("MYLAB_LISTEN_ADDR"); ok && v != "" {
		addr = v
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host, port = addr, "8080"
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	scheme := "http"
	for _, name := range []string{"MYLAB_TLS_CERT_FILE", "MYLAB_TLS_CERT_FILE_FILE"} {
		if v, ok := lookup(name); ok && v != "" {
			scheme = "https"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port) + "/readyz"
}
