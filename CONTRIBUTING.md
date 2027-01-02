# Contributing

Thanks for helping with mylab. Everyone who takes part follows the [code of conduct](CODE_OF_CONDUCT.md). A vulnerability is reported privately, as [`SECURITY.md`](SECURITY.md) says, never in an issue or a pull request.

## Workflow

- **Talk about a big change first.** Report a bug or ask for a feature in the [issues](https://github.com/analitika-tech/mylab/issues), and agree on the approach there before you write much code.
- **Every change has an issue,** a small fix too: one without an issue gets one first.
- **Name the branch `{type}/{issue_number}-{short-description}`,** such as `bug/22-cluster-groups-collapsed` or `feature/9-gitlab-runners`. The type is the issue's label `bug`, `feature` or `docs`; its other labels, such as `area:e2e`, don't count.
- **One change per pull request,** from a branch of your fork to `main`. Its title says what's true once it's merged, such as `labctl: stack apply --deploy saves nothing when the deploy is refused`, and its description why, with a link to its issue. Fill in the template's checklist.
- **Sign off every commit** (`git commit -s`): your contribution comes in under the AGPL-3.0, as the [DCO](#sign-off-your-commits-dco) says.
- **Design changes update [`docs/DESIGN.md`](docs/DESIGN.md) in the same pull request.** That includes what the pull request decides: the packages it adds go in §3, tables in §8.1, internal seams in §11.
- **A pull request runs the checks** (lint, test, authz, generate, compose, installer, vuln, public, and dco for the sign-offs) **and the end-to-end areas that it affects** ([below](#what-a-pull-request-runs-of-the-suite)) on the project's runners, an outside contributor's once a maintainer has approved the run. A push to `main` runs nothing. A release tag runs the checks again, the image's isolation test and the whole end-to-end suite, and the suite runs every night too ([CI](#ci)). An image to try out, of any branch, tag or commit, is built by hand by a maintainer, without the tests, and is never a release ([below](#an-image-without-the-tests)).
- **The whole suites run on the runners only, never on a laptop** (DEV-01): the whole unit suite with `-race`, the authorization matrix and lint of everything for each pull request and at a release, and the whole end-to-end suite every night and at a release. Nobody runs `make test`, `make authz`, `make lint`, `make e2e` or `go test ./...` locally, agents included. Before you push, run `make check`, which checks only what your branch changes, the end-to-end areas that your change touches on the live lab (`make lab-test AREAS=…`), and `make smoke` for a change that it covers ([Running the checks](#running-the-checks), [`dev/README.md`](dev/README.md#working-in-the-live-lab)). Then watch the pull request's run, and fix what it finds with another commit.
- **A feature brings its end-to-end tests** ([below](#end-to-end-tests)).

## Sign off your commits (DCO)

mylab is under the [GNU AGPL v3](LICENSE), and so is every contribution: by sending one, you license it under the AGPL-3.0, and you keep your copyright. There's no contributor licence agreement. Instead, every commit of a pull request carries a `Signed-off-by:` line with your name and the commit's author's email address, which `git commit -s` adds:

```text
Signed-off-by: Ada Lovelace <ada@example.com>
```

With it, you certify the [Developer Certificate of Origin 1.1](https://developercertificate.org/): that you wrote the change, or otherwise have the right to submit it under the project's licence, and that you understand that it and your sign-off are public and kept for good.

CI's `dco` job checks every commit of a pull request but merges, with [`.github/scripts/check-dco.sh`](.github/scripts/check-dco.sh). To check your branch before you push, give it the branch that your pull request goes to, such as `upstream/main`. To sign off the commits that lack it, rebase onto that branch with `--signoff`, then push with `--force-with-lease`:

```sh
.github/scripts/check-dco.sh upstream/main
git rebase --signoff upstream/main
```

## Definition of done

From DESIGN §12. A change is done when:

- `make check` passes locally: the build; vet, lint and the unit tests of the packages that the branch changes; generated code current; compose files and workflows valid; the end-to-end list complete; the installer's tests. The pull request's CI run passes: the whole unit suite with `-race`, the authorization matrix, lint of everything, generate, compose, installer, vuln, public and dco, and the end-to-end areas that the change affects, which `checks-passed` sums up.
- Every new endpoint declares `x-permission` and appears in `api/openapi.json`.
- Every new endpoint has a fixture in the authorization matrix: see [below](#the-authorization-matrix).
- Security-relevant actions write audit events.
- No secret value appears in responses, logs or output. Decrypted values are held as a secret value (`internal/platform/secret`).
- Queries on project data filter by the project, and every new reference has an explicit delete behavior (DESIGN §8).
- The PR records what it decided (tables, packages, internal seams) in `docs/DESIGN.md` §3, §8.1 or §11, in the same PR.
- `docs/DESIGN.md` is updated in the same PR when the design changes.
- A change to the web UI's design system updates [`docs/GUIDE.md`](docs/GUIDE.md) and `/styleguide` in the same PR.
- **A change that users or operators see updates the [served docs](#the-served-docs)** in the same PR: the reference page of each resource that it adds or changes, with both tabs, Web UI and labctl, and the guides that describe what it changes. A new resource gets its page, in `nav.yaml`'s section that matches the web UI's side navigation.
- **A permission that a seeded role gains reaches upgraded installs:** seeding creates the seeded roles once, so the PR that adds a permission to `viewer`, `operator`, `maintainer` or `project-creator`, in `internal/master/rbac/roles.go` or through the catalog, as the maintainer's "every project permission" does, adds a migration that gives it to the existing seeded role while it still holds the permission's counterpart, as `00033_seeded_role_permissions.sql` does, and lists it in `grantedByMigration` (`internal/master/rbac/seeded_test.go`). The tests fail until it does (RBAC-08, DESIGN §7.2).
- **Every feature brings its end-to-end tests:** the PR adds its steps to `test/e2e/`, through `labctl`: its resources' whole life (create, list, get, update and delete), its actions, what each role may and may not do, with `permissions.yaml` and `roles.yaml` updated for a new permission or a changed role, and its lines in `coverage.yaml`. A PR without them isn't done. `make e2e-coverage`, in `make check`, catches a missing line; the release catches a line whose test didn't run. [End-to-end tests](#end-to-end-tests) says how.

## End-to-end tests

The end-to-end suite, [`test/e2e/`](test/e2e), starts a fresh deployment of the platform image, as production runs it, with a mail server, a registry and six VMs, and drives it through the `labctl` that its master serves, as users do (DESIGN §12). `make e2e` runs it, and every release tag does, before the image is built. [`dev/README.md`](dev/README.md#the-end-to-end-suite) says what it needs, and where its recording goes.

**A feature's tests** go in the area of the scenario that its resources belong to, a function of `test/e2e/area*_test.go`, or in a new area, in the list in `e2e_test.go`, before the clean-up, and with its line in [`test/e2e/areas.yaml`](#what-a-pull-request-runs-of-the-suite). They run its commands with `labctl` in the client, as the users of `invitees`, and check the exit codes, the fields of `-o json` and, for a refusal, the API's error code, exactly. The harness calls the API only for what a person does in a browser, and reads the cluster with `docker` in the VMs, only to read. Nothing is random but the secrets that the suite makes, and waiting polls for a stated condition with a deadline: never a fixed sleep, and no retries around a check.

**To run only them**, on the live lab ([`dev/README.md`](dev/README.md#working-in-the-live-lab)), whose seed stands in for the setup areas, 1 to 14, so that a feature area runs alone, from the snapshot each time. An area that reads what other feature areas leave runs with them, as area 18 does with 15 and 26, and area 51 with 26:

```sh
make lab-use DIR=$PWD           # the lab follows your worktree
make lab-test AREAS='(41|42)'   # areas 41 and 42, each alone, after make lab-reset
```

An area that needs the production deployment, such as the setup areas, 20 to 24 or 50, runs in the suite's own environment instead:

```sh
make e2e-up                     # builds mylab-platform:e2e, starts the environment
make e2e-run E2E_RUN=15         # area 15, which continues from what the earlier ones left
make e2e-run E2E_RUN='0[1-9]'   # areas 1 to 9
make e2e-down                   # removes it, volumes included
```

An area continues from the state that the earlier ones left in the environment, and in `test/e2e/.work/state.json`: run the areas before it first, and `make e2e-down e2e-up` to start over. Run only the areas that your change touches, never the whole suite on a laptop: the whole suite runs every night on `main`'s head, and at a release (DEV-01).

**The lists:**

- **`test/e2e/coverage.yaml`** has a line for every `labctl` command and every API operation. A new one fails `make e2e-coverage`, which prints the line to add, as `todo`. Replace `todo` with the area that tests it: `{step: NN-area}` for a command, which must run there and exit as the area expects; and for an operation, `{method, path, step, status}`, with the status that Caddy's access log must show for it. What can't run in the environment is `{excluded: <reason>}`, which the PR lists. The suite's last area fails while any line is `todo`.
- **`test/e2e/testdata/permissions.yaml`** maps every permission of the catalog to one action that needs it, which the permission matrix (area 18) runs as every role. A new permission needs its action: read-only, reversible, or on a throwaway that its `setup` creates.
- **`test/e2e/testdata/roles.yaml`** holds DESIGN §7.2's roles and their permissions, written by hand: a role that gains or loses a permission changes it, in the same PR. Never derive either file from what a master answers.

## The served docs

The docs that every instance serves, at `/docs` and through the API, are in [`docs/site/`](docs/site) (DOC-01, DESIGN §4). The master embeds them, so the docs of a release are what its tag has: fix them before tagging. The images of later minor lines carry them too, as the tag has them, as long as that release is the newest patch of its line ([Releasing](#releasing)). `docs/DESIGN.md`, `docs/GUIDE.md` and `dev/README.md` are for contributors, and aren't served.

**To add a page:**

1. Write it in Markdown, as `docs/site/<section>/<name>.md`: lowercase letters, digits and hyphens make a page's path, which its URL takes, `/docs/current/<section>/<name>`. It reads as it does on GitHub: CommonMark, with GitHub's tables, strikethrough, autolinks and task lists. `search.md`, and anything below `files/`, can't be pages: the web UI's routes take them.
2. Give it a title: front matter at its top, between lines of `---`, with `title` and an optional `description`, one or two sentences, 200 characters at most, that the page and agents show; or a `#` heading at its top, then its only one. Sections are `##` headings and below.
3. List it in [`docs/site/nav.yaml`](docs/site/nav.yaml), once, in its section, where it goes in the order. A page with children has `path:` and `pages:`, three levels at most.
4. **Links** to other pages are relative paths to their `.md` files, `../guides/deploy-a-stack.md#deploy` with a heading's id as GitHub makes it, so they work on GitHub too. Links out of the docs are `http`, `https` or `mailto`, and links into the app are paths, such as `/cli`.
5. **Images** go in `docs/site/images/`, PNG, WebP or SVG without scripts, and pages show them with relative paths, `![What it shows](../images/flow.svg)`.
6. **Notices** are GitHub's alerts: `> [!NOTE]`, `> [!TIP]`, `> [!IMPORTANT]`, `> [!WARNING]` or `> [!CAUTION]` on a line of their own, then the text, quoted.
7. **Tabs** show the ways to do one task, one at a time, as Microsoft Learn's do: a heading whose only content is a link to `#tab/<id>` starts a tab, and the link's text is its label. The tabs that follow each other, at one heading level, make a group, which a line of `---` ends, with a blank line before it: right below a paragraph, `---` makes the paragraph a heading. A heading of the group's level or higher ends it too, and a tab holds no headings. A task's steps in the web UI and with `labctl` are the tabs `ui` and `cli`, labelled "Web UI" and "labctl", in this order, so that a reader's choice holds on every page:

   ````md
   #### [Web UI](#tab/ui)

   1. Open the project's **Servers**, then select **Add server**.

   #### [labctl](#tab/cli)

   ```sh
   labctl server create vm-1 --address 10.0.0.11 --ssh-key lab --ssh-user deploy
   ```

   ---
   ````

8. **Code blocks** name their language, ```` ```sh ````, for highlighting. `%%public_url%%` and `%%version%%` become the instance's URL and version, so a command can be copied as it is; `{{ }}` and `${ }` stay as they are.
9. **Commands to paste** are ```` ```sh ```` blocks, which run as they are when pasted, in bash, zsh and dash (#255):
   - **No `#` comments.** Interactive zsh, macOS's shell, has `interactivecomments` off: it passes a comment's words as arguments, and an apostrophe in one opens a quote that takes the lines after it. Say what a command does in the text before or after its block. `go test ./docs/site/` refuses a comment in a `sh`, `bash`, `shell` or `zsh` block, in these pages and in the README.
   - **What a command prints** is a ```` ```text ```` block of its own, which the check leaves alone.
   - **A command that may ask for something ends its block:** `sudo`, a password, an editor, `labctl` with `--secret` or a file of `-`, and whatever takes the terminal, such as `docker compose exec` and `run` or `labctl exec`. Otherwise it takes the lines pasted after it as its answer: Ubuntu's `sudo`, with `use_pty`, swallows them.
   - **The editor** is `${EDITOR:-nano}`, since a new server has no `EDITOR`.
10. No raw HTML: it isn't rendered, and fails the checks.

**Check it** with `go test ./docs/site/`, which `make check` runs too when a page changes: each problem names its file and line, as the master's log does when a version fails at startup. The dev lab serves them at `localhost:8080/docs`, and through the API ([`dev/README.md`](dev/README.md#the-docs)); air rebuilds the master when a page changes. The test fixtures, `internal/platform/docs/testdata/fixtures/`, show every feature, and `MYLAB_DOCS_FIXTURES=1 make lab-up` serves them.

### What a pull request runs of the suite

CI's `e2e` job runs the areas that the change affects, within 15 minutes, after the setup areas, 1 to 14. [`test/e2e/areas.yaml`](test/e2e/areas.yaml) says which those are, and [`dev/tools/e2e-areas`](dev/tools/e2e-areas) reads it:

| The change | What runs |
| --- | --- |
| docs, unit tests and generated files alone | nothing |
| an area's own test, `test/e2e/areaNN_test.go` | that area |
| a feature's code | the areas that the map names for its path |
| shared code, such as a migration, `go.mod` or the suite's harness, and any file that the map doesn't know | the core: signing in and the workers, which the setup has, stacks (15), and a Kubernetes cluster (25) and its resources (26); and the areas that the change affects directly |
| the alerts' engine alone | its areas, on two runners side by side |

An area runs with those that it needs, such as 18 with 15 and 26. When not all of them fit, the pull request's own tests go first, then 15 and 25, then the others that it affects, the shortest first, and 26 last. What doesn't fit is skipped, and the nightly run and a release's run it.

**What ran, and what was skipped,** is in the summary of the pull request's run, on its page under the Actions tab, or "Details" beside a check, then "Summary": each area with the files that chose it, and each skipped one with the reason. Before you push, `make e2e-affected` prints the same for your branch. Run a skipped area that matters to your change on the live lab.

**To add an area,** besides its line in `e2e_test.go`'s scenario, add it to `areas` in the map: its `seconds`, which a run prints as `NN-name took …`, the areas that it `needs`, and `worker_image: true` when it runs the worker's image in a cluster. Keep its needs few: an area that runs after the setup alone runs on more pull requests.

**To add a path,** add a line to `paths`, above the first that would match it: an expression for the files, and either the `areas`, or `run: none`, `setup` or `shared`. Add `after_setup: true` only when none of the setup areas uses that code: such a change may start from a [snapshot](#what-pull-requests-keep-on-the-runners) of them. The tool's tests, in `make check` when it changes and in CI's `test` job, fail for an area or a Go package that the map lacks.

## Running the checks

**Stage your changes first** (`git add -A`), then run `make check`. It checks what your branch changes against `origin/main`, or the branch that `BASE=` names, and leaves the whole suites to the runners. It runs:

| Target | What it does |
| --- | --- |
| `make build` | builds `bin/mylab-master`, `bin/mylab-worker` and `bin/labctl`, stamped with the version, the commit and the build time. [`build/version.sh`](build/version.sh) computes the version, SemVer, from the release tags in the commit's history, or from [`build/base-version`](build/base-version) when it has none, such as `0.8.0-dev.312` ([DESIGN §3](docs/DESIGN.md#3-repository-layout-and-architecture-rules)); `make -s print-buildinfo` prints it |
| `make vet` | `go vet ./...` |
| `make vet-changed` | `go vet -tags e2e` of the packages that the branch changes. A changed file counts for the package of its directory, or of the nearest directory above it with Go files: a migration for `internal/master/store`, a page of `docs/site` for `docs/site` ([`dev/scripts/changed.sh`](dev/scripts/changed.sh); `dev/scripts/changed.sh list` prints them) |
| `make lint-changed` | golangci-lint, configured in `.golangci.yml`, of those packages; it also enforces the import rules of DESIGN §3 |
| `make test-changed` | `go test -count=1 -timeout 20m` of those packages that have tests, without the race detector and without the authorization matrix |
| `make generate-check` | runs `make generate`, then fails if that changed or created any file |
| `make notice-check` | [`build/notice.sh`](build/notice.sh) `--check`: fails if `NOTICE` isn't what `make notice` writes, the Go modules that the binaries link, on every platform, with their licences, or if one of them is under a licence that isn't on the script's allow list, of licences that AGPL-3.0 code may link. After adding, removing or upgrading a module, run `make notice` and commit `NOTICE`; a module under another licence that's compatible goes on the list, with the reason |
| `make compose-check` | `docker compose -f <file> config -q` for every `compose*.yaml` under `dev/`, and `deploy/check.sh` for `deploy/` and the end-to-end suite's `test/e2e/compose.test.yaml`, so it needs Docker with Compose, and `jq` |
| `make installer-check` | [`test/installer/check.sh`](test/installer/check.sh): shellcheck on `install.sh` and `update.sh`, as a release has them, and their tests in containers of Debian, Ubuntu and Rocky Linux, with a script that stands in for `docker`; `RUN=<regexp>` runs only some of them. It needs Docker, and pulls the systems' images the first time |
| `make actionlint` | actionlint, at the version in the `Makefile`, on the GitHub Actions workflows |
| `make e2e-coverage` | `test/e2e/coverage.yaml` lists exactly `bin/labctl`'s commands and `api/openapi.json`'s operations: the end-to-end suite's list, without its environment |

`make smoke` isn't part of `make check`: it builds the platform image and runs the production deployment's smoke test on it, then the runs that must fail, a master without `CAP_KILL` and one with `no-new-privileges`, which take a few minutes besides the build, and need Docker, `curl`, `jq` and `openssl`. No workflow runs it: run it before you push and merge a change to `deploy/`, the image, the master's startup or `mylab-master ansible`, and before a release tag, since it's the only check of Caddy, the master's capabilities and the Ansible installs (RUN-05). It installs a small collection from Galaxy and a package from PyPI, so it needs internet access.

`make installer-smoke` isn't part of `make check` either: it builds the platform image, and installs it for real with `install.sh` ([`test/installer/smoke.sh`](test/installer/smoke.sh)), in the dev lab's "VM" with Docker Engine, without email and with it, as root and with `sudo`, interrupted, and a second time. Then it installs the previous release, from its published image, and updates it with `update.sh`: with versions that don't start, interrupted, and back with `--rollback`. It needs the release tags: `git fetch --tags` first. `release.yml` does the same on the candidate before it publishes. Run it before you push a change to [`packaging/install/`](packaging/install), [`build/installer.sh`](build/installer.sh) or the files of `deploy/`. It needs Docker with privileged containers, and internet access. What it can't check is a real domain with a certificate that browsers trust: [Releasing](#releasing) has those steps.

`make e2e` isn't part of `make check` either: it runs the whole end-to-end suite ([above](#end-to-end-tests)), which takes about half an hour, and needs Docker with privileged containers. It's the runners': every night, and at a release. `make e2e-affected` prints the areas that a pull request of your branch would run, and why ([above](#what-a-pull-request-runs-of-the-suite)).

**The whole suites are the runners'** (DEV-01). CI's jobs run them for each pull request, and at a release, with their make targets, which nobody runs on a laptop:

| Target | What it does |
| --- | --- |
| `make test` | `go test -race -count=1 -timeout 45m -skip '^TestAuthorizationMatrix$' ./...`: every test but the authorization matrix, with the race detector |
| `make authz` | `go test -count=1 -timeout 45m -run '^TestAuthorizationMatrix$' ./cmd/mylab-master`: the authorization matrix, without the race detector ([below](#the-authorization-matrix)) |
| `make lint` | golangci-lint of everything |
| `make ci` | `lint`, `test`, `authz` and `generate-check` in one go |

**One heavy job at a time.** `make check`, `test-changed`, `lint-changed`, `test`, `authz`, `lint`, `fuzz` and `ci`, the image builds (`image`, `worker-image`, `smoke`, `test-isolation`) and `e2e`, `e2e-up` and `e2e-run` take the machine's heavy lock, `dev/.secrets/locks/heavy` in the shared tree, which every worktree of the repository shares. While another job holds it, they wait, and `heavy: waiting for …` says which job. They run at a lower priority (`nice`), and Go with `GOFLAGS=-p=6`, half of the laptop's cores. A lock whose process is gone is taken over. On the runners, where `CI=true`, they just run. [`dev/scripts/heavy.sh`](dev/scripts/heavy.sh) is the wrapper, for any other heavy command: `dev/scripts/heavy.sh go test ./internal/master/store/`.

`generate-check` compares the working tree with the index, so it can't tell an unstaged edit from a stale generated file. It reports both, and untracked files too.

`make generate` also writes the OpenAPI document, `api/openapi.json`, with `mylab-master openapi`. Run it after adding or changing an API operation, and commit the document. It also generates `internal/labctl/api/operations_gen.go` from the document, the operations that `labctl` calls: commit that too.

**A new operation needs a `labctl` command**, or a reason for having none: `TestEveryOperationHasACommand` fails without either. Most commands are a line in [`internal/labctl/resources.go`](internal/labctl/resources.go), and take their flags from the operation; a reason goes in the test's `withoutCommand`.

`make generate` compiles the web UI's templates too, `internal/web/*.templ`, into the `_templ.go` files beside them. Run it after changing a template, and commit what it generates. While you work on templates, `make web-watch` compiles each one whenever it changes ([`docs/GUIDE.md`](docs/GUIDE.md#changing-the-design-system)).

`make fmt` formats the code with gofmt and goimports, and the web UI's templates with `templ fmt`.

A test that needs a service which `make check` doesn't start is skipped unless its variables are set. `TestMailpit` sends an email through the outbox to a Mailpit, and finds it with Mailpit's API:

```sh
docker run -d --rm --name mailpit-test -p 127.0.0.1:11025:1025 -p 127.0.0.1:18025:8025 axllent/mailpit:v1.34.1
MYLAB_TEST_SMTP_ADDR=127.0.0.1:11025 MYLAB_TEST_MAILPIT_URL=http://127.0.0.1:18025 \
  go test -count=1 -run TestMailpit ./internal/master/mail/
docker stop mailpit-test
```

**The playbook runner's isolation test** isn't part of `make check`, since it needs Docker. `make test-isolation` builds the `isolation-test` target of `build/master.Dockerfile`, the platform image with the test binary in it, and runs it as CI's `isolation` job does: as uid 10001, with only `CAP_CHOWN`, `CAP_KILL`, `CAP_SETGID` and `CAP_SETUID`. Run it after a change to `internal/master/runner`, to the image, or to Ansible's pins. The runner's unit tests are in `make test`. They fake the capabilities, and never drop a privilege or switch uids, so they need neither Docker nor root.

## The authorization matrix

`TestAuthorizationMatrix`, in [`cmd/mylab-master/authz_test.go`](cmd/mylab-master/authz_test.go), calls every operation of the API as each principal of its world: an admin, a project creator, an owner, a maintainer, an operator and a viewer of project A, an outsider, a disabled user and an anonymous caller, and, with their tokens, a worker of each project, a revoked worker, a join token of A and an expired one. The holder of the operation's permission, a user whose only role holds that permission alone, calls it too. It checks each outcome against the operation's `x-permission` (DESIGN §12). `make authz` runs it, and so does CI's `authz` job, both without the race detector (REL-06); `make check` doesn't (DEV-01). The matrix checks each call's outcome, not concurrency, and under `-race`, which instruments every access of the pure-Go SQLite, it took about 30 of the test job's 32 minutes on CI's runners. The handlers' concurrency stays covered by their own packages' tests, which `make test` runs with `-race`, and which skips the matrix. To run it on its own, and see every call with its outcome:

```sh
go test -count=1 -v -run 'TestAuthorizationMatrix|TestFixtureProblems' ./cmd/mylab-master/
```

**Every operation needs a fixture** in `authzFixtures`, under its method and its path as `api/openapi.json` shows them, such as `"DELETE /api/v1/projects/{project_id}/members/{user_id}"`. Without one, the test fails with `missing authz fixture for <METHOD> <path>`, and so does a fixture whose operation is gone. A fixture builds a valid request for each call:

- **An operation with no path parameters, query or body** needs only `{}`.
- **`build`** returns the request: its path parameters, its query and its body. The matrix sets `project_id` to the call's project, A or B. The request must succeed for the callers that `x-permission` admits, so that it's refused only for want of the permission.
- **What a call uses up,** such as a user to remove, an invite to accept or a project to delete, `build` creates anew with the helpers of `authzCall`, such as `user`, `invite` and `clone`: each call is made with its own. Add a helper when the operation needs a resource that none creates.
- **A role that a request grants or revokes** is `alone(<the operation's permission>)`, the role that holds that permission alone. Under the escalation rule (DESIGN §7.3), every caller whom the operation admits may grant it, the holder of the permission included.
- **`status` and `code`** declare an allowed call's outcome when it isn't a 2xx, such as the 409 `setup_closed` of setup, which is closed in the matrix.
- **`foreign`** is for an operation under `/api/v1/projects/{project_id}` whose path names another resource of the project: it returns the path parameters of a resource of project B in place of A's, and the code of the 404 that the call gets under A's path. When that resource belongs to no project, as a user doesn't, `global` says why instead. The test fails when an operation like this has neither.

**Don't write the expected outcomes:** the matrix derives them from `x-permission` and the principals' roles. A call that the matrix expects to be admitted but isn't, or the other way round, is a finding. Check the operation's `x-permission` and the permission that its service checks before you change the fixture.

## CI

The workflows in [`.github/workflows/`](.github/workflows) run on GitHub Actions, on the organization's self-hosted runners (labels `self-hosted`, and `c1` or `c1-light`, [below](#ci)). The nightly run reports its failures in the repository's [issues](https://github.com/analitika-tech/mylab/issues). The maintainers keep the details of their runners and secrets outside this repository.

**What runs when:**

| When | Workflow | Jobs |
| --- | --- | --- |
| a pull request to `main` | [`ci.yml`](.github/workflows/ci.yml) | `lint`, `test`, `authz`, `generate`, `compose`, `installer`, `vuln`, `public` and `dco`; `areas`, which chooses the end-to-end areas that the change affects, and `e2e`, which runs them; and `checks-passed`, which fails unless all of them passed. A new push to the pull request cancels the run of the one before, and removes its environment. An outside contributor's run waits for a maintainer's approval ([For maintainers](#for-maintainers)) |
| a push to `main` | none | nothing: what's merged passed as a pull request |
| a release tag, `v*` | [`release.yml`](.github/workflows/release.yml) | `checks`, `ci.yml`'s jobs on the tagged commit, but the pull request's own, `dco`, `areas` and `e2e`; `build` ([`build.yml`](.github/workflows/build.yml)); `isolation` and `e2e` ([`e2e.yml`](.github/workflows/e2e.yml)) on `build`'s image, and `installer`, which installs it with `install.sh`, and updates the previous release to it with `update.sh`; then `publish`, `release` and `cleanup` ([Releasing](#releasing)) |
| every night, at 04:00 UTC | [`nightly.yml`](.github/workflows/nightly.yml) | `e2e` on `main`'s head: the job builds the linux/amd64 images into the runner's Docker, and pushes and publishes nothing. When a job of the suite fails, `report` opens an issue in the repository, labelled `bug`, `area:e2e` and `type:test`, or comments on the one that's still open ([`.github/scripts/nightly-report.sh`](.github/scripts/nightly-report.sh)), with the job's own token, which its permissions grant `issues: write`. Beside it, `retention` deletes the `dev-*` images of `image.yml` older than 14 days, but the newest 5 of each repository ([`.github/scripts/delete-dev-images.sh`](.github/scripts/delete-dev-images.sh)). It can be started by hand on the Actions page, or with `gh workflow run nightly.yml`, with a regexp of the suite's areas to run only some |
| by hand, on the Actions page | [`image.yml`](.github/workflows/image.yml) | `prepare`, which checks the inputs and finds the commit; `build` ([`build.yml`](.github/workflows/build.yml)), as a release's, into the candidate repositories, under a `dev-*` name; and `summary`, the images by their digests, and how to pull and run them ([below](#an-image-without-the-tests)) |

**A pull request's run** has the workflow's read-only token, and none of the repository's secrets: GitHub gives a run of a fork's pull request none. Nothing that pushes or publishes an image runs on a pull request: `release.yml`, `image.yml` and `nightly.yml` never do, and the images that `e2e` builds stay on its runner. Pushing a branch of this repository starts no workflow by itself. Before you push, run `make check`, and `make smoke` where it applies. No bot opens pull requests: dependencies are bumped by hand ([Tools](#tools)). Each job has a make target that runs the same check; those of `lint`, `test` and `authz` run the whole suites, which are the runners' alone, and `make check` runs their forms for the changed packages (DEV-01):

| Job | What it checks | Locally |
| --- | --- | --- |
| `lint` | golangci-lint, at the version in `.golangci-lint-version` | `make lint` |
| `test` | `go test -race -count=1 ./...` without the authorization matrix, then the fuzz test of the protocol's frame decoding for 60s, in at most 60 minutes | `make test`, `make fuzz` |
| `authz` | the authorization matrix, without the race detector, in at most 60 minutes | `make authz` |
| `generate` | the generated files are current | `make generate-check` |
| `compose` | the compose files are valid | `make compose-check` |
| `installer` | `install.sh` and `update.sh` pass shellcheck, their tests on Debian, Ubuntu and Rocky Linux, and the warning about the missing SMTP credentials has the install page's words | `make installer-check` |
| `vuln` | govulncheck: no known vulnerability that the code reaches, in the standard library or a dependency | `make vuln` |
| `public` | [`build/check-public.sh`](build/check-public.sh): no tracked file names the maintainers' own hosts, internal addresses, VPN or company, outside the repository's own paths, nor a person's email address, nor holds a placeholder that a release mustn't carry. The script's header lists what's allowed, such as Forgejo, which GitOps supports and the dev lab runs, and the addresses reserved for examples | `make public-check` |
| `dco` | on a pull request only: every commit is signed off ([DCO](#sign-off-your-commits-dco)) | `.github/scripts/check-dco.sh upstream/main` |
| `areas` | on a pull request only: the end-to-end areas that the change affects, by [`test/e2e/areas.yaml`](test/e2e/areas.yaml), and whether they take one runner, two or none | `make e2e-affected` |
| `e2e` | on a pull request only, when an area runs: those areas, on the images of the change, within 15 minutes | `make lab-test AREAS=…` |
| `checks-passed` | every job above passed, or had nothing to run: the one check that `main` requires | |
| `build` | the worker builds for linux/amd64 and linux/arm64, the platform image builds, and both print the version they're stamped with; the worker's systemd unit, `packaging/systemd/mylab-worker.service`, passes `systemd-analyze verify` in Debian, with no warning; the image carries the worker binaries and `labctl` of its version, for each platform, which match their `SHA256SUMS`, root's and read-only, and the docs of the earlier releases that `make docs-versions` wrote, each with its `VERSION`, root's and read-only, runs as uid 10001, and has what the playbook runner needs: the binary's file capabilities, the runs dir, the directory of the installed collections, the run users, the pinned ansible-core and pip, the OpenSSH client, and no setuid or setgid program | `make worker-binaries`, `make unit-check`, `make docs-versions`, `make image` |
| `isolation` | the playbook runner's isolation test (DESIGN §6.7): runs execute in the platform image as the master executes them, as uid 10001 with the four capabilities that production gives it and no others, and can't reach the master's data, environment, process or binary, nor another run's workspace, and can read the installed collections and Python packages, but not change them | `make test-isolation` |

**`make ci`** runs the checks of the `lint`, `test`, `authz` and `generate` jobs in one go, under the heavy lock: the whole suites, for the runners. As with `make check`, stage your changes first.

**The runners** have one of two labels. A job goes where its work belongs, so that the small ones never wait for the heavy ones:

| Label | Its jobs |
| --- | --- |
| `c1` | the heavy ones: `lint`, `test`, `authz`, `vuln`, which is short but takes nearly 5 GB of memory, the end-to-end suite, `isolation`, the image builds, and a release's `publish` and `release` |
| `c1-light` | the small ones: `generate`, `compose`, `public`, `dco`, `areas`, `checks-passed`, and the `prepare`, `summary`, `retention`, `report` and `cleanup` of the other workflows |

Those of `c1` are two VMs, 8 cores and 8 GB each, with a disk of at least 40 GB each: the end-to-end suite adds about 16–17 GB to it while it runs, and the kubelets of the suite's k3s nodes evict pods once it's 95% full. What pull requests keep there besides takes more ([below](#what-pull-requests-keep-on-the-runners)). The runners run one job at a time each, on the VM itself, as the runner's user, with the VM's Docker and sudo, and keep Go's module and build caches between jobs, so the workflows cache nothing in GitHub's cache. The end-to-end suite, which mounts its certificates and connects to the ports it publishes, runs on the VM's Docker, as on a developer's machine, and removes what a cancelled run left before it starts. `make unit-check` still copies its files in with `docker cp` rather than bind-mounting them, so that it works with a Docker that doesn't see the workspace. The release's image builds cache their layers in GHCR, a tag for each job, which the nightly run reads too; a pull request's, on the runner.

### What pull requests keep on the runners

The `e2e` job of a pull request leaves two things on its runner, for the next one:

- **The images' build cache,** in a BuildKit builder of its own, `mylab-pr` ([`.github/scripts/pr-builder.sh`](.github/scripts/pr-builder.sh)), which BuildKit keeps under 11 GB, and under less while the disk has fewer than 10 GB free. A build needs about 10 GB of it to be of use to the next one: with less, BuildKit drops Go's whole build cache, and the images take about 4 minutes rather than half a minute or so.
- **A snapshot of the end-to-end environment after its setup areas,** one for each runner ([`test/e2e/snapshot.sh`](test/e2e/snapshot.sh)), about 3 GB: the volume `mylab-e2e-snapshot`, and the images of the same name. A pull request whose change the setup areas don't test starts from it, and its workers and `labctl` are then replaced with the change's own. Its key is a hash of every file that the setup areas may depend on, so that a snapshot of other code is never used, nor one older than 3 days. One is taken only when the time and the disk allow it: 7 GB stay free beside it.

Neither is needed: without them, a job builds and sets up anew, and its log says so. Both fit on a runner that has about 27 GB free without them; with less, one gives way to the other, and a run takes a few minutes more. The nightly and the release runs use neither, and delete them first while fewer than 25 GB are free. The cache and the snapshot are a pull request's work, like all that runs on these VMs, which is why a run of an outside contributor's waits for approval. **To clear them,** on the runner's VM, as the runner's user, while no job runs:

```sh
docker buildx rm mylab-pr
docker volume rm mylab-e2e-snapshot
docker image rm $(docker image ls -q mylab-e2e-snapshot)
```

**Compose files** are checked if they're named `compose*.yaml` and live under `dev/`. [`deploy/check.sh`](deploy/check.sh) checks `deploy/compose.yaml` with `.env.example`, alone and with each of its overrides: that it's valid, and that it mounts no `docker.sock`, sets no `DOCKER_HOST`, publishes no port of the master's, names every image with an explicit version, never `latest`, and doesn't give the master `no-new-privileges`. It checks the end-to-end suite's override, `test/e2e/compose.test.yaml`, the same way, and that it and the smoke test's publish ports on 127.0.0.1 alone. It needs `jq`.

**The worker binaries** are the run's `mylab-worker` artifact, kept for 14 days: `linux/amd64/mylab-worker`, `linux/arm64/mylab-worker`, `SHA256SUMS` and `VERSION`, their version, which is the release's. CI builds only commits: `make require-commit` fails the job if the tree has uncommitted changes, or no history to compute the version from. To check them, download the artifact from the run's page, then:

```sh
unzip mylab-worker.zip -d mylab-worker
cd mylab-worker
sha256sum -c SHA256SUMS        # on macOS: shasum -a 256 -c SHA256SUMS
chmod +x linux/*/mylab-worker  # the artifact's zip loses the executable bit
```

**The platform image** that `build` builds is a candidate, pushed to a candidate repository on GHCR, `ghcr.io/analitika-tech/mylab/platform-candidate`, never to the platform's repository: `isolation` and `e2e` test it, a release's `publish` copies it, by its digest, to the platform's repository once everything has passed, and `cleanup` deletes the candidate at the end of every release run, whatever its outcome. The nightly run pushes no image at all, and `image.yml` only to the candidate repositories, under names that no release takes. So every image in the platform's repository is a release's that passed, the very one that was tested, and an image of a release that failed stays in the registry only while its run lasts.

**The end-to-end suite**, `e2e.yml`, pulls the candidate's amd64 image, and runs `make e2e` on it, in at most 150 minutes. It keeps the master's `/version`, and the image's checksums of the worker binaries and of `labctl`, as the artifact `e2e`, for the release; when the suite fails, its recording, the services' logs and the workers' journals are the artifact `e2e-logs`, kept for 14 days.

### An image without the tests

**Build one to try a change out**, before it's merged or released: a branch's fix on a master of a lab, or `main`'s head between releases. [`image.yml`](.github/workflows/image.yml), started by hand, builds an image of any branch, tag or commit on the runners, with `build.yml`, as a release does, and its checks of the image itself, but none of the tests: neither `ci.yml`'s checks, nor the isolation test, nor the end-to-end suite. Never instead of them: a build that runs isn't one that passed. The maintainers start it on the Actions page, or with `gh workflow run image.yml -f ref=<ref>`, and its `summary` says how to run its image.

**It's never a release:**

- Its images go to the candidate repositories on GHCR, `platform-candidate` and `worker-candidate`, never to the platform's repository or to Docker Hub.
- Their name is `dev-` and the commit's short SHA, such as `dev-06172e5`, or the one given. `latest`, a name that starts with `v`, and a version, `X.Y…`, are refused before anything is built, so a release's candidate, which is tagged with its version, never shares a tag with one, and `release.yml`'s `cleanup` deletes only its own.
- They carry the version that `build/version.sh` gives for the commit: a pre-release between releases, such as `0.8.0-dev.12`, or on a release tag's commit, that release's version.
- The nightly run's `retention` deletes the `dev-*` images older than 14 days, but the newest 5 of each repository, whatever their age. An image under a name of your own stays until someone deletes it, on its package's page.

Its inputs: `ref`, `main` by default; `name`; `platforms`, `linux/amd64,linux/arm64` by default, of which `linux/amd64` can't be left out, since `build.yml` checks that image; and `worker`, whether to build the worker's image too, true by default. The run's `summary` gives the images by their digests, the `docker pull` line, and the `.env` lines that run the platform's with `deploy/compose.yaml`. The worker binaries and `labctl` come with the image, as in a release, and the worker binaries are the run's artifact `mylab-worker` too.

**Locally**, `make image` builds the platform image, `mylab-platform:dev`, without tests, for the machine's own platform alone, as `make e2e`'s build does, under the heavy lock, with the docs of the earlier releases that `make docs-versions` takes from your clone's tags: `git fetch --tags` first.

## Releasing

A release is a SemVer tag, `vX.Y.Z`, on a commit of `main`, whose version the binaries carry, without the `v`. A pre-release, such as `v0.2.0-rc.1`, is a release too, which never moves `X.Y`. Name pre-releases `-rc.N`, with the number: SemVer then orders them after the builds before them, `-dev.N` and `-rc.1.dev.N`. It would order `-alpha.N` and `-beta.N` before `-dev.N`.

Releases are cut by hand: a maintainer runs `make smoke` on the commit, which no workflow runs, and is the only check of Caddy, the master's capabilities and the Ansible installs (RUN-05), then pushes the tag, which runs [`release.yml`](.github/workflows/release.yml):

```sh
git tag -a v0.1.0-rc.1 -m 'mylab 0.1.0-rc.1' origin/main
git push origin v0.1.0-rc.1
```

1. **The gate:** `checks` runs `ci.yml`'s checks on the tagged commit, which may be any of `main`'s: a push to `main` runs none. Meanwhile `build` builds the candidate, `isolation` and `e2e` test it, and `installer` installs it with `install.sh`, and updates the previous release to it; the suite keeps the master's `/version` as `version.json`. Nothing is published unless all of them pass: a tag that isn't SemVer, or isn't on `main`, publishes nothing either.
2. **The image:** `publish` copies the candidate to the platform's repository on GHCR, `ghcr.io/analitika-tech/mylab/platform`, for linux/amd64 and linux/arm64, with an SBOM and provenance, tagged `X.Y.Z`. A stable release also moves `X.Y`, when it's the newest of its line. A release moves `latest` when it's the newest release on `main` by SemVer, pre-releases included, so a tag of an older line doesn't move it back. When the repository variable `DOCKERHUB_REPOSITORY` names a Docker Hub repository, and the secrets `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` are set, every release goes there too, with the same digest, tagged `X.Y.Z`; a stable release also `X.Y` as above, and `latest` when it's the newest stable release, so a pre-release moves neither (REL-10). `publish` then checks that Docker Hub serves each of its tags without a login. Without the variables or the secrets, `prepare`'s notice says that the release goes to GHCR alone.
   **The worker's image** (K8S-11), the Dockerfile's target `worker`, which `build` builds from the same build stage, so that its binary is the one that the platform image serves, and pushes as a candidate to `worker-candidate`: `build` checks it (its binary, its version, its non-root user and entrypoint, no shell), `e2e` runs it in the customer's cluster of area 27, and `publish` copies it, by its digest, to the worker's repository, `ghcr.io/analitika-tech/mylab/worker`, with the platform's tags, and to the Docker Hub repository that `DOCKERHUB_WORKER_REPOSITORY` names, with the platform's Docker Hub tags. It needs a repository of its own there, since a master tags the repository that `MYLAB_WORKER_IMAGE` names with its version. A master names it, tagged with its own worker version, for `labctl cluster connect` (`MYLAB_WORKER_IMAGE`), and `cleanup` deletes its candidate too.
3. **The release** on GitHub, with the image's digest, the commits since the previous release, and the assets `mylab-worker-linux-amd64`, `mylab-worker-linux-arm64`, `labctl-<os>-<arch>` for Linux, macOS (`darwin`) and Windows (`.exe`) on amd64 and arm64, `install.sh`, `update.sh` and `mylab-deploy.tar.gz`, `SHA256SUMS` and `version.json`. The worker binaries and `labctl` are copied out of the pushed image, and are those that its master serves. When `min_worker_version` differs from the previous release's, the notes say that every project needs `worker-install` again. The job creates it as a draft, and publishes it once every asset is there; the newest stable release on `main` is GitHub's latest.

**The installer and the update:** `install.sh` is what the README and [the install page](docs/site/operations/install.md) have people run, from `releases/latest/download/`, `update.sh` is [the upgrade page](docs/site/operations/upgrade.md)'s, and `mylab-deploy.tar.gz` has the files of `deploy/` that they download. [`build/installer.sh`](build/installer.sh) makes them: it puts [`packaging/install/`](packaging/install)'s parts into one file for each script, with the release's version, and the archive's address and SHA-256, so each script goes to its own release. `update.sh` also gets the SHA-256 of every version that `deploy/`'s files have had, by which it tells an edited file, and the minimum worker version, so this needs git's whole history and the release tags. A file that `deploy/` gains goes into `build/installer.sh`'s list. `make installer` writes them to `dist/installer/`.

After a release, install it once on an empty server with a real domain, since no test has one: run the README's command, and check that it says `https://<domain> works`, that the setup link opens without a warning in the browser, and that the admin is created with the token. Then update an installation of the previous release, with a real domain, with the upgrade page's command.

**The docs of the earlier releases** (REL-04): the image carries, beside its own docs, the newest patch of each earlier minor line's, from the release tags, which the docs' version switcher and `labctl docs --version` show. `make docs-versions` writes them into `dist/docs/<X.Y>/`, each with its `VERSION`, before every image's build (`build.yml` and `e2e.yml` run it, with the whole history), and the image has them in `/usr/share/mylab/docs/`. Pre-releases aren't carried, so a release's docs are those of its stable tag, as that tag has them, for good: fix the docs before tagging, since a patch release is the only way to change them afterwards. `make smoke` checks that the master lists them after its own, and reads a page of each.

There are no build attestations: BuildKit attaches an SBOM and provenance to the image instead.

**The repository's secrets and variables** are the maintainers', in the repository's settings, never in the repository. GHCR and the release use the jobs' own `GITHUB_TOKEN`; `release.yml`'s and `nightly.yml`'s headers name what else they expect.

**When a run fails** in the gate, nothing is published: fix the cause on `main`, and tag the fix with the next version, such as `v0.1.0-rc.2`. When only the release job failed, after the image was pushed, re-run the failed jobs: the image's tags already name the release's image. A draft release that the job created before it failed must be deleted first. A re-run runs the tagged commit's `release.yml`, though: when the fix is in the workflow itself, as for `v0.1.1-rc.2`, whose release job couldn't copy the binaries out of the image, fix it on `main` and tag the next version.

[Installing and upgrading](docs/site/operations/install.md), in the served docs, installs and upgrades a release.

## For maintainers

- **Approve a pull request's run only after reading it.** The repository's setting "Require approval for all external contributors" (Settings, Actions, General) holds every run of an outside contributor's pull request until a maintainer approves it, on the pull request's page. The run executes the pull request's code on the runners, which keep their state between jobs, with Docker and sudo: read the diff first, and above all what it changes in `.github/`, the `Makefile`, `build/`, `dev/`, the scripts and the tests. A new push to the pull request needs a new approval.
- **`main` requires one check, `checks-passed`** (Settings, Rules, Rulesets, "Protect main", "Require status checks to pass"), of GitHub Actions, with "Require branches to be up to date before merging": since a push to `main` runs nothing, a pull request must have passed on the `main` that it goes into. `checks-passed` always reports, also when no end-to-end area runs, so never require `e2e` or another job by its name. A new job of `ci.yml` goes into its `needs`.
- **Merge with "Rebase and merge",** so that `main` stays linear and each commit keeps its author and its sign-off. Your own commits, pushed to `main` or in a pull request, are signed off too.
- **The code of conduct's contact address** is support@analitika.tech, which `build/check-public.sh` allows by name. `make public-check`, part of `make check`, and CI's `public` job still refuse the code of conduct's placeholder, should it come back.
- **Private vulnerability reporting,** which [`SECURITY.md`](SECURITY.md) names as the way to report, can only be turned on once the repository is public (Settings, Code security).
- **A report from the nightly run** is an issue labelled `bug`, `area:e2e` and `type:test` ([CI](#ci)): fix the cause on `main`, or file the flake, and close it.

## Tools

- **Go:** `go.mod` pins the toolchain with its `toolchain` line. Go 1.21 or later downloads that toolchain by itself, as long as `GOTOOLCHAIN` isn't set to `local`. The golang image in `build/master.Dockerfile` must have the same Go version, and the image build fails if it doesn't: change both together.
- **golangci-lint:** pinned in `.golangci-lint-version`, which CI reads too. `make lint` builds that version into `bin/` the first time it runs. To upgrade, change the file.
- **govulncheck:** pinned by `GOVULNCHECK_VERSION` in the `Makefile`. `make vuln` builds that version into `bin/` the first time it runs. To upgrade, change the variable.
- **actionlint:** pinned by `ACTIONLINT_VERSION` in the `Makefile`. `make actionlint`, in `make check`, builds that version into `bin/` the first time it runs, and checks the workflows, with [`.github/actionlint.yaml`](.github/actionlint.yaml), which names the self-hosted runners' labels. To upgrade, change the variable.
- **go-licenses:** pinned by `GO_LICENSES_VERSION` in the `Makefile`. `make notice` and `make notice-check` build that version into `bin/` the first time they run. To upgrade, change the variable, and commit the `NOTICE` that `make notice` writes, if it changes.
- **sqlc:** pinned by `SQLC_VERSION` in the `Makefile`. `make generate` builds that version into `bin/` the first time it runs, and generates the query code in `internal/master/store/queries` as `sqlc.yaml` says. Run it after changing a query or a migration, and commit what it generates. To upgrade, change the variable and commit the regenerated code.
- **templ:** the version of `github.com/a-h/templ` that `go.mod` requires, since the code it generates calls that module. `make generate`, `make fmt` and `make web-watch` build it into `bin/` the first time they run. The generated files name the version, so a change that upgrades the module fails `generate-check` until it commits the code that `make generate` regenerates.
- **The web UI's vendored files:** Tailwind's browser build, the IBM Plex fonts, Carbon's icons, htmx and its SSE extension, and CodeMirror's packages, each pinned by its version and its integrity in `internal/web/vendor.sh` (DESIGN §13), and esbuild, which bundles CodeMirror, pinned by its module version. CI never downloads them. To upgrade one, change both: the version, and the integrity that `npm view <package>@<version> dist.integrity` prints. Then run `make web-vendor`, commit what it changes, and check `/styleguide` in both themes.
- **Actions and base images:** the workflows pin each action to a commit SHA, with the version in a comment. The Dockerfiles in `build/`, `dev/` and `test/e2e/`, `dev/compose.yaml` and `test/e2e/compose.test.yaml` pin each image by digest. Nothing checks them, or the Go modules, for updates, and no bot such as Dependabot opens pull requests: bump them by hand, to releases at least 7 days old. Security updates don't wait. Update the golang and debian images in `build/` and `dev/` together.
- **Ansible:** the platform image installs ansible-core into a venv from `build/ansible/requirements.txt`, which pins it and every dependency with the hashes of their files, and the collections from `build/ansible/requirements.yml`, each pinned to an exact version. An installation's operator adds others with `mylab-master ansible` (RUN-05, [Ansible collections and Python packages](docs/site/operations/ansible.md)), so a provider's collection doesn't belong in the image. pip is pinned too, since that command uses it, and `mylab-ansible.pth` makes the venv find what it installs. Both follow the 7-day rule, unless a security fix needs a newer release. The image installs wheels only, so a new version needs wheels for Python 3.13 on x86_64 and aarch64.
  - To update the Python packages, edit `requirements.in`, then regenerate `requirements.txt` with the Python of the image's Debian. pip-compile keeps the versions that `requirements.txt` already has while they still fit; `--upgrade-package <name>` bumps one. `--allow-unsafe` lets it pin pip.

    ```sh
    docker run --rm -v "$PWD/build/ansible:/w" -w /w debian:trixie-slim sh -c 'apt-get update -q && apt-get install -qy python3-venv &&
      python3 -m venv /v && /v/bin/pip install -q pip-tools && /v/bin/pip-compile --allow-unsafe --generate-hashes --strip-extras requirements.in'
    ```

  - Bump the collections by hand, each to a release on [Galaxy](https://galaxy.ansible.com/) that's at least 7 days old, and pin any collection that a new version starts to depend on. ansible-galaxy checks every download against the sha256 that Galaxy lists, so the version is the whole pin.
  - A base image with another minor version of Python leaves every installation without its Python packages until its operator runs `ansible sync`: say so in the release notes, and change the `python3.13` of the isolation test.
  - Then check the image with `make image test-isolation smoke`. The dev lab's master installs the same files into the same venv, and `make lab-up` rebuilds it.
- **The dev lab** ([`dev/README.md`](dev/README.md)) has pins of its own. Bump them by hand, then check them with `make lab-down lab-up lab-seed-data`, which runs the built-in playbook `swarm-cluster`, as [`dev/README.md`](dev/README.md) shows:
  - air, by its version in `dev/master.Dockerfile`;
  - Docker Engine's major version in the VMs, in `dev/vm/docker.pref`. Within it, the VM image gets the latest release whenever its layers are rebuilt, for example after the debian image is updated;
  - Docker's apt key, by its checksum in `dev/vm.Dockerfile`. If Docker replaces the key, the build fails. Check the new key's fingerprint against [Docker's instructions](https://docs.docker.com/engine/install/debian/) before you change the checksum;
  - the images that the scripts use, by tag and digest: httpd, which hashes the registry password, in `dev/scripts/lab-secrets.sh`, and traefik/whoami and busybox in `dev/scripts/lab-seed.sh`.
