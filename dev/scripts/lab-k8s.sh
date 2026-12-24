#!/usr/bin/env bash
# make lab-k8s: the dev lab's Kubernetes project, kube (K8S-02). It starts
# the VMs without a container runtime, vm-5 and vm-6, and vm-7 too with
# K8S_HA=1; makes them kube's servers, through the API, with labctl, as a
# user would: vm-5 its control plane, or vm-5 to vm-7 with K8S_HA=1, and
# vm-6 an agent otherwise; installs their workers; and runs k3s-cluster.
# Then it gives kube the lab registry's credentials, creates the namespace
# shop, and deploys whoami there, from k8s/whoami.yaml (K8S-10), as the
# Swarm lab has hello. Running it again changes nothing that's as it
# should be.
#
# labctl logs in to LAB_URL, http://localhost:8080 unless it's set, as
# LAB_ADMIN_EMAIL with LAB_ADMIN_PASSWORD, dev/README.md's admin unless
# they're set, with a HOME of its own, dev/.secrets/lab-k8s-home: the
# machine's labctl config is yours. kube's SSH key is the lab's own,
# dev/.secrets/lab_ed25519, which root on every VM authorizes.
set -euo pipefail

cd "$(dirname "$0")/.."
url="${LAB_URL:-http://localhost:8080}"
email="${LAB_ADMIN_EMAIL:-admin@lab.test}"
password="${LAB_ADMIN_PASSWORD:-correct horse battery staple}"
labctl_bin="$(cd .. && pwd)/bin/labctl"
home="$PWD/.secrets/lab-k8s-home"
mkdir -p "$home"
chmod 0700 "$home"

log() { echo "lab-k8s: $*"; }
die() {
	echo >&2 "lab-k8s: $*"
	exit 1
}
lab() { HOME="$home" "$labctl_bin" "$@"; }

vms=(vm-5 vm-6)
profiles=(--profile bare)
if [[ -n "${K8S_HA:-}" ]]; then
	vms+=(vm-7)
	profiles+=(--profile k8s-ha)
fi

log "starting ${vms[*]}"
BUILDX_NO_DEFAULT_ATTESTATIONS=1 docker compose -f compose.yaml "${profiles[@]}" up -d --build --wait --wait-timeout 300 "${vms[@]}"

# A device login, which the admin approves through the API with a password
# session that ends right after.
if ! lab auth status >/dev/null 2>&1; then
	log "logging labctl in to $url as $email"
	out="$(mktemp)"
	trap 'rm -f "$out"' EXIT
	lab login "$url" --no-browser >"$out" 2>&1 &
	login=$!
	code=""
	for _ in $(seq 1 50); do
		code="$(sed -n 's/^ *Code: *//p' "$out")"
		[[ -n "$code" ]] && break
		sleep 0.2
	done
	[[ -n "$code" ]] || die "labctl login printed no code: $(cat "$out")"
	token="$(jq -n --arg email "$email" --arg password "$password" '{email: $email, password: $password}' |
		curl -fsS "$url/api/v1/auth/password" -H 'Content-Type: application/json' -d @- | jq -r .token)"
	curl -fsS "$url/api/v1/auth/device-logins/approve" -H "Authorization: Bearer $token" \
		-H 'Content-Type: application/json' -d "$(jq -n --arg code "$code" '{user_code: $code}')" >/dev/null
	curl -fsS -X POST "$url/api/v1/auth/sign-out" -H "Authorization: Bearer $token" >/dev/null
	unset token
	wait "$login" || die "labctl login failed: $(cat "$out")"
fi

if ! lab project get kube >/dev/null 2>&1; then
	log "creating the project kube"
	lab project create kube --cluster-type kubernetes --description "The dev lab's Kubernetes project (make lab-k8s)" >/dev/null
fi
if ! lab ssh-key get lab --project kube >/dev/null 2>&1; then
	lab ssh-key create lab --private-key-file .secrets/lab_ed25519 --project kube >/dev/null
fi

for vm in "${vms[@]}"; do
	n="${vm#vm-}"
	role=worker
	if [[ "$vm" == vm-5 || -n "${K8S_HA:-}" ]]; then
		role=manager
	fi
	if lab server get "$vm" --project kube >/dev/null 2>&1; then
		lab server update "$vm" --cluster-role "$role" --project kube >/dev/null
		continue
	fi
	fingerprint="$(docker compose -f compose.yaml exec -T "$vm" ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub | awk '{print $2}')"
	log "adding $vm, $role, whose host key is $fingerprint"
	lab server create "$vm" --address "10.213.0.1$n" --ssh-user root --ssh-key lab --cluster-role "$role" \
		--expected-host-key-fingerprint "$fingerprint" --project kube >/dev/null
done

log "installing the workers"
lab run worker-install --builtin --follow --project kube
log "forming the cluster"
lab run k3s-cluster --builtin --follow --project kube

# whoami, from the lab registry, which refuses anonymous pulls: its
# credentials reach the cluster as the resource's pull secret.
if ! lab registry get lab --project kube >/dev/null 2>&1; then
	log "adding the lab registry"
	lab registry create lab --url http://registry:5000 --username lab --password-file .secrets/registry-password \
		--project kube >/dev/null
fi
if ! lab namespace get shop --project kube >/dev/null 2>&1; then
	log "creating the namespace shop"
	lab namespace create shop --description "The dev lab's shop (make lab-k8s)" --project kube >/dev/null
fi
log "deploying whoami in shop"
lab resource apply -f k8s/whoami.yaml --project kube
lab deploy whoami --follow --project kube
log "kube's cluster is formed, with whoami in shop: labctl inventory --project kube, or make lab-ssh N=5, then k3s kubectl get pods -n shop"
