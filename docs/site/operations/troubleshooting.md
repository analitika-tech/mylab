---
title: Troubleshooting
description: What to check when something doesn't work, by what you see, from emails, alerts and git to playbook runs, workers, deploys and Kubernetes.
---

## Installing and updating

### The installer stops

[`install.sh`](install.md#install-with-the-script) says what's wrong, and what it left. After you've fixed it, run the same command again. By its message:

- `nothing was changed. Fix this first`: the list below it has each problem, with what to do. `Port 80/tcp is taken` is often a web server such as nginx or Apache: `sudo ss -lntup` shows which.
- `There's no terminal to ask you through`: log in to the server and run it there, or use `ssh -t`.
- `mylab's database is here already`: the Docker volume `mylab_mylab-data` is from an earlier install, whose `/opt/mylab` is gone. Put the directory back, with its `secrets/mylab_kek`, or [restore a backup](backup.md). Delete the volume only if you don't need the data.
- `/opt/mylab isn't empty, and isn't a complete install either`: put the files that it names back, or move the directory away.
- `Couldn't download`, or `its checksum is wrong`: check that the server reaches `github.com`, also through your proxy, and try again.
- `Couldn't pull the images`: the lines above it are Docker's. The server must reach `ghcr.io` and Docker Hub.
- `Another install is running`: wait for it. If there's none, delete `/opt/mylab.installing`.
- `mylab didn't start`: the end of the master's log is above it. A port that was taken meanwhile, a typo in `.env`, or `Pool overlaps with other one on this address space`, when `MYLAB_SUBNET` overlaps another network of the server's. Correct `/opt/mylab/.env`, and run the command again.

### The domain doesn't open after installing

mylab runs, but Caddy has no certificate yet, or nobody reaches the server. Check that the domain's DNS record points at the server's public address, IPv6 included, and that the ports 80 and 443 are open, also in your provider's firewall. `docker compose logs caddy`, in `/opt/mylab`, has Let's Encrypt's answer. Caddy keeps trying by itself. For a wrong domain, set `MYLAB_DOMAIN` in `.env`, and run `docker compose up -d`.

### An update stops, or went back

[`update.sh`](upgrade.md#update-with-the-script) says what's wrong, and whether it changed anything. By its message:

- `nothing was changed. Fix this first`: the list below it has each problem, with what to do.
- `isn't running well`: an update needs a mylab that works, or else there's nothing to go back to. `docker compose ps` and `docker compose logs master` show what's wrong now.
- `was changed since mylab was started`: `.env` or a compose file names another image than the one that runs, as after an update by hand that stopped halfway. Run `docker compose up -d`, or set the old version again.
- `You've edited compose.yaml`, or another file: [A file that you edited](upgrade.md#a-file-that-you-edited).
- `There's too little space`: it needs room for the new image, and for three copies of the database where Docker keeps its volumes. `docker image prune -a` removes the images that no container uses, such as those of older releases.
- `which is newer than`: the script is an older release's than the one that runs. Take the newest script, or [go back](upgrade.md#go-back).
- `More than one mylab`, or `doesn't run with its compose.yaml`: the script can't tell what to update. Do it [by hand](upgrade.md#update-by-hand).
- `Couldn't pull the images`: the lines above it are Docker's. The server must reach `ghcr.io` and Docker Hub, or your mirror must have the new version.
- `Another update is running`: wait for it. It may be one whose connection was lost, which is going back to the old version.
- `mylab <version> runs again, with its data as it was before`: the new version didn't start, and the message says why: `it stopped`, `it isn't ready`, or Docker's own words. The `log` in the backup that it names has all that the new version said. Look for the cause there, and in the [issues](https://github.com/analitika-tech/mylab/issues), before you try again.
- `An earlier run was cut off`: the server went down in the middle of an update. The script ends that first, by going back to the old version. Then run it again to update.
- `didn't come back either`: [The master doesn't come back after an update](#the-master-doesnt-come-back-after-an-update).

### The master doesn't come back after an update

`update.sh` says `mylab <version> didn't come back either` when the new version didn't start, and the old one doesn't either, such as when the disk is full or Docker has stopped. Nothing is lost: the database from before the update is in the backup that it names. Look at the reason that it gives, correct that, and run `update.sh` again: it goes on with going back, and doesn't update.

To do it by hand instead, in the deployment's directory, as root. `sudo -i` gives you a shell of root's:

```sh
sudo -i
```

Put the files of the newest backup back, with the database, and start the old version:

```sh
cd /opt/mylab && backup=$(ls -d backups/*/ | tail -n 1) && echo "$backup"
docker compose stop
for file in .env compose.yaml Caddyfile compose.previous-kek.yaml; do cat "$backup$file" >"$file"; done
docker compose run --rm --no-deps -T --entrypoint sh master -c \
  'cd /var/lib/mylab && umask 077 && cat >mylab.db.restore && rm -f mylab.db-wal mylab.db-shm && mv mylab.db.restore mylab.db' \
  <"${backup}mylab.db"
docker compose up -d
```

Once `docker compose ps` shows the master as `healthy`, remove what the script keeps of the update that broke off, so that the next run doesn't go back again:

```sh
rm -r .update
```

## Email and alerts

### Emails don't arrive

When the answer is `email_not_configured`, or the master's log says at startup that the SMTP settings are missing, [email isn't set up](install.md#email). Otherwise, the master sends them from an outbox, and tries a failed send again, 10 times in about two hours. Then it drops the message, and records `mail.failed` in the audit log, with the stage that failed and the server's reply code: see the platform's audit log in the web UI, `/admin/audit-log`, `labctl audit list --platform --action mail.failed`, or `GET /api/v1/audit-events?action=mail.failed`. Check the `MYLAB_SMTP_*` settings, the password file, and that the host may connect to the mail server's port.

### Alert notifications don't arrive

Nothing is sent without a rule: `labctl alert notify list` shows yours, as **Alerts → Silences and notifications** does in the web UI. Then check, in order:

- **A silence of yours holds it back:** `labctl alert silence list`, and `labctl alert list --silenced only`. A firing that a silence held back is sent when the silence ends, if the alert still fires.
- **The rule doesn't match:** its matchers, its minimum severity, and `on` (fired, resolved). A `disk` alert fires as a warning, so a rule of critical alerts hears of it only once it goes up.
- **Emails wait a minute** from the first change, and more than 10 changes come as one email. `labctl alert notify test <rule>` puts a test email in the outbox at once. Beyond that, it's the outbox's: see [Emails don't arrive](#emails-dont-arrive), and `mail.failed` in the audit log, whose `kind` is `alert`, `alerts` or `alert_test`.
- **Email isn't set up:** the rule's last error says so, and it's paused until [email is set up](install.md#email). Webhooks work without it.
- **A webhook's last error** is on its rule: `labctl alert notify get <rule>`, such as `HTTP 404`, `no answer within 10s`, or an address that the master doesn't connect to (a loopback, link-local or metadata address; private ones are fine). It never quotes what the server answered. A failed POST is retried for about two hours, and `labctl alert notify test <rule>` tries it once at once. The master's log has `sending an alert to a webhook failed`, and `gave up sending an alert to a webhook` after the 10th failure, with the rule's ID.
- **You lost the project's access:** a change goes only to a user who may read its project's alerts when it's sent.

## Git and CI jobs

### A git sync fails

`labctl git repo get <repository>` shows the last sync's `Last error`, and `labctl git binding get` a binding's ([Follow a git repository](../guides/gitops.md)). By its code:

- `auth_failed`: the forge refused the repository's SSH key, or its token. Check that the repository's **deploy key**, `labctl git repo get`'s, is on the forge's repository, and an HTTPS token's expiry and scopes.
- `repository_unavailable`: the forge doesn't serve the repository at that path, or the key can't read it, as a deploy key of another repository can't. Check the URL's path.
- `host_key_changed`: see [A repository's host key changed](#a-repositorys-host-key-changed).
- `branch_not_found`: the repository has no such branch, or is empty. `labctl git repo update --branch` changes it.
- `unreachable`, `timeout`, `tls_error`: the master can't reach the forge, or doesn't trust its certificate: `curl -v https://<forge>` from the master's host shows why. `address_not_allowed`: the forge's address is a loopback, link-local or metadata one, which the master never connects to; use its private address or name.
- `too_large`, `too_many_files`: the bound folders hold over 100 MB, or 10,000 files. Bind a smaller folder, and keep large files out of the repository. A single file over 1 MB is only skipped, and listed in the binding's `errors`.

A binding that says `paused` names the permission that its user lost: `labctl git binding resume` resumes it, as whoever may set it up. Each sync's result is in the audit log: `labctl audit list --platform --action git_repository.synced`.

### A repository's host key changed

A changed host key stops a repository's syncs with `host_key_changed`, as for servers: the forge's SSH server presented another key than the one that the first sync pinned. `labctl git repo get` shows it as the `New host key`, with its fingerprint. Check it against the forge's own, such as `ssh-keyscan -p 2222 <forge> | ssh-keygen -lf -`, then `labctl git repo host-key accept <repository> --fingerprint <fingerprint>`, which syncs at once. A key that changed unexpectedly is a reason to look before accepting it.

### A git webhook doesn't arrive

`labctl git delivery list <repository>` lists what the master got, and why: nothing at all means that the forge doesn't reach it, so check the forge's own list of deliveries, and that the webhook's URL is the master's, as `labctl git repo get` shows it. `bad_signature` or `missing_signature` (a 401): the forge's webhook has another secret, or none; `labctl git repo rotate-secret` makes a new one to give it. `other_branch`: the push was to another branch than the repository's. A forge that may not post to private addresses, as Forgejo and Gitea refuse by default, needs its webhook allowlist (`[webhook] ALLOWED_HOST_LIST`). Meanwhile, the poll interval syncs anyway, every 5 minutes by default.

### A push doesn't change a playbook

`labctl git binding sync` syncs at once, and `labctl git binding get -o json` lists under `errors` each file of the binding's playbooks that it didn't apply, and why: the validation's errors, with their lines and columns; two files of one name, such as `x.yml` and `x.yaml`; a playbook that's detached from git, which `labctl playbook attach` hands back; or a binding whose user doesn't hold `playbooks.create` or `playbooks.update` in the project, which one who does fixes by pausing the binding and resuming it, on their behalf ([Playbooks from git](../guides/gitops.md#playbooks-from-git)). A file in a subfolder of `playbooks/`, and a hidden one, are never playbooks.

### A push doesn't change or deploy a stack or a resource

The project's **Settings → Git** in the web UI, under **Errors**, and `labctl git binding get -o json`, under `errors`, list each file that it didn't apply, or whose revision it didn't deploy, and why: the validation's errors; a folder whose name isn't a stack's, or, in a Kubernetes project, isn't one of its namespaces (`namespace_unknown`: create the namespace first); two files of one name; a stack or a resource that's detached, which `labctl stack attach` or `labctl resource attach` hands back; a binding whose user doesn't hold `stacks.update`, `resources.update` or, for auto-deploy, `deployments.create`; or a deploy that couldn't start, such as with `variables_missing`. Its `auto_deploy_paused` names the stacks and resources whose auto-deploy a restore paused: the next push that changes the file resumes it. A revision waits for a deployment that runs, and `labctl deployment list <stack>` shows its deployment, with the trigger `gitops`, once it started ([Stacks and resources from git](../guides/gitops.md#stacks-and-resources-from-git)).

### CI jobs don't show, or a run stays as it was

The project's **Monitoring → CI jobs → Connections**, or `labctl ci-jobs connection get <connection>`, says when the last delivery came and why the last refused one was: usually another secret, or the webhook's events. Nothing at all means that the forge doesn't reach the master. [When nothing comes](../guides/connect-ci-jobs.md#when-nothing-comes) has each case. The master's log has a line per delivery, with its status and nothing of what it said.

## Runs

### Runs fail with 503 `runner_unavailable`

The master couldn't isolate playbook runs, and its startup log says why, in an error that starts with `playbook runs are unavailable`. Usually the container lacks one of `CHOWN`, `KILL`, `SETGID` and `SETUID`, or has `no-new-privileges`: keep `compose.yaml`'s `cap_drop`, `cap_add` and `security_opt` as they are. `docker compose logs master | grep 'playbook runner ready'` says `"isolated":true` when all is well.

### A playbook fails with `Failed to import the required Python library`

The module needs a Python package that the master doesn't have: install it, as [Ansible collections and Python packages](ansible.md) says. For a module that runs on a server, install the package on that server instead.

## Workers and servers

### A worker can't connect

On the server, `journalctl -u mylab-worker` says why.

- **The address:** the worker connects to `MYLAB_WORKER_URL`, the master's public URL unless it's set. The server must resolve the domain and reach port 443.
- **TLS:** the worker checks the master's certificate against the server's CA certificates. A Let's Encrypt certificate needs the server's `ca-certificates` to be current.
- **The clock:** a server whose clock is far off rejects a valid certificate as expired or not yet valid. Keep it synchronized, with `timedatectl set-ntp true`.
- **The version:** a worker older than the master's `min_worker_version` is refused with 4400; run `worker-install` again.
- **The credential:** a revoked worker exits and stays stopped; register it again with `worker-install`.
- **The host:** `the master refused the host`, with close code 4403. A host is one active worker's, of one project, by its machine ID, the SHA-256 of `/etc/machine-id`, or, for a worker older than the master, by its Docker engine's ID. Either another worker on the same host is active, which `labctl worker list` shows in each project: revoke it, or remove its server from its project. Or the server is a VM cloned from another, with the same `/etc/machine-id`: give it one of its own, with `rm /etc/machine-id && systemd-machine-id-setup`, then `systemctl restart mylab-worker`. The audit log records `worker.rejected`, with the reason `machine_in_use` or `engine_in_use`.

### A worker doesn't pick up Docker

A worker serves the Swarm's commands only while the server has Docker's socket, `/var/run/docker.sock` or `DOCKER_HOST`'s, and the `docker` CLI on its `PATH`. It looks every 30 seconds, and reconnects when that changes, once the log follows and container sessions that it serves have ended, within 10 minutes. `labctl worker get <server> -o json | jq .facts.docker.state` says which it sees:

- `absent`: no socket, or no CLI. Install Docker, which [`swarm-cluster`](../guides/swarm-cluster.md) does.
- `unreachable`: the engine doesn't answer the worker. Usually `mylab-worker` isn't in the `docker` group, or was added without a restart: run `swarm-cluster` again, which adds it and restarts the worker, or run `usermod -aG docker mylab-worker && systemctl restart mylab-worker` on the server. Otherwise, check that Docker runs: `systemctl status docker`.
- `ready`: Docker answers, and the worker serves the Swarm's commands.

In a bare-metal project, the worker serves the commands of the server's containers instead, and [`worker-install`](../guides/worker-install.md#the-servers-containers) adds it to the `docker` group, with its parameter `manage_containers` on, which is the default. The Containers page says which reason a server has for showing none, and [A bare-metal project's containers](../monitoring/containers.md#why-a-server-shows-no-containers) what to do about each.

A project whose managers' workers are all without Docker refuses the Swarm's operations with 503 `cluster_unavailable`, whose message says that no worker of the project can run them.

### A worker doesn't pick up its kubeconfig

In a Kubernetes project, a worker serves Kubernetes' commands only while its kubeconfig, `/var/lib/mylab-worker/kubeconfig`, names an API server that answers its `/readyz`. It looks when it starts and every 30 seconds, and reconnects when that changes, without reinstalling. `labctl worker get <server> -o json | jq .facts.kubernetes` says which it sees:

- `absent`: no kubeconfig. Only the control-plane nodes' workers have one, so an agent's worker is `absent`, as it should be. On a control-plane node, run [`k3s-cluster`](../guides/k3s-cluster.md), which writes it where it's missing, or with `rotate_worker_credentials` to write it again. The worker reads it as the user `mylab-worker`: `ls -l /var/lib/mylab-worker/kubeconfig` shows `-rw------- mylab-worker`.
- `unreachable`: the API server doesn't answer. Check k3s on the server, with `systemctl status k3s` and `k3s kubectl get --raw /readyz`. The worker's log, `journalctl -u mylab-worker`, says why, with its token masked.
- `ready`: the worker serves the `k8s.*` commands. A cluster outside the supported versions, 1.35 to 1.37, has `version_supported: false`: the worker still serves it ([Workers](../provisioning/workers.md#the-supported-kubernetes-versions)).

### A service's logs warn that a node's part is missing

Docker reads a Swarm service's logs from every node that ran one of its tasks, and mylab waits at most 20 seconds for a node's part before it goes on without it. The warning names the node, and says why:

- `node <id> is not available`: Docker's own message. Its swarm's leader has no log subscription from that node's Docker, as while the node is down. It can stay so after the node is back, ready, and its worker connected: then mylab reads that node's lines from its worker instead, and the warning ends with `The master reads its tasks' logs from the node's worker instead`. In the web UI, the logs' page says **Some lines come from a node's worker.** To make Docker serve them again, restart Docker on that node, `systemctl restart docker`, which restarts the node's containers too.
- `its agent didn't answer`, or `Docker sent nothing … without ending the service's logs`: the node's Docker didn't answer, as right after a crash, before the swarm sees the node as down. Wait until `labctl node list` shows it `ready`, or `down`.
- `No connected worker is verified on the node`, or `couldn't read the logs of the task`: the node's worker can't help either. Check the node, and its worker with `labctl worker get <server>`.

`labctl logs` prints each warning on stderr, after `warning:`, and a download has the line `[mylab] warning: <why>`. A followed stream warns about the nodes that it lacks when it starts, and reads them from their workers as it does.

### Read a server's state without a playbook

Reading a server's state needs no playbook: `labctl server exec` runs a command on one, several or all of the project's servers, as root, and prints each server's output, after its name ([Run commands on servers](../guides/server-commands.md)). It needs `servers.exec`, and works while a run of the project hangs, since it takes no run slot. Quote the command for your own shell:

- **A unit:** `labctl server exec vm-1 -- 'systemctl status docker --no-pager'`, and its log, `labctl server exec vm-1 -- 'journalctl -u docker -n 100 --no-pager'`.
- **The disks and memory:** `labctl server exec --all -- 'df -h; findmnt -D; free -m'`.
- **A task's container on another node:** `labctl server exec vm-2 -- 'docker ps -a --filter name=hello_web'`, then `labctl server exec vm-2 -- 'docker logs --tail 100 <container>'`.
- **A tool on the host,** with a secret by reference, which the output masks: `labctl server exec vm-1 -- 'ETCDCTL_API=3 etcdctl --user root:"${ETCD_PASSWORD}" endpoint health'`.

A server that doesn't answer is `unreachable` within 15 seconds, with the SSH error, and holds the others up no longer. `sudo_failed` is a server whose SSH user may not use `sudo` without a password: add `--no-root`, or fix its sudoers. `server_exec_disabled` is the project's `server_exec` setting, which an owner changes with `labctl project update --server-exec on`. Each command is in the project's audit log, `labctl audit list --action server_exec`; its output isn't kept anywhere.

## Deploys

### A stack's deploy fails with `rollout_failed`

A replica of a service, or a global service's task on a node, failed 3 times in a row since the deploy began, and the deployment's last line names the service and the last task's error: `labctl deployment output <id>`, whose lines before it say each task's state. By the error:

- `task: non-zero exit (<code>)`: the container exits at once. Its logs say why: `labctl logs <stack>_<service> --since 10m`, or `labctl service tasks <stack>_<service> --history`.
- `unhealthy container`: the image's or the file's health check never passes, and Docker kills the container. A service inherits the image's `HEALTHCHECK`: give it its own `healthcheck:` in the file, a longer `start_period`, or `disable: true`.
- `No such image`, or `pull access denied`: the node can't pull the image; see [`ImagePullBackOff`](#a-pod-is-in-imagepullbackoff) for the same causes. A rejected task counts only once the rejections have lasted 30 seconds, since Swarm retries a rejection that the node resolves by itself.

Nothing is rolled back: Docker keeps restarting the failing tasks, and the revision that failed stays the latest, which the next deploy takes again. Only a service whose `update_config` has `failure_action: rollback` goes back by itself, which `labctl stack diff` warns of ([Safe updates](../deployments/stacks.md#safe-updates)). Fix the file and deploy again, or restore a revision that worked: `labctl revision restore <stack> <number> --deploy --follow`, which `labctl deploy --follow` prints after the output, and the inventory's `deployment_failed` suggests, with the last revision that deployed, as the stack's page does ([When a deploy fails](../deployments/stacks.md#when-a-deploy-fails)). A deploy that's only slow fails at its timeout instead, `MYLAB_DEPLOY_DEFAULT_TIMEOUT`, 5 minutes by default: deploy with a longer `--timeout`, up to an hour.

### A stack's deploy fails because a service's update paused

The output says `<service ID>: service update paused: update paused due to failure or early termination of task <task ID>`, then `deploy_failed: docker stack deploy exited with the status 1`; or, for a global service, it ends with `the update of the service <name> didn't complete: paused`. A new task of the service failed, such as on an image that doesn't exist, and Swarm paused the update, as the default `failure_action: pause` of `update_config` says. With the default `order: stop-first`, the update had stopped an old task first, so the service runs one task fewer than it desires. It shows **Degraded**, with its update **Paused**, until you act: `labctl service get <stack>_<service>` shows the update's message, and `labctl service tasks <stack>_<service> --history` the failed task's error, such as `failed to resolve reference "<image>": <image>: not found`. Fix the file and deploy again, or restore a revision that worked: `labctl revision restore <stack> <number> --deploy --follow`, which `labctl deploy --follow` prints after the output ([When a deploy fails](../deployments/stacks.md#when-a-deploy-fails)). With `order: start-first` and `failure_action: rollback`, Swarm keeps every task up and rolls back by itself, and `labctl stack diff` warns of a service without them ([Safe updates](../deployments/stacks.md#safe-updates)).

### A stack's deploy fails because another one is running on the worker

The last line says `docker_error: conflict: a deploy of the stack <stack> is running on this worker`. A worker runs one deploy, removal, refresh or restart of a stack at a time. By the version of the worker, which the project's **Workers** and `labctl worker list` show:

- **The same as the master's:** a deploy that the master no longer follows still runs there. Wait a moment, and deploy again. When the line says `was stopped, and still hasn't ended on this worker` instead, the old deploy didn't stop within 20 seconds: look at the Docker Engine on that server, then deploy again.
- **Older:** it may refuse a deploy that replaces a running one, while it's still stopping that one. Deploying again a few seconds later works. Run `worker-install` again, which upgrades the worker to one that waits.

### A resource's deploy fails with `rollout_failed`

A pod of a Deployment, StatefulSet or DaemonSet didn't come up, and the deployment's last line names it, its container's reason, and the pod's latest warning event: `labctl deployment output <id>`. Nothing is rolled back: a Deployment keeps its old pods running while the new ones don't come up. By the reason:

- `ImagePullBackOff`: see [A pod is in `ImagePullBackOff`](#a-pod-is-in-imagepullbackoff).
- `CrashLoopBackOff`: the container starts and exits, again and again, after two restarts. Its log says why: on a control-plane node, `k3s kubectl -n <namespace> logs <pod> -c <container> --previous`.
- `CreateContainerConfigError`: the pod names a ConfigMap, a Secret or a key that isn't there, such as a Secret of another resource that isn't deployed yet, or a typo in `secretKeyRef`.
- `FailedScheduling`, after 30 seconds: no node can take the pod, by its resource requests, its node selector, its affinity or the nodes' taints. The event's message says which, such as `0/2 nodes are available: 2 Insufficient memory`.

Fix the file and deploy again, or restore the revision that worked: `labctl revision restore <resource> <number> --deploy --follow`. A rollout that's only slow fails with `timeout` instead, naming what was still rolling out: deploy with a longer `--timeout`, up to an hour.

### A resource's deploy fails with `apply_conflict`

Another field manager owns fields of an object that the file sets, and the message names the fields and the manager, such as `conflict with "kubectl-edit": .spec.replicas`. Someone changed the object outside mylab, with `kubectl edit`, `kubectl scale` or another tool, and mylab never takes a field over. Either drop the field from the file, and let the other tool keep it, as with a HorizontalPodAutoscaler that owns `spec.replicas`, or give it back: on a control-plane node, delete the object, `k3s kubectl -n <namespace> delete <kind> <name>`, and deploy again, which creates it as mylab's alone.

### A pod is in `ImagePullBackOff`

The node can't pull the image, and the deployment's last line, `rollout_failed`, has the kubelet's message. By what it says:

- `not found` or `manifest unknown`: the image or its tag doesn't exist. Check the name in the file, and that the tag was pushed.
- `unauthorized` or `authentication required`: the registry is private, and the project has no credentials for it, or wrong ones. Add the registry to the project, with `labctl registry create`, and check it with `labctl registry test <name>`: the next deploy adds its pull secret, `mylab-pull-<hash>`, and the line `[mylab] pull secrets of the registries: <host>`. The registry's host must be the image's, as Docker reads it: `registry.example.com:5000/team/web:1.2` is `registry.example.com:5000`, and `nginx:1.29` is `docker.io`.
- `http: server gave HTTP response to HTTPS client`: the registry serves plain HTTP, which containerd refuses unless the node's `/etc/rancher/k3s/registries.yaml` names it as a mirror with an `http://` endpoint, and k3s restarted since. Prefer a registry with TLS.
- `dial tcp` or `no such host`: the node can't reach the registry. Check its DNS and firewall from the node, as `curl -v https://<registry>/v2/` shows.

## Kubernetes

### Kubernetes answers 503 `cluster_forbidden`

The workers' credentials may not do what was asked, and the message names the verb and the resource, such as `cannot list resource "widgets" in API group "example.com"`. The worker's read role lists the cluster's API groups as `k3s-cluster` last found them, so an upgrade of k3s, or a new CRD, adds groups that it can't read yet: run `k3s-cluster` again, which reads them anew. A namespace's tree lists such kinds under `unlisted`, with `forbidden`, rather than failing. The workers never read Secrets, and write only in the namespaces that mylab manages: a request outside them is `cluster_forbidden` by design.

### Nodes show no CPU or memory, and metrics-server doesn't answer

A Kubernetes node's usage comes from metrics-server, which k3s runs in `kube-system`; `labctl node list -o json` has `metrics_error` with why. Right after `k3s-cluster` forms the cluster, metrics-server needs a minute before its first figures. Otherwise, check it on a control-plane node: `k3s kubectl -n kube-system get deploy metrics-server` should be `1/1`, and `k3s kubectl top nodes` should answer; its log, `k3s kubectl -n kube-system logs deploy/metrics-server`, says why it can't scrape a node, often a kubelet's certificate or port 10250 between the nodes, which `k3s-cluster`'s network check tests. A cluster where metrics-server is disabled, as with k3s's `--disable metrics-server`, has none: the nodes still show everything else.

## Projects

### A project is gone: who deleted it, and when

A project's deletion is `project.deleted` in the platform's audit log, with the project's name and ID, and the project's own events stay there after it's gone: `labctl audit list --platform --action project.delete`, as a platform admin, or `/admin/audit-log` in the web UI. `labctl audit list` without `--platform` reads one project's log only, so a deleted project's can't be given.
