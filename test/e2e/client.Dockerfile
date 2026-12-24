# The end-to-end suite's client (test/e2e/compose.test.yaml), where labctl
# runs: the suite downloads it from the master under test, as users install
# it. Each of the suite's users has a HOME of their own in it.
#
# The base image is the VMs' (dev/vm.Dockerfile), pinned by digest, and
# bumped by hand with it (CONTRIBUTING.md).
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

# postgresql-client is psql, with which area 45 signs in to PgBouncer, as a
# client of postgres-server (RUN-11).
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl postgresql-client \
    && rm -rf /var/lib/apt/lists/*
