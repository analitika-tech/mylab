# Security policy

## Reporting a vulnerability

Please don't report a vulnerability in a public issue, pull request or discussion.

Report it privately, through GitHub's private vulnerability reporting: on the repository's **Security** tab, select **Report a vulnerability**, or open <https://github.com/analitika-tech/mylab/security/advisories/new>. Only you and the maintainers see the report and what follows from it.

Tell us, as far as you know them:

- what the vulnerability lets an attacker do, and what they need for it, such as an account, a role, a worker's token or network access;
- the version, from the web UI's footer, `labctl version`, or the master's `/version`;
- the steps to reproduce it, or a proof of concept;
- what you've told anyone else so far.

## What happens next

- **Within 7 days**, a maintainer answers your report: whether we can reproduce it, and what we need from you.
- We fix it in private, in a security advisory of this repository, and agree with you when to publish it. We ask for a CVE through GitHub where it applies.
- The advisory, the fix and the release notes credit you, unless you'd rather not be named.

## Supported versions

The newest [release](https://github.com/analitika-tech/mylab/releases/latest) gets security fixes, as a patch release. From 1.0, the newest minor release of 1.x does. `main`, whose builds between releases are development builds, gets fixes as they land. An older release gets none: upgrade to get a fix ([Upgrade the master](docs/site/operations/upgrade.md)).

## Scope

In scope: `mylab-master`, `mylab-worker`, `labctl`, the platform's and the worker's images, the built-in playbooks, and the production deployment in [`deploy/`](deploy/).

Out of scope: the dev lab in [`dev/`](dev/), and the end-to-end suite's environment in [`test/e2e/`](test/e2e/). They're for development on your own machine, with fixed passwords and their secrets in the clear, by design.
