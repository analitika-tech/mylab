package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/apperr"
)

// problemContentType is the media type of problems (RFC 9457).
const problemContentType = "application/problem+json"

// Problem is the body of every error response: an RFC 9457 problem details
// object, extended with code and errors (DESIGN §5).
type Problem struct {
	Type     string         `json:"type" example:"about:blank" doc:"Always about:blank: code tells problems apart."`
	Title    string         `json:"title" example:"Not Found" doc:"The text of the HTTP status."`
	Status   int            `json:"status" example:"404" doc:"The HTTP status code."`
	Detail   string         `json:"detail" example:"the server doesn't exist" doc:"What went wrong, for people."`
	Instance string         `json:"instance" example:"019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8d" doc:"The request's ID, which the X-Request-ID header also gives."`
	Code     string         `json:"code" example:"server_not_found" doc:"What went wrong, for programs: a stable snake_case code."`
	Errors   []ProblemError `json:"errors" nullable:"false" doc:"The fields at fault, if any."`

	// retryAfter is how long a rate-limited client should wait, for the
	// Retry-After header of a 429.
	retryAfter time.Duration
	// cause is the error behind an internal error. The log gets it, and
	// the client doesn't.
	cause error
}

// ProblemError is a field at fault in a request.
type ProblemError struct {
	Location string `json:"location" example:"body.name" doc:"Where the field is: body, query, path or header, then a dot and the field's path."`
	Message  string `json:"message" example:"is required" doc:"What's wrong with the field."`
	Line     int    `json:"line,omitempty" doc:"For a field that holds a document, such as a Compose file: the line at fault, counting from 1."`
	Column   int    `json:"column,omitempty" doc:"The column at fault in that line, counting from 1."`
}

// GetStatus returns the HTTP status, for huma.
func (p *Problem) GetStatus() int {
	return p.Status
}

// Error returns the code and the detail.
func (p *Problem) Error() string {
	return p.Code + ": " + p.Detail
}

// GetHeaders returns the headers that go with the problem, for huma:
// WWW-Authenticate with a 401, as RFC 9110 requires, and Retry-After with a
// 429.
func (p *Problem) GetHeaders() http.Header {
	h := http.Header{}
	switch p.Status {
	case http.StatusUnauthorized:
		h.Set("WWW-Authenticate", "Bearer")
	case http.StatusTooManyRequests:
		h.Set("Retry-After", strconv.Itoa(retryAfterSeconds(p.retryAfter)))
	}
	return h
}

// retryAfterSeconds returns d in whole seconds, rounded up, and at least 1:
// a client that waits that long finds the limit lifted.
func retryAfterSeconds(d time.Duration) int {
	return max(1, int((d+time.Second-1)/time.Second))
}

// ContentType returns the media type of problems, for huma.
func (p *Problem) ContentType(string) string {
	return problemContentType
}

// newProblem returns a problem with the status, the code, which is the
// status's own when empty, and the detail.
func newProblem(status int, code, detail, instance string) *Problem {
	return &Problem{
		Type:     "about:blank",
		Title:    http.StatusText(status),
		Status:   status,
		Detail:   detail,
		Instance: instance,
		Code:     cmp.Or(code, statusCode(status)),
		Errors:   []ProblemError{},
	}
}

// internalProblem returns the problem of an unexpected error. It tells the
// client nothing about the error, which only the log gets, under the
// request's ID.
func internalProblem(instance string) *Problem {
	return newProblem(http.StatusInternalServerError, "", "an internal error occurred", instance)
}

// statusCodes are the codes of the problems that have no code of their own,
// such as those that huma reports.
var statusCodes = map[int]string{
	http.StatusBadRequest:            "malformed_request",
	http.StatusUnauthorized:          "unauthenticated",
	http.StatusForbidden:             "forbidden",
	http.StatusNotFound:              "not_found",
	http.StatusMethodNotAllowed:      "method_not_allowed",
	http.StatusNotAcceptable:         "not_acceptable",
	http.StatusRequestTimeout:        "request_timeout",
	http.StatusConflict:              "conflict",
	http.StatusRequestEntityTooLarge: "body_too_large",
	http.StatusUnsupportedMediaType:  "unsupported_media_type",
	http.StatusUnprocessableEntity:   "validation_failed",
	http.StatusTooManyRequests:       "rate_limited",
	http.StatusInternalServerError:   "internal_error",
	http.StatusServiceUnavailable:    "unavailable",
	http.StatusGatewayTimeout:        "timeout",
}

// statusCode returns the code of a problem with the status and no code of
// its own. A status without one in statusCodes gets its text in snake_case,
// such as precondition_failed.
func statusCode(status int) string {
	if code, ok := statusCodes[status]; ok {
		return code
	}
	var b strings.Builder
	underscore := false
	for _, r := range strings.ToLower(http.StatusText(status)) {
		if ('a' <= r && r <= 'z') || ('0' <= r && r <= '9') {
			if underscore && b.Len() > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r)
			underscore = false
		} else {
			underscore = true
		}
	}
	if b.Len() == 0 {
		return "error"
	}
	return b.String()
}

// kindStatus maps the kinds of application errors to HTTP statuses: the one
// place that does (DESIGN §5).
var kindStatus = map[apperr.Kind]int{
	apperr.NotFound:        http.StatusNotFound,
	apperr.Conflict:        http.StatusConflict,
	apperr.Validation:      http.StatusUnprocessableEntity,
	apperr.Forbidden:       http.StatusForbidden,
	apperr.Unauthenticated: http.StatusUnauthorized,
	apperr.Unavailable:     http.StatusServiceUnavailable,
	apperr.Timeout:         http.StatusGatewayTimeout,
	apperr.RateLimited:     http.StatusTooManyRequests,
}

// toProblem returns the problem that answers err: err itself when it's a
// Problem, the problem of an application error, and otherwise an internal
// error, whose cause is err.
func toProblem(err error) *Problem {
	if p, ok := errors.AsType[*Problem](err); ok {
		return p
	}
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		if status, ok := kindStatus[e.Kind]; ok {
			p := newProblem(status, e.Code, e.Message, "")
			for _, d := range e.Details {
				p.Errors = append(p.Errors, ProblemError{
					Location: d.Location,
					Message:  d.Message,
					Line:     d.Line,
					Column:   d.Column,
				})
			}
			p.retryAfter = e.RetryAfter
			return p
		}
	}
	p := internalProblem("")
	p.cause = err
	return p
}

func init() {
	// huma builds its errors, such as those of a request that fails
	// validation, with these functions. Every one becomes a Problem.
	huma.NewError = humaProblem
	huma.NewErrorWithContext = func(_ huma.Context, status int, msg string, errs ...error) huma.StatusError {
		return humaProblem(status, msg, errs...)
	}
}

// humaProblem returns the problem of an error that huma reports, with its
// status and message, and errs as its errors. An internal error's message and
// errs are its cause.
func humaProblem(status int, msg string, errs ...error) huma.StatusError {
	if status >= http.StatusInternalServerError {
		p := internalProblem("")
		p.Status, p.Title, p.Code = status, http.StatusText(status), statusCode(status)
		p.cause = errors.New(msg)
		if len(errs) > 0 {
			p.cause = fmt.Errorf("%s: %w", msg, errors.Join(errs...))
		}
		return p
	}
	if msg == "validation failed" {
		// huma's message for every failure to decode or validate a
		// request.
		switch status {
		case http.StatusBadRequest:
			msg = "malformed request"
		case http.StatusUnsupportedMediaType:
			msg = "the request body's Content-Type isn't supported: send application/json"
		}
	}
	p := newProblem(status, "", msg, "")
	for _, err := range errs {
		var d huma.ErrorDetailer
		if errors.As(err, &d) {
			// The detail's value isn't sent back: it may be a secret
			// that the client sent.
			detail := d.ErrorDetail()
			p.Errors = append(p.Errors, ProblemError{Location: detail.Location, Message: detail.Message})
			continue
		}
		p.Errors = append(p.Errors, ProblemError{Message: err.Error()})
	}
	return p
}

// prepareProblem is a huma Transformer. It prepares the problems that huma
// writes.
func prepareProblem(ctx huma.Context, _ string, v any) (any, error) {
	if p, ok := v.(*Problem); ok {
		return prepare(ctx.Context(), p), nil
	}
	return v, nil
}

// prepare returns the problem to send as the response to the request that
// ctx serves: a copy of p with the request's ID as its instance. It logs p's
// cause.
func prepare(ctx context.Context, p *Problem) *Problem {
	st := stateOf(ctx)
	c := *p
	if c.Instance == "" {
		c.Instance = st.info.ID
	}
	if c.Errors == nil {
		c.Errors = []ProblemError{}
	}
	if c.cause != nil {
		// A request whose client went away often fails for that reason,
		// which isn't a fault of the master.
		level := slog.LevelError
		if ctx.Err() != nil {
			level = slog.LevelInfo
		}
		st.log.LogAttrs(ctx, level, "API request failed",
			slog.String("request_id", c.Instance),
			slog.Int("status", c.Status),
			slog.String("error", c.cause.Error()),
		)
		c.cause = nil
	}
	return &c
}

// writeProblem writes p as the response to w, for the requests that huma
// doesn't serve.
func writeProblem(w http.ResponseWriter, p *Problem) {
	h := w.Header()
	for name, values := range p.GetHeaders() {
		h[name] = values
	}
	h.Set("Content-Type", problemContentType)
	w.WriteHeader(p.Status)
	_ = huma.DefaultJSONFormat.Marshal(w, p)
}

// writeHumaProblem writes p as the response to the request that ctx serves,
// for the middlewares, which answer before an operation's handler would.
func writeHumaProblem(ctx huma.Context, p *Problem) {
	p = prepare(ctx.Context(), p)
	for name, values := range p.GetHeaders() {
		for _, v := range values {
			ctx.SetHeader(name, v)
		}
	}
	ctx.SetHeader("Content-Type", problemContentType)
	ctx.SetStatus(p.Status)
	_ = huma.DefaultJSONFormat.Marshal(ctx.BodyWriter(), p)
}
