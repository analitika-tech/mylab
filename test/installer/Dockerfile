# The servers of the installer's tests (check.sh): a system's base image,
# with what install.sh needs but docker, for which testdata/docker stands in,
# and the tests' users.
ARG BASE
FROM ${BASE}
RUN set -eu; \
    if command -v apt-get; then \
        apt-get update; \
        apt-get install -y --no-install-recommends ca-certificates curl diffutils iproute2 openssl procps sudo; \
        rm -rf /var/lib/apt/lists/*; \
    else \
        dnf install -y diffutils findutils gawk iproute openssl procps-ng sudo tar; \
        command -v curl; \
        dnf clean all; \
    fi
RUN set -eu; \
    useradd -u 1001 admin; \
    useradd -u 1002 asked; \
    useradd -u 1003 plain; \
    printf 'asked:asked\nplain:plain\n' | chpasswd; \
    echo 'admin ALL=(ALL) NOPASSWD: ALL' >/etc/sudoers.d/admin; \
    echo 'asked ALL=(ALL) ALL' >/etc/sudoers.d/asked; \
    chmod 0440 /etc/sudoers.d/*
