#!/usr/bin/env bash
# Fails when a tracked file names what only the maintainers' own setup has,
# which a public repository mustn't: the hosts, addresses and VPN of their
# network, the company outside the repository's own paths, and people's email
# addresses. It also fails while a placeholder that must be filled in before
# a release is in the tree, such as CODE_OF_CONDUCT.md's contact address.
# ci.yml's public job runs it, on every pull request and for every release.
# "make public-check" runs it locally.
#
# Each rule is a pattern, matched without regard to case in every tracked
# text file but this one, and an allow-list: the matches that are
# legitimate, which are taken out of the line before the pattern is tried
# again. What's allowed:
# - Forgejo, a forge that GitOps supports, and the dev lab's and the
#   end-to-end suite's test forge: the word, the lab's service name
#   (forgejo:3000), and a host named forgejo under a name that's reserved for
#   examples and tests (RFC 2606, RFC 6761), such as forgejo.example.com or
#   forgejo.test. Any other forgejo host is a real one.
# - The company's name as a word on its own, such as the README's story of
#   how myLab came about, in the repository's own paths, on GitHub and on
#   GHCR, in the skillset's path on GitHub (github.com/analitika-tech/
#   mylab-skillset), in the docs' example repository's
#   (github.com/analitika-tech/mylab-example), and in the project's public
#   contact address,
#   support@analitika.tech.
#   Any other host, domain, path or address of the company's is a real one.
# - Addresses: examples use the documentation ranges (RFC 5737), or the dev
#   lab's and Docker's private ones. VPNs such as mesh VPNs hand out
#   100.64.0.0/10, and offices and homes use 192.168.0.0/16: only the few
#   that the code names on purpose are allowed.
# - An email address at a reserved domain (example.com, example.org,
#   example.net, .example, .test, .invalid, .localhost), git@ in an SSH URL,
#   a URL's user info, OpenSSH's algorithm names, and the project's public
#   contact address, support@analitika.tech. The licences of third
#   parties (NOTICE, LICENSE, the vendored files' licences) are exempt.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

# The end of a host's name: no more of it follows, though a sentence's full
# stop may.
end='(?![a-z0-9-]|\.[a-z0-9])'
reserved="(example|test|invalid|localhost|example\\.(com|net|org))$end"
failed=0

# rule NAME PREFILTER PATTERN ALLOW ADVICE [PATHSPEC...] reports the matches
# of PATTERN (Perl) that aren't ALLOW's, on the lines of the tracked files
# that PREFILTER (an extended regexp, for git grep) matches.
rule() {
	local name="$1" prefilter="$2" pattern="$3" allow="$4" advice="$5" hits
	shift 5
	hits="$(git grep -nIiE -e "$prefilter" -- . ':!build/check-public.sh' "$@" |
		PATTERN="$pattern" ALLOW="$allow" perl -ne '
			my ($where, $text) = /^([^:]+:[0-9]+):(.*)$/ or next;
			$text =~ s/$ENV{ALLOW}//gi if length $ENV{ALLOW};
			print "  $where: $&\n" while $text =~ /$ENV{PATTERN}/gi;
		' || true)"
	if [[ -n "$hits" ]]; then
		printf '%s: %s\n%s\n' "$name" "$advice" "$hits"
		failed=1
	fi
}

rule "a real Forgejo host" 'forgejo[.]' \
	'forgejo(\.[a-z0-9-]+)+' \
	"forgejo(\.[a-z0-9-]+)*\.$reserved|forgejo\.(go|ya?ml|json|md|sh|sql|txt)$end" \
	'name an example host instead, such as forgejo.example.com or forge.example.test'

rule "a ticket of the maintainers' Forgejo" 'forgejo ?#' \
	'forgejo ?#[0-9]+' '' \
	"the repository's issues are GitHub's: name one by its URL, or say what it decided"

rule "a host of an internal domain" '[.]internal' \
	'[a-z0-9-]+(\.[a-z0-9-]+)*\.internal(?![a-z0-9-])' \
	"host\.docker\.internal$end|([a-z0-9-]+\.)*lab\.internal$end" \
	'name an example host instead, such as server.example.com, or the tests'\'' cluster domain lab.internal'

rule "a host named after the maintainers' servers" '-vps-' \
	'[a-z0-9]+-vps-[a-z0-9-]+' '' \
	'name an example host instead, such as vm-1'

rule "a host, path or address of the company's" 'analitika' \
	'analitika' \
	'(github\.com|ghcr\.io)/analitika-tech/mylab(?![a-z0-9_-])|github\.com/analitika-tech/mylab-(skillset|example)(?![a-z0-9_-])|support@analitika\.tech(?![a-z0-9-]|\.[a-z0-9])|(?<![a-z0-9_.@/-])analitika(?![a-z0-9_-]|\.[a-z0-9])' \
	'the name on its own, github.com/analitika-tech/mylab, github.com/analitika-tech/mylab-skillset, github.com/analitika-tech/mylab-example, ghcr.io/analitika-tech/mylab and support@analitika.tech are allowed: use "Example Co" or example-org in examples'

rule "the maintainers' VPN" 'netbird' \
	'netbird' '' \
	'a VPN is the operator'\''s choice: name none, or a generic "VPN"'

rule "the maintainers' sandbox" 'test-lab' \
	'test-lab' '' \
	'name the dev lab, or an example host'

rule "a VPN's address (100.64.0.0/10)" '100[.]' \
	'(?<![0-9.])100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.[0-9]{1,3}\.[0-9]{1,3}(?![0-9])' \
	'(?<![0-9.])(100\.64\.0\.1|100\.100\.100\.(199|200|201))(?![0-9]|\.[0-9])' \
	'use a documentation address in examples: 192.0.2.x, 198.51.100.x or 203.0.113.x'

rule "a LAN's address (192.168.0.0/16)" '192[.]168[.]' \
	'(?<![0-9.])192\.168\.[0-9]{1,3}\.[0-9]{1,3}(?![0-9])' \
	'(?<![0-9.])192\.168\.1\.1(?![0-9]|\.[0-9])' \
	'use a documentation address in examples: 192.0.2.x, 198.51.100.x or 203.0.113.x' \
	':!internal/master/webhooks/testdata/'

rule "an email address" '@[a-z0-9-]+[.][a-z]' \
	'[a-z0-9._%+-]+@[a-z0-9-]+(\.[a-z0-9-]+)*\.[a-z]{2,}(?![a-z0-9-])' \
	"[a-z0-9._%+-]+@([a-z0-9-]+\.)*$reserved|(?<![a-z0-9._%+-])git@[a-z0-9.-]+|://[^/@\s]+@[a-z0-9.-]+|[a-z0-9.-]+@openssh\.com|(?<![a-z0-9._%+-])support@analitika\.tech(?![a-z0-9-]|\.[a-z0-9])" \
	'use an address at a reserved domain, such as ada@example.com or admin@lab.test' \
	':!NOTICE' ':!LICENSE' ':(exclude,glob)**/*LICENSE*'

rule "a placeholder to fill in before a release" '\[CONTACT ADDRESS\]' \
	'\[CONTACT ADDRESS\]' '' \
	"the code of conduct's contact address is pending: a maintainer replaces the placeholder with the project's address"

if ((failed)); then
	echo "check-public: tracked files name what a public repository mustn't (build/check-public.sh says what's allowed)" >&2
	exit 1
fi
echo "check-public: no internal names in the $(git ls-files | wc -l | tr -d ' ') tracked files"
