-- Idempotency keys (DESIGN §5): the Idempotency-Key headers of requests to
-- the operations that accept one, and the responses to replay.
--
--   principal        the key's scope: the principal's kind and ID, such as
--                    user:<id>
--   idempotency_key  the header's value
--   request_hash     the hex SHA-256 of the request's method, route, path
--                    parameters and body
--   created_at       when the key was first used
--   response_status  the response's status code, NULL while the request is
--                    in flight
--   response_header  the response's headers, a JSON object of arrays of
--                    values, NULL while the request is in flight
--   response_body    the response's body, NULL while the request is in
--                    flight or when it had none
--
-- Only 2xx responses are kept: a request that fails deletes its key. A key
-- expires 24h after created_at; an hourly job deletes the expired keys, and
-- startup deletes the keys of requests that a crash left in flight.

-- +goose Up
CREATE TABLE idempotency_keys (
    principal       TEXT    NOT NULL,
    idempotency_key TEXT    NOT NULL,
    request_hash    TEXT    NOT NULL,
    created_at      INTEGER NOT NULL,
    response_status INTEGER,
    response_header TEXT,
    response_body   BLOB,
    PRIMARY KEY (principal, idempotency_key)
) STRICT;

CREATE INDEX idempotency_keys_created_at ON idempotency_keys (created_at);
