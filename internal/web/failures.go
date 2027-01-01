package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// failure returns the notice that tells the user that err, a call to the
// API, failed, and the status that the UI answers with. The API's own
// failures and the UI's go to the log too, since the user can't act on
// them.
func (s *server) failure(r *http.Request, err error) (alert, int) {
	e, ok := asAPIError(err)
	if !ok {
		s.log.Error("a call to the API failed", "path", r.URL.Path, "error", err.Error())
		return alert{
			kind:    noticeError,
			title:   "Something went wrong.",
			message: "Try again, and if it keeps failing, look in the master's log.",
		}, http.StatusInternalServerError
	}
	switch {
	case e.status == http.StatusTooManyRequests:
		return alert{kind: noticeWarning, title: "Too many attempts.", message: "Try again " + retryIn(e.retryAfter) + "."}, e.status
	case e.status >= 500:
		s.log.Error("a call to the API failed", "path", r.URL.Path, "error", e.Error())
		return alert{
			kind:      noticeError,
			title:     "Something went wrong.",
			message:   "Try again, and if it keeps failing, look up the request ID in the master's log.",
			requestID: e.requestID,
		}, e.status
	case e.code == "email_not_configured":
		return alert{kind: noticeError, title: "Email isn't set up.", message: "Whoever runs this myLab sets it up: until then, it can't send this."}, e.status
	case e.status < 400:
		// The API answers nothing else that isn't a success.
		s.log.Error("a call to the API got an answer that the UI doesn't expect", "path", r.URL.Path, "error", e.Error())
		return alert{kind: noticeError, title: "Something went wrong.", message: sentence(e.detail), requestID: e.requestID},
			http.StatusBadGateway
	}
	return alert{kind: noticeError, title: "Something went wrong.", message: sentence(e.detail), requestID: e.requestID}, e.status
}

// failPage answers a page, for v, whose call to the API failed with err. A
// browser whose session has ended goes to sign in again. Otherwise the
// error page says what failed, with the status that failure returns.
func (s *server) failPage(w http.ResponseWriter, r *http.Request, v *viewer, err error) {
	if isUnauthenticated(err) {
		s.toSignIn(w, r, true)
		return
	}
	if hasCode(err, "mfa_enrollment_required") {
		// The API requires MFA that the viewer hasn't set up, which the
		// viewer's loading may not have known yet (LATER-05).
		s.toEnrollment(w, r)
		return
	}
	a, status := s.failure(r, err)
	title := "Something went wrong"
	switch status {
	case http.StatusNotFound:
		title = "Page not found"
	case http.StatusForbidden:
		title = "Not allowed"
	case http.StatusTooManyRequests:
		title = "Too many requests"
	}
	// The page's title says what the notice's would.
	a.title = ""
	passRetryAfter(w, err)
	s.render(w, r, status, errorPage(s.newPage(r, v, title), a))
}

// notAllowed answers a page that v's permissions plainly rule out, such as
// a form that the API would refuse: the 403 page, whose message says what
// it takes.
func (s *server) notAllowed(w http.ResponseWriter, r *http.Request, v *viewer, message string) {
	s.render(w, r, http.StatusForbidden, errorPage(s.newPage(r, v, "Not allowed"), alert{kind: noticeError, message: message}))
}

// refused reports whether err is a 403, for a permission that the viewer
// lacks, or a 404, for what they don't see. A form whose post the API
// refuses so answers with failPage, since nothing in the form would change
// the answer.
func refused(err error) bool {
	status := statusOf(err)
	return status == http.StatusForbidden || status == http.StatusNotFound
}

// formFailed returns the notice above a form whose post failed with err,
// and the status to answer with. A 422 validation_failed puts the error of
// each of fields under it, and the notice, titled title, such as "Profile
// not saved.", says to fix them. Any other error, or one of a field that
// the form hasn't, gets failure's notice, and a 429's Retry-After.
func (s *server) formFailed(w http.ResponseWriter, r *http.Request, err error, title string, fields ...*formField) (*alert, int) {
	if errs, others, ok := validationErrors(err); ok && len(others) == 0 {
		if n := setFieldErrors(errs, fields...); n > 0 && n == len(errs) {
			return &alert{kind: noticeError, title: title, message: fixBelow(n)}, http.StatusUnprocessableEntity
		}
	}
	a, status := s.failure(r, err)
	passRetryAfter(w, err)
	return &a, status
}

// passRetryAfter passes on the Retry-After of err, if it's a 429 with one,
// to the UI's answer.
func passRetryAfter(w http.ResponseWriter, err error) {
	if e, ok := asAPIError(err); ok && e.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(e.retryAfter/time.Second)))
	}
}

// validationErrors returns the errors of err's fields, if it's a 422
// validation_failed, by the name of the field in the request's body, such
// as "email". Errors at another location, such as the body itself, are in
// others: they mean that the UI sent what the API didn't expect.
func validationErrors(err error) (fields map[string]string, others []fieldProblem, ok bool) {
	e, ok := asAPIError(err)
	if !ok || e.code != "validation_failed" {
		return nil, nil, false
	}
	fields = map[string]string{}
	for _, f := range e.fields {
		name, isField := strings.CutPrefix(f.Location, "body.")
		if !isField || name == "" || strings.ContainsAny(name, ".[") {
			others = append(others, f)
			continue
		}
		if _, dup := fields[name]; !dup {
			fields[name] = f.Message
		}
	}
	return fields, others, true
}

// fieldError returns the error of the field labeled label, from message,
// the API's phrase that follows the field's name: "Password must be at
// least 12 characters long."
func fieldError(label, message string) string {
	return sentence(label + " " + message)
}

// sentence returns phrase, such as the detail of an API's problem, as a
// sentence: capitalized, with a full stop. A phrase that starts with a name
// written in lowercase, such as metrics-server's error, keeps it as named.
func sentence(phrase string) string {
	phrase = strings.TrimSpace(phrase)
	if phrase == "" {
		return ""
	}
	if !startsWithLowercaseName(phrase) {
		r, size := utf8.DecodeRuneInString(phrase)
		phrase = string(unicode.ToUpper(r)) + phrase[size:]
	}
	if !strings.HasSuffix(phrase, ".") {
		phrase += "."
	}
	return phrase
}

// lowercaseNames are the names that the API's messages may start with and
// that are written in lowercase even at the start of a sentence, such as a
// component's.
var lowercaseNames = []string{"metrics-server"}

// startsWithLowercaseName reports whether phrase starts with one of
// lowercaseNames, as a whole word: "metrics-server doesn't answer" or
// "metrics-server's figures", but not "metrics-servers".
func startsWithLowercaseName(phrase string) bool {
	for _, name := range lowercaseNames {
		rest, ok := strings.CutPrefix(phrase, name)
		if !ok {
			continue
		}
		if r, _ := utf8.DecodeRuneInString(rest); rest == "" || !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' {
			return true
		}
	}
	return false
}

// retryIn says when to try again, d from now: "in 42 seconds", "in 2
// minutes" or "in 5 hours", rounded up, or "later" when the API didn't say.
func retryIn(d time.Duration) string {
	switch secs := int((d + time.Second - 1) / time.Second); {
	case secs <= 0:
		return "later"
	case secs == 1:
		return "in 1 second"
	case secs < 120:
		return fmt.Sprintf("in %d seconds", secs)
	case secs <= 120*60:
		return fmt.Sprintf("in %d minutes", (secs+59)/60)
	default:
		return fmt.Sprintf("in %d hours", (secs+3599)/3600)
	}
}
