<!--
Thanks for the pull request. Its title says what's true once it's merged, such as
"labctl: stack apply --deploy saves nothing when the deploy is refused".
Every commit needs a Signed-off-by: line (git commit -s): CONTRIBUTING.md says why.
-->

## What this changes, and why

<!-- The problem, and how this solves it. Link the issue it comes from, if there is one. -->

## How you checked it

<!-- The commands you ran and what they showed, the areas of make lab-test, the pages of the web UI. -->

## Checklist

<!-- From CONTRIBUTING.md's definition of done. Tick what doesn't apply, and add "(n/a)". -->

- [ ] Every commit is signed off (`git commit -s`), for the DCO, and the change is yours to contribute under the AGPL-3.0.
- [ ] `make check` passes locally.
- [ ] A new feature brings its end-to-end tests in `test/e2e/`, through `labctl`, and its areas pass with `make lab-test AREAS=…`.
- [ ] A new endpoint declares `x-permission`, is in `api/openapi.json`, has a fixture in the authorization matrix, and has a `labctl` command.
- [ ] Security-relevant actions write audit events, and no secret value appears in responses, logs or output.
- [ ] What users or operators see is in the served docs, `docs/site/`, with both tabs, Web UI and labctl.
- [ ] `docs/DESIGN.md` says what this decided: the packages, tables and seams that it adds or changes.
- [ ] A change to `deploy/`, the image or the master's startup passes `make smoke`.
