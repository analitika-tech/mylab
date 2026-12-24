# The dev lab's master (dev/compose.yaml): the Go toolchain, air, and what
# playbook runs need, Ansible and the OpenSSH client. The repository is
# mounted at /src, and air builds ./cmd/mylab-master, runs "serve", and does
# both again when the source changes (dev/air.toml).
#
# The golang image is the one build/master.Dockerfile uses: bump both
# together. air is pinned here, and updated by hand too (CONTRIBUTING.md).
# As in build/master.Dockerfile, there's no syntax directive.

FROM golang:1.27.5-trixie@sha256:523e75d7317f946a01ec5c2be132f9b54a7440a23c82cc1c05410652921e8001

RUN apt-get update \
    && apt-get install -y --no-install-recommends openssh-client python3-venv \
    && rm -rf /var/lib/apt/lists/*

# Ansible as build/master.Dockerfile installs it, where the runner looks for
# it: a venv at /opt/ansible, with ansible-core and the collections at the
# versions that build/ansible pins, and the .pth file that adds the Python
# packages installed beside them (RUN-05). dev/compose.yaml passes
# build/ansible as the build context "ansible".
COPY --from=ansible requirements.txt requirements.yml mylab-ansible.pth /tmp/ansible/
RUN python3 -m venv /opt/ansible \
    && /opt/ansible/bin/pip install --no-cache-dir --disable-pip-version-check --require-hashes \
        --only-binary :all: --no-deps -r /tmp/ansible/requirements.txt \
    && ANSIBLE_COLLECTIONS_PATH=/opt/ansible/collections /opt/ansible/bin/ansible-galaxy collection install \
        -r /tmp/ansible/requirements.yml -p /opt/ansible/collections \
    && install -m 0644 /tmp/ansible/mylab-ansible.pth /opt/ansible/lib/python3.*/site-packages/

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOBIN=/usr/local/bin go install github.com/air-verse/air@v1.67.4

# The data directory, a volume in the lab, is private to the master. What
# "mylab-master ansible" installs, another volume, anyone may read. The Go
# caches go to a volume too, so a new container doesn't start cold.
RUN install -d -m 0700 /var/lib/mylab \
    && install -d -m 0755 /var/lib/mylab-ansible \
    && install -d /var/cache/go

# air builds the master into /tmp/air (dev/air.toml). The link puts it on
# the PATH, for "docker compose exec master mylab-master <command>".
RUN ln -s /tmp/air/mylab-master /usr/local/bin/mylab-master

# - GOTOOLCHAIN=auto: build with the Go that go.mod's toolchain line names,
#   downloading it into the module cache if this image's Go is another one.
# - GOFLAGS=-buildvcs=false: git refuses the mounted repository, which
#   another user owns, and the master doesn't use VCS stamping anyway
#   (internal/platform/buildinfo).
ENV GOTOOLCHAIN=auto \
    GOFLAGS=-buildvcs=false \
    GOCACHE=/var/cache/go/build \
    GOMODCACHE=/var/cache/go/mod

WORKDIR /src
EXPOSE 8080
CMD ["air", "-c", "dev/air.toml"]
