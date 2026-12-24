#!/usr/bin/env bash
# Writes NOTICE (REL-09): myLab's copyright, then every Go module that the
# binaries link, mylab-master, mylab-worker and labctl, on each platform
# that they're built for, with its version, its licences and their texts.
#
#   build/notice.sh           writes NOTICE
#   build/notice.sh --check   fails if NOTICE isn't what it would write
#
# Both fail on a module whose licence go-licenses can't tell, or one that
# isn't on the allow list below: licences that AGPL-3.0 code may link.
# GPL-2.0-only code may not, for one. A module with a licence that's
# compatible but not listed is added to the list with the reason, in the
# commit that adds the module.
#
# GO_LICENSES is the pinned go-licenses that "make notice" builds. The
# texts come from the module cache, so the modules must be downloaded.
set -euo pipefail
cd "$(dirname "$0")/.."

check=0
case "${1:-}" in
--check) check=1 ;;
"") ;;
*)
	echo >&2 "usage: $0 [--check]"
	exit 2
	;;
esac

go_licenses="${GO_LICENSES:?set GO_LICENSES to the go-licenses binary: make notice builds it}"
module="$(go list -m)"

# The platforms that each binary is built for: the Makefile's
# WORKER_PLATFORMS, which the master shares, and CLI_PLATFORMS.
server_platforms="linux/amd64 linux/arm64"
cli_platforms="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"

# The licences that may be linked, by their SPDX identifiers: the
# permissive ones, MPL-2.0, whose files stay under it, and OFL-1.1, the
# font that chroma's SVG output embeds.
allowed=" 0BSD Apache-2.0 BSD-2-Clause BSD-3-Clause CC0-1.0 ISC MIT MPL-2.0 OFL-1.1 Unlicense Zlib "

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# One line per module and licence: its path, version, licence file and
# licence. A module under two licences, such as code and a font, has two.
cat >"$tmp/row.tmpl" <<'EOF'
{{range .}}{{.Name}}	{{.Version}}	{{.LicensePath}}	{{.LicenseName}}
{{end}}
EOF

for platform in $cli_platforms; do
	pkgs=./cmd/labctl
	case " $server_platforms " in
	*" $platform "*) pkgs="./cmd/mylab-master ./cmd/mylab-worker $pkgs" ;;
	esac
	# The non-Go files that go-licenses can't read for imports, such as
	# assembly, are only warned of: its errors make the report fail below.
	# shellcheck disable=SC2086 # pkgs is a list of packages
	if ! GOOS="${platform%/*}" GOARCH="${platform#*/}" CGO_ENABLED=0 \
		"$go_licenses" report --ignore "$module" --template "$tmp/row.tmpl" $pkgs \
		>>"$tmp/rows" 2>"$tmp/err"; then
		cat >&2 "$tmp/err"
		echo >&2 "notice: go-licenses failed for $platform"
		exit 1
	fi
	if grep -q '^E' "$tmp/err"; then
		grep '^E' "$tmp/err" >&2
		echo >&2 "notice: go-licenses couldn't tell a licence for $platform"
		exit 1
	fi
done
# One line per module, with its licences joined.
LC_ALL=C sort -u "$tmp/rows" | awk -F'\t' -v OFS='\t' '
	NF == 0 { next }
	{ key = $1 OFS $2 OFS $3 }
	key == last { names = names ", " $4; next }
	last != "" { print last, names }
	{ last = key; names = $4 }
	END { if (last != "") print last, names }
' >"$tmp/modules"

status=0
while IFS=$'\t' read -r name version path licences; do
	if [[ -z "$path" || ! -f "$path" ]]; then
		echo >&2 "notice: $name $version has no licence file"
		status=1
		continue
	fi
	IFS=, read -ra list <<<"$licences"
	for l in "${list[@]}"; do
		l="${l# }"
		if [[ "$allowed" != *" $l "* ]]; then
			echo >&2 "notice: $name $version is under $l, which isn't on build/notice.sh's allow list"
			status=1
		fi
	done
done <"$tmp/modules"
if ((status)); then
	exit 1
fi

# Each licence text once, with the modules whose texts are the same but for
# their white space, in the order of the first module that has it.
while IFS=$'\t' read -r name version path licences; do
	sum="$(tr -s ' \t\r\n' ' ' <"$path" | sed 's/^ //; s/ $//' | cksum | tr ' ' -)"
	printf '%s\t%s\t%s\t%s\t%s\n' "$sum" "$name" "$version" "$path" "$licences"
done <"$tmp/modules" >"$tmp/sums"

{
	cat <<'EOF'
myLab
Copyright (C) 2026 The myLab authors

myLab is free software: you can redistribute it and/or modify it under the
terms of the GNU Affero General Public License, version 3, as published by
the Free Software Foundation, in LICENSE. It's distributed in the hope that
it will be useful, but WITHOUT ANY WARRANTY; without even the implied
warranty of MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
license for more details.

Its binaries, mylab-master, mylab-worker and labctl, link the Go standard
library and the Go modules below, each under its own licences, whose texts
follow the list, and then the modules' own NOTICE files. The images also
carry programs that aren't linked, Ansible among them, under their own
licences: THIRD-PARTY.md says which, and where their sources are.

build/notice.sh writes this file ("make notice"), and CI checks that it's
current: don't edit it by hand.

EOF
	printf '%-56s %-38s %s\n' "Module" "Version" "Licences"
	printf '%-56s %-38s %s\n' "Go's standard library" "$(go env GOVERSION)" "BSD-3-Clause"
	while IFS=$'\t' read -r name version path licences; do
		printf '%-56s %-38s %s\n' "$name" "$version" "$licences"
	done <"$tmp/modules"

	printf '\n\n'
	rule='================================================================================'
	printf '%s\n%s\n%s\n\n' "$rule" "Go's standard library $(go env GOVERSION)" "$rule"
	cat "$(go env GOROOT)/LICENSE"
	awk -F'\t' '!seen[$1]++ { print $1 }' "$tmp/sums" | while read -r sum; do
		printf '\n\n%s\n' "$rule"
		awk -F'\t' -v sum="$sum" '$1 == sum { printf "%s %s (%s)\n", $2, $3, $5 }' "$tmp/sums"
		printf '%s\n\n' "$rule"
		path="$(awk -F'\t' -v sum="$sum" '$1 == sum { print $4; exit }' "$tmp/sums")"
		# The text as it is, with a newline at its end and no
		# trailing spaces or carriage returns, the same with BSD's
		# tools and GNU's.
		awk '{ sub(/[ \t\r]+$/, ""); print }' "$path"
	done

	# The modules' own NOTICE files, which Apache-2.0 asks redistributions
	# to carry, beside their licences.
	while IFS=$'\t' read -r name version path licences; do
		for n in NOTICE NOTICE.txt NOTICE.md; do
			if [[ -f "$(dirname "$path")/$n" ]]; then
				printf '\n\n%s\n%s\n%s\n\n' "$rule" "$name $version: its $n" "$rule"
				awk '{ sub(/[ \t\r]+$/, ""); print }' "$(dirname "$path")/$n"
			fi
		done
	done <"$tmp/modules"
} >"$tmp/NOTICE"

if ((check)); then
	if ! diff -u NOTICE "$tmp/NOTICE" >"$tmp/diff"; then
		head -50 "$tmp/diff" >&2
		echo >&2 'notice: NOTICE is stale: run "make notice" and commit it'
		exit 1
	fi
	echo "NOTICE is current: $(wc -l <"$tmp/modules" | tr -d ' ') modules"
else
	cp "$tmp/NOTICE" NOTICE
	echo "wrote NOTICE: $(wc -l <"$tmp/modules" | tr -d ' ') modules"
fi
