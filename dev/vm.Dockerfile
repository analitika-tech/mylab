# A dev lab "VM" (dev/compose.yaml): Debian with systemd as PID 1, sshd, and
# Docker Engine from Docker's apt repository. It stands in for a server that
# myLab manages: Ansible reaches it over SSH, and it joins a Swarm.
#
# Two targets:
# - bare: the VM without a container runtime, no Docker Engine and no
#   containerd, as a new server is before worker-install runs on it (WRK-08).
#   The lab's vm-5 and vm-6, and the end-to-end suite's, are of it.
# - vm, the last, so the default: the VM with Docker Engine. Its instructions
#   don't depend on bare's, so that adding bare didn't change its image, and
#   lab-up didn't recreate the VMs.
#
# - Every VM gets its own identity when it first starts. The image has no SSH
#   host keys, and its /etc/machine-id is empty. RES-02 refuses two servers
#   with the same host key.
# - The base image is pinned by digest. It, Docker Engine's major version
#   (vm/docker.pref) and Docker's apt key (below) are bumped by hand
#   (CONTRIBUTING.md).

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS bare

# Tells systemd that it runs in a container.
ENV container=docker

# The VM's packages, as vm's below, without Docker's.
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates curl dbus e2fsprogs iproute2 iptables openssh-server procps python3 \
        systemd systemd-sysv \
    && rm -rf /var/lib/apt/lists/*

COPY vm/mylab-lab-ssh.service /etc/systemd/system/mylab-lab-ssh.service
# The dev lab's worker reload (DEV-01): the units stay inactive where no
# build is mounted, as in the end-to-end suite.
COPY vm/mylab-dev-worker.path vm/mylab-dev-worker.service /etc/systemd/system/
COPY --chmod=0755 vm/mylab-dev-worker /usr/local/libexec/mylab-dev-worker
# k3s's containerd trusts the lab's registry, which serves plain HTTP, as
# vm's daemon.json has Docker do (K8S-06). k3s-cluster leaves the file.
COPY vm/k3s-registries.yaml /etc/rancher/k3s/registries.yaml

# vm's masked units, below, which say why.
RUN rm -f /etc/ssh/ssh_host_* /var/lib/dbus/machine-id \
    && : > /etc/machine-id \
    && systemctl enable mylab-lab-ssh.service mylab-dev-worker.path mylab-dev-worker.service \
    && systemctl mask \
        getty.target systemd-firstboot.service systemd-modules-load.service \
        systemd-binfmt.service proc-sys-fs-binfmt_misc.automount proc-sys-fs-binfmt_misc.mount \
        sys-kernel-config.mount sys-kernel-debug.mount sys-kernel-tracing.mount fstrim.timer \
        apt-daily.timer apt-daily-upgrade.timer

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS vm

# Tells systemd that it runs in a container.
ENV container=docker

# python3 is for Ansible, which runs its modules with it; e2fsprogs formats
# a data disk, as the e2e suite's loop disk (#204).
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates curl dbus e2fsprogs iproute2 iptables openssh-server procps python3 \
        systemd systemd-sysv \
    && rm -rf /var/lib/apt/lists/*

# Docker's apt key, pinned by checksum. If Docker replaces the key, the build
# fails until someone checks the new key's fingerprint against
# https://docs.docker.com/engine/install/debian/ and updates the checksum. The
# fingerprint today is 9DC8 5822 9FC7 DD38 854A E2D8 8D81 803C 0EBF CD88.
ADD --checksum=sha256:1500c1f56fa9e26b9b8f42452a553675796ade0807cdce11975eb98170b3a570 --chmod=0644 \
    https://download.docker.com/linux/debian/gpg /etc/apt/keyrings/docker.asc
COPY vm/docker.sources /etc/apt/sources.list.d/docker.sources
COPY vm/docker.pref /etc/apt/preferences.d/docker.pref
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        containerd.io docker-buildx-plugin docker-ce docker-ce-cli docker-compose-plugin \
    && rm -rf /var/lib/apt/lists/*

COPY vm/daemon.json /etc/docker/daemon.json
COPY vm/mylab-lab-ssh.service /etc/systemd/system/mylab-lab-ssh.service
# The dev lab's worker reload (DEV-01), as bare's.
COPY vm/mylab-dev-worker.path vm/mylab-dev-worker.service /etc/systemd/system/
COPY --chmod=0755 vm/mylab-dev-worker /usr/local/libexec/mylab-dev-worker

# The masked units:
# - getty.target, systemd-firstboot and systemd-modules-load fail in a
#   container: there's no console to log in on or answer prompts, and no
#   kernel modules to load.
# - The privileged container shares the host's kernel. systemd-binfmt would
#   register binary formats in it, and when the VM stops, unregister all of
#   them, the host's too: Docker Desktop's amd64 emulation would stop working
#   until Docker Desktop restarts. The kernel's debug filesystems aren't
#   needed, and fstrim would trim the host's filesystems through the volumes.
# - The apt timers would hold the dpkg lock while a playbook installs
#   packages.
RUN rm -f /etc/ssh/ssh_host_* /var/lib/dbus/machine-id \
    && : > /etc/machine-id \
    && systemctl enable mylab-lab-ssh.service mylab-dev-worker.path mylab-dev-worker.service \
    && systemctl mask \
        getty.target systemd-firstboot.service systemd-modules-load.service \
        systemd-binfmt.service proc-sys-fs-binfmt_misc.automount proc-sys-fs-binfmt_misc.mount \
        sys-kernel-config.mount sys-kernel-debug.mount sys-kernel-tracing.mount fstrim.timer \
        apt-daily.timer apt-daily-upgrade.timer

# systemd shuts down cleanly on this signal.
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
