#!/usr/bin/env bash
# Checks the DCO sign-off of a pull request's commits (CONTRIBUTING.md): each
# commit in BASE..HEAD but merges carries a "Signed-off-by:" line with its
# author's email address, as git commit -s writes it. ci.yml's dco job runs
# it on pull requests, with the pull request's base and head; locally,
# .github/scripts/check-dco.sh origin/main checks your branch.
#
# Usage: check-dco.sh BASE [HEAD]
#
# What it prints of a commit is its abbreviated hash and its author's email,
# after a fixed prefix, never the start of a line of the commit's own: a
# pull request's text could otherwise hold a workflow command for the runner.
set -euo pipefail

base="${1:?usage: check-dco.sh BASE [HEAD]}"
head="${2:-HEAD}"
prefix=
[[ "${GITHUB_ACTIONS:-}" == true ]] && prefix='::error::'

commits=() missing=0
while IFS= read -r commit; do
	commits+=("$commit")
done < <(git rev-list --no-merges "$base..$head")

for commit in ${commits[@]+"${commits[@]}"}; do
	email="$(git show -s --format=%ae "$commit")"
	if ! git show -s --format=%B "$commit" | grep -i '^Signed-off-by:' | grep -qiF "<$email>"; then
		echo "${prefix}check-dco: commit $(git rev-parse --short "$commit") has no Signed-off-by: line with its author's address, <$email>"
		missing=$((missing + 1))
	fi
done

if ((missing)); then
	echo "check-dco: $missing of the ${#commits[@]} commits lack a sign-off. Add it with git rebase --signoff onto the pull request's base, such as upstream/main, then push with --force-with-lease."
	exit 1
fi
echo "check-dco: all ${#commits[@]} commits are signed off"
