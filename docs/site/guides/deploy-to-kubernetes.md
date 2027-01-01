---
title: Deploy to Kubernetes
description: Take whoami, a small web service, from a YAML file to a deployed resource of a Kubernetes project, answering through its Ingress, then change it, preview the change, and remove it.
---

This guide takes **whoami**, a small web service that answers with what it
sees of each request, from a YAML file to a deployed
[resource](../deployments/resources.md) of a Kubernetes project: a
Deployment, its Service, and an Ingress, in the namespace `shop`, answering
through k3s's Traefik.

> [!NOTE]
> Each step has its Web UI and its `labctl` tabs: choose the one that you use.

## From a bare server

The whole path, from servers with nothing on them to whoami answering, each
step on its own page:

1. Create a project with the project type **Kubernetes**
   ([Projects](../administration/projects.md)).
2. Give it an SSH key, and add its servers, with the cluster role `manager`
   for the control plane and `worker` for an agent
   ([Servers and SSH keys](../getting-started/concepts.md#servers-and-ssh-keys)).
3. Install their workers, which need no container runtime
   ([Install the workers](worker-install.md)).
4. Form the cluster with k3s ([Form a Kubernetes cluster](k3s-cluster.md)):
   the control-plane workers get their Kubernetes credentials.
5. Add the registry of your images, if it's private
   ([Variables and registries](../getting-started/concepts.md#variables-and-registries)).
6. Then this guide: a namespace, a resource, its deploy.

Once whoami runs, read its [logs, and open a terminal](../monitoring/logs-and-terminals.md),
refresh it to the image that its tag names now, by hand or from your
registry's [webhook](../administration/webhooks.md), and see the whole
project in its [inventory](../monitoring/inventory.md).

## Before you start

- A Kubernetes project, whose cluster
  [`k3s-cluster`](k3s-cluster.md) has formed, with a control-plane node's
  worker connected.
- `namespaces.manage`, `resources.create`, `resources.update`,
  `deployments.create` and `resources.undeploy`, which `maintainer` and
  `owner` have.
- The web UI, or `labctl`, logged in, with the project as its default:
  `labctl project use <project>`.

## 1. Create the namespace

#### [Web UI](#tab/ui)

Open **Deployments → Namespaces**, choose **Create namespace**, name it
`shop`, describe it as "The shop", and choose **Create namespace**.

#### [labctl](#tab/cli)

```sh
labctl namespace create shop --description "The shop"
```

---

mylab creates `shop` in the cluster, and lets its workers manage what's in
it ([Namespaces](../deployments/namespaces.md)).

## 2. Write the file

Save this as `whoami.yaml`: `labctl` names the resource after the file, and
in the web UI you paste it into **Create resource**.

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: whoami
  namespace: shop
spec:
  replicas: 1
  selector:
    matchLabels:
      app: whoami
  template:
    metadata:
      labels:
        app: whoami
    spec:
      containers:
        - name: whoami
          image: traefik/whoami:v1.12.0
          ports:
            - containerPort: 80
          resources:
            requests:
              cpu: 10m
              memory: 16Mi
---
apiVersion: v1
kind: Service
metadata:
  name: whoami
  namespace: shop
spec:
  selector:
    app: whoami
  ports:
    - port: 80
      targetPort: 80
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: whoami
  namespace: shop
spec:
  rules:
    - host: whoami.example.com
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: whoami
                port:
                  number: 80
```

## 3. Validate it

#### [Web UI](#tab/ui)

Open **Deployments → Resources**, choose **Create resource**, name it
`whoami`, paste the file into **File**, and choose **Validate**: "File
valid.", with its three objects.

#### [labctl](#tab/cli)

```sh
labctl resource validate -f whoami.yaml
```

`whoami.yaml is valid.`

---

Each problem prints at its line and column, with its
code; the warnings, such as an image without a tag, don't refuse the file
([What's refused](../deployments/resources.md#whats-refused)).

## 4. Save it

#### [Web UI](#tab/ui)

On the same form, choose **Create resource**. The resource's page shows
revision 1, and its three objects under **Objects**.

#### [labctl](#tab/cli)

```sh
labctl resource apply -f whoami.yaml
```

---

The resource `whoami`, revision 1, with its three objects:

```text
Name:      whoami
Revision:  1

KIND        NAMESPACE  NAME    GROUP              VERSION
Deployment  shop       whoami  apps               v1
Ingress     shop       whoami  networking.k8s.io  v1
Service     shop       whoami                     v1
```

## 5. Deploy it

#### [Web UI](#tab/ui)

On the resource's page, choose **Deploy revision 1**. The deployment's page
follows its output live.

#### [labctl](#tab/cli)

```sh
labctl deploy whoami --follow
```

---

A worker on a control-plane node applies the three objects, and waits until
whoami's pod is ready:

```text
[mylab] deploying revision 1 of the resource whoami
[mylab] variables: none
[mylab] on the server vm-5, by its worker 0193…
Service shop/whoami created
Deployment shop/whoami created
Ingress shop/whoami created
Deployment shop/whoami: 1 of 1 updated, 0 available
Deployment shop/whoami: 1 of 1 updated, 1 available
```

`labctl deployment list whoami` lists it, `succeeded`. A pod that doesn't
come up fails the deploy with its reason, such as `ImagePullBackOff`
([When a deploy fails](../deployments/resources.md#when-a-deploy-fails)).

## 6. Open it

k3s's Traefik answers on port 80 of every node, and routes by the Ingress's
host. Ask any node for `whoami.example.com`:

```sh
curl -H 'Host: whoami.example.com' http://<a node's address>/
```

```text
Hostname: whoami-7c9d8f6b5-x2k4p
IP: 10.42.0.12
GET / HTTP/1.1
Host: whoami.example.com
…
```

To open it in a browser, point `whoami.example.com` at a node, in your DNS or
your `/etc/hosts`.

## 7. Change it, and preview the change

Set `replicas: 2`, then ask what a deploy of the file would do.

#### [Web UI](#tab/ui)

On the resource's page, set `replicas: 2` in **File**, and choose **Save
revision**: revision 2. Then choose **Preview deploy**: the Deployment is
**Changed**, `spec.replicas` from `1` to `2`, and the Service and the
Ingress are **Unchanged**. Choose **Deploy revision 2** below it.

To go back, open **Revisions**, then revision 1, and choose **Restore
revision 1**, which saves its content as revision 3; then deploy it.

#### [labctl](#tab/cli)

Preview the file before saving it:

```sh
labctl resource diff whoami -f whoami.yaml
```

```text
Deployment shop/whoami: changed
  spec.replicas
    - 1
    + 2
Service shop/whoami: unchanged
Ingress shop/whoami: unchanged
```

It exits with 2, since something would change, and changes nothing. Save the
file as revision 2, and deploy it:

```sh
labctl resource apply -f whoami.yaml --deploy --follow
```

To go back, `labctl revision restore whoami 1 --deploy --follow` saves
revision 1's content as revision 3, and deploys it.

---

Remove the Ingress from the file and deploy it again: the output says
`Ingress shop/whoami pruned`, and it's gone from the cluster. A
PersistentVolumeClaim would stay, with its data
([Pruning](../deployments/resources.md#pruning-and-why-pvcs-stay)).

## 8. Remove it

#### [Web UI](#tab/ui)

On the resource's page, choose **Remove from the cluster**, type `whoami`,
and choose **Remove from the cluster**. Once the removal has succeeded,
choose **Delete resource** on its page, and confirm.

#### [labctl](#tab/cli)

```sh
labctl resource undeploy whoami --confirm whoami --follow
labctl resource delete whoami
```

---

The undeploy deletes whoami's objects from the cluster; its PVCs, if it had
any, would stay unless `--delete-volumes`. Then the resource can be deleted,
with its revisions.

## Next

- [The cluster](../monitoring/cluster.md): the namespaces' trees, a pod's
  detail, Pull latest image, and Restart.
- [Logs and terminals](../monitoring/logs-and-terminals.md).
- [The inventory](../monitoring/inventory.md): what the project has, and what
  needs attention.
- [Resources](../deployments/resources.md): variables and secrets, the
  config hash that rolls pods out when a value changes, pull secrets for
  private registries, and what's refused.
- [Troubleshooting](../operations/troubleshooting.md#deploys): a rollout that fails,
  a field-manager conflict, and `ImagePullBackOff`.
