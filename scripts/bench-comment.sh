#!/usr/bin/env bash
# Usage: scripts/bench-comment.sh <out-dir>
#
# Reports the comparison that scripts/bench.sh wrote into <out-dir> on a pull
# request, in a single comment that it edits on each run instead of adding
# another. It posts the comment only when a benchmark changed significantly.
# Once posted, the comment stays, and a later run without a change says so.
#
# It needs gh, and these variables: GH_TOKEN, GITHUB_REPOSITORY, PR_NUMBER,
# BASE_SHA and HEAD_SHA.
set -euo pipefail

if [ $# -ne 1 ]; then
  echo "usage: $0 <out-dir>" >&2
  exit 2
fi

OUT=$1
# shellcheck source=/dev/null
source "$OUT/settings"
# MARKER finds the comment again. It is invisible in the rendered comment.
MARKER='<!-- logi-benchmarks -->'

body=$(mktemp)
trap 'rm -f "$body"' EXIT

{
  echo "$MARKER"
  echo "### Benchmarks"
  echo
  echo "\`${HEAD_SHA:0:7}\` compared with the base, \`${BASE_SHA:0:7}\`, over"
  echo "$COUNT runs of each."
  echo
  if [ -s "$OUT/changes.tsv" ]; then
    echo "Changes of ${THRESHOLD}% or more, with p < $ALPHA:"
    echo
    echo "| Benchmark | Unit | Base | Head | Change |"
    echo "|---|---|--:|--:|--:|"
    while IFS=$'\t' read -r name unit base head delta; do
      echo "| \`$name\` | $unit | $base | $head | **$delta** |"
    done <"$OUT/changes.tsv"
  else
    echo "No change of ${THRESHOLD}% or more, with p < $ALPHA."
  fi
  echo
  echo "<details><summary>benchstat</summary>"
  echo
  echo '```'
  cat "$OUT/benchstat.txt"
  echo '```'
  echo
  echo "</details>"
} >"$body"

comments=repos/$GITHUB_REPOSITORY/issues/$PR_NUMBER/comments
ids=$(gh api --paginate "$comments" --jq \
  ".[] | select(.user.login == \"github-actions[bot]\")
       | select(.body | startswith(\"$MARKER\")) | .id")
id=${ids%%$'\n'*}

if [ -n "$id" ]; then
  gh api --method PATCH "repos/$GITHUB_REPOSITORY/issues/comments/$id" \
    -F body=@"$body" >/dev/null
  echo "updated comment $id" >&2
elif [ -s "$OUT/changes.tsv" ]; then
  gh api --method POST "$comments" -F body=@"$body" >/dev/null
  echo "posted a comment" >&2
else
  echo "no significant change, no comment" >&2
fi
