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
# not be resolved or read, so nothing could be established.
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

# Git reads path arguments and pathspecs relative to the working
# directory, and record paths are relative to the repository root.
if ! top=$(git rev-parse --show-toplevel) || ! cd "$top"; then
	echo "cannot find the root of the repository; whether published records changed cannot be established" >&2
	exit 2
fi

# Every Git call whose output decides the result is checked on its own: a
# failure to read means nothing was established (exit 2), never that no
# record changed or that a record is absent.
#
# Git is given no pathspec: which paths are records is decided here, so no
# setting of how Git reads pathspecs, such as GIT_LITERAL_PATHSPECS, can
# make the check pass without looking. A record is a file of a kind's
# directory of a corpus, which may be in any directory of the repository.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
record='(^|/)\.chroniclr/[^/]+/[^/]+\.yaml$'

if ! git ls-tree -r -z --name-only "$published" >"$tmp/published"; then
	echo "cannot list the records of $published; whether records were published cannot be established" >&2
	exit 2
fi
if ! git diff -z --no-renames --diff-filter=MDT --name-only "$before" "$after" >"$tmp/changed"; then
	echo "cannot compare $before with $after; whether published records changed cannot be established" >&2
	exit 2
fi

# Bash 3.2, as macOS ships it, has no associative arrays. A change touches
# few records, so each is looked up in the published list directly.
published_paths=()
while IFS= read -r -d '' path; do
	if [[ $path =~ $record ]]; then
		published_paths+=("$path")
	fi
done <"$tmp/published"

violations=()
while IFS= read -r -d '' path; do
	for p in ${published_paths[@]+"${published_paths[@]}"}; do
		if [ "$p" = "$path" ]; then
			violations+=("$path")
			break
		fi
	done
done <"$tmp/changed"

if [ ${#violations[@]} -gt 0 ]; then
	echo "These published records were changed, renamed or removed. Published records are never rewritten; add a record instead (supersede, withdraw, annotate or reframe a decision, or examine a source again):"
	printf '  %s\n' "${violations[@]}"
	exit 1
fi
