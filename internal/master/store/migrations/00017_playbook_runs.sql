-- Playbook runs (DESIGN §5, §6.6, §6.7): each run of a playbook of a
-- project, with its own copy of the playbook, and its output, masked and
-- stored in chunks.
--
-- playbook_runs: the runs of the projects, at most one of each project
-- queued or running at a time (P22).
--   id                     the run's ID
--   project_id             the project, whose runs are removed with it
--   playbook_id            the saved playbook that the run copied, which must
--                          be in the run's project, checked when the run is
--                          created; NULL for a built-in playbook, and once
--                          the playbook is deleted: the link is history
--                          (DESIGN §8), and the run keeps its copy
--   builtin_key            the built-in playbook that the run copied
--                          (RUN-04); NULL for a saved one. A run comes from
--                          one or the other, never both
--   playbook_name          the playbook's name, when the run was created
--   playbook_version       the saved playbook's version, when the run was
--                          created; NULL for a built-in one
--   playbook_content       the playbook that the run executes, as it was
--                          when the run was created
--   playbook_content_hash  the SHA-256 of the content, in lower-case hex
--   mode                   run, or check for a dry run (--check --diff)
--   status                 queued, until a uid of the runner is free;
--                          running; then succeeded, failed or cancelled
--   server_ids             the IDs of the servers that the run targets, a
--                          JSON array: those that the request named, or
--                          every server of the project
--   extra_var_keys         the top-level keys of the run's extra vars, a JSON
--                          array, sorted: their values aren't stored
--   variables_used         the project's variables that the run used, a JSON
--                          array of {name, version, secret} (RUN-03): never
--                          their values
--   timeout_seconds        how long ansible-playbook may execute, at least
--                          60 seconds
--   exit_code              ansible-playbook's exit status, once it exited;
--                          NULL when it never started, or a signal killed it
--   error_code             why a failed run failed: ansible_failed, timeout,
--   error_message          master_restarted, output_persist_failed,
--                          runner_error or verification_failed, and what
--                          that means, for people; NULL for a run that didn't
--                          fail
--   output_bytes           the size of the stored output, in bytes
--   output_truncated       1 once the stored output reached its 32 MiB cap,
--                          after which the run's output isn't stored; else 0
--   created_at             when the run was created
--   created_by             the user who started it
--   started_at             when it got a uid and started to execute; NULL
--                          while it's queued, and for a run cancelled then
--   finished_at            when it finished; NULL while it's queued or
--                          running
--   cancelled_by           the user who cancelled it, if anyone did
--
-- playbook_run_output: the output of the runs, stdout and stderr merged and
-- masked, in chunks, each stored as one unit and sent as one SSE event.
--   project_id  the run's project
--   run_id      the run, whose output is removed with it
--   seq         the chunk's number in the run's output, from 1
--   text        the chunk: valid UTF-8, at most 64 KiB
--
-- The foreign key on (project_id, run_id) keeps a chunk in its run's
-- project. A daily job deletes the finished runs older than
-- MYLAB_RUN_RETENTION, with their output.

-- +goose Up
CREATE TABLE playbook_runs (
    id                    TEXT    NOT NULL PRIMARY KEY,
    project_id            TEXT    NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    playbook_id           TEXT    REFERENCES playbooks (id) ON DELETE SET NULL,
    builtin_key           TEXT,
    playbook_name         TEXT    NOT NULL,
    playbook_version      INTEGER CHECK (playbook_version >= 1),
    playbook_content      TEXT    NOT NULL CHECK (length(CAST(playbook_content AS BLOB)) <= 1048576),
    playbook_content_hash TEXT    NOT NULL CHECK (length(playbook_content_hash) = 64
                                                  AND NOT playbook_content_hash GLOB '*[^0-9a-f]*'),
    mode                  TEXT    NOT NULL CHECK (mode IN ('run', 'check')),
    status                TEXT    NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled')),
    server_ids            TEXT    NOT NULL CHECK (json_valid(server_ids) AND json_type(server_ids) = 'array'),
    extra_var_keys        TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(extra_var_keys)
                                                               AND json_type(extra_var_keys) = 'array'),
    variables_used        TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(variables_used)
                                                               AND json_type(variables_used) = 'array'),
    timeout_seconds       INTEGER NOT NULL CHECK (timeout_seconds >= 60),
    exit_code             INTEGER,
    error_code            TEXT    CHECK (error_code IN ('ansible_failed', 'timeout', 'master_restarted',
                                                        'output_persist_failed', 'runner_error',
                                                        'verification_failed')),
    error_message         TEXT,
    output_bytes          INTEGER NOT NULL DEFAULT 0 CHECK (output_bytes >= 0),
    output_truncated      INTEGER NOT NULL DEFAULT 0 CHECK (output_truncated IN (0, 1)),
    created_at            INTEGER NOT NULL,
    created_by            TEXT    NOT NULL REFERENCES users (id),
    started_at            INTEGER,
    finished_at           INTEGER,
    cancelled_by          TEXT    REFERENCES users (id),
    -- A run comes from a saved playbook or a built-in one, never both.
    CHECK (playbook_id IS NULL OR builtin_key IS NULL),
    -- A run has finished exactly when its status says so, and has started
    -- once it's running.
    CHECK ((status IN ('queued', 'running')) = (finished_at IS NULL)),
    CHECK (status != 'queued' OR started_at IS NULL),
    CHECK (status != 'running' OR started_at IS NOT NULL),
    -- Only a failed run has an error, with its code and its message.
    CHECK ((error_code IS NULL) = (error_message IS NULL)),
    CHECK ((status = 'failed') = (error_code IS NOT NULL)),
    -- The parent key of the output, which also lists a project's runs,
    -- newest first, and which the foreign key looks up when the project is
    -- deleted.
    UNIQUE (project_id, id)
) STRICT;

-- At most one run of a project is queued or running (P22), however many
-- start at once.
CREATE UNIQUE INDEX playbook_runs_active ON playbook_runs (project_id) WHERE status IN ('queued', 'running');
-- The foreign key looks up a playbook's runs when the playbook is deleted,
-- and so does the list filtered by playbook.
CREATE INDEX playbook_runs_playbook ON playbook_runs (playbook_id) WHERE playbook_id IS NOT NULL;
-- The retention job deletes by the time a run finished.
CREATE INDEX playbook_runs_finished_at ON playbook_runs (finished_at) WHERE finished_at IS NOT NULL;

CREATE TABLE playbook_run_output (
    project_id TEXT    NOT NULL,
    run_id     TEXT    NOT NULL,
    seq        INTEGER NOT NULL CHECK (seq >= 1),
    text       TEXT    NOT NULL CHECK (length(CAST(text AS BLOB)) <= 65536),
    -- Also the index that reads a run's output in order, and that the
    -- foreign key looks up when the run is deleted.
    PRIMARY KEY (project_id, run_id, seq),
    FOREIGN KEY (project_id, run_id) REFERENCES playbook_runs (project_id, id) ON DELETE CASCADE
) STRICT;
