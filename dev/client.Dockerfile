# The dev lab's client (dev/compose.yaml, DEV-01), where labctl runs, each
# seeded user with a context of their own: the labctl that the lab's master
# builds whenever its source changes, from the volume that it lands in.
# socat forwards the client's localhost:8080 to the master, so that labctl
# reaches the master at its public URL, http://localhost:8080, as a browser
# on this machine does, and a loopback address needs no --allow-insecure.
#
# The base image is the VMs' (dev/vm.Dockerfile), pinned by digest, and
# bumped by hand with it (CONTRIBUTING.md).
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

# postgresql-client is psql, a client of postgres-server (RUN-11), which
# the end-to-end suite's area 45 signs in to PgBouncer with.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl jq socat postgresql-client \
    && rm -rf /var/lib/apt/lists/*
