---
title: Follow a git repository
description: "GitOps: connect the repository that holds your infrastructure, bind its folders to the platform and to projects, sync them with each push, through a webhook or polling, and deploy each push's stacks and Kubernetes resources with auto-deploy."
---

A team keeps its infrastructure in one repository: the company's docs, the
platform's playbooks, and each project's docs, playbooks, stacks and
Kubernetes resources, laid out as below. mylab follows it. An admin
connects the repository, **bindings** map its folders into mylab, and every
push, or poll, **syncs** what changed.

```text
<repository>/
├── docs/                         the company's docs         (docs binding)
├── playbooks/                    the platform's playbooks   (playbooks binding)
└── projects/<project>/           a project                  (the project's binding)
    ├── docs/                     the project's docs
    ├── playbooks/                its playbooks
    ├── <stack>/compose.yaml      a Swarm project's stack
    └── <namespace>/<name>.yaml   a Kubernetes project's resource
```

The mapping lives in mylab, never in the repository, so a push can't send
files into another project. A sync records each binding's files, and which
of them changed. The docs become the [company docs](#company-docs), the
platform's and each project's, the playbooks follow their folders
([Playbooks from git](#playbooks-from-git)), and so do a project's stacks or
Kubernetes resources, which a push can deploy:
[Stacks and resources from git](#stacks-and-resources-from-git).

## Before you start

- **Connecting a repository** needs an admin (`git_repositories.manage`), and
  so do binding the company's docs and any folder outside a project's own.
- **A project's binding** needs `git_bindings.manage` in the project: the
  `owner` and `maintainer` roles have it. A maintainer binds only the
  project's own folder, `projects/<project's name>/`, or one below it.
- **The platform's playbooks' binding** needs `platform_playbooks.manage`.
- **A project's playbooks from git** need its binding's user to hold
  `playbooks.create`, for a new playbook, and `playbooks.update`, for a new
  version: the `owner` and `maintainer` roles have both.
- **A project's stacks or resources from git** need its binding's user to
  hold `stacks.create` and `stacks.update`, or `resources.create` and
  `resources.update`, and, for [auto-deploy](#auto-deploy),
  `deployments.create`: the `owner` and `maintainer` roles have them all.
- **The forge** is reachable from the master, over SSH or HTTPS. The master
  connects to no loopback, link-local or cloud metadata address; private
  ones are fine. For webhooks, the forge reaches the master's URL.

## Connect a repository

A repository has a URL, a branch, `main` by default, and its credentials:

- **An SSH key of its own**, for an `ssh://` URL or SCP's
  `git@host:org/repo.git`: mylab generates it, and shows its public key, the
  **deploy key**, to add on the forge as a read-only deploy key. The first
  sync pins the forge's SSH host key.
- **A user and a token**, for an HTTPS URL, such as a forge's access token
  that can read the repository.
- **None**, for a public HTTPS repository.

mylab stores the private key and the token encrypted, and never shows them.
The webhook's secret is shown once, when the repository is created, or its
secret rotated.

#### [Web UI](#tab/ui)

1. Under **Operations**, open **Git**, then select **Connect
   repository**.
2. Type the **URL**, and, if you like, a **Name**, which is otherwise the
   URL's last part, and a **Branch**, `main` by default.
3. Choose the **Credentials**: **SSH key**, the only choice for an `ssh://`
   URL; **HTTPS user and token**, with the **HTTPS user** and the **HTTPS
   token**; or **None**, for a public repository.
4. Leave the **Poll interval** empty for 5 minutes, or type it in seconds.
5. Select **Connect repository**. The repository's page shows, once, under
   **Set up the forge**: the **deploy key**, and the webhook's **URL** and
   **secret**, each with **Copy**. Copy the secret now: no page shows it
   again.

**Git** lists the repositories, each with its branch and its last sync. A
repository's page has its details, its deploy key and its webhook's URL to
copy again, **Sync now**, its bindings and deliveries, and **Edit
repository**, **Rotate webhook secret** and **Delete repository**.

#### [labctl](#tab/cli)

```sh
labctl git repo create --url ssh://git@forgejo.example.com:2222/acme/infra.git --branch main
```

```text
Webhook secret  4f1c…e9a2
Name            infra
ID              01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f
URL             ssh://git@forgejo.example.com:2222/acme/infra.git
Branch          main
Auth            ssh_key
Deploy key      ssh-ed25519 AAAAC3Nz… mylab-git:01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f
Webhook URL     %%public_url%%/api/v1/git/hooks/01951c2e-7a8b-7c3d-9e4f-5a6b7c8d9e0f
Poll (s)        300
```

An HTTPS repository with a token, read from a file, or from stdin with `-`:

```sh
labctl git repo create --url https://github.com/acme/infra.git --auth https \
  --https-username deploy-bot --https-token-file token.txt
```

`labctl git repo list` lists the repositories, and `labctl git repo get infra`
shows one, with its host key and last sync.

---

Add the **deploy key** on the forge, read-only: on Forgejo and Gitea, the
repository's **Settings → Deploy keys**; on GitHub, **Settings → Deploy
keys**; on GitLab, **Settings → Repository → Deploy keys**.

## Webhooks and polling

A **webhook** syncs each push within seconds. On the forge, add a webhook for
**push events** with the repository's **webhook URL**, content type
**JSON**, and its **secret**:

- **Forgejo and Gitea:** **Settings → Webhooks → Add webhook → Forgejo**
  (or Gitea), with the secret. They sign each delivery with it.
- **GitHub:** **Settings → Webhooks → Add webhook**, content type
  `application/json`, the secret, and **Just the push event**.
- **GitLab:** **Settings → Webhooks**, the secret as the **Secret token**,
  and **Push events**.

A delivery without a signature, or with another secret's, is refused with a
401. A push to another branch, and a forge's ping, are ignored. Each
delivery is recorded, with what it got: the repository's page lists them
under **Webhook deliveries**, the most recent first, and so does
`labctl git delivery list infra`.

**Polling** asks the forge for the branch's head every 5 minutes, by
default, and syncs when it moved: for a forge that can't reach the master,
or a webhook that's missing. `--poll-interval-seconds` changes it, from 60 to
86400, or 0 for never:

```sh
labctl git repo update infra --poll-interval-seconds 60
```

## Bind folders

A binding maps one folder of a repository: the platform has one for the
company's docs, `docs/` by default, and one for its playbooks,
`playbooks/`, and each project has one, `projects/<project's name>/`. The
binding acts on behalf of the user who made it.

#### [Web UI](#tab/ui)

- **A project's:** in the project's **Settings**, choose **Git**. Choose the
  **Repository**, leave the **Folder** empty for `projects/<project's
  name>/`, or type another, then select **Bind folder**. The tab then shows
  the binding: its repository, folder, status, last commit and sync, its
  files, and those that it didn't take, with why.
- **The platform's:** on the repository's page, under **The platform's
  bindings**, **Company docs** and **Platform playbooks** each have a
  **Folder**, `docs/` or `playbooks/` when it's empty, and **Bind**. A
  binding of another repository says which. Under **Projects' bindings**,
  the page lists the projects that read the repository.

#### [labctl](#tab/cli)

A project's binding reads `projects/web/`, and `binding files` lists the
files that the last sync saw. An admin binds the company docs, `docs/`, and
the platform playbooks, `playbooks/`. `binding list` lists every binding
that you see:

```sh
labctl git binding create --repo infra --project web
labctl git binding get --project web
labctl git binding files --project web
labctl git docs-binding create --repo infra
labctl git playbooks-binding create --repo infra
labctl git binding list
```

A repository that serves one project alone is bound at its root, by an
admin: `labctl git binding create --repo web-infra --project web --path /`.

---

- **One binding of each:** a second one is a 409 `git_binding_exists`. A
  project of its own repository, and the company's repository for the
  platform, are fine: each binding names its repository.
- **A maintainer binds only the project's own folder:** another is a 422
  `git_path_outside_project`. An admin binds any folder, but not one that
  another project's binding of the repository reads, nor one in it, nor one
  that holds it: a 409 `git_path_taken`. `projects/web/` never reads
  `projects/web2/`.
- **The folder is fixed.** A rename of the project doesn't change it, and
  doesn't break it: the binding keeps the project's ID.

## Syncs

A sync asks the forge for the branch's head. When it moved, or a binding
hasn't seen it, it fetches the bound folders at the head, shallow, without
the rest of the repository, and compares each file with the last sync's.
A webhook's push, the poll interval, a new or resumed binding, an accepted
host key, or someone asks for one: a project's maintainer, for the
repository of the project's binding, and an admin, for any repository:

```sh
labctl git binding sync --project web
labctl git repo sync infra
```

Both answer once the sync ends, with its commit, or why it failed. A
repository's syncs never overlap: one asked for while another runs follows
it. In the web UI, **Sync now** is on the repository's page, and on the
project's **Settings → Git**: the page says what the sync read, or why it
failed, with its code.

- **Limits:** the bound folders hold at most 100 MB and 10,000 files. A file
  over 1 MB is skipped, as are symbolic links and submodules: the binding
  lists them under `errors`, and syncs the rest.
- **A folder that's gone,** as when a push removed its last file (git keeps
  no empty folder), holds no files: the binding says so under `errors`, and
  what came from its files is marked missing.
- **Status:** a binding is `pending` before its first sync, `ok`, `error`
  when its last sync failed, as `last_error` says, or `paused`.
- **History:** each sync that fetched, failed, or was asked for is in the
  audit log, `git_repository.synced`, with its trigger, commit and result:
  `labctl audit list --platform --action git_repository.synced`. A poll that
  found nothing new isn't.

## Playbooks from git

The platform's playbooks, and each project's, follow their binding's
folder: a push changes them, and never runs one.

- **Which files:** each `*.yml` or `*.yaml` file directly in the folder is one
  playbook. The platform's playbooks' binding reads its own folder,
  `playbooks/` by default, and a project's binding the `playbooks/` folder in
  its folder, `projects/<project's name>/playbooks/`.
- **Its name** is the file's, without the extension: `node-setup.yml` is the
  playbook `node-setup`.
- **Ignored:** subfolders, which hold the playbooks' support files, such as
  `playbooks/setup/`'s cloud-init file and script; other files, such as a
  `README.md`; and hidden files, such as `.ansible-lint.yml`, which the
  shell's `*.yml` doesn't match either.
- **Two files of one name,** `x.yml` and `x.yaml`, are both refused, and so is
  a name that isn't a playbook's: 1 to 100 characters, without white space at
  either end. The binding lists them under `errors`, and the rest syncs.

What a sync does with each file:

| The file | The playbook |
|---|---|
| new, and the project, or the platform, has no playbook of its name | created, at version 1 |
| has the name of a playbook that was there before | **adopted**: git manages it from then on, and it gets a new version only when the file differs from its content |
| changed | new content, its version + 1 |
| fails the validation | not changed: the file's errors are under the binding's `errors`, until it's fixed, and the other files still sync |
| gone from git | marked `missing_from_git`: nothing is deleted |

Each playbook that git wrote has the commit's SHA and subject. The platform's
playbooks are validated as platform playbooks, which may run on the master.
A binding acts on behalf of its user, as the playbooks' creator: a file that
its user couldn't create or change through the API, without
`playbooks.create` or `playbooks.update` in the project, isn't applied, and
the binding's `errors` say why.

#### [Web UI](#tab/ui)

The lists of playbooks, a project's **Playbooks**, its **Platform
playbooks** and **Operations → Playbooks**, tag a playbook that git
manages **Git**, and one whose file is gone **Missing from git**. A
playbook's page shows the **Git** tag under its title, with the commit's
first 12 characters and subject, and a **Git** section: its state, **Managed
by git**, **Missing from git** or **Detached from git**, the commit, its file,
and **View on the forge**, when the repository's URL names the forge. Where
git manages it, the page has **Detach from git** in place of its form and of
**Delete playbook**. The binding's errors, the files that weren't applied,
are on the project's **Settings → Git**, or the repository's page for the
platform's.

#### [labctl](#tab/cli)

Sync now, rather than wait for the webhook; then the binding's `.errors[]`
are the files that weren't applied, and why, and a playbook shows **Managed
by git**, **Git file**, **Git commit** and **Git subject**:

```sh
labctl git binding sync --project web
labctl git binding get --project web -o json
labctl playbook get node-setup
labctl platform-playbook get create-vm
```

---

### Managed by git

A playbook that git manages changes only with its file: an update or a
deletion through the API, `labctl` or the web UI is a 409 `managed_by_git`,
even once its file is gone from git. To change one by hand, as in an
emergency, **detach** it: it's a normal playbook again, and the binding skips
its file, until you **attach** it again. Attached, it takes its file's
content at the binding's next sync, which the attach asks for, as a new
version when they differ.

A platform playbook's **platform-only variables** aren't in its file: an
admin changes them alone, on its page or with
`labctl platform-playbook update --platform-only-variables`, while git
manages it too, and a sync keeps them. A sync that takes a playbook over,
one that an admin made by hand or another binding's, empties them, which
its `platform_playbook.updated` event says: an admin declares them again
once they've read its file. So whoever may push to the binding's
branch writes what the playbook does with those credentials
([A credential for platform playbooks only](../admin/playbooks.md#a-credential-for-platform-playbooks-only)).

#### [Web UI](#tab/ui)

On the playbook's page, choose **Detach from git**, which takes
`playbooks.update`, or `platform_playbooks.manage` for a platform playbook,
under **Operations → Playbooks**. The page then has its form, and
**Delete playbook**, and **Attach to git**, which hands it back to git. A
project's page of a platform playbook shows where git keeps it, without
either.

#### [labctl](#tab/cli)

Detaching a playbook takes `playbooks.update`, and then its update works.
Attached, it's git's again, at the next sync. Detaching a platform playbook
takes `platform_playbooks.manage`:

```sh
labctl playbook detach node-setup
labctl playbook update node-setup -f node-setup.yml
labctl playbook attach node-setup
labctl platform-playbook detach create-vm
labctl platform-playbook attach create-vm
```

---

Deleting a binding leaves its playbooks as normal ones.

## Stacks and resources from git

A project's stacks, in a Swarm project, or its Kubernetes resources, in a
Kubernetes project, follow its binding's folder: a push creates and changes
them, as revisions, and, with [auto-deploy](#auto-deploy), deploys them.
The project type decides which:

```text
projects/web/                    a Swarm project's folder
├── caddy-stack/compose.yaml     the stack caddy-stack
├── web/compose.yaml             the stack web
├── web/README.md                ignored: a stack is one file
├── scripts/backup.sh            ignored: no compose.yaml
├── docs/                        the project's docs, never a stack
└── playbooks/                   its playbooks, never a stack

projects/shop/                   a Kubernetes project's folder
├── shop/whoami.yaml             the resource whoami, in the namespace shop
├── shop/redis.yml               the resource redis, in shop
├── monitoring/exporter.yaml     the resource exporter, in monitoring
└── shop/base/kustomization.yaml ignored: no Kustomize, nothing deeper
```

- **A Swarm project:** each subfolder with a `compose.yaml` is the stack
  named after the folder. The folder's name must be a stack's, 1 to 24
  lower-case letters, digits and hyphens: another is an error of the
  binding. A folder without a `compose.yaml` is ignored, and so are a
  stack's folder's other files.
- **A Kubernetes project:** each subfolder is one of the project's
  [namespaces](../deployments/namespaces.md), and each `*.yaml` or `*.yml`
  file directly in it is one resource, named after the file
  (`whoami.yaml` is `whoami`), whose objects that name no namespace go in
  the folder's. A folder that isn't one of the project's namespaces is an
  error, `namespace_unknown`: mylab never creates a namespace from git, so
  create it first. Two files that give one name, such as `shop/web.yaml`
  and `tools/web.yaml`, are both refused.
- **A bare-metal or a database project** deploys nothing from git: its
  folder's `docs/` and `playbooks/` sync, and its other files, Compose files
  among them, are ignored.
- **Never stacks or namespaces:** `docs/`, `playbooks/` and hidden folders,
  such as `.github/`. Files directly in the project's folder, and anything
  deeper than the above, are ignored.

What a sync does with each file:

| The file | The stack or resource |
|---|---|
| new, and the project has none of its name | created, with revision 1, of the source `git` |
| has the name of a stack or resource that was there before | **adopted**: git manages it from then on, and it gets a revision only when the file differs from its latest one |
| changed | a new revision, of the source `git` |
| fails the validation | not changed: the file's errors are under the binding's `errors`, and the other files still sync |
| gone from git | marked `missing_from_git`: nothing is deleted, and nothing is removed from the cluster |

A file is validated as `labctl stack validate` or `labctl resource validate`
validates it, and a revision from git has the commit's SHA and subject. The
binding acts on behalf of its user: a file that its user couldn't create or
change through the API isn't applied, and the binding's `errors` say why.
A push that changes only docs or playbooks writes no revision, so it
deploys nothing.

mylab deploys revisions: it never puts back what someone changed in the
cluster outside mylab, as Argo CD or Flux would.

#### [Web UI](#tab/ui)

A Swarm project's **Stacks** and a Kubernetes project's **Resources** tag
those that git manages **Git**, and those whose file is gone **Missing from
git**. Their pages show the **Git** tag under the title, with the commit's
first 12 characters and subject, and a **Git** section: the state, the
commit, the file and **View on the forge**. Their **Revisions** list a
revision from git as **Git**, with its commit, and its page has the
commit's subject. A binding's errors, the files that it didn't take or
whose revision it didn't deploy, are on the project's **Settings → Git**.

#### [labctl](#tab/cli)

Sync now, rather than wait for the webhook; then the stack shows **Managed
by git**, **Git file**, **Git commit** and **Git subject**, its revisions
show `git` under `SOURCE`, with each one's `COMMIT`, and a Kubernetes
resource shows the same:

```sh
labctl git binding sync --project web
labctl stack get web --project web
labctl revision list web --project web
labctl resource get whoami --project shop
```

---

### Auto-deploy

With auto-deploy, a project's binding deploys each revision that a sync
writes, as a deployment with the trigger `gitops`, on behalf of its user.
It's off by default, and turning it on needs your `deployments.create` in
the project, besides `git_bindings.manage`.

- **One deployment at a time:** a revision of a stack or a resource that
  has a deployment queued or running waits for it, as a refresh does, and
  never cancels it. Two pushes meanwhile make one deployment, of the latest
  revision.
- **Its user's permission:** each deploy needs the binding's user's
  `deployments.create`. Without it, the revisions are saved, and not
  deployed, and the binding's `errors` name the permission for each file;
  the binding isn't paused, and docs and playbooks keep syncing.
- **A deploy that can't start,** such as one whose variables are missing,
  is an error of the binding too, for that file: the revision stays saved.

#### [Web UI](#tab/ui)

The project's **Settings → Git** shows **Auto-deploy**, **On** or **Off**,
with **Turn auto-deploy on**, for a holder of `deployments.create`, or
**Turn auto-deploy off**. Binding a folder there has an **Auto-deploy**
checkbox too. Deployments with the trigger `gitops` show it as **GitOps**,
in a stack's or a resource's **All deployments**.

#### [labctl](#tab/cli)

`--auto-deploy` turns it on, and `--auto-deploy=false` off. The deployments
that it starts show `gitops` under `TRIGGER`:

```sh
labctl git binding create --repo infra --project web --auto-deploy
labctl git binding update --project web --auto-deploy
labctl git binding update --project web --auto-deploy=false
labctl deployment list web --project web
```

---

### Managed by git

A stack or a resource that git manages changes only with its file: a new
revision, a change of its description, and its deletion, through the API,
`labctl` or the web UI, are a 409 `managed_by_git`, even once its file is
gone from git. `labctl stack apply` of one is refused too. Deploying it,
removing it from the cluster, and restarting or refreshing its services
work as for any other.

**Restoring an older revision**, as in an emergency, still works, and
pauses its binding's auto-deploy for that one stack or resource: the stack
and the binding say so, and why, until the next push that changes its file,
which writes the file as a revision, resumes the auto-deploy and deploys it.
A push that doesn't change that file leaves the restored revision as it is.

To change one by hand for longer, **detach** it: it's a normal stack or
resource again, and the binding skips its file, until you **attach** it
again. Attached, its binding's next sync, which the attach asks for, writes
its file as a new revision when it differs from the latest one, and deploys
it with auto-deploy.

#### [Web UI](#tab/ui)

A stack's or a resource's page has **Detach from git** in place of its
description's and its file's forms and of **Delete stack** or **Delete
resource**, for a holder of `stacks.update` or `resources.update`; its
deploy, and **Remove from the cluster**, stay. Detached, the forms are back,
with **Attach to git**. A revision's **Restore** says that it pauses the
auto-deploy. A restore that paused it shows **Auto-deploy is paused** on
the page, with why, and the binding's **Settings → Git** lists it under
**Auto-deploy paused by a restore**.

#### [labctl](#tab/cli)

A restore pauses the stack's auto-deploy: the binding shows **Auto-deploy
paused: web**, and the stack **Auto-deploy paused** and **Paused because**.
Detaching a stack takes `stacks.update`, and then `stack apply` works;
attached, it's git's again, at the next sync. Detaching a resource takes
`resources.update`:

```sh
labctl revision restore web 3 --deploy --project web
labctl git binding get --project web
labctl stack get web --project web
labctl stack detach web --project web
labctl stack apply -f web/compose.yaml --project web
labctl stack attach web --project web
labctl resource detach whoami --project shop
labctl resource attach whoami --project shop
```

---

Deleting a binding leaves its stacks and resources as normal ones, deployed
as they were.

## Host keys

The first sync over SSH pins the forge's host key, which `labctl git repo get`
shows. A forge that presents another one fails each sync with
`host_key_changed`, and the repository shows the new key as its pending host
key. Check its fingerprint against the forge's, then accept it:

#### [Web UI](#tab/ui)

The repository's page shows **Host key changed**, with the pinned key's
fingerprint and the new one's, which **Copy** copies. Check it, then select
**Accept new host key**: the page accepts only the key that it showed, so a
key that changed again since isn't the one accepted.

#### [labctl](#tab/cli)

`git repo get` shows the new key as **New host key: SHA256:…**:

```sh
labctl git repo get infra
labctl git repo host-key accept infra --fingerprint SHA256:Ux8u4a…
```

---

The accept syncs at once. A change of the repository's URL to another host or
port pins the new host's key at the next sync.

## When a binding pauses

A binding pauses when its user loses the permission that it needs, such as a
maintainer who isn't one any more: its `reason` names the permission, and
its syncs skip it. Whoever may set it up resumes it, and it acts on their
behalf from then on:

#### [Web UI](#tab/ui)

The project's **Settings → Git** says **The binding is paused**, and why,
with **Resume**, and **Pause** pauses it by hand. The platform's bindings
have both on the repository's page.

#### [labctl](#tab/cli)

The binding shows **Status: paused**, and a **Reason**, such as `its user
no longer holds git_bindings.manage …`:

```sh
labctl git binding get --project web
labctl git binding resume --project web
```

`labctl git binding pause --project web` pauses it by hand.

---

## Company docs

The docs that the bindings read are the **company docs**, the company's own,
beside mylab's: the platform's, from the docs binding's folder, `docs/`, and
each project's, from its binding's `docs/`, `projects/<project>/docs/`.
Every sync brings what changed, and they show it at once.

### The layout

The folders are the navigation, and the `README.md` files are the pages:

- **The docs folder is the top,** and its `README.md` is the home page.
- **Only files named `README.md` are pages.** Other Markdown files, such as
  `notes.md` or a `_template.md`, aren't rendered, searched or served.
- **Every subfolder is an item** under its parent, as deep as the folders
  go, sorted by name. Its `README.md` is its page. A folder without one only
  holds its subfolders, and one without a `README.md` anywhere below it isn't
  shown.
- **A page's path is its folder's,** from the top:
  `docs/decisions/2026-12-13-forgejo-ssh/README.md` is
  `decisions/2026-12-13-forgejo-ssh`.
- **The title** is the front matter's `title`, or else the page's `#`
  heading, or else the folder's name. The front matter's other keys are
  ignored.
- The platform's top folder `search` can't be a page: its path is the
  search's.

```text
docs/
├── README.md                       the home page
├── decisions/
│   ├── README.md                   decisions
│   ├── notes.md                    not a page
│   └── 2026-12-13-forgejo-ssh/
│       └── README.md               decisions/2026-12-13-forgejo-ssh
└── site/                           no page: it holds master
    └── master/
        ├── README.md               site/master
        └── network.png             an image of site/master's page
```

### Links and images

Pages link to each other as they do on the forge:

- **A relative link to a folder,** `decisions/`, or to its `README.md`,
  opens its page, and `#a-heading` one of its headings. A link that starts
  with `/` is from the repository's root.
- **A link to any other file** of the repository goes to the forge, at the
  synced commit: a Markdown file that isn't a page, a `compose.yaml`, or a
  folder without a page. mylab makes the forge's address from the
  repository's URL, over https, without an SSH URL's port:
  `https://<host>/<owner>/<repo>/src/commit/<commit>/<path>` on Forgejo, Gitea
  and any other forge, `…/blob/<commit>/<path>` on GitHub, and
  `…/-/blob/<commit>/<path>` on GitLab.
- **Images** are served: PNG, JPEG, GIF and WebP in the docs folder, which a
  page shows with a relative path, `![The network](network.png)`. SVG isn't
  shown, since it can hold a script.

A page with a problem, such as a link to a file that isn't in the
repository, an image that's missing or an SVG, is served with its
problems, and the other pages aren't affected. The binding lists them under
`errors` too.

### Who reads them

Every signed-in user reads the platform's company docs, and a project's
members read its own: anyone else gets a 404, and a client without a session
a 401. They're never public, and never part of mylab's own docs. A project's
pages are masked with its mask set, as its runs' output is: a secret
variable's value shows as `[masked:NAME]`.

Each page shows the commit in which it last changed, its time, and its link
to the forge. Their history stays in git.

### Read and search them

#### [Web UI](#tab/ui)

- **The platform's:** open **Docs**, and choose **Company** at the top of
  its left column, which has **mylab** for mylab's own: **Docs** opens the
  one that you read last. The column has the docs' title, their folder and
  commit, the search, and the folders: one with a page opens it, and one
  without only expands. Each page shows when it last changed, in which
  commit, **View on the forge**, and its problems; the home page shows all
  of the docs' problems. The company docs are at `/docs/company/`.
- **A project's:** open **Docs** in the project's side navigation,
  `/projects/<project ID>/docs/`. The page takes the width, with **On this
  page**, its headings, at its right on a wide screen, and folded above it
  on a narrow one. **Menu**, above the page, has the folders and the
  search, which finds the project's pages only.
- **Search:** the company docs' search, `/docs/company/search`, finds the
  platform's pages and those of your projects, each with its project's name.

#### [labctl](#tab/cli)

The platform's docs, a page's Markdown, and the home page; a project's
docs, and one of its pages; and a search of the platform's docs and your
projects':

```sh
labctl docs --company
labctl docs --company decisions/2026-12-13-forgejo-ssh
labctl docs --company /
labctl docs --company --project web
labctl docs --company --project web runbooks/restore
labctl docs search --company forgejo ssh
```

The platform's list:

```text
Example Co: docs/ at 3f2a9c1e0b7d
/                                   Example Co
decisions                           Decisions
  decisions/2026-12-13-forgejo-ssh  Forgejo over SSH
site                                (no page)
  site/master                       The master
```

They need a session: [log in](../cli/login.md) first. `-o json` adds each
page's HTML, commit, link to the forge and problems.

---

An AI agent reads a page's Markdown, as the repository has it, from
`GET /api/v1/company-docs/{path}?format=markdown`, or with
`Accept: text/markdown`, with its user's session.
`GET /api/v1/company-docs?format=markdown` lists the pages, each a link to its
Markdown, and a relative link in a page's Markdown, such as
`decisions/README.md`, is a path of the API too.

## Delete

Deleting a binding deletes the files that it recorded, and its
[company docs](#company-docs). What else its syncs brought into mylab stays:
its playbooks, stacks and resources are normal ones again, which the API may
change and delete, and nothing is removed from the cluster. A repository with
bindings can't be deleted (409 `git_repository_in_use`): delete them first.

#### [Web UI](#tab/ui)

- **A binding:** **Delete binding**, on the project's **Settings → Git**, or
  on the repository's page for the platform's, opens a page that says what
  goes, with **Delete binding**.
- **A repository:** **Delete repository**, at the end of its page.
- **Its webhook's secret:** **Rotate webhook secret** makes a new one, which
  the repository's page shows once: give it to the forge's webhook.

#### [labctl](#tab/cli)

`rotate-secret` shows the new webhook secret once:

```sh
labctl git binding delete --project web
labctl git repo delete infra
labctl git repo rotate-secret infra
```

---

## Related

- [Troubleshooting](../operations/troubleshooting.md): a sync that fails, a
  webhook that doesn't arrive, a changed host key.
- [Playbooks](playbooks.md), [Platform playbooks](../admin/playbooks.md).
- [Resources](../deployments/resources.md), and their deployments.
