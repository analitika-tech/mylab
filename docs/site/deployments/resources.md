---
title: Resources
description: A Kubernetes project's resources, YAML files of one or more Kubernetes objects with revisions; what's refused, variables and secrets, saving and revisions, resources from git, deploying, previewing, pruning, pull secrets, cluster-scoped objects and CRDs, undeploying and deleting.
---

A Kubernetes project keeps its Kubernetes objects as **resources**. A
resource is a named YAML file of one or more objects, such as a Deployment
and the Service in front of it, with **revisions**, as a Swarm project's
stacks have. mylab validates each revision when it's saved, and deploys
the latest to the project's cluster, through the same deployments, output
and events as a stack's. In the web UI, they're under **Deployments →
Resources** in a Kubernetes project's side navigation.

## Before you start

| To | You need |
|---|---|
| list and read resources, their revisions and objects, and validate a file | `resources.read`, which every default project role has |
| create a resource | `resources.create`, which `maintainer` and `owner` have |
| save a revision, restore one, change a resource's description or default namespace | `resources.update`, which `maintainer` and `owner` have |
| delete a resource | `resources.delete`, which `maintainer` and `owner` have |
| deploy a resource, or preview a deploy | `deployments.create`, which `operator`, `maintainer` and `owner` have |
| save or restore a revision and deploy it, with `resource apply --deploy`, `revision restore --deploy` or the web UI's **Restore and deploy** | `resources.update`, or `resources.create` for a new resource, and `deployments.create`: without it, nothing is saved |
| list a resource's deployments, and follow one | `deployments.read`, which every default project role has |
| cancel a deployment | `deployments.cancel`, which `operator`, `maintainer` and `owner` have |
| remove a resource's objects from the cluster | `resources.undeploy`, which `maintainer` and `owner` have |
| allow a project's cluster-scoped kinds, such as CRDs, or delete a resource's CRDs | the `admin` role ([below](#cluster-scoped-objects-and-crds)) |

The project is a Kubernetes project, with the
[namespaces](namespaces.md) that the objects go in. A Swarm project has no
resources: its requests answer `422 cluster_type_mismatch`.

## What a resource is

- **A file of objects:** one or more YAML documents, separated by `---`,
  each an object with `apiVersion`, `kind` and `metadata.name`. An empty
  document is skipped. The file is at most 1 MiB.
- **Named after the file:** `labctl resource apply -f whoami.yaml` saves the
  resource `whoami`, unless `--resource` names it. A name is 1 to 63
  lower-case letters, digits and hyphens, starting with a letter, and never
  changes.
- **In the project's namespaces:** each object's `metadata.namespace`, or
  the resource's **default namespace**, which `--namespace` sets, must be one
  of the project's namespaces. A cluster-scoped object, of a kind that an
  admin allows the project, such as a CRD, has none
  ([below](#cluster-scoped-objects-and-crds)).
- **Each object is one resource's:** the same object, by group, kind,
  namespace and name, can't be in two resources of the project.
- **Revisions:** each save is a new revision, numbered from 1; the latest is
  what a deploy applies. History never changes: a restore saves an older
  revision's content as a new one.
- **Or from git:** a project's git binding may hold its resources, each
  `<namespace>/<name>.yaml` of its folder, which a push saves as revisions,
  and, with auto-deploy, deploys: [From git](#from-git).

## What's refused

Saving refuses a file with any of these errors, each at its line and column,
with its code:

| Code | What's wrong |
|---|---|
| `cluster_scoped_kind` | a cluster-scoped kind that the project doesn't allow: Node, PersistentVolume, ClusterRole, ClusterRoleBinding, CustomResourceDefinition, StorageClass, PriorityClass, IngressClass, RuntimeClass, a webhook configuration, APIService, CSIDriver or VolumeAttachment, or a custom resource whose CRD, in the file, says it's cluster-scoped. A resource holds objects of the project's namespaces, and the cluster-scoped kinds that an admin allows ([below](#cluster-scoped-objects-and-crds)). A Namespace is always refused: mylab creates the project's [namespaces](namespaces.md) |
| `namespace_unknown` | an object's namespace isn't one of the project's, or it names none and the resource has no default |
| `object_duplicate` | the same object twice in the file |
| `object_owned` | an object that another resource of the project has, which the message names |
| `label_reserved` | the label `app.kubernetes.io/managed-by`, or one that starts with `mylab.`: mylab sets them |
| `secret_variable_not_allowed` | a secret variable outside a Secret's `stringData` ([below](#variables-and-secrets)) |
| `variable_reserved` | a reserved name, such as `MYLAB_TOKEN` |
| `object_invalid` | a document that isn't an object, or one without `apiVersion`, `kind` or `metadata.name` |
| `no_objects`, `yaml_invalid` | no object, or YAML that doesn't parse |

These are **warnings**, which don't refuse it: an image without a tag, or
with `latest`; a container without resource requests; a Service whose
selector matches no pod template of the file; and a variable that neither
the project nor the platform has yet.

A kind that mylab doesn't know, such as a custom resource, is accepted when
it's saved: the deploy's dry run refuses it if the cluster says it's
cluster-scoped, and the project doesn't allow the kind.

## Variables and secrets

`${NAME}` and `${NAME:-default}` in any string value reference the project's
or the platform's [variables](../getting-started/concepts.md), with Compose's
rules: `$$` escapes a `$`. They're filled in when the resource is deployed,
with the values that the variables have then. A value that isn't quoted is
typed again, so `replicas: ${REPLICAS}` is a number; quote it to keep a
string, such as `"${PORT}"` in a ConfigMap's `data`.

A **secret variable** may be referenced only in a `Secret`'s `stringData`:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: db
  namespace: shop
stringData:
  password: ${DB_PASSWORD}
```

The workload reads it from the Secret, as an environment variable
(`valueFrom.secretKeyRef`) or a file. Anywhere else, such as a Deployment's
`env`, it's refused with `secret_variable_not_allowed`: a value there would
be in the object, and in what the cluster shows of it.

## Validate a file

#### [Web UI](#tab/ui)

On **Create resource**, or a resource's page, choose **Validate** below the
file. It saves nothing: above the form, it lists the file's objects and the
variables that it references, then its errors and warnings, each at its
line and column, which the editor marks too. A warning about a missing
variable links to **Create variable**, with the name filled in.

#### [labctl](#tab/cli)

```sh
labctl resource validate -f whoami.yaml
```

Its problems print at their places in the file, each with its code, as
compilers print theirs:

```text
whoami.yaml:7:14: documents[0].metadata.namespace: namespace_unknown: the project has no namespace default: …
```

It exits with 0 when the file is valid, and 1 when it isn't. It saves
nothing.

---

## Save a resource, and its revisions

#### [Web UI](#tab/ui)

1. Open **Resources**, and choose **Create resource**.
2. Give it a **Name**, a **Description** if you like, and a **Default
   namespace**, one of the project's, for the objects that name none.
3. Write or paste the file into **File**, and what the revision is, if you
   like. **Validate** checks it first.
4. Choose **Create resource**. The browser goes to the resource's page, with
   revision 1's objects.

To save a revision, change the file on the resource's page, and choose
**Save revision**. A revision that someone saved since the page loaded, as
with `labctl resource apply`, isn't covered: the page keeps your file, says
which revision is the latest, and links to **Compare**; choosing **Save
revision** again then saves yours over it. **Details** changes the
description and the default namespace.

**Resources** lists the project's resources, with their latest revisions,
their objects' kinds and namespaces, and when each changed. A resource's
**Revisions** lists its revisions, newest first; each one's page shows its
file, and how it differs from the latest.

#### [labctl](#tab/cli)

The first `apply` of the file creates the resource `whoami`, with revision
1, and, after a change to the file, the next saves revision 2:

```sh
labctl resource apply -f whoami.yaml
```

`resource list` lists the resources, or, with `--namespace`, those with an
object in that namespace; `resource get` shows a resource's latest
revision's objects; and `revision list` and `revision get` show its
revisions:

```sh
labctl resource list
labctl resource list --namespace shop
labctl resource get whoami
labctl revision list whoami
labctl revision get whoami 1
```

---

`apply` creates the resource when the project has none of its name, and
otherwise saves the file as its next revision, based on its latest: a
revision that someone saved meanwhile is a `revision_conflict`, never
covered unseen. A file that's the same as the latest revision saves nothing.
`--namespace` sets the default namespace of a resource that it creates;
`labctl resource update whoami --namespace shop` changes it, from the next
revision.

The `revision` commands work on a resource in a Kubernetes project, and on a
stack in a Swarm project: `labctl` reads the project's cluster type.

## From git

A Kubernetes project's resources may come from its [git
binding](../guides/gitops.md#stacks-and-resources-from-git)'s folder: each
`*.yaml` or `*.yml` file directly in a subfolder that names one of the
project's namespaces is the resource named after the file, whose default
namespace is the folder. Each push that changes the file saves it as a
revision, whose `source` is `git`, with the commit's SHA and subject, and,
with the binding's [auto-deploy](../guides/gitops.md#auto-deploy), deploys
it, as a deployment whose `trigger` is `gitops`.

- **`managed_by_git`:** while git manages a resource, saving a revision,
  changing its description or default namespace, and deleting it are a 409
  `managed_by_git`: change its file in the repository, or **detach** it
  first. Its `git` says where its file is, and the commit of its latest
  revision from git.
- **`missing_from_git`:** a resource whose file is gone stays as it was,
  deployed or not: nothing is deleted, nor removed from the cluster.
- **A restore** still works, and pauses the binding's auto-deploy for the
  resource, until the next push that changes its file.

#### [Web UI](#tab/ui)

**Resources** tags a resource that git manages **Git**. Its page shows the
commit, its file with **View on the forge**, and, for a holder of
`resources.update`, **Detach from git** in place of its details' and its
file's forms and of **Delete resource**; deploying and removing it stay.
Detached, it has its forms back, and **Attach to git**. A restore that
paused its auto-deploy shows **Auto-deploy is paused**, with why.

#### [labctl](#tab/cli)

`resource get` shows **Managed by git**, **Git file** and **Git commit**.
`resource detach` makes it a normal resource again, and `resource attach`
makes it git's again, at the binding's next sync:

```sh
labctl resource get whoami
labctl resource detach whoami
labctl resource attach whoami
```

---

## Restore a revision

The content is validated again, since the project's namespaces and its other
resources may have changed since. A restore of a resource that git manages
pauses its binding's auto-deploy for it, until the next push that changes
its file: [Managed by git](../guides/gitops.md#managed-by-git).

#### [Web UI](#tab/ui)

Open the resource's **Revisions**, then the revision, and choose **Restore
revision 1**: its file becomes the next revision, and you deploy it from the
resource's page. **Restore and deploy**, beside it, saves revision 1's file
as the next revision and deploys it, in one request, and the browser goes
to the deployment. The revision and its deployment are saved together, or
neither is: a deploy that the master refuses shows on the revision's page,
and saves no revision, such as while another deployment of the resource
runs, for a variable that's missing, or with no worker connected. It needs
`deployments.create` too. In a project that allows cluster-scoped kinds,
the form has **Adopt existing objects**, as the deploy has
([Cluster-scoped objects and CRDs](#cluster-scoped-objects-and-crds)). For
a resource that git manages, the form says that the restore pauses the
auto-deploy.

#### [labctl](#tab/cli)

It saves revision 1's content as the next revision, here revision 3:

```sh
labctl revision restore whoami 1
```

`--deploy` deploys the new revision too, and `--follow` follows it:

```sh
labctl revision restore whoami 1 --deploy --follow
```

The revision and its deployment are saved together, or neither is, as with
`resource apply --deploy`. A deploy that the master refuses saves no
revision, such as while another deployment of the resource runs
(`409 deployment_in_progress`), or with no worker connected
(`503 cluster_unavailable`), and so does a caller without
`deployments.create`. `--timeout` takes `60s` to `1h`.

---

## Deploy a resource

A deploy applies the resource's **latest revision** to the project's
cluster:

#### [Web UI](#tab/ui)

1. Open the resource's page. Its **Deployment** section shows the latest
   deployment and its status, and links to **All deployments**.
2. Choose **Deploy revision 2**, or **Redeploy revision 2** when it's
   deployed already. The button says **Deploying…**, then the browser goes
   to the deployment's page, whose output follows the deploy live.

A revision saved since the page loaded isn't deployed unseen: the page says
so, and links to the comparison.

#### [labctl](#tab/cli)

`labctl deploy` deploys the latest revision, as `labctl resource deploy`
does, and `resource apply --deploy` saves a file and deploys it:

```sh
labctl deploy whoami --follow
labctl resource deploy whoami --follow
labctl resource apply -f whoami.yaml --deploy --follow
```

`resource apply --deploy` saves the file and deploys it: the revision and
its deployment are saved together, or neither is. A deploy that the master
refuses saves no revision, such as while another deployment of the resource
runs (`409 deployment_in_progress`), or with no worker connected
(`503 cluster_unavailable`), and so does a caller without
`deployments.create`. A file that's the same as the latest revision deploys
that revision. `--timeout` gives the deploy the longest time that it may
take, from `60s` to `1h`: labctl refuses any other before it sends
anything.

---

A worker of the project with Kubernetes credentials, on a control-plane
node, does it:

1. **It applies the objects** with server-side apply, as the field manager
   `mylab`, in this order: CustomResourceDefinitions, each of which it waits
   for until it's `Established` ([below](#cluster-scoped-objects-and-crds)),
   then ServiceAccounts, Roles and ClusterRoles, RoleBindings and
   ClusterRoleBindings, ConfigMaps, Secrets and PVCs,
   then Services, then the workloads, then everything else. Each object gets
   the labels `app.kubernetes.io/managed-by: mylab`, `mylab.project_id` and
   `mylab.resource_id`, and so does each pod template.
2. **It prunes** the resource's objects that the revision no longer has
   ([below](#pruning-and-why-pvcs-stay)).
3. **It waits** for each Deployment's, StatefulSet's and DaemonSet's rollout,
   and reports as it goes: how many pods are of the new template, how many
   are available, and how many old ones still run. A Job doesn't hold the
   deploy up: its state is in the output.

The output says what happened to each object, and how each rollout goes:

```text
[mylab] deploying revision 2 of the resource whoami
[mylab] variables: GREETING, API_KEY
[mylab] pull secrets of the registries: registry.example.com
[mylab] on the server vm-5, by its worker 0193…
ConfigMap shop/whoami-config created
Secret shop/whoami-secret created
Service shop/whoami unchanged
Deployment shop/whoami configured
Ingress shop/whoami unchanged
Deployment shop/whoami: 1 of 2 updated, 2 available, 1 old still running
Deployment shop/whoami: 2 of 2 updated, 2 available
```

`--follow` exits with 0, 1 or 2 when the deployment succeeds, fails or is
cancelled. Without it, `labctl deploy` prints the deployment, queued, and
`labctl deployment output <id> --follow` follows it later:

```sh
labctl deployment list whoami
labctl deployment get <id>
labctl deployment output <id> --follow
labctl deployment cancel <id>
```

Before a deployment is created, these are checked, in this order: the
resource (`404 resource_not_found`), `--expected-revision` against its
latest (`409 stale_revision`), the file again, since a variable may have
become secret since it was saved (`422 resource_invalid`), the variables
that it requires (`422 variables_missing`), `--timeout`, 60 seconds to an
hour, the master's `MYLAB_DEPLOY_DEFAULT_TIMEOUT` by default, 5 minutes unless it says otherwise, a worker that can deploy (`503
cluster_unavailable`), and the cluster-scoped objects that the cluster has
already (`409 cluster_scoped_not_permitted`, `409 owned_by_another_project`,
`409 object_not_managed`, [below](#ownership)). One deployment of a resource runs at a time: another
is refused with `409 deployment_in_progress`, which names it.

The secret variables' values reach the cluster only in the Secrets'
`stringData`. They're in no revision, output, log or preview: the worker
never answers with a Secret's values, and the output is masked with the
project's secret values and the Secrets' own, in base64 too, as a Secret's
`data` holds them ([Masking](../getting-started/concepts.md#masking)).

### A resource's deployments

A resource's deployments have an action:

| Action | What it does |
|---|---|
| `deploy` | applies a revision |
| `remove` | takes the resource's objects out of the cluster: Undeploy |
| `refresh` | pins one workload's images to the digests that their tags name now: [Pull latest image](../monitoring/cluster.md#pull-latest-image) |
| `restart` | starts one workload's pods again, as `kubectl rollout restart` does, and changes nothing else: [Restart](../monitoring/cluster.md#restart) |

A refresh and a restart name their workload, and leave the deployed
revision as it was. `labctl deployment list whoami --action restart` lists
the restarts. A Swarm stack's deployments have the same actions, of a
service.

Each deployment has a `trigger`, what started it: `api`, `cli`, `webhook`
for a [webhook](../administration/webhooks.md)'s refresh, or `gitops`, the
[auto-deploy](../guides/gitops.md#auto-deploy) of the project's git binding,
of a revision that a push saved, whose `created_by` is the binding's user.
`labctl deployment list whoami` shows it, as a stack's do.

## Preview a deploy

#### [Web UI](#tab/ui)

On the resource's page, choose **Preview deploy**. The page shows what a
deploy of the latest revision would do to each object, **Created**,
**Changed**, with each field before (−) and after (+), **Unchanged** or
**Fails**, with why; what it would prune, under **Pruned**; and the PVCs
that it keeps, under **Kept**. **Deploy revision 2**, below them, deploys
it.

#### [labctl](#tab/cli)

`resource diff` previews a deploy of the latest revision, of another with
`--revision`, or, with `-f`, of a file that isn't saved; `resource apply
--dry-run` validates a file, then previews it:

```sh
labctl resource diff whoami
labctl resource diff whoami --revision 1
labctl resource diff whoami -f whoami.yaml
labctl resource apply -f whoami.yaml --dry-run
```

---

A preview changes nothing: the worker asks the API server for a
server-side dry run of each object, as the deploy would apply it, and lists
what the deploy would prune. Each object is `created`, `changed`, with the
fields that would change, before (`-`) and after (`+`), `unchanged`, or
`failed`, with the API server's message, such as an admission webhook's
refusal, or a kind that the cluster doesn't serve:

```text
Deployment shop/whoami: changed
  warning: would violate PodSecurity "restricted:latest": allowPrivilegeEscalation != false (container "whoami" must set securityContext.allowPrivilegeEscalation=false)
  spec.replicas
    - 1
    + 2
Secret shop/whoami-secret: changed, the values of API_KEY
Ingress shop/whoami: pruned: the file no longer has it
PersistentVolumeClaim shop/data: kept, with its data: only labctl resource undeploy --delete-volumes removes it
```

A changed Secret names its keys whose values would change, compared by the
hashes of their sources, never a value. An object's `warning:` lines are
the API server's, such as Pod Security's refusal of a workload's pods in a
namespace that enforces a profile, as RKE2's CIS profile and VKS do: the
deploy would create the workload, and its pods would never start. `diff` exits with 0 when a deploy
would change nothing, 1 when the cluster would refuse an object, and 2 when
it would change something. `--dry-run` saves nothing: a resource that the
project doesn't have yet is only validated.

## Redeploy

Deploying the same revision again changes nothing, and restarts no pod.

A **changed value** rolls the pods out: each pod template that uses a
ConfigMap or a Secret of the same file, by `env`, `envFrom` or `volumes`,
gets the annotation `mylab.config_hash`, the hash of those objects'
contents. A new value of a variable that one of them references changes the
hash at the next deploy, and Kubernetes replaces the pods:

```sh
labctl variable update GREETING --value-file greeting.txt
labctl deploy whoami --follow
```

Nothing redeploys a resource by itself when a variable changes: the running
pods keep the old value until the next deploy.

## Pruning, and why PVCs stay

A deploy deletes the resource's objects, by their label
`mylab.resource_id`, that its revision no longer has: remove the Ingress from
the file, deploy, and the output says `Ingress shop/whoami pruned`.

**PVCs are never pruned.** A PersistentVolumeClaim holds data, which a
deleted line of YAML shouldn't take with it: the output says that it's kept,
and it stays in the namespace. Only an undeploy with `--delete-volumes`
removes a resource's PVCs ([below](#undeploy-and-forget)).

**Nor are CRDs:** deleting a CustomResourceDefinition deletes every object
of its kind, in every namespace. Another cluster-scoped object that the
file no longer has is pruned, as a namespaced one is
([below](#never-pruned)).

## Pull secrets

For each registry that the pod templates' images name, and that the project
has [credentials](../getting-started/concepts.md#variables-and-registries) for, the deploy adds a
`kubernetes.io/dockerconfigjson` Secret, `mylab-pull-<hash>`, in each
namespace whose pods use it, and names it in those pod templates'
`imagePullSecrets`, after the template's own. Each resource has its own,
which goes with it. A private registry's image needs nothing more in the
file.

## When a deploy fails

A failed deployment's last line says why: `[mylab] failed: <code>:
<message>`.

| Code | What happened |
|---|---|
| `rollout_failed` | a pod didn't come up, with its reason and the event's message: `ImagePullBackOff`, `CrashLoopBackOff`, `CreateContainerConfigError`, `FailedScheduling` |
| `apply_conflict` | another field manager, such as `kubectl edit`, owns fields of an object, which the message names: the deploy never takes them over |
| `apply_rejected` | the API server refused an object, or its kind isn't served by the cluster |
| `timeout` | a rollout was still going at the deadline, which the message names |
| `cluster_forbidden`, `cluster_unavailable`, `worker_disconnected` | the worker's credentials, or the cluster, or the worker's connection |

A failed or cancelled deploy rolls nothing back: what it applied stays, and
a Deployment keeps its old pods while the new ones don't come up. Fix the
file and deploy again, or restore an older revision and deploy it
([Restore a revision](#restore-a-revision)).
[Troubleshooting](../operations/troubleshooting.md) has the usual causes.

## Cluster-scoped objects and CRDs

A resource may hold **cluster-scoped objects**, such as an operator's
CustomResourceDefinitions or a ClusterRole, of the kinds that an **admin
allows the project**, as an Argo CD AppProject's
`clusterResourceWhitelist` does. A project allows none at first, so nothing
changes until an admin says so. Custom resources, in the project's
namespaces, need nothing: only their CRDs are cluster-scoped.

### Allow the kinds

The project's `cluster_kinds` are a list of kinds, each with its API group:
`apiextensions.k8s.io/CustomResourceDefinition`,
`rbac.authorization.k8s.io/ClusterRole`, or `PersistentVolume` for the core
group; `*` stands for any group or any kind, as `example.com/*` or `*/*`. A
Namespace is never one: mylab creates the project's
[namespaces](namespaces.md). Only an admin changes them; anyone else is
refused with `403 permission_denied`, which the audit log records as
`authz.denied`.

#### [Web UI](#tab/ui)

An admin opens the project's **Settings**, types the kinds under
**Cluster-scoped kinds**, one a line, as `labctl` takes them, and chooses
**Save kinds**: the field says which kind the API refused, and why. Others
see the kinds there, read-only. A resource's page lists its cluster-scoped
objects without a namespace.

#### [labctl](#tab/cli)

An admin allows the kinds, which `project get` shows under **Cluster
kinds**, and allows none again with an empty list:

```sh
labctl project update shop --cluster-kinds apiextensions.k8s.io/CustomResourceDefinition,rbac.authorization.k8s.io/ClusterRole
labctl project get shop
labctl project update shop --cluster-kinds ""
```

---

Until a kind is allowed, a file with an object of it is refused with
`cluster_scoped_kind`, which names the command that allows it. A kind that
an admin takes out of the list stays in the cluster: the next save or
deploy of a resource that holds it is refused.

### Order

A deploy applies, as Argo CD's sync does:

1. **CRDs first,** each with server-side apply, which a large CRD needs,
   since it doesn't fit kubectl's `last-applied-configuration` annotation.
   The deploy waits until the API server says that each one is
   `Established`, and fails at once when it refuses its names.
2. **Then the rest,** custom resources of those CRDs included, in the order
   [above](#deploy-a-resource). A CRD and its custom resources deploy in one
   go.

A **preview** can't dry-run a custom resource whose CRD the same deploy
brings, since the cluster doesn't serve its kind yet: it's listed as
created, with the warning `not dry-run`, as Argo CD's
`SkipDryRunOnMissingResource` skips it.

### Never pruned

**A CRD that a resource's file no longer has stays in the cluster:**
deleting it would delete every object of its kind. The deploy's output says
that it's kept, and the resource lists it as **missing** until a file of
the project has it again. Another resource of the project may take it:
saving a file with it moves it there. An undeploy keeps it too.

**Deleting it is an admin's explicit action:** an undeploy with
`--delete-crds` deletes the resource's CRDs, the missing ones included,
after their objects. Anyone else's is refused with `403
permission_denied`.

#### [Web UI](#tab/ui)

The resource's page lists a kept CRD among its objects, marked
**Missing**, with what that means under them. **Remove from the cluster**
keeps the CRDs; an admin's has **Also delete its CRDs**, for a resource that
has one, under a warning that deleting a CRD deletes every object of its
kind.

#### [labctl](#tab/cli)

`resource get -o json` shows a kept CRD with `"missing": true`. An admin's
undeploy with `--delete-crds` deletes it:

```sh
labctl resource get operator -o json
labctl resource undeploy operator --confirm operator --delete-crds --follow
```

---

### Ownership

Each cluster-scoped object carries mylab's labels, `mylab.project_id` and
`mylab.resource_id`, as every object does. Before a deploy starts, a worker
reads the labels of the file's cluster-scoped objects that the cluster has
already:

- **Another project's,** or one of mylab's own, such as the worker's
  roles: the deploy is refused with `409 owned_by_another_project`, which
  names it. A deploy never changes it, even with `--adopt`.
- **Without mylab's labels,** as a cluster connected with
  [labctl cluster connect](../guides/connect-a-cluster.md) may have them,
  installed by hand or by Helm: refused with `409 object_not_managed`.
  `--adopt` takes it over: the deploy applies it, with the project's labels,
  and it's the resource's from then on. A field that another field manager
  owns with another value is still an `apply_conflict`.

#### [Web UI](#tab/ui)

**Deploy**, on the resource's page and its preview, has **Adopt existing
objects** in a project that allows cluster-scoped kinds. Without it, a
deploy of such an object is refused, with its code, `object_not_managed`,
and the objects that it names; check it, and deploy again. Another
project's objects are refused, with `owned_by_another_project`, either way.

#### [labctl](#tab/cli)

`--adopt` takes them over, with `resource deploy`, with `labctl deploy`,
which is the same, or with `resource apply --deploy`:

```sh
labctl resource deploy cert-manager --adopt --follow
labctl deploy cert-manager --adopt --follow
labctl resource apply -f cert-manager.yaml --deploy --adopt --follow
```

---

### The workers' role

The workers change cluster-scoped objects through their role
`mylab-worker-cluster`, every kind that the cluster serves but namespaces,
built from the cluster's API resources:

- **A formed cluster's** get it by default, from
  [`k3s-cluster`](../guides/k3s-cluster.md), since mylab owns the cluster.
- **A connected cluster's** get it only when the cluster's admin opts in,
  with [`labctl cluster connect --cluster-scoped`](../guides/connect-a-cluster.md#let-the-workers-change-cluster-scoped-objects).

Which kinds a deploy may change, the project's `cluster_kinds` decide, on
the master. A kind that the role doesn't name, a connected cluster's without
the opt-in, one that an operator added after the role was built, or a
cluster formed before mylab 0.3.0, is refused before the deploy starts,
`409 cluster_scoped_not_permitted`, and the preview fails it, naming what
grants it: `--cluster-scoped`, or `k3s-cluster` run again. A custom kind
whose CRD the same deploy brings, cluster-scoped, isn't in the role until
then: deploy its CRD first, run `k3s-cluster` or connect again, then deploy
its objects.

## Undeploy, and forget

#### [Web UI](#tab/ui)

1. On the resource's page, choose **Remove from the cluster**.
2. The next page says what goes and what stays. Type the resource's name to
   confirm. Check **Also delete volumes** to delete its PVCs too, with their
   data.
3. Choose **Remove from the cluster**. The browser goes to the removal's
   page, whose output follows it.

#### [labctl](#tab/cli)

```sh
labctl resource undeploy whoami --confirm whoami --follow
labctl resource undeploy whoami --confirm whoami --delete-volumes --follow
```

---

An undeploy deletes the resource's objects from the cluster, by their
label, and waits until they're gone. Its **PVCs stay**, with their data,
unless `--delete-volumes`, and its **CRDs stay**, with every object of their
kinds, unless an admin's `--delete-crds` ([above](#never-pruned)). The
resource, its revisions and its history stay in mylab: deploy it again, or
delete it.

`--forget`, or **Forget the resource**, records the removal without
contacting the cluster, for a cluster that's gone for good: nothing is
removed, and the resource no longer counts as deployed.

## Delete a resource

#### [Web UI](#tab/ui)

On the resource's page, choose **Delete resource**, and confirm on the next
page. A resource that may be deployed links to **Remove the resource from
the cluster** instead.

#### [labctl](#tab/cli)

```sh
labctl resource delete whoami
```

---

It deletes the resource from mylab, with its revisions and deployments:
never anything in the cluster. A resource that may be deployed is refused,
`409 resource_deployed`: undeploy it first. So is one with a deployment in
progress, `409 deployment_in_progress`. A namespace that a resource's latest
revision has objects in can't be deleted, `namespace_in_use`: delete the
resource first.

## Related

- [Deploy to Kubernetes](../guides/deploy-to-kubernetes.md): whoami, from a
  file to a page in your browser.
- [Namespaces](namespaces.md): where the objects go.
- [Projects](../administration/projects.md): a project's cluster type.
