#!/usr/bin/env bash
# make lab-ext-k8s: a customer's existing Kubernetes cluster, ext-k8s, for
# the dev lab's connected project (K8S-11). It starts k3s's own image, which
# the lab doesn't form; builds the worker's image, tagged with the version
# of the worker that the lab's master serves, the VERSION that its build
# lands (dev/scripts/lab-build.sh), and loads
# it into ext-k8s's containerd, since nothing publishes it; lets ext-k8s's
# pods resolve the master's name, as a customer's DNS does; and writes the
# admin's kubeconfig, dev/.secrets/ext-admin.yaml, for labctl on this
# machine. dev/README.md connects it. Running it again changes nothing that's
# as it should be.
#
# LAB_MASTER names the container of the master whose workers connect, the
# lab's own unless it's set, and LAB_WORKER_HOST the host name of its
# MYLAB_WORKER_URL, master's unless it's set.
set -euo pipefail

cd "$(dirname "$0")/.."
master="${LAB_MASTER:-mylab-lab-master-1}"
worker_host="${LAB_WORKER_HOST:-master}"
log() { echo "lab-ext-k8s: $*"; }
die() {
	echo >&2 "lab-ext-k8s: $*"
	exit 1
}

version="$(docker exec "$master" cat /var/lib/mylab-dev/worker/VERSION 2>/dev/null)" ||
	die "the master $master serves no worker binaries yet: make lab-up starts it, and its build lands them"
image="mylab-worker:$version"
log "building $image"
(cd .. && BUILDX_NO_DEFAULT_ATTESTATIONS=1 docker buildx build --load --quiet -f build/master.Dockerfile --target worker \
	-t "$image" --build-arg VERSION="$version" .) >/dev/null

log "starting ext-k8s"
docker compose -f compose.yaml --profile ext-k8s up -d --wait --wait-timeout 300 ext-k8s
log "loading $image into ext-k8s"
docker save "$image" | docker compose -f compose.yaml exec -T ext-k8s ctr -n k8s.io images import - >/dev/null

ip="$(docker inspect -f '{{with index .NetworkSettings.Networks "mylab-lab"}}{{.IPAddress}}{{end}}' "$master" 2>/dev/null)" ||
	die "there's no master $master: make lab-up starts the lab's"
[[ -n "$ip" ]] || die "$master isn't on the lab's network"
log "ext-k8s's pods resolve $worker_host as $ip"
docker compose -f compose.yaml exec -T ext-k8s kubectl apply -f - >/dev/null <<YAML
apiVersion: v1
kind: ConfigMap
metadata:
  name: coredns-custom
  namespace: kube-system
data:
  mylab.server: |
    $worker_host:53 {
      hosts {
        $ip $worker_host
      }
    }
YAML
docker compose -f compose.yaml exec -T ext-k8s kubectl -n kube-system rollout restart deployment/coredns >/dev/null
docker compose -f compose.yaml exec -T ext-k8s kubectl -n kube-system rollout status deployment/coredns --timeout=2m >/dev/null

docker compose -f compose.yaml exec -T ext-k8s cat /etc/rancher/k3s/k3s.yaml |
	sed 's#https://127.0.0.1:6443#https://127.0.0.1:6444#' >.secrets/ext-admin.yaml
chmod 0600 .secrets/ext-admin.yaml
log "ext-k8s is ready: its admin's kubeconfig is dev/.secrets/ext-admin.yaml; dev/README.md connects it"
