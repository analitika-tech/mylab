<!-- One ticket per PR. Title it after the ticket: "FND-01: Repository skeleton, layout and tooling". -->

Closes #

## What this does

## How to verify

## Definition of done

<!-- From DESIGN §12. Tick an item that doesn't apply and add "(n/a)". -->

- [ ] `make check` passes locally: the build; vet, lint and the unit tests of the packages that the branch changes; generated code current; compose files and workflows valid; the end-to-end list complete. `main`'s CI run, after the push, runs the whole suites, which never run on a laptop (DEV-01).
- [ ] Every new endpoint declares `x-permission` and appears in `api/openapi.json`.
- [ ] Every new endpoint has a fixture in the authorization matrix, `authzFixtures` in `cmd/mylab-master/authz_test.go`, as CONTRIBUTING.md says, and the matrix passes.
- [ ] Security-relevant actions write audit events.
- [ ] No secret value appears in responses, logs or output. Decrypted values are held as a secret value.
- [ ] Queries on project data filter by the project, and every new reference has an explicit delete behavior (DESIGN §8).
- [ ] What this PR decided (tables, packages, internal seams) is recorded in `docs/DESIGN.md` §3, §8.1 or §11.
- [ ] `docs/DESIGN.md` is updated if the design changed.
- [ ] Every feature brings its end-to-end tests, through `labctl`, in `test/e2e/`: its resources' whole life (create, list, get, update and delete), its actions, what each role may and may not do, with `permissions.yaml` and `roles.yaml` updated for a new permission or a changed role, and its lines in `coverage.yaml`. Its areas pass with `make lab-test AREAS=…` on the live lab, or `make e2e-run` for those that need the production deployment (n/a for a PR that changes no behavior).
- [ ] `make smoke` passes, if this changes `deploy/`, the image, the master's startup or `mylab-master ansible` (no workflow runs it).
- [ ] If this changes the worker so that an older worker no longer works with this master, `gateway.MinWorkerVersion` is raised to the next release's lowest version, `X.Y.Z-0`, which its pre-releases meet (n/a otherwise).
