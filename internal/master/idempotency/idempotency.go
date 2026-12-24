// Package idempotency keeps the idempotency keys of API requests (DESIGN
// §5). An operation that starts something, such as a playbook run, accepts
// an Idempotency-Key header. The first request with a key runs, and the
// store keeps its response for TTL. Within that time, a request from the
// same principal with the same key and the same content gets that response
// again instead of running a second time.
//
// The API's idempotency middleware drives the store: Begin when a request
// arrives, then Complete with a 2xx response, or Abandon otherwise, which
// frees the key for another try. The Cleaner deletes the keys that expire.
package idempotency

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
)

// TTL is how long a key lasts after its first use.
const TTL = 24 * time.Hour

// The errors of Begin.
var (
	// ErrKeyReused is a key that was first used for a request with other
	// content.
	ErrKeyReused = apperr.New(apperr.Validation, "idempotency_key_reused",
		"the idempotency key was already used for a different request").
		WithDetails(apperr.Detail{Location: "header.Idempotency-Key", Message: "was already used for a different request"})
	// ErrKeyInProgress is a key whose first request hasn't finished yet.
	ErrKeyInProgress = apperr.New(apperr.Conflict, "idempotency_key_in_progress",
		"a request with the idempotency key is still in progress")
)

// Response is a response that a key keeps, to replay.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Store keeps the idempotency keys in the database. Each key belongs to a
// scope, the principal that used it, so principals can't see or block each
// other's keys.
type Store struct {
	db *store.DB
}

// NewStore returns a Store that keeps the keys in db.
func NewStore(db *store.DB) *Store {
	return &Store{db: db}
}

// Begin starts a request with key in scope, at now. hash is the digest of
// the request's content, which a replay must match:
//
//   - a key that's new, or expired, becomes the key of a request in flight.
//     Begin returns nil and no error, and the caller runs the request and
//     then ends it with Complete or Abandon;
//   - a key first used with another hash is ErrKeyReused;
//   - a key whose request is in flight is ErrKeyInProgress;
//   - otherwise, Begin returns the response to replay.
func (s *Store) Begin(ctx context.Context, scope, key, hash string, now time.Time) (*Response, error) {
	var resp *Response
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetIdempotencyKey(ctx, queries.GetIdempotencyKeyParams{Principal: scope, IdempotencyKey: key})
		switch {
		case errors.Is(err, sql.ErrNoRows) || (err == nil && expired(row.CreatedAt, now)):
			return q.PutIdempotencyKey(ctx, queries.PutIdempotencyKeyParams{
				Principal:      scope,
				IdempotencyKey: key,
				RequestHash:    hash,
				CreatedAt:      store.TimeToDB(now),
			})
		case err != nil:
			return err
		case row.RequestHash != hash:
			return ErrKeyReused
		case row.ResponseStatus == nil:
			return ErrKeyInProgress
		}
		resp = &Response{Status: int(*row.ResponseStatus), Body: row.ResponseBody}
		if row.ResponseHeader != nil {
			if err := json.Unmarshal([]byte(*row.ResponseHeader), &resp.Header); err != nil {
				return fmt.Errorf("idempotency: the stored headers of a response: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// expired reports whether a key created at createdAt, as the database stores
// it, has expired at now.
func expired(createdAt int64, now time.Time) bool {
	return createdAt < store.TimeToDB(now.Add(-TTL))
}

// Complete stores the response of the request in flight with key in scope,
// for replays.
func (s *Store) Complete(ctx context.Context, scope, key string, resp Response) error {
	header, err := json.Marshal(resp.Header)
	if err != nil {
		return err
	}
	status := int64(resp.Status)
	headerText := string(header)
	return s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.CompleteIdempotencyKey(ctx, queries.CompleteIdempotencyKeyParams{
			ResponseStatus: &status,
			ResponseHeader: &headerText,
			ResponseBody:   resp.Body,
			Principal:      scope,
			IdempotencyKey: key,
		})
		if err == nil && n == 0 {
			err = errors.New("idempotency: no request in flight with the key")
		}
		return err
	})
}

// Abandon deletes the key of a request in flight that didn't succeed, so
// that the key can be used again.
func (s *Store) Abandon(ctx context.Context, scope, key string) error {
	return s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.DeleteInFlightIdempotencyKey(ctx, queries.DeleteInFlightIdempotencyKeyParams{
			Principal:      scope,
			IdempotencyKey: key,
		})
		return err
	})
}

// DeleteExpired deletes the keys that have expired at now, and returns how
// many there were.
func (s *Store) DeleteExpired(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		n, err = q.DeleteIdempotencyKeysCreatedBefore(ctx, store.TimeToDB(now.Add(-TTL)))
		return err
	})
	return n, err
}

// DeleteInFlight deletes the keys of every request in flight, and returns
// how many there were. Only a crash leaves such keys behind, and they would
// block their keys until they expire, so the Cleaner deletes them at
// startup, before the API serves.
func (s *Store) DeleteInFlight(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		n, err = q.DeleteAllInFlightIdempotencyKeys(ctx)
		return err
	})
	return n, err
}
