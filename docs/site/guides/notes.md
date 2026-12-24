---
title: Notes
description: Keep what the platform and each project hold, and what will need doing, as notes that reference their resources, with labels, links, states, search, and dates that raise alerts ahead of time.
---

A **note** says what something is, why it's there, and what will need doing
about it, and links the resources that it's about. It's the dictionary of
the platform and of each project: where a token is used besides myLab, the
steps that rotate it, why a server has a firewall rule, how a stack was
migrated last time.

Take the access key that a playbook uses to write backups to S3 storage.
It expires on a date that myLab doesn't know, it lives in a variable, in the
storage's settings, and in a file that a script outside myLab reads, and
someone has to remember all of it in a year. A note titled **Rotate the
backup key** references the variable, holds the steps in its description,
links the storage's settings and names the file, is due on the key's expiry,
which raises an alert 30, 7 and 1 days before, and once it's done, keeps
what was done for the next time.

## Before you start

| To | You need |
|---|---|
| read a project's notes | `notes.read` in the project, which every default project role has |
| create, change, mark done, archive, reopen and delete them | `notes.manage`, which `owner`, `maintainer` and `operator` have: everyone who does work on the project |
| read the platform's notes | `platform_notes.read`, a platform permission, which admins have |
| write the platform's notes | `platform_notes.manage`, which admins have |

A note shows the name of each resource that it references only to a reader
who may read that resource, such as `variables.read` for a variable; anyone
else sees the reference's type alone.

## A note

| Field | What it is |
|---|---|
| **Title** | 1 to 200 characters, such as "Rotate the backup key" |
| **Description** | Markdown, up to 64 KiB: what it is, why, and the steps |
| **Labels** | up to 20, each lower-case letters, digits and hyphens, such as `secret-rotation`, `certificate` or `runbook` |
| **References** | up to 50 resources of the note's scope that it's about ([below](#references)) |
| **Links** | up to 20 links outside myLab: a URL, a title, or both, such as the storage's settings page, or text alone, such as a file that a script reads |
| **State** | `open`; `done`, with what was done; or `archived` ([below](#done-archive-and-reopen)) |
| **Date** | optionally, when it's due, with or without its alert, its lead times and its repeat ([below](#dates-and-alerts)) |

A **project's notes** are about its resources, and its members read them.
The **platform's notes** are about the platform's own: its variables and
playbooks, the users, the projects, and any project's workers and join
tokens. Only admins read them, unless an admin gives another role
`platform_notes.read`.

## References

A reference names a resource by its type and its ID, never by its name:

- **A rename changes nothing:** the note shows the resource's name as it is
  now.
- **A deleted resource stays** on the note, shown as deleted, so that the
  note still says what it was about.
- **A webhook's rotation** gives its token a new ID, which the note follows.
- **A removed user,** and a deleted project, show as deleted.

What each scope's notes reference, by `labctl`'s names:

| Scope | Types |
|---|---|
| a project | `variable`, `registry`, `ssh-key`, `server`, `stack`, `resource` and `namespace` (a Kubernetes project's), `playbook`, `webhook` (by its service's name), `deployment` (by its ID), `worker` and `join-token` (by its description) |
| the platform | `platform-variable`, `platform-playbook`, `user` (by email address), `project`, and a `worker` or `join-token` of any project |

The API names the types as the audit log does: `ssh_key`, `webhook_token`,
`join_token`, `platform_variable` and `platform_playbook`. `labctl` prints its
own names, which `--ref` takes back, and `-o json` the API's. A variable's ID
is in `labctl variable get NAME -o json`.

You can reference only a resource that you may read. A reference that the
note has stays when someone who may not read it changes the note.

## Create a note

#### [Web UI](#tab/ui)

**Notes**, in a project's side navigation, lists the project's notes, and
**New note** opens the editor:

- **Title**, and **Description** in Markdown, as the docs are written:
  **Preview** shows it as the note's page will, beside the field, or below it
  on a phone.
- **Labels:** the labels of the scope's notes, each a checkbox, and **New
  labels**, separated by spaces or commas.
- **References:** each a checkbox, which you uncheck to take it off. Under
  **Add references**, choose a **Type**, type a part of the **Name** if you
  like, and **Find** lists the matching resources of the project that you
  may read: check those to add. **Save** adds them.
- **Links:** one a line, a URL then its title after a space, or text alone,
  as `--link` takes them.
- **Date (UTC)**, **Raise an alert**, **Lead times** and **Repeat**: the
  note's [date](#dates-and-alerts), all optional.

**Save** creates the note, and opens its page.

**From a resource's page:** a variable's, a server's, a stack's and the
others' have a **Notes** section, with the notes about it, and **Add a
note**, which opens the editor with the resource among the references.

#### [labctl](#tab/cli)

Write the description in a file, then:

```sh
labctl note create --title "Rotate the backup key" \
  --ref variable:BACKUP_S3_KEY --ref server:vm-1 \
  --label secret-rotation \
  --link "https://storage.example.com/access-keys The storage's access keys" \
  --link "/etc/backup/s3-key, which sync.sh reads" \
  -f rotate-backup-key.md
```

`--ref` takes `type:name` or `type:ID`, and may be given more than once, as
may `--label` and `--link`. A `--link` that starts with `http://` or
`https://` is a URL, with a title after the first space; any other is text.
`-f -` reads the description from stdin, and `--description` takes it on the
command line.

---

## Find notes

The lists show the newest change first. **Archived notes are left out,**
unless you ask for them by their state, or search: a search finds them too.

#### [Web UI](#tab/ui)

**Notes**, under Operations in the side navigation, is the board: every
note that you may read, the platform's and each project's, with its scope,
labels, references, date and state, what's due first, then the notes without
a date, each newest change first, 50 a page. **Search** finds a word of the
title, the description or a label. **Filters** has the scope, the project, a
label and the state, **Archived**, or **All, archived too**, for the archived
notes; the **Date**, with one, due by now, or due within 7 or 30 days; and the
**Order**, what's due first or the newest change first. A project's
**Notes**, and **Platform notes**, list their own, with the same search and
filters but the scope and the project.

A note's page shows its description as the docs show a page, its
references, each linked to its resource's page, a deleted one struck
through, and one that you may not read as its type alone, then its links.
On a phone, the lists' rows stack.

A resource's page has a **Notes** section, with the open and done notes
about it.

#### [labctl](#tab/cli)

`note list` lists the project's open and done notes: `--ref` those that
reference a resource, `-q` those with a word in the title, the description
or a label, and `--state archived`, or `all`, the others. `note board`
lists every note that you may read, of every scope, or of one, with
`--scope platform` or `project`, or `--of-project shop`. `--sort due` puts
the soonest date first, then the notes without one, and `--due-before`
lists those with a date before it:

```sh
labctl note list
labctl note list --ref variable:BACKUP_S3_KEY
labctl note list -q backup
labctl note list --label secret-rotation --state open
labctl note list --state archived
labctl note board
labctl note board --scope platform
labctl note list --sort due
labctl note list --due-before 2027-01-01
labctl note get <note>
```

`labctl note get` prints the note, its date, its references as `type:name`,
its links, its cycles, and its description. Notes are named by their IDs,
which `note list` prints. `note board`'s PROJECT is each note's project by
its name, and `-` for a platform note.

---

## Change a note

#### [Web UI](#tab/ui)

**Edit**, on the note's page, opens the editor with the note's values, and
**Save** sends what you changed. An archived note has no **Edit**: reopen
it first.

#### [labctl](#tab/cli)

`--no-links` removes the links, as `--no-refs` and `--no-labels` remove the
references and the labels:

```sh
labctl note update <note> --title "Rotate the backup storage's key"
labctl note update <note> -f rotate-backup-key.md
labctl note update <note> --ref variable:BACKUP_S3_KEY --ref server:vm-2
labctl note update <note> --no-links
```

`--ref`, `--label` and `--link` replace the note's references, labels and
links. An archived note is read-only: reopen it first.

---

## Done, archive and reopen

- **Done** is for a note whose work is done. Say what was done: the comment
  stays on the note as knowledge for the next time. Each done is one of the
  note's **cycles**, with the date that it had then, which `labctl note get`
  lists, the newest first. A note that [repeats](#dates-and-alerts) stays
  open, with its next date.
- **Archive** is for a note that no longer applies, because what it's about
  is gone or was replaced. It's read-only, and the lists leave it out, but a
  search still finds it.
- **Reopen** opens a done or archived note again. Its last done goes; the
  audit log keeps it.
- **Delete** is for a note made by mistake. Archive a note that no longer
  applies instead.

#### [Web UI](#tab/ui)

At the end of an open note's page, **Mark done** takes what was done, which
the page then shows under **Done**. **Archive** and **Reopen** follow, as
the note's state allows, and **Delete note** asks first, on a page of its
own.

#### [labctl](#tab/cli)

```sh
labctl note done <note> --comment "Rotated in the storage and in myLab, and sync.sh's file"
labctl note archive <note>
labctl note reopen <note>
labctl note delete <note>
```

---

## Dates and alerts

A note may have a **date**, when it's due, such as the day that a token
expires. Without its alert, the date is only shown, and the lists sort by it.
**With its alert on,** the date raises the alert `reminder_due` ahead of
time, through the [alerts](../monitoring/alerts.md) that everyone already
filters, silences and is told of:

- It **fires as a warning at the first lead time,** 30 days before the date
  by default, with the note's title and its date.
- **Each further lead time,** 7 days and then 1 day before by default, is a
  change of the alert, which tells those who chose to be told again.
- It **turns critical once the date has passed,** and stays so until the
  note is done.
- It **resolves** when the note is done, archived or deleted, or its date
  moves out of its lead time. A date that moves within it resolves the
  alert of the old date, and raises one of the new.

The alert is about the note, as its target. A project's note raises its
project's alert, which the project's members with `alerts.read` see; **a
platform note's alert is of no project,** and only admins, with
`alerts.read_all`, see it and are told of it. A project's note in its lead
time, or overdue, is also in the project's [inventory](../monitoring/inventory.md),
under Attention, as `reminder_due`, so that `labctl inventory` and AI
harnesses see it too. There's no inventory of the platform: its notes'
reminders are in the alerts, and on the notes' lists.

| Field | What it is |
|---|---|
| **Date** (`due_at`) | when it's due, a time in UTC |
| **Alert** | on or off; it needs a date |
| **Lead times** (`lead`) | up to 5, in days (`d`), hours (`h`) or minutes (`m`), up to `365d`: `30d`, `7d` and `1d` when the alert is on without any |
| **Repeat** | months (`mo`), up to `120mo`, or days (`d`), up to `3650d`, such as `12mo` or `90d`; it needs a date |

**A repeating note** stays open when it's marked done: the cycle keeps its
date and what was done, and the date moves on by the repeat, **counted from
the date, not from the day that it was done,** so that the schedule doesn't
drift. A note done so late that its next date has passed too moves on until
its date is to come. A month that's shorter than the date's day ends on its
last day: 31 January, every month, is due on 28 February next.

**A restart of the master** doesn't fire or tell anyone twice: the alert
keeps the lead time that it reached, and the master that comes back goes on
from there. The master checks the dates every 30 seconds, and at once when a
note changes ([Configuration](../operations/configuration.md),
`MYLAB_ALERTS_INTERVAL`).

#### [Web UI](#tab/ui)

The editor has the note's date:

- **Date (UTC):** a day, such as `2027-12-09`, or a day and a time,
  `2027-12-09 17:59`. Empty removes it, with its alert and its repeat.
- **Raise an alert,** with **Lead times**, such as `30d, 7d, 1d`, which
  empty means.
- **Repeat,** such as `12mo` or `90d`.

A note's page shows the date, relative to now, **Overdue** or **Due soon**
while it's open, the alert's lead times and the repeat, and its alert while
it fires, which links to the alert. **Cycles** lists each time that it was
marked done, with its date then and what was done. The lists' **Due**
column shows the same, and sorts by it.

The alerts that the dates raise are on **Alerts**, as any other, each
linked to its note: a platform note's is the **Platform**'s.

#### [labctl](#tab/cli)

A note due when the backup key expires, whose alert fires 30, 7 and 1 days
before:

```sh
labctl note create --title "Rotate the backup key" --ref variable:BACKUP_S3_KEY \
  --due 2027-12-09T17:59:00Z --alert
```

Other lead times, and a yearly repeat; or the date alone, without its
alert, as `--no-repeat` removes the repeat, and `--no-due` the date:

```sh
labctl note update <note> --alert --lead 14d,2d --repeat 12mo
labctl note update <note> --no-alert
```

What's due first, and the notes' alerts. Then mark the note done, and see
its next date, and its cycles:

```sh
labctl note list --sort due
labctl alert list --rule reminder_due
labctl note done <note> --comment "Rotated in the storage, myLab and sync.sh's file"
labctl note get <note>
```

`--due` takes an RFC 3339 time, such as `2027-12-09T17:59:00Z`, or a day,
such as `2027-12-09`, from midnight UTC. `--no-due` removes the date, and
with it the alert and the repeat; `--no-alert` removes the alert, with its
lead times.

---

## Platform notes

The platform's notes work as a project's, with `--platform`:

#### [Web UI](#tab/ui)

**Platform notes**, under Administration in the side navigation, lists the
platform's notes, with **New note**, for the holders of
`platform_notes.read` and `platform_notes.manage`. The editor's reference
picker lists the platform's variables and playbooks, the users, the
projects, and every project's workers and join tokens, each after its
project's name. The pages of a platform variable, a platform playbook and a
user have a **Notes** section, and so does a project's overview, with
**Platform notes**, for those who read them.

#### [labctl](#tab/cli)

```sh
labctl note create --platform --title "Rotate the backup key" \
  --ref platform-variable:BACKUP_S3_KEY --ref platform-playbook:create-vm --label secret-rotation
labctl note list --platform
labctl note done --platform <note> --comment "Rotated"
```

A platform note may reference a project's worker or join token: name it with
`--project` for its project, such as
`labctl --project shop note create --platform --ref worker:vm-1 …`, or by
its ID.

---

## Notes on resources, and the timeline

A resource shows the notes that reference it, and a note's timeline shows
what happened to the resources that it references. Both are only recorded:
nothing raises an alert when a referenced resource changes or goes.

- **On each resource:** the get of each type that notes reference, such as a
  variable, a server or a worker, lists the notes that reference it and that
  you may read: the project's, and the platform's too for a worker, a project
  or another of the platform's types, with `platform_notes.read`. Open notes
  come first, then done ones, each newest change first, up to 50. An
  archived note isn't listed: `labctl note list --ref variable:BACKUP_S3_KEY
  --state all` lists every one. Join tokens have no get: `labctl note list
  --ref join-token:<description>` finds theirs.
- **A note's timeline** is its own events, created, updated, done, archived
  and reopened, and the audit log's events about each resource that it
  references, such as `variable.updated` or `variable.deleted`, with who did
  it and when, newest first. It's read from the audit log when you ask for
  it, so nothing new is recorded, and it reaches back as far as the log
  keeps events (`MYLAB_AUDIT_RETENTION`).
  - The resources' events need `audit.read` in the project too, which
    `owner` and `maintainer` have, or `audit.read_all` for a platform note's.
    Without it, you see the note's own events.
  - A reference whose type you may not read adds none. A deleted one keeps
    its events, its deletion among them.
- **Suggestions,** which never happen by themselves:
  - **Mark done?** An open note with a date, in its lead time, whose
    referenced resource someone changed after its first lead time began,
    such as the variable that the note says to rotate. Only a change made
    after the note was created, and after it was last marked done, counts,
    and only a person's, in the web UI or with labctl: the master's own,
    such as a git sync of a playbook, and a worker's don't.
  - **Archive?** A note whose every reference is deleted. One that you may
    not read counts as there.

#### [Web UI](#tab/ui)

Each of those resources' pages has a **Notes** section, with the open and
done notes that reference it, each with its date, and **Add a note**. A
service's or a workload's drawer has it in its **Webhook** section, about the
webhook.

A note's page has its **Timeline** below its links, with **Older events**,
and the suggestions at its top: **Mark done?**, with a link to **Mark done**,
and **Archive?**, with **Archive**, for those who may change the note.

#### [labctl](#tab/cli)

A resource's get shows its notes, such as **Notes: Rotate the backup key
(due 2027-12-09)**. `note timeline` says what happened to the note and its
resources, and `note get` shows **Mark done? …** or **Archive? …** when it
suggests them:

```sh
labctl variable get BACKUP_S3_KEY
labctl note timeline <note>
labctl note timeline --platform <note>
labctl note get <note>
```

A get prints its notes on a **Notes** line, a note a line, with its date,
and `done` or `platform` when it's so. With `-o json`, the get has `notes`,
each `{id, scope, title, state, due_at}`, and a note has `suggest_done` and
`suggest_archive`. `note timeline` prints each event's time, action, actor,
and what it's about: `note`, or the referenced resource's type, name and ID.

---

## History

There are no versions of a note: the audit log is its history. Each change is an event, `note.created`, `note.updated`,
`note.done`, `note.archived`, `note.reopened` or `note.deleted`, with who
made it and when, about the note as a `note` target. A creation and each
change of the description carry the new description, and `note.done` the
comment, so the log holds every version. A creation, and a change of the
date, the alert, the lead times or the repeat, carry the new ones, and
`note.done` the note's date then, and a repeating note's next one,
`next_due_at`.

A project's notes' events, and every note's, the platform's too:

```sh
labctl audit list --action note.
labctl audit list --platform --action note.
```

## When it's refused

| Code | Why |
|---|---|
| `permission_denied` (403) | you lack `notes.manage`, or `notes.read`; or `platform_notes.read` or `platform_notes.manage` for the platform's |
| `note_not_found` (404) | the scope has no note with this ID: a platform note isn't a project's, nor the other way round |
| `note_ref_not_found` (422) | a reference names a resource that the note's scope doesn't have, or that you may not read: the details name each |
| `validation_failed` (422) | a field is too long or malformed, such as a label with capitals, or a type that the scope's notes don't reference; an alert or a repeat without a date, lead times without the alert, or a repeat in minutes, `12m`, rather than months, `12mo` |
| `note_archived` (409) | the note is archived, which makes it read-only: reopen it first |
| `note_not_open` (409) | the note is done already |
| `note_already_open` (409) | the note is open |
| `note_limit_reached` (422) | the scope has 10,000 notes: delete or archive some |

## Related

- [Concepts](../getting-started/concepts.md): projects, roles and permissions.
- [Inventory](../monitoring/inventory.md): what a project has, and its state now.
- [Alerts](../monitoring/alerts.md): the alerts that notes' dates raise, and how you're told of them.
