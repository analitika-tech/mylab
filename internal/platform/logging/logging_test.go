package logging

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/platform/secret"
)

const plaintext = "hunter2"

const redacted = secret.Redacted

// session logs as a group, to check that values resolved through LogValue
// are redacted too.
type session struct{ id, token string }

func (s session) LogValue() slog.Value {
	return slog.GroupValue(slog.String("id", s.id), slog.String("token", s.token))
}

func TestRedaction(t *testing.T) {
	tests := []struct {
		name string
		log  func(*slog.Logger)
		want map[string]string // field, with its groups joined by ".", to value
	}{
		{
			name: "the ticket's keys",
			log: func(l *slog.Logger) {
				l.Info("m", "token", plaintext, "Authorization", "Bearer "+plaintext, "db_password", plaintext, "user", "bob")
			},
			want: map[string]string{"token": redacted, "Authorization": redacted, "db_password": redacted, "user": "bob"},
		},
		{
			name: "every word in any spelling",
			log: func(l *slog.Logger) {
				l.Info("m",
					"PASSWORD", plaintext,
					"X-Auth-Token", plaintext,
					"client_secret", plaintext,
					"Set-Cookie", plaintext,
					"credentials", plaintext,
					"private_key", plaintext,
					"privateKey", plaintext,
					"ssh.private.key", plaintext,
					"Private Key", plaintext,
				)
			},
			want: map[string]string{
				"PASSWORD":        redacted,
				"X-Auth-Token":    redacted,
				"client_secret":   redacted,
				"Set-Cookie":      redacted,
				"credentials":     redacted,
				"private_key":     redacted,
				"privateKey":      redacted,
				"ssh.private.key": redacted,
				"Private Key":     redacted,
			},
		},
		{
			name: "values of any kind",
			log: func(l *slog.Logger) {
				l.Info("m", "token", 1234, "secret", []byte(plaintext), "password", struct{ P string }{plaintext})
			},
			want: map[string]string{"token": redacted, "secret": redacted, "password": redacted},
		},
		{
			name: "other keys are kept",
			log: func(l *slog.Logger) {
				l.Info("m", "user", "bob", "key", "k1", "path", "/login", "count", 3)
			},
			want: map[string]string{"user": "bob", "key": "k1", "path": "/login", "count": "3", "msg": "m", "level": "INFO"},
		},
		{
			name: "inside a group",
			log: func(l *slog.Logger) {
				l.Info("m", slog.Group("db", "user", "bob", "password", plaintext))
			},
			want: map[string]string{"db.user": "bob", "db.password": redacted},
		},
		{
			name: "everything in a sensitive group",
			log: func(l *slog.Logger) {
				l.Info("m", slog.Group("credentials", "user", plaintext, "id", 7))
			},
			want: map[string]string{"credentials.user": redacted, "credentials.id": redacted},
		},
		{
			name: "a LogValuer that resolves to a group",
			log: func(l *slog.Logger) {
				l.Info("m", "session", session{id: "s1", token: plaintext})
			},
			want: map[string]string{"session.id": "s1", "session.token": redacted},
		},
		{
			name: "WithAttrs",
			log: func(l *slog.Logger) {
				l.With("token", plaintext, "user", "bob").Info("m")
			},
			want: map[string]string{"token": redacted, "user": "bob"},
		},
		{
			name: "WithGroup",
			log: func(l *slog.Logger) {
				l.WithGroup("req").Info("m", "Authorization", plaintext, "path", "/x")
			},
			want: map[string]string{"req.Authorization": redacted, "req.path": "/x"},
		},
		{
			name: "a sensitive WithGroup",
			log: func(l *slog.Logger) {
				l.WithGroup("secrets").Info("m", "name", plaintext)
			},
			want: map[string]string{"secrets.name": redacted},
		},
		{
			name: "WithGroup then WithAttrs",
			log: func(l *slog.Logger) {
				l.WithGroup("auth").With("cookie", plaintext).Info("m", "user", "bob")
			},
			want: map[string]string{"auth.cookie": redacted, "auth.user": "bob"},
		},
	}
	for _, format := range []Format{FormatJSON, FormatText} {
		for _, tt := range tests {
			t.Run(string(format)+"/"+tt.name, func(t *testing.T) {
				var b bytes.Buffer
				logger, err := New(&b, slog.LevelInfo, format)
				if err != nil {
					t.Fatal(err)
				}
				tt.log(logger)

				out := b.String()
				if strings.Contains(out, plaintext) {
					t.Errorf("the output leaks the secret: %s", out)
				}
				fields := parseRecord(t, format, out)
				for k, want := range tt.want {
					if got, ok := fields[k]; !ok || got != want {
						t.Errorf("field %q = %q (present: %v), want %q, in: %s", k, got, ok, want, out)
					}
				}
			})
		}
	}
}

// parseRecord parses a single log record into its fields, with group names
// joined to the keys by ".". All values are returned as strings.
func parseRecord(t *testing.T, format Format, out string) map[string]string {
	t.Helper()
	line, rest, _ := strings.Cut(out, "\n")
	if line == "" || rest != "" {
		t.Fatalf("want exactly one record, got: %q", out)
	}
	fields := map[string]string{}
	switch format {
	case FormatJSON:
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("invalid JSON record: %v: %s", err, line)
		}
		flatten("", record, fields)
	case FormatText:
		// next reads a key or a value: a quoted string, or the text up to
		// sep.
		next := func(s string, sep byte) (token, rest string) {
			if strings.HasPrefix(s, `"`) {
				quoted, err := strconv.QuotedPrefix(s)
				if err != nil {
					t.Fatalf("invalid quoted string: %v: %s", err, out)
				}
				token, _ = strconv.Unquote(quoted)
				return token, s[len(quoted):]
			}
			if i := strings.IndexByte(s, sep); i >= 0 {
				return s[:i], s[i:]
			}
			return s, ""
		}
		for line != "" {
			key, rest := next(line, '=')
			if !strings.HasPrefix(rest, "=") {
				t.Fatalf("invalid text record: %s", out)
			}
			value, rest := next(rest[1:], ' ')
			fields[key] = value
			line = strings.TrimPrefix(rest, " ")
		}
	}
	return fields
}

func flatten(prefix string, v any, fields map[string]string) {
	m, ok := v.(map[string]any)
	if !ok {
		fields[prefix] = fmt.Sprint(v)
		return
	}
	for k, v := range m {
		if prefix != "" {
			k = prefix + "." + k
		}
		flatten(k, v, fields)
	}
}

func TestLevel(t *testing.T) {
	tests := []struct {
		level     slog.Leveler
		wantDebug bool
		wantInfo  bool
		wantWarn  bool
	}{
		{level: nil, wantInfo: true, wantWarn: true},
		{level: slog.LevelDebug, wantDebug: true, wantInfo: true, wantWarn: true},
		{level: slog.LevelWarn, wantWarn: true},
	}
	for _, tt := range tests {
		var b bytes.Buffer
		logger, err := New(&b, tt.level, FormatText)
		if err != nil {
			t.Fatal(err)
		}
		logger.Debug("debug")
		logger.Info("info")
		logger.Warn("warn")
		out := b.String()
		for msg, want := range map[string]bool{"debug": tt.wantDebug, "info": tt.wantInfo, "warn": tt.wantWarn} {
			if got := strings.Contains(out, "msg="+msg); got != want {
				t.Errorf("level %v: logged %q = %v, want %v", tt.level, msg, got, want)
			}
		}
	}
}

func TestNewInvalidFormat(t *testing.T) {
	if _, err := New(&bytes.Buffer{}, nil, "logfmt"); err == nil {
		t.Error("New with format \"logfmt\": want an error")
	}
}

func TestParseLevel(t *testing.T) {
	valid := map[string]slog.Level{
		"debug": slog.LevelDebug,
		"DEBUG": slog.LevelDebug,
		"info":  slog.LevelInfo,
		"Info":  slog.LevelInfo,
		"warn":  slog.LevelWarn,
		"error": slog.LevelError,
	}
	for s, want := range valid {
		if got, err := ParseLevel(s); err != nil || got != want {
			t.Errorf("ParseLevel(%q) = %v, %v; want %v", s, got, err, want)
		}
	}
	for _, s := range []string{"", "warning", "trace", "info+1", " info"} {
		if _, err := ParseLevel(s); err == nil {
			t.Errorf("ParseLevel(%q): want an error", s)
		}
	}
}

func TestParseFormat(t *testing.T) {
	valid := map[string]Format{"json": FormatJSON, "JSON": FormatJSON, "text": FormatText, "Text": FormatText}
	for s, want := range valid {
		if got, err := ParseFormat(s); err != nil || got != want {
			t.Errorf("ParseFormat(%q) = %q, %v; want %q", s, got, err, want)
		}
	}
	for _, s := range []string{"", "logfmt", "yaml"} {
		if _, err := ParseFormat(s); err == nil {
			t.Errorf("ParseFormat(%q): want an error", s)
		}
	}
}
