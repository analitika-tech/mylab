---
title: Deploy an app
description: Deploy a small website to the swarm as a stack, open it in your browser, change it and deploy it again without downtime, and read its logs.
---

What you deploy to a swarm is a **stack**: a Compose file, which lists the
app's services. This one, `hello`, is a web server, nginx, with a page of
its own, in three containers.

## 1. Write the Compose file

On your computer, make a directory called `hello`, and save this in it as
`compose.yaml`:

```yaml
services:
  web:
    image: nginx:1.30.9-alpine
    ports:
      - "80:80"
    configs:
      - source: page
        target: /usr/share/nginx/html/index.html
    healthcheck:
      test: ["CMD", "wget", "-q", "--spider", "http://127.0.0.1/"]
      interval: 5s
      start_period: 10s
    deploy:
      replicas: 3
      update_config:
        order: start-first
        failure_action: rollback
        monitor: 30s

configs:
  page:
    content: |
      <!doctype html>
      <html lang="en">
        <head>
          <meta charset="utf-8">
          <meta name="viewport" content="width=device-width, initial-scale=1">
          <title>Hello from mylab</title>
          <style>
            body { margin: 0; min-height: 100vh; display: grid; place-items: center;
                   background: #16161d; color: #dcdff0; font: 18px/1.6 system-ui, sans-serif; }
            main { max-width: 34rem; padding: 2rem; }
            h1 { margin: 0 0 1rem; font-size: 2.75rem; line-height: 1.15; }
            p { color: #a5a9c4; }
          </style>
        </head>
        <body>
          <main>
            <h1>Hello from mylab</h1>
            <p>nginx serves this page from three containers, on a Docker Swarm of three servers.</p>
            <p>Change this text in compose.yaml, and deploy it again.</p>
          </main>
        </body>
      </html>
```

`update_config` and `healthcheck` are what make an update safe: Swarm starts
a new container, waits until it answers, and only then stops an old one. If
the new version fails, Swarm goes back to the old one.

## 2. Deploy it

#### [Web UI](#tab/ui)

1. In the project, open **Stacks**, and choose **Create stack**.
2. Name it `hello`, paste the file into **Compose file**, and choose
   **Create stack**. The stack's page opens.
3. Under **Deployment**, choose **Deploy revision 1**, and wait until the
   deployment has succeeded. The stack's page then says so:

   ![The page of the stack hello, whose latest deployment succeeded](../images/first-steps/stack.webp)

#### [labctl](#tab/cli)

One command saves the file and deploys it. The stack gets its name from the
directory, `hello`:

```sh
labctl stack apply -f hello/compose.yaml --deploy --follow
```

It ends with `succeeded`.

---

## 3. Open it

Open `http://203.0.113.11` in your browser, with the address of one of your
servers. Use `http`, not `https`: this small app has no certificate.

![The app in the browser: Hello from mylab](../images/first-steps/app.webp)

Try the other two addresses as well: every server of the swarm answers,
whichever of them runs the containers.

#### [Web UI](#tab/ui)

**Cluster** shows the stack as **Healthy**, with **3 of 3 running**:

![The Cluster page, with the stack hello, healthy, and its service hello_web](../images/first-steps/deployed.webp)

#### [labctl](#tab/cli)

```sh
labctl service list
```

`hello_web` has 3 running of 3 desired.

---

## 4. Change it, and deploy again

In `compose.yaml`, change `<h1>Hello from mylab</h1>` to
`<h1>Hello again</h1>`.

#### [Web UI](#tab/ui)

1. On the stack's page, make the same change in the Compose file, and choose
   **Save revision**.
2. Choose **Preview deploy**, to see what would change, then **Deploy
   revision 2**.

#### [labctl](#tab/cli)

The first command shows what would change, and saves nothing. The second
deploys it:

```sh
labctl stack apply -f hello/compose.yaml --dry-run
labctl stack apply -f hello/compose.yaml --deploy --follow
```

---

Reload the page while it deploys: it answers all the time, and then says
**Hello again**. Each save is a **revision**, so you can go back to an
earlier one ([Stacks](../deployments/stacks.md#save-a-stack-and-its-revisions)).

## 5. Read its logs

#### [Web UI](#tab/ui)

On **Cluster**, open the stack `hello`, and choose **Logs** in the row of
`hello_web`. New lines appear as you reload the app.

#### [labctl](#tab/cli)

Ctrl-C ends it:

```sh
labctl logs hello_web --follow
```

---

The lines with `Wget` are the health check, which asks each container every
five seconds.

## Next

You've gone from an empty server to a running app. Next, let a push
[deploy it from git](deploy-from-git.md). Or [clean up](clean-up.md), if you
no longer need the servers.
