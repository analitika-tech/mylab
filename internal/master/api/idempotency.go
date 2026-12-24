package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/idempotency"
	"github.com/analitika-tech/mylab/internal/master/request"
)

// idempotencyKeyHeader is the header of an idempotent request's key.
const idempotencyKeyHeader = "Idempotency-Key"

// maxIdempotencyKeyLen is the length limit of an idempotency key.
const maxIdempotencyKeyLen = 255

var errInvalidIdempotencyKey = apperr.New(apperr.Validation, "validation_failed", "the Idempotency-Key header is invalid").
	WithDetails(apperr.Detail{
		Location: "header." + idempotencyKeyHeader,
		Message:  "must be one header of 1 to 255 printable ASCII characters",
	})

// idempotent is the middleware of the Idempotent operations (DESIGN §5). A
// request with an Idempotency-Key runs once: the first response, when it's a
// success, is stored, and the requests of the same principal with the same
// key get it again for idempotency.TTL, when they have the same content.
//
// It reads the request body ahead, for its hash, so the handler reads it
// from memory. That's why an operation with a multipart body can't be
// idempotent: huma reads multipart forms from the request itself.
func (a *API) idempotent(ctx huma.Context, next func(huma.Context)) {
	oc := opConfigOf(ctx.Operation())
	if oc == nil || !oc.idempotent {
		next(ctx)
		return
	}
	keys := headerValues(ctx, idempotencyKeyHeader)
	if len(keys) == 0 {
		next(ctx)
		return
	}
	if len(keys) > 1 || !validIdempotencyKey(keys[0]) {
		writeHumaProblem(ctx, toProblem(errInvalidIdempotencyKey))
		return
	}
	key := keys[0]
	store := a.cfg.Idempotency
	if store == nil {
		writeHumaProblem(ctx, toProblem(errors.New("api: an idempotent request, and no idempotency store")))
		return
	}
	op := ctx.Operation()
	body, err := readBodyAhead(ctx, op)
	if err != nil {
		writeHumaProblem(ctx, toProblem(err))
		return
	}

	p := request.FromContext(ctx.Context()).Principal
	scope := p.Kind.String() + ":" + p.ID
	// Keys are a credential's: a personal access token never gets an
	// answer stored for its user's session or another token (LATER-01).
	if p.Token != nil {
		scope = "pat:" + p.Token.ID
	}
	hash := requestHash(ctx, op, oc.pathParams, body)
	stored, err := store.Begin(ctx.Context(), scope, key, hash, a.now())
	if err != nil {
		writeHumaProblem(ctx, toProblem(err))
		return
	}
	if stored != nil {
		replay(ctx, stored)
		return
	}

	rec := &recorder{humaContext: ctx, body: body, header: http.Header{}}
	// Ending the key in a defer frees it when the handler panics. There's no
	// recover, which would lose the panic's stack for the log.
	done := false
	defer func() {
		a.finishIdempotent(ctx.Context(), scope, key, rec, done)
	}()
	next(rec)
	done = true
}

// validIdempotencyKey reports whether key is 1 to 255 printable ASCII
// characters.
func validIdempotencyKey(key string) bool {
	if key == "" || len(key) > maxIdempotencyKeyLen {
		return false
	}
	for i := range len(key) {
		if key[i] < 0x20 || key[i] > 0x7e {
			return false
		}
	}
	return true
}

// readBodyAhead reads the request body, with the operation's limits on its
// size and on the time it takes to arrive.
func readBodyAhead(ctx huma.Context, op *huma.Operation) ([]byte, error) {
	r := ctx.BodyReader()
	if r == nil {
		return nil, nil
	}
	if op.BodyReadTimeout > 0 {
		_ = ctx.SetReadDeadline(time.Now().Add(op.BodyReadTimeout))
		defer func() { _ = ctx.SetReadDeadline(time.Time{}) }()
	}
	body, err := io.ReadAll(http.MaxBytesReader(nil, io.NopCloser(r), op.MaxBodyBytes))
	if err == nil {
		return body, nil
	}
	if tooLarge, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return nil, newProblem(http.StatusRequestEntityTooLarge, "",
			fmt.Sprintf("the request body is larger than the limit of %d bytes", tooLarge.Limit), "")
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return nil, newProblem(http.StatusRequestTimeout, "", "the request body took too long to arrive", "")
	}
	return nil, fmt.Errorf("read the request body: %w", err)
}

// requestHash returns the digest of what the requests with a key must have
// in common: the method, the operation, the values of the path parameters
// and the body. Each part is prefixed with its length, so that different
// parts can't make the same bytes.
func requestHash(ctx huma.Context, op *huma.Operation, pathParams []string, body []byte) string {
	h := sha256.New()
	write := func(b []byte) {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(b))))
		h.Write(b)
	}
	write([]byte(op.Method))
	write([]byte(op.Path))
	for _, name := range pathParams {
		write([]byte(ctx.Param(name)))
	}
	write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// replay sends a stored response again.
func replay(ctx huma.Context, resp *idempotency.Response) {
	for name, values := range resp.Header {
		for i, v := range values {
			if i == 0 {
				ctx.SetHeader(name, v)
			} else {
				ctx.AppendHeader(name, v)
			}
		}
	}
	ctx.SetHeader("Idempotent-Replayed", "true")
	ctx.SetStatus(resp.Status)
	_, _ = ctx.BodyWriter().Write(resp.Body)
}

// finishIdempotent ends the request with key in scope: it stores the
// response of a success for replays, and otherwise frees the key for another
// try. done is false when the handler panicked.
//
// When storing fails, the key stays in flight, and retries get a 409 until
// it expires: running the request again could repeat what it did.
func (a *API) finishIdempotent(ctx context.Context, scope, key string, rec *recorder, done bool) {
	// The key must end even when the client has gone.
	ctx = context.WithoutCancel(ctx)
	store := a.cfg.Idempotency
	status := cmp.Or(rec.status, http.StatusOK)
	var err error
	if done && status >= 200 && status < 300 {
		header := rec.header.Clone()
		header.Del("Content-Length")
		header.Del("X-Request-ID")
		err = store.Complete(ctx, scope, key, idempotency.Response{Status: status, Header: header, Body: rec.out.Bytes()})
	} else {
		err = store.Abandon(ctx, scope, key)
	}
	if err != nil {
		st := stateOf(ctx)
		st.log.Error("can't end an idempotency key",
			"request_id", st.info.ID,
			"status", status,
			"error", err.Error(),
		)
	}
}

// recorder is the context of an idempotent request's handler. It serves the
// body read ahead, and keeps a copy of the response's status, the headers
// that huma and the handler set, and the body, to store.
type recorder struct {
	humaContext
	body   []byte
	status int
	header http.Header
	out    bytes.Buffer
}

func (r *recorder) BodyReader() io.Reader {
	return bytes.NewReader(r.body)
}

func (r *recorder) SetStatus(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.humaContext.SetStatus(code)
}

func (r *recorder) SetHeader(name, value string) {
	r.header.Set(name, value)
	r.humaContext.SetHeader(name, value)
}

func (r *recorder) AppendHeader(name, value string) {
	r.header.Add(name, value)
	r.humaContext.AppendHeader(name, value)
}

func (r *recorder) BodyWriter() io.Writer {
	return io.MultiWriter(&r.out, r.humaContext.BodyWriter())
}

// Unwrap returns the context underneath, for humago.Unwrap.
func (r *recorder) Unwrap() huma.Context {
	return r.humaContext
}

// humaContext is huma.Context under another name, to embed: a field named
// Context would hide the method Context.
type humaContext = huma.Context
