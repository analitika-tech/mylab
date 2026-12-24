// Package logging builds the structured logger that both binaries use, and
// keeps credentials out of what it writes.
//
// The logger replaces the value of any attribute whose key looks like it
// holds a credential with "[redacted]". It's a safety net, not the main
// defense: the logger sees only keys, so a credential inside a value with an
// innocent key, such as an http.Header logged as "headers", gets through.
// Hold decrypted values as a [secret.Value], which redacts itself under any
// key.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"unicode"

	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// Format is the encoding of log records.
type Format string

// The formats New accepts.
const (
	FormatJSON Format = "json" // one JSON object per line, for production
	FormatText Format = "text" // key=value pairs, for reading in a terminal
)

// ParseLevel parses a log level name: debug, info, warn or error, in any
// case.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("invalid log level %q: want debug, info, warn or error", s)
}

// ParseFormat parses a log format name: json or text, in any case.
func ParseFormat(s string) (Format, error) {
	switch f := Format(strings.ToLower(s)); f {
	case FormatJSON, FormatText:
		return f, nil
	}
	return "", fmt.Errorf("invalid log format %q: want json or text", s)
}

// New returns a logger that writes records at level and above to w, in the
// given format. A nil level means info.
//
// The logger redacts every attribute whose key contains password, token,
// secret, authorization, cookie, credential or private_key, ignoring case
// and the separators "_", "-", "." and " ": "db_password", "Authorization",
// "X-Auth-Token" and "privateKey" are all redacted. A group whose name
// matches has everything inside it redacted.
func New(w io.Writer, level slog.Leveler, format Format) (*slog.Logger, error) {
	opts := &slog.HandlerOptions{Level: level, ReplaceAttr: redact}
	switch format {
	case FormatJSON:
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	case FormatText:
		return slog.New(slog.NewTextHandler(w, opts)), nil
	}
	return nil, fmt.Errorf("invalid log format %q: want json or text", format)
}

// sensitiveWords are the words that mark a key as holding a credential,
// written as sensitive compares them: lowercase, without separators.
var sensitiveWords = []string{
	"password",
	"token",
	"secret",
	"authorization",
	"cookie",
	"credential",
	"privatekey",
}

// sensitive reports whether an attribute key or a group name contains one of
// sensitiveWords, ignoring case and the separators "_", "-", "." and " ".
func sensitive(key string) bool {
	k := strings.Map(func(r rune) rune {
		switch r {
		case '_', '-', '.', ' ':
			return -1
		}
		return unicode.ToLower(r)
	}, key)
	for _, w := range sensitiveWords {
		if strings.Contains(k, w) {
			return true
		}
	}
	return false
}

// redact is the handlers' ReplaceAttr function. slog calls it for every
// attribute except groups, with the names of the groups that contain the
// attribute, so a sensitive group name redacts everything inside the group.
func redact(groups []string, a slog.Attr) slog.Attr {
	if sensitive(a.Key) || slices.ContainsFunc(groups, sensitive) {
		a.Value = slog.StringValue(secret.Redacted)
	}
	return a
}
