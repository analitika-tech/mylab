package config_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/config"
)

// validEnv returns the variables of a valid production configuration, with
// the least that Load requires.
func validEnv(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"MYLAB_PUBLIC_URL":       "https://mylab.example.com",
		"MYLAB_TLS_BEHIND_PROXY": "true",
		"MYLAB_DATA_DIR":         privateDir(t),
		"MYLAB_RUNS_DIR":         runsDir(t),
		"MYLAB_KEK":              base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, config.KEKLen)),
		"MYLAB_SMTP_HOST":        "smtp.example.com",
		"MYLAB_MAIL_FROM":        "myLab <noreply@example.com>",
	}
}

// The SMTP settings default to STARTTLS without signing in, the port
// defaults to the TLS mode's, and TLS none is a problem in production. With
// none of them, email isn't set up, and with only some, such as one that an
// empty host leaves over, the master doesn't start. No problem quotes the
// password.
func TestLoadSMTP(t *testing.T) {
	const password = "hunter2-hunter2"
	tests := []struct {
		env map[string]string // set on top of validEnv
		// want is the settings as format formats them, when Load succeeds.
		want string
		// problems start the problems that Load reports, if any.
		problems []string
	}{
		{want: "smtp.example.com:587 starttls from myLab <noreply@example.com>"},
		{env: map[string]string{"MYLAB_SMTP_TLS": "tls"}, want: "smtp.example.com:465 tls from myLab <noreply@example.com>"},
		{
			env:  map[string]string{"MYLAB_SMTP_HOST": "10.0.0.25", "MYLAB_SMTP_PORT": "2525", "MYLAB_MAIL_FROM": "noreply@example.com"},
			want: "10.0.0.25:2525 starttls from noreply@example.com",
		},
		{
			env:  map[string]string{"MYLAB_SMTP_USERNAME": "mylab", "MYLAB_SMTP_PASSWORD": password},
			want: "smtp.example.com:587 starttls from myLab <noreply@example.com> as mylab:" + password,
		},
		{
			env:  map[string]string{"MYLAB_ENV": "development", "MYLAB_SMTP_HOST": "mailpit", "MYLAB_SMTP_TLS": "none"},
			want: "mailpit:25 none from myLab <noreply@example.com>",
		},
		{
			env:      map[string]string{"MYLAB_SMTP_TLS": "none"},
			problems: []string{"MYLAB_SMTP_TLS: none sends email in plain text, which only MYLAB_ENV=development allows"},
		},
		{env: map[string]string{"MYLAB_SMTP_TLS": "ssl"}, problems: []string{`MYLAB_SMTP_TLS: invalid value "ssl"`}},
		{env: map[string]string{"MYLAB_SMTP_HOST": "", "MYLAB_MAIL_FROM": ""}, want: "no email"},
		{env: map[string]string{"MYLAB_SMTP_HOST": ""}, problems: []string{"MYLAB_SMTP_HOST: required"}},
		{env: map[string]string{"MYLAB_MAIL_FROM": ""}, problems: []string{"MYLAB_MAIL_FROM: required"}},
		{
			env:      map[string]string{"MYLAB_SMTP_HOST": "", "MYLAB_MAIL_FROM": "", "MYLAB_SMTP_PORT": "587"},
			problems: []string{"MYLAB_SMTP_HOST: required", "MYLAB_MAIL_FROM: required"},
		},
		{
			env:      map[string]string{"MYLAB_SMTP_HOST": "", "MYLAB_MAIL_FROM": "", "MYLAB_SMTP_TLS": "tls"},
			problems: []string{"MYLAB_SMTP_HOST: required", "MYLAB_MAIL_FROM: required"},
		},
		{
			env: map[string]string{"MYLAB_SMTP_HOST": "", "MYLAB_MAIL_FROM": "", "MYLAB_SMTP_USERNAME": "mylab"},
			problems: []string{
				"MYLAB_SMTP_HOST: required",
				"MYLAB_SMTP_PASSWORD: required when MYLAB_SMTP_USERNAME is set",
				"MYLAB_MAIL_FROM: required",
			},
		},
		{
			env: map[string]string{"MYLAB_SMTP_HOST": "", "MYLAB_MAIL_FROM": "", "MYLAB_SMTP_PASSWORD_FILE": "/nonexistent/smtp"},
			problems: []string{
				"MYLAB_SMTP_HOST: required",
				"MYLAB_SMTP_PASSWORD_FILE: open /nonexistent/smtp",
				"MYLAB_SMTP_USERNAME: required when MYLAB_SMTP_PASSWORD is set",
				"MYLAB_MAIL_FROM: required",
			},
		},
		{
			env:      map[string]string{"MYLAB_SMTP_HOST": "smtp.example.com:587"},
			problems: []string{`MYLAB_SMTP_HOST: invalid host "smtp.example.com:587"`},
		},
		{
			env:      map[string]string{"MYLAB_SMTP_HOST": "smtps://smtp.example.com"},
			problems: []string{`MYLAB_SMTP_HOST: invalid host "smtps://smtp.example.com"`},
		},
		{env: map[string]string{"MYLAB_SMTP_PORT": "0"}, problems: []string{`MYLAB_SMTP_PORT: invalid port "0"`}},
		{
			env:      map[string]string{"MYLAB_SMTP_USERNAME": "mylab"},
			problems: []string{"MYLAB_SMTP_PASSWORD: required when MYLAB_SMTP_USERNAME is set"},
		},
		{
			env:      map[string]string{"MYLAB_SMTP_PASSWORD": password},
			problems: []string{"MYLAB_SMTP_USERNAME: required when MYLAB_SMTP_PASSWORD is set"},
		},
		{env: map[string]string{"MYLAB_MAIL_FROM": "noreply"}, problems: []string{`MYLAB_MAIL_FROM: invalid address "noreply"`}},
		{
			env:      map[string]string{"MYLAB_MAIL_FROM": "a@example.com, b@example.com"},
			problems: []string{`MYLAB_MAIL_FROM: invalid address "a@example.com, b@example.com"`},
		},
	}
	format := func(c *config.Config) string {
		if !c.EmailConfigured() {
			if c.SMTP.Port != 0 || c.SMTP.TLS != "" || c.MailFrom != "" {
				return fmt.Sprintf("no email, but %s:%d %s from %s", c.SMTP.Host, c.SMTP.Port, c.SMTP.TLS, c.MailFrom)
			}
			return "no email"
		}
		s := fmt.Sprintf("%s:%d %s from %s", c.SMTP.Host, c.SMTP.Port, c.SMTP.TLS, c.MailFrom)
		if c.SMTP.Username != "" || len(c.SMTP.Password.Reveal()) != 0 {
			s += fmt.Sprintf(" as %s:%s", c.SMTP.Username, c.SMTP.Password.Reveal())
		}
		return s
	}
	for _, tt := range tests {
		env := validEnv(t)
		maps.Copy(env, tt.env)
		cfg, _, err := config.Load(lookup(env))
		if tt.problems == nil {
			if err != nil {
				t.Errorf("%v: %v", tt.env, err)
			} else if got := format(cfg); got != tt.want {
				t.Errorf("%v: the settings are %q, want %q", tt.env, got, tt.want)
			}
			continue
		}
		cerr, ok := errors.AsType[*config.Error](err)
		if !ok || len(cerr.Problems) != len(tt.problems) {
			t.Errorf("%v: Load = %v, want the problems %q", tt.env, err, tt.problems)
			continue
		}
		for i, p := range cerr.Problems {
			if !strings.HasPrefix(p, tt.problems[i]) {
				t.Errorf("%v: problem %d is %q, want %q", tt.env, i, p, tt.problems[i])
			}
			if strings.Contains(p, password) {
				t.Errorf("%v: the problem quotes the password: %s", tt.env, p)
			}
		}
	}
}

// MYLAB_SOURCE_URL is unset by default, for the build's own source, and an
// http or https URL when it's set.
func TestLoadSourceURL(t *testing.T) {
	env := validEnv(t)
	if cfg, _, err := config.Load(lookup(env)); err != nil || cfg.SourceURL != "" {
		t.Fatalf("by default: %v, %q", err, cfg.SourceURL)
	}
	env["MYLAB_SOURCE_URL"] = "https://git.example.com/me/mylab/src/branch/patched/"
	if cfg, _, err := config.Load(lookup(env)); err != nil || cfg.SourceURL != "https://git.example.com/me/mylab/src/branch/patched" {
		t.Errorf("set: %v, %q", err, cfg.SourceURL)
	}
	env["MYLAB_SOURCE_URL"] = "git@example.com:me/mylab.git"
	if cerr, ok := errors.AsType[*config.Error](func() error { _, _, err := config.Load(lookup(env)); return err }()); !ok ||
		len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], "MYLAB_SOURCE_URL: invalid URL") {
		t.Errorf("not a URL: %v", cerr)
	}
}

// The docs' fixtures are off by default, and for development only.
func TestLoadDocsFixtures(t *testing.T) {
	env := validEnv(t)
	if cfg, _, err := config.Load(lookup(env)); err != nil || cfg.DocsFixtures {
		t.Fatalf("by default: %v, fixtures %v", err, cfg != nil && cfg.DocsFixtures)
	}
	env["MYLAB_DOCS_FIXTURES"] = "1"
	if cerr, ok := errors.AsType[*config.Error](func() error { _, _, err := config.Load(lookup(env)); return err }()); !ok ||
		len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], "MYLAB_DOCS_FIXTURES: the docs' test fixtures are for development only") {
		t.Errorf("in production: %v", cerr)
	}
	env["MYLAB_ENV"] = "development"
	if cfg, _, err := config.Load(lookup(env)); err != nil || !cfg.DocsFixtures {
		t.Errorf("in development: %v", err)
	}
}

// The docs of the earlier releases are the image's by default (REL-04), and
// their directory is an absolute path.
func TestLoadDocsDir(t *testing.T) {
	env := validEnv(t)
	if cfg, _, err := config.Load(lookup(env)); err != nil || cfg.DocsDir != "/usr/share/mylab/docs" {
		t.Fatalf("by default: %v, %q", err, cfg.DocsDir)
	}
	env["MYLAB_DOCS_DIR"] = "/src/dist/docs"
	if cfg, _, err := config.Load(lookup(env)); err != nil || cfg.DocsDir != "/src/dist/docs" {
		t.Errorf("set: %v, %q", err, cfg.DocsDir)
	}
	env["MYLAB_DOCS_DIR"] = "dist/docs"
	if cerr, ok := errors.AsType[*config.Error](func() error { _, _, err := config.Load(lookup(env)); return err }()); !ok ||
		len(cerr.Problems) != 1 || cerr.Problems[0] != `MYLAB_DOCS_DIR: "dist/docs" isn't an absolute path` {
		t.Errorf("relative: %v", cerr)
	}
}

func TestLoadAuditRetention(t *testing.T) {
	tests := []struct {
		value string
		want  time.Duration
		// problem starts the one problem that Load reports, if any.
		problem string
	}{
		{value: "", want: 8760 * time.Hour},
		{value: "720h", want: 720 * time.Hour},
		{value: "0s", problem: `MYLAB_AUDIT_RETENTION: invalid duration "0s": want more than zero`},
		{value: "-24h", problem: `MYLAB_AUDIT_RETENTION: invalid duration "-24h": want more than zero`},
		{value: "a year", problem: `MYLAB_AUDIT_RETENTION: invalid duration "a year": want Go syntax`},
	}
	for _, tt := range tests {
		env := validEnv(t)
		env["MYLAB_AUDIT_RETENTION"] = tt.value
		cfg, _, err := config.Load(lookup(env))
		if tt.problem == "" {
			if err != nil {
				t.Errorf("MYLAB_AUDIT_RETENTION=%q: %v", tt.value, err)
			} else if cfg.AuditRetention != tt.want {
				t.Errorf("MYLAB_AUDIT_RETENTION=%q: the retention is %v, want %v", tt.value, cfg.AuditRetention, tt.want)
			}
			continue
		}
		if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], tt.problem) {
			t.Errorf("MYLAB_AUDIT_RETENTION=%q: Load = %v, want the one problem %q", tt.value, err, tt.problem)
		}
	}
}

// The alerts' settings (ALR-01): the interval, of at least 1s; the
// retention, the audit log's when it's unset; and the factor of the rules'
// durations, of more than 0 and at most 1.
func TestLoadAlerts(t *testing.T) {
	tests := []struct {
		env      map[string]string
		interval time.Duration
		// retention and scale are what Load returns without a problem.
		retention time.Duration
		scale     float64
		// problem starts the one problem that Load reports, if any.
		problem string
	}{
		{env: map[string]string{}, interval: 30 * time.Second, retention: 8760 * time.Hour, scale: 1},
		{env: map[string]string{"MYLAB_AUDIT_RETENTION": "720h"}, interval: 30 * time.Second, retention: 720 * time.Hour, scale: 1},
		{env: map[string]string{"MYLAB_AUDIT_RETENTION": "720h", "MYLAB_ALERTS_RETENTION": "48h", "MYLAB_ALERTS_INTERVAL": "5s",
			"MYLAB_ALERTS_DURATION_SCALE": "0.1"}, interval: 5 * time.Second, retention: 48 * time.Hour, scale: 0.1},
		{env: map[string]string{"MYLAB_ALERTS_DURATION_SCALE": "1"}, interval: 30 * time.Second, retention: 8760 * time.Hour, scale: 1},
		{env: map[string]string{"MYLAB_ALERTS_INTERVAL": "500ms"}, problem: `MYLAB_ALERTS_INTERVAL: 500ms is too short: want at least 1s`},
		{env: map[string]string{"MYLAB_ALERTS_RETENTION": "0s"}, problem: `MYLAB_ALERTS_RETENTION: invalid duration "0s": want more than zero`},
		{env: map[string]string{"MYLAB_ALERTS_DURATION_SCALE": "0"}, problem: `MYLAB_ALERTS_DURATION_SCALE: invalid factor "0": want a number of more than 0 and at most 1`},
		{env: map[string]string{"MYLAB_ALERTS_DURATION_SCALE": "1.5"}, problem: `MYLAB_ALERTS_DURATION_SCALE: invalid factor "1.5"`},
		{env: map[string]string{"MYLAB_ALERTS_DURATION_SCALE": "NaN"}, problem: `MYLAB_ALERTS_DURATION_SCALE: invalid factor "NaN"`},
		{env: map[string]string{"MYLAB_ALERTS_DURATION_SCALE": "fast"}, problem: `MYLAB_ALERTS_DURATION_SCALE: invalid factor "fast"`},
	}
	for _, tt := range tests {
		env := validEnv(t)
		maps.Copy(env, tt.env)
		cfg, _, err := config.Load(lookup(env))
		if tt.problem == "" {
			if err != nil {
				t.Errorf("%v: %v", tt.env, err)
			} else if cfg.AlertsInterval != tt.interval || cfg.AlertsRetention != tt.retention || cfg.AlertsDurationScale != tt.scale {
				t.Errorf("%v: the interval %v, retention %v and scale %v, want %v, %v and %v", tt.env, cfg.AlertsInterval,
					cfg.AlertsRetention, cfg.AlertsDurationScale, tt.interval, tt.retention, tt.scale)
			}
			continue
		}
		if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], tt.problem) {
			t.Errorf("%v: Load = %v, want the one problem %q", tt.env, err, tt.problem)
		}
	}
}

func TestLoadLogDownloadMaxBytes(t *testing.T) {
	tests := []struct {
		value   string
		want    int64
		problem string
	}{
		{value: "", want: 256 << 20},
		{value: "1048576", want: 1 << 20},
		{value: "0", problem: `MYLAB_LOG_DOWNLOAD_MAX_BYTES: invalid byte count "0": want more than zero`},
		{value: "1GiB", problem: `MYLAB_LOG_DOWNLOAD_MAX_BYTES: invalid byte count "1GiB": want a number of bytes`},
	}
	for _, tt := range tests {
		env := validEnv(t)
		env["MYLAB_LOG_DOWNLOAD_MAX_BYTES"] = tt.value
		cfg, _, err := config.Load(lookup(env))
		if tt.problem == "" {
			if err != nil {
				t.Errorf("MYLAB_LOG_DOWNLOAD_MAX_BYTES=%q: %v", tt.value, err)
			} else if cfg.LogDownloadMaxBytes != tt.want {
				t.Errorf("MYLAB_LOG_DOWNLOAD_MAX_BYTES=%q: the cap is %d, want %d", tt.value, cfg.LogDownloadMaxBytes, tt.want)
			}
			continue
		}
		if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], tt.problem) {
			t.Errorf("MYLAB_LOG_DOWNLOAD_MAX_BYTES=%q: Load = %v, want the one problem %q", tt.value, err, tt.problem)
		}
	}
}

func TestLoadContainerSessionTimeouts(t *testing.T) {
	env := validEnv(t)
	cfg, _, err := config.Load(lookup(env))
	if err != nil || cfg.ContainerSessionIdleTimeout != 15*time.Minute || cfg.ContainerSessionMaxDuration != 4*time.Hour {
		t.Fatalf("by default, the session timeouts are %v, %v: %v", cfg.ContainerSessionIdleTimeout, cfg.ContainerSessionMaxDuration, err)
	}
	for _, name := range []string{"MYLAB_CONTAINER_SESSION_IDLE_TIMEOUT", "MYLAB_CONTAINER_SESSION_MAX_DURATION"} {
		for _, value := range []string{"0s", "-1m"} {
			env := validEnv(t)
			env[name] = value
			_, _, err := config.Load(lookup(env))
			if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 ||
				!strings.HasPrefix(cerr.Problems[0], name+": invalid duration") {
				t.Errorf("%s=%s: Load = %v", name, value, err)
			}
		}
	}
	env["MYLAB_CONTAINER_SESSION_IDLE_TIMEOUT"], env["MYLAB_CONTAINER_SESSION_MAX_DURATION"] = "30s", "1h"
	if cfg, _, err := config.Load(lookup(env)); err != nil || cfg.ContainerSessionIdleTimeout != 30*time.Second ||
		cfg.ContainerSessionMaxDuration != time.Hour {
		t.Errorf("the set session timeouts are %v, %v: %v", cfg.ContainerSessionIdleTimeout, cfg.ContainerSessionMaxDuration, err)
	}
}

func TestLoadServerExecTimeout(t *testing.T) {
	env := validEnv(t)
	if cfg, _, err := config.Load(lookup(env)); err != nil || cfg.ServerExecTimeout != 5*time.Minute {
		t.Fatalf("by default, the timeout of a command on a server is %v: %v", cfg.ServerExecTimeout, err)
	}
	for _, value := range []string{"0s", "500ms", "61m", "soon"} {
		env := validEnv(t)
		env["MYLAB_SERVER_EXEC_TIMEOUT"] = value
		_, _, err := config.Load(lookup(env))
		if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 ||
			!strings.HasPrefix(cerr.Problems[0], "MYLAB_SERVER_EXEC_TIMEOUT: invalid duration") {
			t.Errorf("MYLAB_SERVER_EXEC_TIMEOUT=%s: Load = %v", value, err)
		}
	}
	for value, want := range map[string]time.Duration{"1s": time.Second, "90s": 90 * time.Second, "1h": time.Hour} {
		env := validEnv(t)
		env["MYLAB_SERVER_EXEC_TIMEOUT"] = value
		if cfg, _, err := config.Load(lookup(env)); err != nil || cfg.ServerExecTimeout != want {
			t.Errorf("MYLAB_SERVER_EXEC_TIMEOUT=%s: %v, %v, want %v", value, cfg.ServerExecTimeout, err, want)
		}
	}
}

func TestLoadRunRetention(t *testing.T) {
	tests := []struct {
		value string
		want  time.Duration
		// problem starts the one problem that Load reports, if any.
		problem string
	}{
		{value: "", want: 2160 * time.Hour},
		{value: "720h", want: 720 * time.Hour},
		{value: "0s", problem: `MYLAB_RUN_RETENTION: invalid duration "0s": want more than zero`},
		{value: "-24h", problem: `MYLAB_RUN_RETENTION: invalid duration "-24h": want more than zero`},
		{value: "a year", problem: `MYLAB_RUN_RETENTION: invalid duration "a year": want Go syntax`},
	}
	for _, tt := range tests {
		env := validEnv(t)
		env["MYLAB_RUN_RETENTION"] = tt.value
		cfg, _, err := config.Load(lookup(env))
		if tt.problem == "" {
			if err != nil {
				t.Errorf("MYLAB_RUN_RETENTION=%q: %v", tt.value, err)
			} else if cfg.RunRetention != tt.want {
				t.Errorf("MYLAB_RUN_RETENTION=%q: the retention is %v, want %v", tt.value, cfg.RunRetention, tt.want)
			}
			continue
		}
		if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], tt.problem) {
			t.Errorf("MYLAB_RUN_RETENTION=%q: Load = %v, want the one problem %q", tt.value, err, tt.problem)
		}
	}
}

// The session timeouts default to DESIGN §4's 168h and 720h, and must be
// durations of more than zero.
func TestLoadSessionTimeouts(t *testing.T) {
	cfg, _, err := config.Load(lookup(validEnv(t)))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SessionIdleTimeout != 168*time.Hour || cfg.SessionMaxAge != 720*time.Hour {
		t.Errorf("the defaults are %v and %v, want 168h and 720h", cfg.SessionIdleTimeout, cfg.SessionMaxAge)
	}

	env := validEnv(t)
	env["MYLAB_SESSION_IDLE_TIMEOUT"] = "30m"
	env["MYLAB_SESSION_MAX_AGE"] = "12h"
	if cfg, _, err = config.Load(lookup(env)); err != nil {
		t.Fatal(err)
	}
	if cfg.SessionIdleTimeout != 30*time.Minute || cfg.SessionMaxAge != 12*time.Hour {
		t.Errorf("the timeouts are %v and %v, want 30m and 12h", cfg.SessionIdleTimeout, cfg.SessionMaxAge)
	}

	env["MYLAB_SESSION_IDLE_TIMEOUT"] = "0s"
	env["MYLAB_SESSION_MAX_AGE"] = "a month"
	_, _, err = config.Load(lookup(env))
	want := []string{
		`MYLAB_SESSION_IDLE_TIMEOUT: invalid duration "0s": want more than zero`,
		`MYLAB_SESSION_MAX_AGE: invalid duration "a month": want Go syntax`,
	}
	cerr, ok := errors.AsType[*config.Error](err)
	if !ok || len(cerr.Problems) != len(want) {
		t.Fatalf("Load = %v, want the problems %q", err, want)
	}
	for i, p := range cerr.Problems {
		if !strings.HasPrefix(p, want[i]) {
			t.Errorf("problem %d is %q, want %q", i, p, want[i])
		}
	}
}

// MYLAB_ALLOWED_ORIGINS lists origins, which Load keeps in the form that
// browsers send in Origin. Origins adds the master's own, those of the
// public URL and of the frontend URL, and lists each once.
func TestLoadAllowedOrigins(t *testing.T) {
	cfg, _, err := config.Load(lookup(validEnv(t)))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AllowedOrigins != nil || !slices.Equal(cfg.Origins(), []string{"https://mylab.example.com"}) {
		t.Errorf("by default, AllowedOrigins = %q and Origins = %q, want none and the public URL's", cfg.AllowedOrigins, cfg.Origins())
	}

	env := validEnv(t)
	env["MYLAB_PUBLIC_URL"] = "https://MyLab.example.com:443/lab"
	env["MYLAB_FRONTEND_URL"] = "https://app.example.com:8443/ui/"
	env["MYLAB_ALLOWED_ORIGINS"] = " https://Ops.Example.com , http://localhost:5173,,https://mylab.example.com/,http://[::1]:80"
	if cfg, _, err = config.Load(lookup(env)); err != nil {
		t.Fatal(err)
	}
	allowed := []string{"https://ops.example.com", "http://localhost:5173", "https://mylab.example.com", "http://[::1]"}
	if !slices.Equal(cfg.AllowedOrigins, allowed) {
		t.Errorf("AllowedOrigins = %q, want %q", cfg.AllowedOrigins, allowed)
	}
	origins := []string{
		"https://mylab.example.com", "https://app.example.com:8443",
		"https://ops.example.com", "http://localhost:5173", "http://[::1]",
	}
	if !slices.Equal(cfg.Origins(), origins) {
		t.Errorf("Origins = %q, want %q", cfg.Origins(), origins)
	}

	env["MYLAB_ALLOWED_ORIGINS"] = "https://ops.example.com,https://*.example.com"
	_, _, err = config.Load(lookup(env))
	want := `MYLAB_ALLOWED_ORIGINS: invalid origin "https://*.example.com": invalid host`
	if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], want) {
		t.Errorf("Load = %v, want the problem %q", err, want)
	}
}

// ParseOrigin returns an origin as browsers send it in Origin, and refuses
// anything that isn't one origin, saying why: another scheme, no host, a
// path, a query, a fragment, user info or a wildcard.
func TestParseOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://ops.example.com":     "https://ops.example.com",
		"HTTPS://Ops.Example.COM/":    "https://ops.example.com",
		"https://ops.example.com:443": "https://ops.example.com",
		"https://ops.example.com:80":  "https://ops.example.com:80",
		"http://ops.example.com:80":   "http://ops.example.com",
		"http://ops.example.com:443":  "http://ops.example.com:443",
		"http://localhost:5173":       "http://localhost:5173",
		"http://127.0.0.1:8080":       "http://127.0.0.1:8080",
		"http://[::1]":                "http://[::1]",
		"http://[::1]:80":             "http://[::1]",
		"http://[FE80::1]:5173":       "http://[fe80::1]:5173",
	} {
		if got, err := config.ParseOrigin(in); err != nil || got != want {
			t.Errorf("ParseOrigin(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	// Each invalid origin, and why: net/url's reason, in part, for those it
	// doesn't parse.
	const notOne = "want only a scheme, a host and a port, such as https://ops.example.com"
	for in, why := range map[string]string{
		"":                                      "want http:// or https://",
		"null":                                  "want http:// or https://",
		"ops.example.com":                       "want http:// or https://",
		"//ops.example.com":                     "want http:// or https://",
		"ftp://ops.example.com":                 "want http:// or https://",
		"wss://ops.example.com":                 "want http:// or https://",
		"https://":                              "no host",
		"https:ops.example.com":                 "no host",
		"http://:8080":                          "no host",
		"https://*":                             "invalid host",
		"https://*.example.com":                 "invalid host",
		"https://ops!.example.com":              "invalid host",
		"https://ops.example.com:https":         "invalid port",
		"https://ops.example.com:65536":         "invalid port",
		"https://[::1":                          "missing ']' in host",
		"https://user@ops.example.com":          notOne,
		"https://user:password@ops.example.com": notOne,
		"https://ops.example.com/ui":            notOne,
		"https://ops.example.com//":             notOne,
		"https://ops.example.com/%2F":           notOne,
		"https://ops.example.com?":              notOne,
		"https://ops.example.com/?tab=1":        notOne,
		"https://ops.example.com#top":           notOne,
		"https://ops.example.com\n":             "invalid control character",
		"https://ops.example.com https://evil.example.com": `invalid character " " in host`,
	} {
		got, err := config.ParseOrigin(in)
		prefix := fmt.Sprintf("invalid origin %q: ", in)
		if err == nil || !strings.HasPrefix(err.Error(), prefix) || !strings.Contains(err.Error()[len(prefix):], why) {
			t.Errorf("ParseOrigin(%q) = %q, %v, want the error %s%s", in, got, err, prefix, why)
		}
	}
}

// A setup token must be one: mlb_ and the base32 of 32 bytes. The problem
// doesn't quote the value.
func TestLoadSetupToken(t *testing.T) {
	const valid = "mlb_" + "abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrsa"
	env := validEnv(t)
	cfg, _, err := config.Load(lookup(env))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SetupToken.Reveal()) != 0 {
		t.Error("without MYLAB_SETUP_TOKEN, the setup token isn't empty")
	}

	env["MYLAB_SETUP_TOKEN_FILE"] = writeFile(t, t.TempDir(), "setup-token", valid+"\n", 0o600)
	cfg, _, err = config.Load(lookup(env))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(cfg.SetupToken.Reveal()); got != valid {
		t.Errorf("the setup token from the file is %q, want %q", got, valid)
	}
	delete(env, "MYLAB_SETUP_TOKEN_FILE")

	for _, bad := range []string{
		"hunter2-hunter2",
		valid[:len(valid)-1],
		valid + "a",
		"mls_" + valid[4:],         // a session token
		valid[:len(valid)-1] + "b", // bits past the 32 bytes
		strings.ToUpper(valid[:4]) + valid[4:],
	} {
		env["MYLAB_SETUP_TOKEN"] = bad
		_, _, err := config.Load(lookup(env))
		cerr, ok := errors.AsType[*config.Error](err)
		if !ok || len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], "MYLAB_SETUP_TOKEN: the value isn't a setup token") {
			t.Errorf("MYLAB_SETUP_TOKEN=%q: %v, want its one problem", bad, err)
			continue
		}
		if strings.Contains(cerr.Problems[0], bad) {
			t.Errorf("the problem quotes the token: %s", cerr.Problems[0])
		}
	}
}

// runsDir returns a new directory with mode 0711, as production wants the
// runs dir. It's in /tmp, as t.TempDir's paths can be longer than a runs
// dir may be.
func runsDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "mylab-runs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(dir); err != nil {
			t.Error(err)
		}
	})
	if err := os.Chmod(dir, 0o711); err != nil { //nolint:gosec // G302: run uids traverse the runs dir.
		t.Fatal(err)
	}
	return dir
}

// runsDirOfLen returns a new directory in /tmp with mode 0711, whose path
// is n bytes long.
func runsDirOfLen(t *testing.T, n int) string {
	t.Helper()
	dir := fmt.Sprintf("/tmp/mylab-runs-%d-", os.Getpid())
	dir += strings.Repeat("r", n-len(dir))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(dir); err != nil {
			t.Error(err)
		}
	})
	if err := os.Chmod(dir, 0o711); err != nil { //nolint:gosec // G302: run uids traverse the runs dir.
		t.Fatal(err)
	}
	return dir
}

// MYLAB_RUNS_DIR is an absolute, clean path of at most 39 bytes, apart
// from the data dir, to a directory with mode 0711 or 0701. Development
// allows a missing directory, and only warns about the length and the
// mode.
func TestLoadRunsDir(t *testing.T) {
	_, warnings, err := config.Load(lookup(validEnv(t)))
	if err != nil || len(warnings) != 0 {
		t.Fatalf("Load = %v, %q", err, warnings)
	}

	dataDir := privateDir(t)
	lax := runsDir(t)
	if err := os.Chmod(lax, 0o755); err != nil { //nolint:gosec // G302: the test needs a mode that's too open.
		t.Fatal(err)
	}
	traverse := runsDir(t)
	if err := os.Chmod(traverse, 0o701); err != nil { //nolint:gosec // G302: run uids traverse the runs dir.
		t.Fatal(err)
	}
	file := writeFile(t, traverse, "file", "", 0o600)
	t.Cleanup(func() {
		if err := os.Remove(file); err != nil {
			t.Error(err)
		}
	})
	longest, long := runsDirOfLen(t, config.MaxRunsDirLen), runsDirOfLen(t, config.MaxRunsDirLen+1)
	missing := traverse + "/missing"

	tests := []struct {
		dir string
		dev bool
		// problem and warning start the one problem or warning that Load
		// reports, if any.
		problem, warning string
	}{
		{dir: traverse},
		{dir: traverse, dev: true},
		{dir: longest},
		{dir: missing, dev: true},
		{dir: missing, problem: "MYLAB_RUNS_DIR: " + missing + " doesn't exist; create it with mode 0711"},
		{dir: file, problem: "MYLAB_RUNS_DIR: " + file + " isn't a directory"},
		{dir: file, dev: true, problem: "MYLAB_RUNS_DIR: " + file + " isn't a directory"},
		{dir: lax, problem: "MYLAB_RUNS_DIR: " + lax + " has mode 0755: want 0711 or 0701"},
		{dir: lax, dev: true, warning: "MYLAB_RUNS_DIR: " + lax + " has mode 0755: want 0711 or 0701"},
		{dir: long, problem: "MYLAB_RUNS_DIR: " + long + " is 40 bytes long, more than 39: the SSH control sockets"},
		{dir: long, dev: true, warning: "MYLAB_RUNS_DIR: " + long + " is 40 bytes long, more than 39"},
		{dir: dataDir, problem: "MYLAB_RUNS_DIR: " + dataDir + " is in MYLAB_DATA_DIR, which run uids can't traverse"},
		{dir: dataDir + "/runs", dev: true, problem: "MYLAB_RUNS_DIR: " + dataDir + "/runs is in MYLAB_DATA_DIR"},
		{dir: filepath.Dir(dataDir), problem: "MYLAB_RUNS_DIR: " + filepath.Dir(dataDir) + " holds MYLAB_DATA_DIR"},
		{dir: "/", dev: true, problem: "MYLAB_RUNS_DIR: / holds MYLAB_DATA_DIR"},
		{dir: "runs", problem: `MYLAB_RUNS_DIR: invalid path "runs": want an absolute path`},
		{dir: "/var/lib/mylab-runs/", problem: `MYLAB_RUNS_DIR: invalid path "/var/lib/mylab-runs/"`},
		{dir: "/var/lib/../mylab-runs", problem: `MYLAB_RUNS_DIR: invalid path "/var/lib/../mylab-runs"`},
		{dir: "/var//mylab-runs", problem: `MYLAB_RUNS_DIR: invalid path "/var//mylab-runs"`},
		{dir: "/var/lib/my lab", dev: true, problem: `MYLAB_RUNS_DIR: invalid path "/var/lib/my lab"`},
		{dir: "/var/lib/mylab%runs", problem: `MYLAB_RUNS_DIR: invalid path "/var/lib/mylab%runs"`},
		{dir: "/var/lib/m\u00fdlab", problem: "MYLAB_RUNS_DIR: invalid path \"/var/lib/m\u00fdlab\""},
	}
	for _, tt := range tests {
		env := validEnv(t)
		env["MYLAB_DATA_DIR"] = dataDir
		env["MYLAB_RUNS_DIR"] = tt.dir
		if tt.dev {
			env["MYLAB_ENV"] = "development"
			env["MYLAB_SMTP_TLS"] = "none"
		}
		cfg, warnings, err := config.Load(lookup(env))
		if tt.problem != "" {
			if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], tt.problem) {
				t.Errorf("MYLAB_RUNS_DIR=%q, development %t: Load = %v, want the one problem %q", tt.dir, tt.dev, err, tt.problem)
			}
			continue
		}
		if err != nil {
			t.Errorf("MYLAB_RUNS_DIR=%q, development %t: %v", tt.dir, tt.dev, err)
			continue
		}
		if cfg.RunsDir != tt.dir {
			t.Errorf("MYLAB_RUNS_DIR=%q: the runs dir is %q", tt.dir, cfg.RunsDir)
		}
		switch {
		case tt.warning == "" && len(warnings) != 0:
			t.Errorf("MYLAB_RUNS_DIR=%q, development %t: the warnings are %q, want none", tt.dir, tt.dev, warnings)
		case tt.warning != "" && (len(warnings) != 1 || !strings.HasPrefix(warnings[0], tt.warning)):
			t.Errorf("MYLAB_RUNS_DIR=%q, development %t: the warnings are %q, want the one warning %q", tt.dir, tt.dev, warnings, tt.warning)
		}
	}

	env := validEnv(t)
	delete(env, "MYLAB_RUNS_DIR")
	env["MYLAB_ENV"] = "development"
	env["MYLAB_SMTP_TLS"] = "none"
	cfg, _, err := config.Load(lookup(env))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RunsDir != "/var/lib/mylab-runs" {
		t.Errorf("the default runs dir is %q, want /var/lib/mylab-runs", cfg.RunsDir)
	}
}

// MYLAB_RUNNER_UIDS is a range or a comma-separated list of uids and
// ranges: at most 64 uids, each listed once, none of them root, the
// master's uid or the master's gid.
func TestLoadRunnerUIDs(t *testing.T) {
	tests := []struct {
		value string
		want  []int
		// problem starts the one problem that Load reports, if any.
		problem string
	}{
		{value: "", want: []int{20001, 20002, 20003, 20004}},
		{value: "30000", want: []int{30000}},
		{value: "20003,20001", want: []int{20003, 20001}},
		{value: " 20001 , 20003 - 20004 ,20010-20010", want: []int{20001, 20003, 20004, 20010}},
		{value: "200001-200064", want: seq(200001, 200064)},
		{value: "200001-200032,300000,200033-200063", want: slices.Concat(seq(200001, 200032), []int{300000}, seq(200033, 200063))},
		{value: "2147483646-2147483647", want: []int{2147483646, 2147483647}},
		{value: "1-65", problem: `MYLAB_RUNNER_UIDS: "1-65" lists more than 64 uids`},
		{value: "1-32,33-65", problem: `MYLAB_RUNNER_UIDS: "1-32,33-65" lists more than 64 uids`},
		{value: "1-63,100,101", problem: `MYLAB_RUNNER_UIDS: "1-63,100,101" lists more than 64 uids`},
		{value: "1-2147483647", problem: `MYLAB_RUNNER_UIDS: "1-2147483647" lists more than 64 uids`},
		{value: "20001,20001", problem: "MYLAB_RUNNER_UIDS: uid 20001 is listed twice"},
		{value: "20001-20004,20003", problem: "MYLAB_RUNNER_UIDS: uid 20003 is listed twice"},
		{value: "0", problem: `MYLAB_RUNNER_UIDS: invalid uid list item "0": uid 0 is root`},
		{value: "0-3", problem: `MYLAB_RUNNER_UIDS: invalid uid list item "0-3": uid 0 is root`},
		{value: "20004-20001", problem: `MYLAB_RUNNER_UIDS: invalid range "20004-20001": the first uid is above the last`},
		{value: "2147483648", problem: `MYLAB_RUNNER_UIDS: invalid uid list item "2147483648": want a uid`},
	}
	for _, bad := range []string{"runner", "20001,", ",20001", "20001-", "-20001", "+20001", "-1", "20001--20002", "20001-20002-20003", "0x4e21", "20 001"} {
		tests = append(tests, struct {
			value   string
			want    []int
			problem string
		}{value: bad, problem: "MYLAB_RUNNER_UIDS: invalid uid list item "})
	}
	if uid := os.Getuid(); uid != 0 {
		tests = append(tests, struct {
			value   string
			want    []int
			problem string
		}{value: "20001," + strconv.Itoa(uid), problem: fmt.Sprintf("MYLAB_RUNNER_UIDS: uid %d is the master's own uid", uid)})
	}
	if gid := os.Getgid(); gid != 0 && gid != os.Getuid() {
		tests = append(tests, struct {
			value   string
			want    []int
			problem string
		}{value: strconv.Itoa(gid), problem: fmt.Sprintf("MYLAB_RUNNER_UIDS: uid %d is the master's gid, and a run's gid is its uid", gid)})
	}
	for _, tt := range tests {
		env := validEnv(t)
		env["MYLAB_RUNNER_UIDS"] = tt.value
		cfg, _, err := config.Load(lookup(env))
		if tt.problem == "" {
			if err != nil {
				t.Errorf("MYLAB_RUNNER_UIDS=%q: %v", tt.value, err)
			} else if !slices.Equal(cfg.RunnerUIDs, tt.want) {
				t.Errorf("MYLAB_RUNNER_UIDS=%q: the uids are %v, want %v", tt.value, cfg.RunnerUIDs, tt.want)
			}
			continue
		}
		if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], tt.problem) {
			t.Errorf("MYLAB_RUNNER_UIDS=%q: Load = %v, want the one problem %q", tt.value, err, tt.problem)
		}
	}
}

// seq returns the ints from first to last.
func seq(first, last int) []int {
	var s []int
	for i := first; i <= last; i++ {
		s = append(s, i)
	}
	return s
}

// MYLAB_RUN_MAX_DURATION defaults to 2h, and is at least a minute, the
// shortest timeout of a run.
func TestLoadRunMaxDuration(t *testing.T) {
	tests := []struct {
		value string
		want  time.Duration
		// problem starts the one problem that Load reports, if any.
		problem string
	}{
		{value: "", want: 2 * time.Hour},
		{value: "1m", want: time.Minute},
		{value: "24h", want: 24 * time.Hour},
		{value: "59s", problem: "MYLAB_RUN_MAX_DURATION: 59s is too short: want at least 1m0s, the shortest timeout of a run"},
		{value: "0s", problem: `MYLAB_RUN_MAX_DURATION: invalid duration "0s": want more than zero`},
		{value: "two hours", problem: `MYLAB_RUN_MAX_DURATION: invalid duration "two hours": want Go syntax`},
	}
	for _, tt := range tests {
		env := validEnv(t)
		env["MYLAB_RUN_MAX_DURATION"] = tt.value
		cfg, _, err := config.Load(lookup(env))
		if tt.problem == "" {
			if err != nil {
				t.Errorf("MYLAB_RUN_MAX_DURATION=%q: %v", tt.value, err)
			} else if cfg.RunMaxDuration != tt.want {
				t.Errorf("MYLAB_RUN_MAX_DURATION=%q: the duration is %v, want %v", tt.value, cfg.RunMaxDuration, tt.want)
			}
			continue
		}
		if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], tt.problem) {
			t.Errorf("MYLAB_RUN_MAX_DURATION=%q: Load = %v, want the one problem %q", tt.value, err, tt.problem)
		}
	}
}

// MYLAB_DEPLOY_DEFAULT_TIMEOUT defaults to 5m, and is a deployment's
// timeout: whole seconds, from a minute to an hour (DEP-10).
func TestLoadDeployDefaultTimeout(t *testing.T) {
	tests := []struct {
		value   string
		want    time.Duration
		problem string
	}{
		{value: "", want: 5 * time.Minute},
		{value: "1m", want: time.Minute},
		{value: "1h", want: time.Hour},
		{value: "59s", problem: "MYLAB_DEPLOY_DEFAULT_TIMEOUT: 59s isn't a whole number of seconds from 1m0s to 1h0m0s"},
		{value: "61m", problem: "MYLAB_DEPLOY_DEFAULT_TIMEOUT: 1h1m0s isn't"},
		{value: "90.5s", problem: "MYLAB_DEPLOY_DEFAULT_TIMEOUT: 1m30.5s isn't"},
	}
	for _, tt := range tests {
		env := validEnv(t)
		env["MYLAB_DEPLOY_DEFAULT_TIMEOUT"] = tt.value
		cfg, _, err := config.Load(lookup(env))
		if tt.problem == "" {
			if err != nil || cfg.DeployDefaultTimeout != tt.want {
				t.Errorf("MYLAB_DEPLOY_DEFAULT_TIMEOUT=%q: %v, %v, want %v", tt.value, cfg, err, tt.want)
			}
			continue
		}
		if cerr, ok := errors.AsType[*config.Error](err); !ok || len(cerr.Problems) != 1 || !strings.HasPrefix(cerr.Problems[0], tt.problem) {
			t.Errorf("MYLAB_DEPLOY_DEFAULT_TIMEOUT=%q: Load = %v, want the one problem %q", tt.value, err, tt.problem)
		}
	}
}

// LoadRunnerPool reads the runs dir and the uids, for the kill helper. It
// checks their syntax, and nothing that only the master can check.
func TestLoadRunnerPool(t *testing.T) {
	dir, uids, err := config.LoadRunnerPool(lookup(nil))
	if err != nil || dir != "/var/lib/mylab-runs" || !slices.Equal(uids, []int{20001, 20002, 20003, 20004}) {
		t.Errorf("by default, LoadRunnerPool = %q, %v, %v, want /var/lib/mylab-runs and 20001-20004", dir, uids, err)
	}

	missing := "/" + strings.Repeat("r", config.MaxRunsDirLen+10)
	dir, uids, err = config.LoadRunnerPool(lookup(map[string]string{
		"MYLAB_RUNS_DIR":    missing,
		"MYLAB_RUNNER_UIDS": "20001,20005-20006",
		"MYLAB_DATA_DIR":    "relative",
	}))
	if err != nil || dir != missing || !slices.Equal(uids, []int{20001, 20005, 20006}) {
		t.Errorf("LoadRunnerPool = %q, %v, %v, want %q and 20001,20005-20006", dir, uids, err, missing)
	}

	_, _, err = config.LoadRunnerPool(lookup(map[string]string{"MYLAB_RUNS_DIR": "runs", "MYLAB_RUNNER_UIDS": "0"}))
	want := []string{`MYLAB_RUNS_DIR: invalid path "runs"`, `MYLAB_RUNNER_UIDS: invalid uid list item "0": uid 0 is root`}
	cerr, ok := errors.AsType[*config.Error](err)
	if !ok || len(cerr.Problems) != len(want) {
		t.Fatalf("LoadRunnerPool = %v, want the problems %q", err, want)
	}
	for i, p := range cerr.Problems {
		if !strings.HasPrefix(p, want[i]) {
			t.Errorf("problem %d is %q, want %q", i, p, want[i])
		}
	}
}
