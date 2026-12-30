# The forges' deliveries

- `forgejo/`: what a Forgejo 17.0.2 with a runner 12.13.3 sent, in the order that it sent it, `{"event", "body"}` each: a push whose workflow has a matrix, and a rerun of it all; a failure, a rerun of its run, and one of a job; a cancelled run; and a pull request, whose job has a name to escape. The forge's address and its user are replaced, and the push's own payload, which Forgejo nests in `run.event_payload`, is `{}`.
- `github/`: GitHub's published example payloads, from [octokit/webhooks](https://github.com/octokit/webhooks) at `aa80c24a3f55354465b8b1438d33dd5602956d0d`, `payload-examples/api.github.com`, under the MIT licence, © Octokit contributors, trimmed to the fields that matter. Nothing here was sent by GitHub itself.
