---
description: Review the codebase (code and design, SQL, security, docs, tests, CI/CD pipeline) and file the verified findings as one GitHub issue that agents work through, one PR per work package
argument-hint: "[paths…] [--only=security,sql,design,tests,docs,pipeline] [--since=<ref>] [--ref=<ref>] [--dry-run]"
---

# Codebase review → one GitHub issue

You review myLab without changing it, and file what you find as **one GitHub issue** that coding agents work through, **one pull request per work package**. A wrong finding costs an agent a PR, and a vague one costs it an investigation. So every finding you file is verified, located to the line, and comes with its fix and the test that proves the fix.

Arguments: `$ARGUMENTS`

- **paths**: review only these paths. The `docs` and `pipeline` dimensions run only if a path in scope belongs to them.
- `--only=<dims>`: run only these dimensions, from `security`, `sql`, `design`, `tests`, `docs` and `pipeline`. The default is all six.
- `--since=<ref>`: review what changed since `<ref>` (`git diff <ref>...<reviewed commit>`) and the code it touches, not the whole tree.
- `--ref=<ref>`: the commit to review. The default is `origin/main`, which agents branch from.
- `--dry-run`: write the report under `dist/review/` and don't file it.

## Rules

1. **Read-only.** Don't change a tracked file, a branch or a commit, and don't push. Write only under `dist/review/` (gitignored) and in the temporary worktree. The issue and its comments are the only thing you publish.
2. **Pin the commit.** Everything refers to one SHA. Locations are `path:line` at that SHA, with a permalink: `https://github.com/<owner>/<repo>/blob/<sha>/<path>#L<a>-L<b>`.
3. **Evidence, or no finding.** Each finding quotes the code (15 lines at most), gives a concrete scenario (these inputs or this state, then this wrong outcome), and names the rule it breaks. "Could be cleaner" and "consider X" without a cost aren't findings.
4. **The repo's rules come first.** `CONTRIBUTING.md` (its definition of done), `docs/DESIGN.md` and `.golangci.yml` are the standard. Cite them by section, such as "DESIGN §6.6" or "DoD: queries on project data filter by the project". After them come general practice: Effective Go, the OWASP ASVS, CWE numbers for security findings.
5. **Respect what's been decided.** DESIGN §2.1 (settled by the user) and §6.9 (accepted risks) aren't findings. If the code contradicts one, that's a finding. If its premise no longer holds, it goes under "Decisions for a human", not into a work package.
6. **Don't redo the linter's job.** golangci-lint runs with this config (`gosec`, `errcheck`, `sqlclosecheck`, `noctx`, `depguard` and the rest). Don't report what it already catches. Do review every `//nolint` and `#nosec`: a suppression without a valid reason is a finding.
7. **Severity:**
   - **critical**: exploitable now, or broken now. That means access without the permission, crossing into another project, disclosing a secret, running code, losing data, or `main` failing to build, test or release.
   - **high**: a vulnerability that needs one more condition, a correctness bug that users will hit, or a definition-of-done rule that's broken in a way that hides bugs.
   - **medium**: a robustness or maintainability problem with a concrete cost, a missing test on a security or data path, or docs that mislead users or agents.
   - **low**: small cleanups. File 20 at most, in batches, and give the count of the rest.
8. **Confidence:** `confirmed` means you traced it end to end (route → handler → service → query) or proved it with a test. `plausible` means the evidence is strong but one step is unproven, and the finding says which. Don't file anything less.
9. **Private repos only.** If the repository isn't private, don't file. Write the dry run, then ask the user, because the issue would publish how to exploit the security findings.

## 0. Set up

1. Parse the arguments. Then `git fetch origin`, `SHA=$(git rev-parse <ref>)`, `SHORT=${SHA:0:9}`, and today's date.
2. Review in a detached worktree outside the repository, so the user's working tree stays untouched: `git worktree add --detach "${TMPDIR:-/tmp}/mylab-review-$SHORT" "$SHA"`. The report goes to `OUT="$(git rev-parse --show-toplevel)/dist/review/$SHORT"`, an absolute path, since the checks run in the worktree.
3. Run `gh auth status` and `gh repo view --json nameWithOwner,visibility,url`. If origin isn't on GitHub (after the move to Forgejo), the visibility isn't `PRIVATE`, or `gh` isn't signed in, carry on as a dry run, and ask at the end where to file.
4. **Read the standards in full**, not skimmed: `CONTRIBUTING.md`, and DESIGN §2, §3, §5, §6 (all of it), §7, §8, §11 and §12, plus `.golangci.yml` and the `Makefile`. Write down each rule with its section in `$OUT/rules.md`. Reviewers get this file, and findings cite it.
5. **For de-duplication:** open issues (`gh issue list --state open --limit 500 --json number,title,labels`, reading the bodies of related-looking ones when you need them), and the newest issue whose title starts with `REV:`, in any state. Find the highest `REV-NN` that issues and PRs have used, and number on from it, starting at `REV-01` if there's none.

## 1. Run the checks

Run these in the worktree, in the background while you read. Record each command's result in `$OUT/checks.md`.

| Command | What it gives |
| --- | --- |
| `make build vet lint generate-check actionlint e2e-coverage` | the definition of done's static checks. A target that fails on `main` is a **high** finding: it blocks every agent's PR, so its work package goes first |
| `go test -race -count=1 -timeout 45m -coverprofile=$OUT/cover.out ./...` then `go tool cover -func` | `make test` with coverage, for the `tests` dimension. A failing or flaky test is a finding |
| `make compose-check` | needs Docker and `jq`. If they're missing, skip it and note it |
| `make vuln` | govulncheck. Only vulnerabilities that the code can reach are findings |
| `grep -rn --include='*.go' -e '//nolint' -e '#nosec' .` | the suppressions, each reviewed by the dimension it belongs to |

Don't run `make e2e`, `make smoke`, `make test-isolation` or `make fuzz` unless the arguments ask for them: they take long and need Docker. List them under "Not run".

## 2. Review

If you can start subagents, run the reviewers in parallel. If not, work through the dimensions one at a time. A reviewer's brief has:

- its dimension and paths;
- the worktree's path and the SHA;
- `rules.md`;
- this file's **Rules**, and its dimension's checklist below, verbatim;
- the **finding format** below;
- "Report findings only: change nothing, and say what you couldn't check."

A split that fits roughly 114k lines of Go and 101k of tests:

- `security`: three reviewers.
  - The master's API surface: `api`, `auth`, `rbac`, `token`, `request`, `httpserver`, `ratelimit`, `invites`, `users`, `useradmin` and `members`.
  - Execution: `runner`, `ansible`, `extravars`, `playbook*`, `gateway`, `workers`, `containersessions`, `streams`, `internal/worker`, `protocol` and `cmd/*`.
  - Secrets, outbound and UI: `encryption`, `secret`, `redact`, `output`, `variables`, `registries`, `webhooks`, `mail`, `internal/web`, `docs` and `internal/labctl`.
- `sql`: one reviewer, on `internal/master/store` (queries and migrations), plus every SQL statement outside sqlc.
- `design`: two reviewers, one on `internal/master` and one on `internal/worker`, `internal/platform`, `internal/labctl`, `internal/web` and `protocol`.
- `tests`, `docs` and `pipeline`: one reviewer each.

A reviewer may prove a finding with a throwaway test in the worktree, never in the user's working tree. Such a test is the best evidence there is: put it in the finding's `test` field, so that the fixing agent starts from a failing test.

**Finding format.** Each reviewer returns a YAML list:

```yaml
- dimension: security            # security | sql | design | tests | docs | pipeline
  severity: high                 # critical | high | medium | low
  confidence: confirmed          # confirmed | plausible (say which step is unproven)
  title: The defect in one line, not the fix
  location: internal/master/x/y.go:120-134
  evidence: |
    <the quoted code, 15 lines at most>
  scenario: <concrete inputs or state, then the wrong outcome>
  breaks: <DESIGN §…, DoD item, CWE-…, or the practice, with a link>
  fix: <the smallest change that removes it, in the design's terms>
  test: <the test that fails before the fix and passes after: unit, authz fixture, or e2e area>
  files: [internal/master/x/y.go, internal/master/x/y_test.go]
```

## 3. Verify

Every **medium or higher** finding gets an independent verification from an agent that didn't find it. It gets only the title, the location, the scenario and the SHA, not the reviewer's reasoning. Its job is to refute the finding by reading the code itself: a check elsewhere that already prevents it, a caller that never passes such input, a test that already covers it. For a critical finding, it traces the path from the entry point. It returns `confirmed`, `plausible` (and why) or `refuted` (and why). Give a verifier eight findings at most. Without subagents, verify each finding yourself, by re-reading the code from its entry point.

Drop refuted findings, but keep them in `findings.yaml` with the reason. Lows are checked by the reviewer who found them. Then merge duplicates, keeping the strongest evidence.

## 4. Group into work packages

- **A work package is one PR** that one agent can finish: one fix area, of size S or M. Split anything of size L.
- **Disjoint files**, so that agents can work in parallel. When two packages must touch the same file, the later one says `Depends on: REV-NN`.
- **Order:** a broken `make check` first, then by highest severity, then by what the package unblocks.
- **Lows:** at most two cleanup packages per area.
- **Every package says** what the definition of done asks of its PR: unit tests, authz fixtures, e2e steps and `coverage.yaml` lines for behaviour that changes, DESIGN updates for decisions, and served-docs updates for anything users see.
- **Bigger than one PR,** or challenging a decision? It goes under "Decisions for a human", with the evidence and the options. Agents don't take those.

## 5. Write the report

In `$OUT/`:

- `findings.yaml`: every finding, refuted ones included, with the verdicts;
- `REV-NN.md`: one per work package, in the **work package template** below;
- `issue.md`: the issue body, in the **issue template** below.

The issue body and each comment must stay under 65,000 characters. Split a package's comment if it's longer.

If this is a dry run, stop here, and give the user the path to `$OUT/` and the summary.

## 6. File it

1. Run `gh label list`, and use only labels that exist. Never create one. Use `bug` if there's a correctness or security finding, `security-sensitive` if there's a security finding, and the `area:*` label of each area that the packages touch. Set no milestone and no assignee.
2. `gh issue create --title "REV: Review of main at $SHORT, <date>: <N> findings in <K> work packages" --body-file $OUT/issue.md --label …`
3. Post each work package, in order, with `gh issue comment <n> --body-file $OUT/REV-NN.md`, and keep each comment's URL.
4. Put the comment URLs into the body's links, and update it with `gh issue edit <n> --body-file …`.
5. Remove the worktree with `git worktree remove "${TMPDIR:-/tmp}/mylab-review-$SHORT"`.

## 7. Report back

Tell the user:

- the issue's URL;
- the counts by severity;
- the three biggest risks, in a line each;
- the decisions waiting for them;
- what didn't run, and why.

## Dimension checklists

These are where to look. Report only what you can prove there, and look further when the code leads you.

### security

- **Sign-in and sessions (§6.3):**
  - cookie flags, and the session rotating on sign-in and on a role change;
  - CSRF protection on every state-changing route that a cookie authenticates;
  - argon2id parameters;
  - rate limits on sign-in, setup, invites and resets;
  - constant-time comparison of tokens, tokens stored hashed, expiry enforced;
  - user enumeration, through different errors or timing.
- **Authorization (§7):**
  - every operation's `x-permission` matches the permission that its service actually checks;
  - an ID from the path is resolved inside the project (IDOR);
  - the escalation rule (§7.3);
  - worker tokens are confined to their project, and join tokens to their operations;
  - streams, SSE, WebSockets, logs and container sessions check on connect, and stop when access is revoked;
  - authz fixtures that pass for the wrong reason.
- **Secrets (§6.1, §6.2, §6.6):**
  - decrypted values are held as `secret.Value`, end to end;
  - no secret in a response, log, error, audit event, Ansible output or the run's files;
  - encryption at rest: nonce reuse, and AAD binding the ciphertext to its row and column;
  - how the KEK is loaded, and how keys rotate;
  - temporary files with secrets are 0600, and removed.
- **Injection:**
  - `exec.Command` with `sh -c`, or arguments built from user input, in SSH, Docker and `ansible-playbook`;
  - Jinja in user-supplied variables (`{{ }}` rendered as a template);
  - YAML or compose built by concatenation;
  - path traversal and zip-slip, in uploads, archives, playbooks and docs files;
  - header and log injection.
- **Outbound and SSRF:**
  - webhooks, registries and anything that fetches a URL a user gave: private and link-local ranges, redirects, DNS rebinding;
  - `InsecureSkipVerify`;
  - SSH host key checking.
- **Web UI and docs:**
  - `templ.Raw` and other unescaped output;
  - CSP and frame-ancestors;
  - open redirects (`next=`);
  - the Markdown renderer refusing raw HTML;
  - SVGs without scripts.
- **The worker protocol (§9):**
  - limits on message size and rate;
  - validation of every field;
  - the master trusting what a worker reports;
  - version negotiation.
- **Isolation (§6.7, §6.8):**
  - capabilities dropped, uids switched;
  - environment variables leaking into playbook runs;
  - the worker host's privileges.
- **Denial of service:**
  - `io.ReadAll` without `http.MaxBytesReader`;
  - servers and clients without timeouts;
  - a goroutine per request with no bound;
  - list endpoints without a limit;
  - regular expressions on user input.
- **Supply chain:**
  - reachable `make vuln` results;
  - `replace` directives;
  - base images not pinned by digest;
  - Ansible and Galaxy pins.

### sql

- **Every statement in `internal/master/store/queries/*.sql`, and every one outside sqlc.** Look for `Exec(`, `Query(`, `QueryRow(`, and `fmt.Sprintf` or `+` building SQL. Also `sqlc.slice`, a dynamic `ORDER BY` or column, and `LIKE` on user input without `ESCAPE`.
- **Project scoping (DoD):**
  - queries on project data filter by `project_id`;
  - a query keyed by a child's ID alone, called from a route under a project, is an IDOR.
- **Transactions:**
  - check-then-write outside a transaction (uniqueness, the last owner, quotas);
  - a missing rollback on an error path;
  - a transaction held across network calls, which keeps SQLite's write lock.
- **SQLite:**
  - `foreign_keys` on every connection;
  - `busy_timeout`, WAL, `_txlock=immediate`;
  - the pool size for a single writer.
- **Migrations and the schema:**
  - destructive changes without a data migration;
  - `NOT NULL` added without a default;
  - indexes on foreign keys and hot filters;
  - an explicit `ON DELETE` on every reference (§8);
  - the unique constraints that the code relies on, existing.
- **Errors:**
  - a unique violation answered with a 409, not a 500;
  - `sql.ErrNoRows` handled;
  - NULLs scanned.
- **Performance:**
  - N+1 loops;
  - full scans on hot paths;
  - unbounded lists.
- **The data's life:**
  - deletes consistent across tables;
  - retention of the audit log;
  - secret columns encrypted (§6.2).

### design

- **Architecture (§3, §11):**
  - each package does what §3 says it does: handlers don't run SQL, services don't know HTTP;
  - the orchestrator seam holds, so that Swarm assumptions don't leak into generic code as Kubernetes arrives;
  - the API conventions of §5 are applied consistently: status codes, the error envelope, pagination, idempotency.
- **Errors:**
  - swallowed (`_ =`, or an empty branch);
  - logged and returned both;
  - wrapped without `%w`;
  - `apperr` mapped inconsistently;
  - a panic in library code;
  - a goroutine with no `recover` where a panic would bring down the master.
- **Context:**
  - `context.Background()` on a request path;
  - SSH, HTTP or Docker calls without a deadline;
  - a context not passed to the database.
- **Concurrency:**
  - goroutines with no way out;
  - a mutex held across I/O;
  - a receiver closing a channel;
  - unbounded buffers;
  - `time.After` in a loop;
  - races that the tests don't exercise.
- **Resources:**
  - bodies, rows and files not closed;
  - `defer` inside a loop;
  - temporary files left behind.
- **Duplication and complexity:** report them only when they've caused a divergence, or will. Examples are the same validation done differently across resources, and a 200-line function on a critical path.
- **Dead code:** unused exports, and features that are half-removed.
- **Configuration (§4, §10):**
  - environment variables read outside the config package;
  - defaults that are unsafe.
- **Observability:**
  - structured log fields and request IDs;
  - health versus readiness.

### tests

- **The coverage map:** read `cover.out` for the paths where a bug costs most: `auth`, `rbac`, `encryption`, `secret`, `redact`, `output`, `runner`, `gateway`, `store` and `protocol`. Report the untested behaviour (this refusal, this error path), not the percentage.
- **Quality:**
  - assertions that can't fail;
  - tests that only check `err == nil`;
  - `time.Sleep` used to synchronize;
  - shared global state;
  - `t.Parallel` with shared fixtures;
  - tests that skip on an environment variable and that no workflow or make target ever sets.
- **Negative paths:** malformed input, boundaries, refusals, and the errors of dependencies.
- **Fuzzing:** parsers without a fuzz target, such as the protocol, docs Markdown, `imageref`, versions and YAML.
- **The authorization matrix:**
  - `foreign` or `global` exemptions that are wrong;
  - fixtures whose allowed call never exercises the real path.
- **End to end:**
  - each `coverage.yaml` exclusion's reason still holds;
  - areas that check exit codes but not effects;
  - DESIGN §12's claims about the suite are true.
- **Integration:** features tested only per unit, where their bug class lives in the seam between them.

### docs

- **DESIGN.md against the code:**
  - §3's packages against `internal/`;
  - §5.1's endpoints against `api/openapi.json`;
  - §7.1's catalog against the code's;
  - §8.1's tables against the migrations;
  - §9's messages against `protocol/`;
  - §10's variables against the config;
  - §12's numbers (areas, VMs) against `test/e2e`.
- **The served docs (`docs/site/`):**
  - every resource has its page, with both tabs, Web UI and labctl;
  - each `labctl` command and flag shown exists (check `bin/labctl … --help`);
  - `nav.yaml` covers every page;
  - operators find every environment variable.
- **Contributor docs (`CONTRIBUTING.md`, `dev/README.md`, `README.md`):** make targets, paths and commands that no longer exist or work, and statements that contradict each other.
- **In the code:**
  - comments that describe old behaviour;
  - exported identifiers in `protocol` and `internal/platform` whose purpose isn't obvious and that have no doc comment;
  - packages without a package comment.
- **labctl's help:** commands without a description or an example.

### pipeline

- **Workflows (`ci.yml`, `e2e.yml`, `release.yml`):**
  - `permissions:` least privilege, per job;
  - `${{ github.event.* }}` or other untrusted values interpolated into `run:`;
  - actions pinned by SHA, and Dependabot updating them;
  - job timeouts, and concurrency for two tags at once;
  - cache keys that are correct;
  - artifact retention.
- **Release flow:**
  - nothing is pushed unless CI and e2e passed (check the `needs:` graph);
  - what a release that fails halfway leaves behind;
  - the logic that moves `latest` and the `X.Y` tags, and how pre-releases are handled;
  - the way back to an earlier version;
  - reproducible builds (`-trimpath`, the build time, buildinfo);
  - SBOM, provenance and signing: recommended, not required.
- **Cost and speed:** multi-arch builds through QEMU, cold module and build caches, and where the release's minutes go.
- **The gating model:** nothing runs before a tag, and there's no branch protection (E2E-03, a settled decision). Assess what it lets through, such as a merge without `make check`, and give the cheapest mitigations. This goes under "Decisions for a human", not into a work package.
- **Portability to Forgejo Actions** (the planned move off GitHub): list what's GitHub-only, such as GHCR, reusable workflows, `GITHUB_TOKEN` scopes, marketplace actions and `gh`, and what each needs. This is input for the migration ticket, so link it if it exists, and don't duplicate it.
- **`Makefile` and `build/`:**
  - tool pins;
  - targets that need the network;
  - `build/version.sh` in a shallow clone and with no tags.
- **Dockerfiles:**
  - base images pinned by digest;
  - a non-root user;
  - minimal capabilities;
  - no secrets in layers;
  - `.dockerignore`.
- **`deploy/`:** compose security against §6.7, and secrets passed as files.
- **Dependabot:** its scope (gomod, actions, docker) and its grouping.

## Issue template

````markdown
> Review of `main` at [`<SHORT>`](<commit URL>) on <date>, by <harness and model>. Read-only. **<N> findings** (<C> critical, <H> high, <M> medium, <L> low) in **<K> work packages**. <R> candidate findings were refuted in verification and aren't listed.

## How agents work on this

1. **Pick:** take the first unchecked work package below whose **Depends on** are done. Comment `Taking REV-NN` here first, and skip a package that someone took in the last 24 hours.
2. **Re-check:** read the package's comment (linked), then re-check each finding at current `main`, since code moves. If a finding no longer holds, say why in a comment, and tick it with `(obsolete)`.
3. **One PR per package,** as CONTRIBUTING.md says:
   - branch `rev-NN-<slug>`;
   - title `REV-NN: <title>`;
   - body `Part of #<this issue> (REV-NN)`, with the PR template's definition of done.

   The PR that ticks the last box says `Closes #<this issue>`.
4. **Before you merge,** run what CONTRIBUTING.md asks: `make check`, `make smoke` where it applies, and the e2e areas you touched. Nothing runs on GitHub until a tag.
5. **After the merge,** tick your box here, with the PR number. Re-read the body right before you edit it, and change only your line.
6. **Never** take an item under "Decisions for a human".

## Work packages

- [ ] **REV-01** · critical · S · area:master — <title> — [details](<comment URL>)
- [ ] **REV-02** · high · M · area:ci — <title> — [details](<comment URL>) · depends on REV-01

## Summary

| Dimension | Critical | High | Medium | Low |
| --- | --- | --- | --- | --- |
| Security | | | | |
| SQL and data | | | | |
| Design and code | | | | |
| Tests | | | | |
| Docs | | | | |
| Pipeline | | | | |

<Three to six sentences: the biggest risks, the patterns behind several findings, and what's in good shape and should stay that way.>

## Decisions for a human

- **<Topic>:** <what the evidence shows, with links>. Options: <a>, <b>. Recommendation: <one>.

## Already tracked

- <finding, in a line> → #<issue>

## What ran

| Check | Result |
| --- | --- |
| `make build vet lint generate-check actionlint e2e-coverage` | |
| `go test -race` with coverage | <pass or fail>; <total>%; lowest on critical paths: … |
| `make compose-check` | |
| `make vuln` | |

**Not run:** `make e2e`, `make smoke`, `make test-isolation` and `make fuzz`: they take long and need Docker.

## Not reviewed

<Paths or dimensions left out, and why.>
````

## Work package template

````markdown
## REV-NN: <title>

**<severity>** · size:<S|M> · <area labels> · <type:…> · <security-sensitive, if so>

- **Found in:** `main` at `<SHORT>`, on <date>
- **Depends on:** <REV-NN, or none>
- **Files:** `<path>`, `<path>`

### What happens

#### REV-NN.1 · <severity> · <dimension> · <confidence> · [`<path>:<lines>`](<permalink>)

```go
<evidence>
```

- **Scenario:** <inputs or state, then the wrong outcome>
- **Breaks:** <DESIGN §…, DoD item, CWE-…>
- **Fix:** <the smallest change, in the design's terms>

<repeat for each finding>

### Goal

<one paragraph: the state after the PR>

### Requirements

1. <the change>
2. **Tests:** <the failing test to add first, with authz fixtures, e2e steps and `coverage.yaml` lines where behaviour changes>
3. **Docs:** <DESIGN §… for a decision, and `docs/site/…` for anything users see, or "none">

### Out of scope

<what a tempted agent shouldn't touch, with the REV-NN that does>

### Acceptance criteria

- [ ] <observable outcome, one per finding>
- [ ] `make check` passes

### How to verify

```sh
go test -race -count=1 -run '<TestName>' ./<package>/
make check
```
````
