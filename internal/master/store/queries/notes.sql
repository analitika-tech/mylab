-- name: CreateNote :one
-- CreateNote stores a new note, of a project or, with a NULL project_id, of
-- the platform, and returns it.
INSERT INTO notes (id, project_id, title, description, labels, links, due_at, alert, leads, repeat_every, created_at,
                   created_by, updated_at, updated_by)
VALUES (@id, @project_id, @title, @description, @labels, @links, @due_at, @alert, @leads, @repeat_every, @created_at,
        @created_by, @updated_at, @updated_by)
RETURNING *;

-- name: GetNote :one
-- GetNote returns the note with the ID.
-- unscoped: a note is found by its ID alone, of a project or of the
-- platform, and the service checks that it's of the scope that was asked
-- for: another's is note_not_found.
SELECT *
FROM notes
WHERE id = @id;

-- name: CountNotes :one
-- CountNotes returns how many notes the project has, or the platform with a
-- NULL project_id.
-- unscoped: the platform's notes are those of no project.
SELECT count(*)
FROM notes
WHERE project_id IS sqlc.narg('project_id');

-- name: ListNotes :many
-- ListNotes returns up to row_limit notes, newest change first, from those
-- before the note whose updated_at and ID are before_at and before_id; or,
-- when by_due is 1, by their dates, the soonest first and those without one
-- last, then newest change first, from those that come after the note whose
-- date, or the largest integer for none, is after_due, and whose updated_at
-- and ID are before_at and before_id. They're the platform's when platform is 1,
-- and those of every project when all_projects is 1, or else of the
-- projects whose IDs project_ids lists, a JSON array. Each filter that isn't
-- NULL selects the notes that match it: the project; the label; a reference
-- of the type, and of the ID; q, lower-case text in the title, the
-- description or a label; and due_before, a date before it. state is any,
-- listed for every note but the archived ones, or a state.
-- unscoped: the caller reads the notes of the projects whose IDs the
-- service gives, of those in which they may read them, and the platform's
-- when they may.
SELECT notes.*
FROM notes, (SELECT CAST(@by_due AS INTEGER) AS by_due) AS sort
WHERE CASE sort.by_due
          WHEN 1 THEN coalesce(notes.due_at, 9223372036854775807) > CAST(@after_due AS INTEGER)
                      OR (coalesce(notes.due_at, 9223372036854775807) = CAST(@after_due AS INTEGER)
                          AND (notes.updated_at < @before_at OR (notes.updated_at = @before_at AND notes.id < @before_id)))
          ELSE notes.updated_at < @before_at OR (notes.updated_at = @before_at AND notes.id < @before_id)
      END
  AND ((CAST(@platform AS INTEGER) = 1 AND notes.project_id IS NULL)
       OR (notes.project_id IS NOT NULL
           AND (CAST(@all_projects AS INTEGER) = 1
                OR notes.project_id IN (SELECT value FROM json_each(CAST(@project_ids AS TEXT))))))
  AND (sqlc.narg('project_id') IS NULL OR notes.project_id = sqlc.narg('project_id'))
  AND CASE CAST(@state AS TEXT)
          WHEN 'any' THEN 1
          WHEN 'listed' THEN notes.state <> 'archived'
          ELSE notes.state = CAST(@state AS TEXT)
      END
  AND (sqlc.narg('label') IS NULL
       OR EXISTS (SELECT 1 FROM json_each(notes.labels) AS l WHERE l.value = sqlc.narg('label')))
  AND (sqlc.narg('ref_type') IS NULL
       OR EXISTS (SELECT 1
                  FROM note_refs AS r
                  WHERE r.note_id = notes.id
                    AND r.type = sqlc.narg('ref_type')
                    AND (sqlc.narg('ref_id') IS NULL OR r.ref_id = sqlc.narg('ref_id'))))
  AND (sqlc.narg('q') IS NULL
       OR instr(lower(notes.title), sqlc.narg('q')) > 0
       OR instr(lower(notes.description), sqlc.narg('q')) > 0
       OR instr(lower(notes.labels), sqlc.narg('q')) > 0)
  AND (sqlc.narg('due_before') IS NULL OR notes.due_at < sqlc.narg('due_before'))
ORDER BY CASE sort.by_due WHEN 1 THEN coalesce(notes.due_at, 9223372036854775807) ELSE 0 END,
         notes.updated_at DESC, notes.id DESC
LIMIT @row_limit;

-- name: UpdateNote :one
-- UpdateNote sets the note's content and its date, and who changed it when,
-- and returns it.
-- unscoped: the service has read the note in its scope, in the same
-- transaction.
UPDATE notes
SET title = @title,
    description = @description,
    labels = @labels,
    links = @links,
    due_at = @due_at,
    alert = @alert,
    leads = @leads,
    repeat_every = @repeat_every,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;

-- name: SetNoteState :one
-- SetNoteState sets the note's state, its last done and its archiving, and
-- who changed it when, and returns it.
-- unscoped: the service has read the note in its scope, in the same
-- transaction.
UPDATE notes
SET state = @state,
    done_at = @done_at,
    done_by = @done_by,
    done_comment = @done_comment,
    archived_at = @archived_at,
    archived_by = @archived_by,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;

-- name: MoveNoteDue :one
-- MoveNoteDue moves the open note's date, as marking a repeating note done
-- does, and sets who changed it when, and returns it.
-- unscoped: the service has read the note in its scope, in the same
-- transaction.
UPDATE notes
SET due_at = @due_at,
    updated_at = @updated_at,
    updated_by = @updated_by
WHERE id = @id
RETURNING *;

-- name: AddNoteCycle :exec
-- AddNoteCycle records that the note was marked done, with the date that it
-- had then.
INSERT INTO note_cycles (id, note_id, due_at, done_at, done_by, comment)
VALUES (@id, @note_id, @due_at, @done_at, @done_by, @comment);

-- name: NoteCycles :many
-- NoteCycles returns up to row_limit of the note's cycles, the newest first.
SELECT *
FROM note_cycles
WHERE note_id = @note_id
ORDER BY id DESC
LIMIT @row_limit;

-- name: DueNotes :many
-- DueNotes returns the open notes whose alert is on, and whose first lead
-- time began at the time now or before, the soonest date first: of every
-- scope, which the alerts' engine evaluates, or of the project when
-- project_id isn't NULL, which its inventory lists.
-- unscoped: the engine raises the reminders of every scope, the platform's
-- too, and the inventory gives its project.
SELECT id, project_id, title, CAST(due_at AS INTEGER) AS due_at, leads
FROM notes
WHERE alert = 1 AND state = 'open'
  AND due_at - CAST(json_extract(leads, '$[0]') AS INTEGER) * 1000 <= @now
  AND (sqlc.narg('project_id') IS NULL OR project_id = sqlc.narg('project_id'))
ORDER BY due_at, id;

-- name: DeleteNote :exec
-- DeleteNote deletes the note, with its references.
-- unscoped: the service has read the note in its scope, in the same
-- transaction.
DELETE FROM notes
WHERE id = @id;

-- name: AddNoteRef :exec
-- AddNoteRef adds a reference to the note, at the position.
INSERT INTO note_refs (note_id, position, type, ref_id)
VALUES (@note_id, @position, @type, @ref_id);

-- name: DeleteNoteRefs :exec
-- DeleteNoteRefs deletes the note's references.
DELETE FROM note_refs
WHERE note_id = @note_id;

-- name: NoteRefs :many
-- NoteRefs returns the references of the notes with the IDs, in each note's
-- order.
SELECT *
FROM note_refs
WHERE note_id IN (sqlc.slice('ids'))
ORDER BY note_id, position;

-- name: MoveNoteRefs :exec
-- MoveNoteRefs moves the references to a resource to another ID of its
-- type, as a webhook's rotation gives its token a new one: a note that
-- references both keeps the one it had.
UPDATE note_refs
SET ref_id = @new_id
WHERE note_refs.type = @ref_type AND note_refs.ref_id = @old_id
  AND NOT EXISTS (SELECT 1 FROM note_refs AS o
                  WHERE o.note_id = note_refs.note_id AND o.type = @ref_type AND o.ref_id = @new_id);

-- name: ProjectNotesLinking :many
-- ProjectNotesLinking returns up to row_limit of the project's notes that
-- reference the resource of the type with the ID, but the archived ones:
-- the open ones first, then each newest change first (NOTE-03).
SELECT notes.*
FROM note_refs AS r
JOIN notes ON notes.id = r.note_id AND notes.project_id = @project_id
WHERE r.type = @ref_type
  AND r.ref_id = @ref_id
  AND notes.state <> 'archived'
ORDER BY CASE notes.state WHEN 'open' THEN 0 ELSE 1 END, notes.updated_at DESC, notes.id DESC
LIMIT @row_limit;

-- name: PlatformNotesLinking :many
-- PlatformNotesLinking is ProjectNotesLinking for the platform's notes.
-- unscoped: the platform's notes are those of no project.
SELECT notes.*
FROM note_refs AS r
JOIN notes ON notes.id = r.note_id
WHERE r.type = @ref_type
  AND r.ref_id = @ref_id
  AND notes.project_id IS NULL
  AND notes.state <> 'archived'
ORDER BY CASE notes.state WHEN 'open' THEN 0 ELSE 1 END, notes.updated_at DESC, notes.id DESC
LIMIT @row_limit;

-- name: NoteRefVariables :many
-- NoteRefVariables and the queries below return the names of the
-- resources of a type that notes reference, by their IDs.
-- unscoped: by ID, of the note's project, which the service checks.
SELECT id, project_id, name FROM variables WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefRegistries :many
-- unscoped: by ID, of the note's project, which the service checks.
SELECT id, project_id, name FROM registries WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefSSHKeys :many
-- unscoped: by ID, of the note's project, which the service checks.
SELECT id, project_id, name FROM ssh_keys WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefServers :many
-- unscoped: by ID, of the note's project, which the service checks.
SELECT id, project_id, name FROM servers WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefStacks :many
-- unscoped: by ID, of the note's project, which the service checks.
SELECT id, project_id, name FROM stacks WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefResources :many
-- unscoped: by ID, of the note's project, which the service checks.
SELECT id, project_id, name FROM resources WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefNamespaces :many
-- unscoped: by ID, of the note's project, which the service checks.
SELECT id, project_id, name FROM namespaces WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefPlaybooks :many
-- unscoped: by ID, of the note's project, which the service checks.
SELECT id, project_id, name FROM playbooks WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefWebhooks :many
-- NoteRefWebhooks names a webhook after its service, or its workload as
-- namespace/kind/name.
-- unscoped: by ID, of the note's project, which the service checks.
SELECT id, project_id,
       CAST(coalesce(service_name, namespace || '/' || workload_kind || '/' || workload_name) AS TEXT) AS name
FROM webhook_tokens
WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefDeployments :many
-- NoteRefDeployments names a deployment after its stack or its resource,
-- with its action and when it was created.
-- unscoped: by ID, of the note's project, which the service checks.
SELECT d.id, d.project_id, d.action, d.created_at,
       CAST(coalesce(s.name, r.name, '') AS TEXT) AS name
FROM stack_deployments AS d
LEFT JOIN stacks AS s ON s.id = d.stack_id AND s.project_id = d.project_id
LEFT JOIN resources AS r ON r.id = d.resource_id AND r.project_id = d.project_id
WHERE d.id IN (sqlc.slice('ids'));

-- name: NoteRefWorkers :many
-- NoteRefWorkers names a worker after its server, or its host.
-- unscoped: by ID, of the note's project or of any for a platform note,
-- which the service checks.
SELECT w.id, w.project_id, CAST(coalesce(s.name, w.hostname) AS TEXT) AS name
FROM workers AS w
LEFT JOIN servers AS s ON s.id = w.server_id AND s.project_id = w.project_id
WHERE w.id IN (sqlc.slice('ids'));

-- name: NoteRefJoinTokens :many
-- NoteRefJoinTokens names a join token after its description, or nothing.
-- unscoped: by ID, of the note's project or of any for a platform note,
-- which the service checks.
SELECT id, project_id, description, created_at FROM join_tokens WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefPlatformVariables :many
SELECT id, name FROM platform_variables WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefPlatformPlaybooks :many
SELECT id, name FROM platform_playbooks WHERE id IN (sqlc.slice('ids'));

-- name: NoteRefUsers :many
-- NoteRefUsers names a user after their email address: a removed user is
-- deleted, as a reference.
SELECT id, email FROM users WHERE id IN (sqlc.slice('ids')) AND status <> 'removed';

-- name: NoteRefProjects :many
SELECT id, name FROM projects WHERE id IN (sqlc.slice('ids'));
