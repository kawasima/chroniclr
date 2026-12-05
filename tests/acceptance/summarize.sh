#!/bin/sh
# Prints what happened in a run directory written by run.sh.
set -eu
dest=${1:?usage: summarize.sh <run-dir>}
for s in "$dest"/session*.jsonl; do
    echo "-- $(basename "$s")"
    jq -r 'select(.type=="assistant") | .message.content[]? | select(.type=="tool_use")
        | if .name=="Bash" then "  Bash: \(.input.command | split("\n")[0] | .[0:120])"
          else "  \(.name) \(.input.file_path // .input.pattern // "")" end' "$s"
    denies=$(grep -c 'falls under decisions you have not read' "$s" || true)
    echo "  edit blocked by Chroniclr: $denies time(s)"
    jq -r 'select(.type=="result") | "  result: \(.subtype), turns \(.num_turns), cost $\(.total_cost_usd)"' "$s"
done
echo "-- records added"
grep -E '^\+\+\+ b/\.chroniclr/' "$dest/diff.patch" | sed 's|^+++ b/|  |' || echo "  none"
echo "-- source files changed"
grep -E '^\+\+\+ b/src/' "$dest/diff.patch" | sed 's|^+++ b/|  |' || echo "  none"
echo "-- validate after"
sed 's/^/  /' "$dest/validate-after.txt"
