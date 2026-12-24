# Registries' webhook payloads

The documented example payloads that the webhooks' golden tests read
(DEP-07), as their sources published them:

| File | Source |
| --- | --- |
| `harbor_push_artifact.json` | Harbor's "Artifact pushed", default format: <https://goharbor.io/docs/main/working-with-projects/project-configuration/configure-webhooks/> |
| `harbor_artifact_pushed_cloudevents.json` | the same page's CloudEvents format, without its two `//` comment lines, which aren't JSON |
| `dockerhub_push.json` | Docker Hub's example payload: <https://docs.docker.com/docker-hub/repos/manage/webhooks/> |
| `github_package_published.json` | GitHub's `package` event, `published`, from octokit/webhooks (MIT), which GitHub's docs don't show in full: `payload-examples/api.github.com/package/published.docker.payload.json` |
| `github_registry_package_published.json` | GitHub's `registry_package` event, `published`, from the same: `payload-examples/api.github.com/registry_package/published.docker.payload.json` |

Harbor's examples push an artifact by its digest, so their `resource_url` names
no tag, and GitHub's push a version without a tag: both are ignored. The tests
derive a tagged push from each by changing only the tag.
