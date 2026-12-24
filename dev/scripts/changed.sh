#!/bin/sh
# changed.sh MODE: the checks of the Go packages that the branch changes
# against origin/main, or BASE, for make vet-changed, lint-changed and
# test-changed (DEV-01). The whole suites run on the runners only.
#
#   list   prints the packages, as ./dir lines
#   vet    go vet, with the end-to-end suite's build tag
#   lint   golangci-lint, the binary that LINT names
#   test   go test of those that have tests, without -race, and without the
#          authorization matrix, which the runners' authz job runs
#
# A changed file counts for the package of its directory, or of the nearest
# directory above it that has Go files: a migration for internal/master/store,
# a template for its package of internal/web, a page of docs/site for
# docs/site. The changes are those since the branch left BASE, committed or
# not, and the untracked files. Deleted directories are left out.
set -eu

mode="${1:-list}"
cd "$(git rev-parse --show-toplevel)"
base="${BASE:-origin/main}"
mb="$(git merge-base "$base" HEAD)" || {
	echo >&2 "changed: no merge base with $base: set BASE, such as BASE=main"
	exit 1
}

pkgs="$(
	{
		git diff --name-only --no-renames "$mb"
		git ls-files --others --exclude-standard
	} | while IFS= read -r f; do
		d="$(dirname "$f")"
		while [ "$d" != . ]; do
			if [ -d "$d" ] && ls "$d"/*.go >/dev/null 2>&1; then
				echo "./$d"
				break
			fi
			d="$(dirname "$d")"
		done
	done | sort -u
)"

if [ -z "$pkgs" ]; then
	[ "$mode" = list ] || echo "$mode-changed: no Go package changed against $base"
	exit 0
fi

# The packages go into the commands' arguments one by one: none has a space.
# shellcheck disable=SC2086
case "$mode" in
list)
	echo "$pkgs"
	;;
vet)
	echo "go vet -tags e2e" $pkgs
	go vet -tags e2e $pkgs
	;;
lint)
	: "${LINT:?set LINT to golangci-lint: make lint-changed does}"
	echo "$LINT run" $pkgs
	"$LINT" run $pkgs
	;;
test)
	# The end-to-end suite's package has only files of its build tag: make
	# lab-test runs its areas.
	tested="$(go list -e -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' $pkgs)"
	if [ -z "$tested" ]; then
		echo "test-changed: none of the changed packages has tests:" $pkgs
		exit 0
	fi
	echo "go test -count=1 -timeout 20m -skip '^TestAuthorizationMatrix\$'" $tested
	go test -count=1 -timeout 20m -skip '^TestAuthorizationMatrix$' $tested
	;;
*)
	echo >&2 'usage: changed.sh list|vet|lint|test'
	exit 2
	;;
esac
