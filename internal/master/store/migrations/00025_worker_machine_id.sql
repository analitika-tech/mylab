-- The host's machine ID on a worker (DESIGN §8.1, WRK-08): the worker is
-- installed before any container runtime, so a host without Docker has no
-- engine ID to bind it by. A worker sends the SHA-256 of the host's
-- /etc/machine-id in its facts, and the master binds a host to one active
-- worker by it, in any project, as it binds an engine.
--
-- workers gains:
--   machine_id  the SHA-256 of the host's machine ID, in lower-case hex, as
--               the worker's latest connection said; NULL for a worker
--               older than WRK-08, or a host without a machine ID, which
--               the engine binding alone covers
--
-- A new column with a check needs no rebuild of the table.

-- +goose Up
ALTER TABLE workers ADD COLUMN machine_id TEXT
    CHECK (machine_id IS NULL OR (length(machine_id) = 64 AND NOT machine_id GLOB '*[^0-9a-f]*'));

-- A machine is one active worker's: a connection looks it up.
CREATE INDEX workers_active_machine ON workers (machine_id) WHERE status = 'active' AND machine_id IS NOT NULL;
