#!/usr/bin/env bash
# Usage: check-published-records.sh PUBLISHED BEFORE AFTER
#
# Fails when the change from BEFORE to AFTER modifies, renames or deletes a
# record file that is published, that is, present at PUBLISHED: the
# canonical branch as it was before the change. Records the change adds,
# and drafts it corrects or removes, pass. See Immutability in
# spec/semantics.md.
#
# The two states are compared directly, not from their merge base, so a
# history rewrite that drops a published record is caught too.
#
# Exit status: 0 no published record changed, 1 some did, 2 a commit could
# not be resolved, so nothing could be established.
set -euo pipefail

if [ $# -ne 3 ]; then
	echo "usage: $0 PUBLISHED BEFORE AFTER" >&2
	exit 2
fi
for ref in "$@"; do
	if ! git rev-parse --verify --quiet "$ref^{commit}" >/dev/null; then
		echo "cannot resolve $ref to a commit; whether records were published cannot be established" >&2
		exit 2
	fi
done
published=$1 before=$2 after=$3

violations=()
while IFS= read -r -d '' path; do
	if git cat-file -e "$published:$path" 2>/dev/null; then
		violations+=("$path")
	fi
done < <(git diff -z --no-renames --diff-filter=MDT --name-only "$before" "$after" -- ':(glob).chroniclr/*/*.yaml')

if [ ${#violations[@]} -gt 0 ]; then
	echo "These published records were changed, renamed or removed. Published records are never rewritten; add a record instead (supersede, withdraw, annotate or reframe):"
	printf '  %s\n' "${violations[@]}"
	exit 1
fi
