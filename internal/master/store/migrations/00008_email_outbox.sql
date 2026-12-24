-- The email outbox (DESIGN §6.1): the emails that the master hasn't sent
-- yet. A message can hold a token, such as a sign-in link's, so it's stored
-- encrypted, and deleted once the mail server accepts it, or after its
-- tenth failed send.
--
--   id               the message's ID, which the logs and the mail.failed
--                    event name it by
--   kind             the template that the message was rendered from, such
--                    as sign_in_link
--   message          the recipient, subject and text, as JSON sealed with
--                    the platform DEK for this column of the row
--   attempts         how many sends failed so far
--   next_attempt_at  when the sender tries next
--   last_error       why the last send failed, in the sender's words, which
--                    never quote the server's reply; NULL until a send fails
--   enqueued_at      when the message was enqueued

-- +goose Up
CREATE TABLE email_outbox (
    id              TEXT    NOT NULL PRIMARY KEY,
    kind            TEXT    NOT NULL,
    message         BLOB    NOT NULL,
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at INTEGER NOT NULL,
    last_error      TEXT,
    enqueued_at     INTEGER NOT NULL,
    CHECK ((attempts = 0) = (last_error IS NULL))
) STRICT;

-- The messages that are due, in the order that the sender sends them.
CREATE INDEX email_outbox_due ON email_outbox (next_attempt_at, id);
