// Package mail sends the master's emails (DESIGN §6.1): the Renderer
// renders a message from an embedded template, the Outbox stores it
// encrypted in the caller's transaction, and the Outbox's sender sends it in
// the background through a Sender, which in production is an SMTPSender.
//
// A message can hold a token, such as a sign-in link's, so its text is a
// secret.Value, the outbox stores it sealed with the platform DEK and
// deletes it once it's sent, and nothing logs it but development's debug
// log. Neither the outbox nor the logs keep the mail server's replies,
// which can quote the message or its recipient: a failed send is described
// by its stage, its reply codes and whether it's temporary (SendError).
package mail

import (
	"context"
	"errors"
	"fmt"
	netmail "net/mail"
	"strings"
	"unicode"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// ErrNotConfigured refuses what needs an email while email isn't set up: an
// invite, a sign-in link, or a notification rule by email. It says nothing
// of who asked, or about whom.
var ErrNotConfigured = apperr.New(apperr.Conflict, "email_not_configured",
	"email isn't set up on this master, so it can't send this: whoever runs the master sets it up with "+
		"MYLAB_SMTP_HOST and MYLAB_MAIL_FROM, as its docs show under Install the master")

// Kind names the template that a message was rendered from, such as
// sign_in_link: lowercase letters, digits and underscores, starting with a
// letter. The outbox stores it in the clear, and the logs and the
// mail.failed event show it.
type Kind string

// The kinds of the templates.
const (
	// KindTest is the kind of the test template, which renders a short
	// email with a note.
	KindTest Kind = "test"
	// KindSignInLink is the kind of the email of a sign-in link (AUTH-05).
	// Its data are Token, the link's token, and ExpiresAt, when the link
	// stops working.
	KindSignInLink Kind = "sign_in_link"
	// KindInvite is the kind of the email of an invite (RBAC-04). Its data
	// are Token, the invite's token; Inviter, the inviter's display name;
	// Grants, a line for each role that the invite gives, such as
	// "operator in the project Shop"; and ExpiresAt, when the invite stops
	// working.
	KindInvite Kind = "invite"
	// KindAlert is the kind of the email of a change of an alert, which a
	// user's notification rule sends (ALR-03). Its data are Change, Firing
	// or Resolved; Severity; Summary; Where, "in the project" and its name,
	// or "on the platform" for a platform note's (NOTE-02); Rule;
	// Target, such as "service shop_web"; When, "Fired:" or "Resolved:",
	// with the spaces up to the values' column, and At, the time; AlertID; and Notification, the rule's ID.
	KindAlert Kind = "alert"
	// KindAlerts is the kind of the email of more than 10 changes of
	// alerts within a user's window (ALR-03). Its data are Count, the
	// number of changes; Counts, such as "18 firing, 2 resolved"; Window,
	// such as "a minute"; and Lines, a line for each change.
	KindAlerts Kind = "alerts"
	// KindAlertTest is the kind of the email of a test of a notification
	// rule (ALR-03). Its data are Notification, the rule's ID.
	KindAlertTest Kind = "alert_test"
	// KindTokenExpiring is the kind of the email that tells a user that a
	// personal access token of theirs expires within 7 days (LATER-01).
	// Its data are Name, the token's name, and ExpiresAt, when it
	// expires.
	KindTokenExpiring Kind = "token_expiring" //nolint:gosec // G101: a template's name, not a credential.
	// KindMFALocked is the kind of the email that tells a user that five
	// wrong codes locked their sign-in's second step (LATER-05). Its data
	// is LockedUntil.
	KindMFALocked Kind = "mfa_locked"
	// KindMFARecoveryCodeUsed is the kind of the email that tells a user
	// that one of their recovery codes was used (LATER-05): to sign in, to
	// turn MFA off or to make new codes. Its data are UsedFor, what it was
	// used for, UsedAt, and Remaining, how many codes are left.
	KindMFARecoveryCodeUsed Kind = "mfa_recovery_code_used"
	// KindMFAReset is the kind of the email that tells a user that an
	// admin reset their MFA (LATER-05). Its data are ResetBy, the admin's
	// email address, and ResetAt.
	KindMFAReset Kind = "mfa_reset"
	// KindSSORequired is the kind of the email that a user whose email
	// domain a provider enforces gets in place of a sign-in link
	// (LATER-06). Its data is Providers, the providers' names.
	KindSSORequired Kind = "sso_required"
)

// valid reports whether k is a well-formed kind.
func (k Kind) valid() bool {
	for i, c := range k {
		switch {
		case c >= 'a' && c <= 'z':
		case i > 0 && (c >= '0' && c <= '9' || c == '_'):
		default:
			return false
		}
	}
	return k != ""
}

// Message is a plain-text email to one recipient.
type Message struct {
	// Kind is the template that the message was rendered from.
	Kind Kind
	// To is the recipient's address.
	To string
	// Subject is the subject: one line of text.
	Subject string
	// Text is the body, which can hold a token.
	Text secret.Value
}

// check returns an error when m can't be sent. It doesn't quote m's
// fields.
func (m Message) check() error {
	if !m.Kind.valid() {
		return fmt.Errorf("mail: the kind %q isn't one: want lowercase letters, digits and underscores", m.Kind)
	}
	if _, err := netmail.ParseAddress(m.To); err != nil {
		return errors.New("mail: the recipient isn't an email address")
	}
	if strings.TrimSpace(m.Subject) == "" || strings.ContainsFunc(m.Subject, unicode.IsControl) {
		return errors.New("mail: the subject isn't one line of text")
	}
	if len(m.Text.Reveal()) == 0 {
		return errors.New("mail: the message has no text")
	}
	return nil
}

// Sender sends messages. The outbox calls it from one goroutine at a time.
type Sender interface {
	// Send sends m, whose outbox ID is id, and returns when the mail server
	// has accepted it, or when ctx ends. id is the same for each attempt to
	// send m. Send mustn't keep m.Text after it returns: the outbox wipes
	// it. An error that the outbox can store and log, without the server's
	// reply, is a *SendError; the outbox describes any other error only as
	// failed.
	Send(ctx context.Context, id string, m Message) error
}

// SendError describes a failed send in words that can be stored and
// logged: they never quote the server's reply, which can quote the message
// or its recipient.
type SendError struct {
	// Stage is the step of the send that failed: message (making the email
	// to send), connect, tls, session (the greeting, EHLO, STARTTLS or
	// AUTH), MAIL FROM, RCPT TO, DATA or send.
	Stage string
	// Code is the reply code of the server's refusal, or 0 when the send
	// failed for another reason, which Reason gives.
	Code int
	// Enhanced is the refusal's enhanced status code, such as 5.1.1, when
	// the server gave one.
	Enhanced string
	// Temporary reports a refusal that the server called temporary.
	Temporary bool
	// Reason is a fixed description of a failure other than a refusal,
	// such as timeout or connection failed.
	Reason string
}

// Error describes e, such as "RCPT TO: permanent failure, reply code 550
// 5.1.1" or "connect: connection failed".
func (e *SendError) Error() string {
	if e.Code == 0 {
		return e.Stage + ": " + e.Reason
	}
	class := "permanent"
	if e.Temporary {
		class = "temporary"
	}
	s := fmt.Sprintf("%s: %s failure, reply code %d", e.Stage, class, e.Code)
	if e.Enhanced != "" {
		s += " " + e.Enhanced
	}
	return s
}
