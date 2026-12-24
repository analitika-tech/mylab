# The platform image, which runs the master, and the worker's image, which
# labctl cluster connect runs inside a connected Kubernetes cluster (K8S-11).
# build.yml builds both for every release tag and every night, as
# candidates that the isolation test and the end-to-end suite test, and
# release.yml publishes a release's candidates once they've passed: no other
# image is published (REL-05). To build them locally, run "make image" and
# "make worker-image",
# which passes the same build information as the binaries get:
#
#   docker buildx build -f build/master.Dockerfile \
#     --build-arg VERSION=... --build-arg COMMIT=... --build-arg BUILT_AT=... .
#
# The stages:
#
# - build compiles the master, and isolation-build the runner's isolation
#   test, on the build machine's platform;
# - ansible installs Ansible into a venv, which runtime copies;
# - runtime is the platform image, and isolation-test is runtime with the
#   isolation test in it, which "make test-isolation" and the CI job
#   isolation run;
# - certs takes the CA certificates, and worker is the worker's image: the
#   worker binary that the master serves, of the target's platform, the
#   certificates, and nothing else.
#
# The last stage is runtime again, so a build without --target gives the
# platform image.
#
# The base images are pinned by digest, and bumped by hand, the tag and the
# digest together (CONTRIBUTING.md). The FROM lines spell them out rather
# than read them from an ARG, so that a search finds every pin. The golang tag's Go version must be the one
# go.mod's toolchain line names; the build stage checks it.
#
# There's no syntax directive on purpose: BuildKit's built-in Dockerfile
# frontend has every feature used here, so no unpinned frontend image is
# pulled.

FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie@sha256:523e75d7317f946a01ec5c2be132f9b54a7440a23c82cc1c05410652921e8001 AS build

# setcap, which gives the binaries their file capabilities. Only this stage
# has it.
RUN apt-get update \
    && apt-get install -y --no-install-recommends libcap2-bin \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src

# Download the modules in their own layer, which stays cached until go.mod
# or go.sum changes. go.sum doesn't exist while there are no dependencies.
COPY go.mod go.sum* ./

# The repository uses one Go version, go.mod's toolchain line, and CI tests
# with it. The golang image sets GOTOOLCHAIN=local, so a different Go here
# would build the master without a word. Fail instead.
RUN want="$(sed -n 's/^toolchain //p' go.mod)" have="$(go env GOVERSION)" \
    && if [ "$have" != "$want" ]; then \
        echo "the golang image has $have, but go.mod's toolchain line names ${want:-no version}: change both together" >&2; \
        exit 1; \
    fi

RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

# The licences that both images carry in /usr/share/doc/mylab/ (REL-09):
# myLab's, NOTICE, with the Go modules' that the binaries link,
# THIRD-PARTY.md, of what the images carry beside them, Ansible among it,
# and the licences of the web UI's files, which the master embeds. They're
# laid out here, readable by all, since COPY --chmod would give the
# directories that it creates the files' mode, which nobody can enter.
RUN install -d -m 0755 /doc/mylab/web \
    && install -m 0444 LICENSE NOTICE packaging/THIRD-PARTY.md /doc/mylab/ \
    && install -m 0444 internal/web/static/vendor/*-LICENSE.txt /doc/mylab/web/ \
    && install -m 0444 internal/web/static/fonts/OFL.txt /doc/mylab/web/IBM-Plex-OFL.txt

# The docs of the earlier releases (REL-04, DESIGN P29): of each minor line
# older than this version, the newest patch's, from its release tag. The
# context has no .git, so "make docs-versions" writes them into dist/docs/
# before the build, which .dockerignore lets in; a build without it
# carries none. They're laid out here, as the licences are: directories
# that anyone may enter and files that anyone may read, and nobody but root
# change.
RUN mkdir -p dist/docs \
    && cp -R dist/docs /docs \
    && find /docs -type d -exec chmod 0555 {} + \
    && find /docs -type f -exec chmod 0444 {} +

# The build stage runs on the build machine's platform and cross-compiles
# for the target's, as the Makefile builds the worker. The .git directory
# isn't in the build context, so the build information comes in as
# arguments.
ARG VERSION=0.0.0-dev
ARG COMMIT=unknown
ARG BUILT_AT=unknown

# The worker binaries that the master serves (P13), of the same commit and
# version: make worker-binaries cross-compiles one for each platform into
# dist/worker/, with SHA256SUMS and VERSION, which the master checks at
# startup (WRK-05). This step comes before the target's platform is
# declared, so a multi-platform build (REL-01) runs it once, and every
# platform's image carries the same bytes, which the release's assets are.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    make worker-binaries VERSION="$VERSION" COMMIT="$COMMIT" BUILT_AT="$BUILT_AT"

# labctl, which the master serves too (P27), likewise: one for each of its
# platforms, into dist/cli/ (REL-03).
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    make cli-binaries VERSION="$VERSION" COMMIT="$COMMIT" BUILT_AT="$BUILT_AT"

# The master starts runs as their uids, gives their workspaces to them and
# kills their processes (DESIGN §6.7), with these file capabilities. COPY
# keeps them, and changing the file's owner afterwards would clear them.
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS="$TARGETOS" GOARCH="$TARGETARCH" \
    make bin/mylab-master VERSION="$VERSION" COMMIT="$COMMIT" BUILT_AT="$BUILT_AT" \
    && setcap cap_setuid,cap_setgid,cap_chown,cap_kill=ep bin/mylab-master

# The runner's isolation test, as one binary with the master's file
# capabilities, so that it runs the executor as the master does.
FROM build AS isolation-build
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" \
    go test -c -tags isolation -o bin/runner-isolation.test ./internal/master/runner \
    && setcap cap_setuid,cap_setgid,cap_chown,cap_kill=ep bin/runner-isolation.test

# Ansible, in a venv at /opt/ansible: ansible-core from requirements.txt and
# the collections of requirements.yml (DESIGN §6.7). It runs on the target's
# platform, since some of the wheels are compiled code.
#
# - pip installs nothing but the files whose hashes requirements.txt lists:
#   wheels only, so that no package's build code runs, and no dependency that
#   the file doesn't pin.
# - ansible-galaxy checks each collection against the hash that Galaxy lists,
#   and the check after it fails the build when a collection is installed
#   at another version than requirements.yml's, or as an unpinned dependency.
#   Galaxy fails a download now and then (a 502 failed v0.2.0-rc.2's e2e
#   on Forgejo), and ansible-galaxy doesn't retry one: the install is tried
#   up to four times, and each try skips the collections installed already.
# - pip stays, pinned like the rest, since "mylab-master ansible python
#   install" uses it. mylab-ansible.pth adds the packages that it installs
#   after the venv's own (RUN-05).
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS ansible
RUN apt-get update \
    && apt-get install -y --no-install-recommends python3-venv \
    && rm -rf /var/lib/apt/lists/*
COPY build/ansible/requirements.txt build/ansible/requirements.yml build/ansible/mylab-ansible.pth /tmp/ansible/
ENV ANSIBLE_COLLECTIONS_PATH=/opt/ansible/collections \
    PIP_DISABLE_PIP_VERSION_CHECK=1
RUN python3 -m venv /opt/ansible \
    && /opt/ansible/bin/pip install --no-cache-dir --require-hashes --only-binary :all: --no-deps \
        -r /tmp/ansible/requirements.txt \
    && for attempt in 1 2 3 4; do \
        /opt/ansible/bin/ansible-galaxy collection install -r /tmp/ansible/requirements.yml \
            -p /opt/ansible/collections && break; \
        [ "$attempt" -lt 4 ] || exit 1; \
        echo "ansible-galaxy failed, attempt $attempt of 4: trying again in $((attempt * 15))s" >&2; \
        sleep $((attempt * 15)); \
    done \
    && /opt/ansible/bin/ansible-galaxy collection list --format json \
        | /opt/ansible/bin/python3 -c 'import json, sys, yaml; \
want = {c["name"]: c["version"] for c in yaml.safe_load(open(sys.argv[1]))["collections"]}; \
got = {n: c["version"] for path in json.load(sys.stdin).values() for n, c in path.items()}; \
sys.exit(None if got == want else f"the collections installed, {got}, are not those of requirements.yml, {want}")' \
        /tmp/ansible/requirements.yml \
    && install -m 0644 /tmp/ansible/mylab-ansible.pth /opt/ansible/lib/python3.*/site-packages/

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS runtime

# CA certificates, for TLS to the mail server and registries; Python, for
# Ansible; and the OpenSSH client, which Ansible connects with. No Docker
# CLI: the master never talks to Docker.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates openssh-client python3 \
    && rm -rf /var/lib/apt/lists/*

# No setuid or setgid programs, such as su or ssh-keysign: a run's processes
# can't gain a privilege through one.
RUN find / -xdev -perm /6000 -type f -exec chmod a-s {} +

# The master runs as mylab (uid and gid 10001). Its data directory,
# MYLAB_DATA_DIR, is private to it. The runs dir, MYLAB_RUNS_DIR, holds the
# runs' workspaces: run uids can reach their own, but can't list the
# others. /var/lib/mylab-ansible, a volume, holds the Ansible collections and
# Python packages that the operator installs (RUN-05): run uids read it, and
# only mylab writes to it. A new volume gets its owner and mode.
RUN groupadd --gid 10001 mylab \
    && useradd --uid 10001 --gid 10001 --no-log-init --no-create-home \
        --home-dir /var/lib/mylab --shell /usr/sbin/nologin mylab \
    && install -d -o mylab -g mylab -m 0700 /var/lib/mylab \
    && install -d -o mylab -g mylab -m 0711 /var/lib/mylab-runs \
    && install -d -o mylab -g mylab -m 0755 /var/lib/mylab-ansible

# The run uids, MYLAB_RUNNER_UIDS's default, each with a group of the same
# ID: Ansible and OpenSSH refuse to run as a uid without a passwd entry. To
# give the runs other uids, build an image with entries for them.
RUN for uid in 20001 20002 20003 20004; do \
        groupadd --gid "$uid" "mylab-run-$uid" \
        && useradd --uid "$uid" --gid "$uid" --no-log-init --no-create-home \
            --home-dir /nonexistent --shell /usr/sbin/nologin "mylab-run-$uid" \
        || exit 1; \
    done

COPY --from=ansible /opt/ansible /opt/ansible

# root owns the master's binary, and only the mylab group may run it: not
# the run uids. The master runs a run's kill helper as the run uid, with
# mylab as its only supplementary group, which the helper drops at once.
COPY --from=build --chown=root:mylab --chmod=0750 /src/bin/mylab-master /usr/local/bin/mylab-master

# The worker binaries, MYLAB_WORKER_BINARIES_DIR's default: root's, and
# read-only. Anyone may run them, as CI does to check their version.
COPY --from=build --chown=root:root --chmod=0555 /src/dist/worker/ /usr/share/mylab/worker/

# labctl, MYLAB_CLI_BINARIES_DIR's default. The master serves it from here,
# and only root can change it: the master checks it once, at startup.
COPY --from=build --chown=root:root --chmod=0555 /src/dist/cli/ /usr/share/mylab/cli/

# The docs of the earlier releases, MYLAB_DOCS_DIR's default (REL-04),
# which the master loads at startup, root's and read-only, as the build
# stage laid them out.
COPY --from=build --chown=root:root /docs/ /usr/share/mylab/docs/

# The licences (REL-09), as the build stage laid them out.
COPY --from=build --chown=root:root /doc/mylab/ /usr/share/doc/mylab/

ARG VERSION=0.0.0-dev
ARG COMMIT=unknown
ARG BUILT_AT=unknown
LABEL org.opencontainers.image.title="mylab-platform" \
      org.opencontainers.image.description="The myLab platform" \
      org.opencontainers.image.source="https://github.com/analitika-tech/myLab" \
      org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$COMMIT" \
      org.opencontainers.image.created="$BUILT_AT"

USER 10001:10001
EXPOSE 8080

# The image has no curl or wget: the master checks its own /readyz (REL-01).
# A start takes seconds, migrations included; until the first check passes,
# Docker checks every 2s for up to a minute.
HEALTHCHECK --interval=30s --timeout=5s --retries=3 --start-period=60s --start-interval=2s \
    CMD ["/usr/local/bin/mylab-master", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/mylab-master"]
CMD ["serve"]

# The runner's isolation test runs as the master does: as mylab, from a
# binary with the same owner, mode and file capabilities. The binary has the
# package's unit tests too, which the ENTRYPOINT leaves out.
FROM runtime AS isolation-test
HEALTHCHECK NONE
COPY --from=isolation-build --chown=root:mylab --chmod=0750 /src/bin/runner-isolation.test /usr/local/bin/runner-isolation.test
ENTRYPOINT ["/usr/local/bin/runner-isolation.test", "-test.run=^TestIsolation", "-test.v", "-test.count=1", "-test.timeout=10m"]
CMD []

# The CA certificates of the worker's image, which are the same on every
# platform: the build machine's platform installs them.
FROM --platform=$BUILDPLATFORM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS certs
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# The worker's image (K8S-11): static, without a shell, a package manager or
# a Docker client, run as a user without a name (65532) on a read-only root
# filesystem, which meets Pod Security's restricted profile. Its binary is
# the worker that the master serves for the platform, of dist/worker/, so a
# connected cluster's workers and the hosts' are the same bytes. It runs
# mylab-worker run --in-cluster, with the Kubernetes driver alone.
FROM scratch AS worker
ARG TARGETARCH
ARG VERSION=0.0.0-dev
ARG COMMIT=unknown
ARG BUILT_AT=unknown
LABEL org.opencontainers.image.title="mylab-worker" \
      org.opencontainers.image.description="The myLab worker, inside a connected Kubernetes cluster" \
      org.opencontainers.image.source="https://github.com/analitika-tech/myLab" \
      org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$COMMIT" \
      org.opencontainers.image.created="$BUILT_AT"
COPY --from=certs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
# An empty /tmp, where the pod mounts an emptyDir.
COPY --from=certs --chmod=1777 /tmp /tmp
COPY --from=build --chown=0:0 --chmod=0555 /src/dist/worker/linux/$TARGETARCH/mylab-worker /usr/local/bin/mylab-worker
# The licences, as in the platform image but for the web UI's (REL-09).
COPY --from=build --chown=0:0 /doc/mylab/LICENSE /doc/mylab/NOTICE /doc/mylab/THIRD-PARTY.md /usr/share/doc/mylab/
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/mylab-worker"]
CMD ["run", "--in-cluster"]

FROM runtime
