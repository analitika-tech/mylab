package users

import (
	"fmt"
	"net/mail"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/analitika-tech/myLab/internal/master/apperr"
)

// MaxEmailLength is the length of the longest email address, in bytes,
// that the master accepts: RFC 5321's limit on a path, less its angle
// brackets.
const MaxEmailLength = 254

// MaxDisplayNameLength is the length of the longest display name, in Unicode
// code points.
const MaxDisplayNameLength = 100

// NormalizeEmail returns the email address s as the master stores it and
// looks it up: trimmed of whitespace and lowercased. That must be a plain
// address, as net/mail parses it, of at most MaxEmailLength bytes: no
// display name, angle brackets, comment or quoted local part. Otherwise the
// error is an apperr.Validation error about body.email, the field that
// every request with an email address has.
func NormalizeEmail(s string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(s))
	var problem string
	switch {
	// Before lowercasing, which replaces invalid bytes with U+FFFD.
	case !utf8.ValidString(s):
		problem = "must be valid UTF-8"
	case email == "":
		problem = "is empty"
	case len(email) > MaxEmailLength:
		problem = fmt.Sprintf("is longer than %d bytes", MaxEmailLength)
	default:
		a, err := mail.ParseAddress(email)
		if err == nil && a.Name == "" && a.Address == email {
			return email, nil
		}
		problem = "isn't an email address, such as ann@example.com"
	}
	return "", apperr.New(apperr.Validation, "validation_failed", "the email address is invalid").
		WithDetails(apperr.Detail{Location: "body.email", Message: problem})
}

// NormalizeDisplayName returns the display name s as the master stores it:
// trimmed of whitespace. That must be 1 to MaxDisplayNameLength Unicode
// code points, in UTF-8, without control characters. Otherwise the error is
// an apperr.Validation error about body.display_name.
func NormalizeDisplayName(s string) (string, error) {
	name := strings.TrimSpace(s)
	var problem string
	switch {
	case !utf8.ValidString(s):
		problem = "must be valid UTF-8"
	case name == "":
		problem = "is empty"
	case utf8.RuneCountInString(name) > MaxDisplayNameLength:
		problem = fmt.Sprintf("is longer than %d characters", MaxDisplayNameLength)
	case strings.ContainsFunc(name, unicode.IsControl):
		problem = "has a control character"
	default:
		return name, nil
	}
	return "", apperr.New(apperr.Validation, "validation_failed", "the display name is invalid").
		WithDetails(apperr.Detail{Location: "body.display_name", Message: problem})
}
