#!/bin/sh
# Runs one acceptance scenario against Claude Code with the Chroniclr plugin.
#
#   tests/acceptance/run.sh <scenario> [runs]
#
# Environment: MODEL (default sonnet), OUT (default tests/acceptance/results).
# Each run gets a fresh copy of the fixture repository. Prompts are the
# scenario's prompt.txt, or session1.txt, session2.txt, ... run as separate
# sessions in the same repository. Transcripts, the final diff and a short
# summary are written under $OUT/<scenario>/<run>/. Judge them with the
# rubric in tests/acceptance/README.md.
#
# The script stops at once if the fixture corpus does not validate, since no
# result from a broken fixture means anything. A run where claude exits with
# an error or leaves a corpus that does not validate is reported, the other
# runs still go ahead, and the script exits 1 at the end.
set -eu

scenario=${1:?usage: run.sh <scenario> [runs]}
runs=${2:-1}
model=${MODEL:-sonnet}
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
sdir="$here/scenarios/$scenario"
[ -d "$sdir" ] || { echo "no scenario $scenario" >&2; exit 2; }
out=${OUT:-$here/results}/$scenario/$(date +%Y%m%dT%H%M%S)

bindir=$(mktemp -d)
(cd "$repo" && go build -o "$bindir/chroniclr" ./cmd/chroniclr)
PATH="$bindir:$PATH"
export PATH

failed=0
i=1
while [ "$i" -le "$runs" ]; do
    work=$(mktemp -d)
    dest="$out/$i"
    mkdir -p "$dest"
    cp -R "$here/fixture/." "$work/"
    mkdir -p "$work/.chroniclr"
    cp -R "$here/corpus/." "$work/.chroniclr/"
    [ -d "$sdir/corpus" ] && cp -R "$sdir/corpus/." "$work/.chroniclr/"
    printf 'schemaVersion: 1\n' > "$work/.chroniclr/config.yaml"
    printf '.local/\n' > "$work/.chroniclr/.gitignore"
    (cd "$work" && git init -q && git add -A && git -c user.name=fixture -c user.email=fixture@example.invalid commit -qm fixture)
    if ! (cd "$work" && chroniclr validate) > "$dest/validate-before.txt" 2>&1; then
        echo "fixture corpus for $scenario does not validate:" >&2
        cat "$dest/validate-before.txt" >&2
        exit 1
    fi

    n=0
    for prompt in $(ls "$sdir" | grep -E '^(prompt|session[0-9]+)\.txt$' | sort); do
        n=$((n + 1))
        (cd "$work" && claude -p \
            --setting-sources project,local \
            --plugin-dir "$repo/plugin" \
            --model "$model" \
            --permission-mode acceptEdits \
            --allowedTools "Bash(chroniclr:*)" "Bash(git log:*)" "Bash(git show:*)" "Bash(git diff:*)" "Bash(javac:*)" "Bash(java:*)" "Read" "Edit" "Write" "Glob" "Grep" \
            --output-format stream-json --verbose \
            < "$sdir/$prompt") > "$dest/session$n.jsonl" 2>&1 || {
            echo "session$n: claude exited with status $?" >> "$dest/errors.txt"
        }
    done

    (cd "$work" && git add -A && git diff --cached HEAD) > "$dest/diff.patch"
    (cd "$work" && chroniclr validate) > "$dest/validate-after.txt" 2>&1 || {
        echo "corpus does not validate after the run" >> "$dest/errors.txt"
    }
    "$here/summarize.sh" "$dest" > "$dest/summary.txt"
    echo "== $scenario run $i: $dest"
    cat "$dest/summary.txt"
    if [ -s "$dest/errors.txt" ]; then
        sed 's/^/FAILED: /' "$dest/errors.txt"
        failed=1
    fi
    rm -rf "$work"
    i=$((i + 1))
done
rm -rf "$bindir"
exit "$failed"
