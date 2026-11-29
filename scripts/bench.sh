#!/usr/bin/env bash
# Usage: scripts/bench.sh <base-ref> <out-dir>
#
# Compares the benchmarks of the working tree against <base-ref>. It builds the
# test binaries of both trees, then runs them in alternation, BENCH_COUNT times
# each (default 6), so that a slow spell on the machine hits both sides alike.
#
# It writes into <out-dir>:
#   base.txt, head.txt  the raw benchmark output of each side
#   benchstat.txt       benchstat's comparison
#   changes.tsv         one line per significant change of at least
#                       BENCH_THRESHOLD percent (default 5): benchmark, unit,
#                       base, head, delta. Empty when nothing changed.
set -euo pipefail

if [ $# -ne 2 ]; then
  echo "usage: $0 <base-ref> <out-dir>" >&2
  exit 2
fi

BASE_REF=$1
OUT=$(mkdir -p "$2" && cd "$2" && pwd)
COUNT=${BENCH_COUNT:-6}
THRESHOLD=${BENCH_THRESHOLD:-5}
HEAD_DIR=$(git rev-parse --show-toplevel)

log() { printf '==> %s\n' "$*" >&2; }

WORK=$(mktemp -d)
BASE_DIR=$WORK/base
cleanup() {
  git -C "$HEAD_DIR" worktree remove --force "$BASE_DIR" 2>/dev/null || true
  rm -rf "$WORK"
}
trap cleanup EXIT

git -C "$HEAD_DIR" worktree add --quiet --detach "$BASE_DIR" "$BASE_REF"

# build <side> <tree>: compiles a test binary for each package of <tree> that
# has tests, into $WORK/<side>/, and lists "<binary> <package dir>" in
# $WORK/<side>.list.
build() {
  local side=$1 tree=$2 pkg dir bin
  mkdir -p "$WORK/$side"
  : >"$WORK/$side.list"
  while read -r pkg dir; do
    bin=$WORK/$side/$(echo "$pkg" | tr / _).test
    (cd "$tree" && go test -c -o "$bin" "$pkg" >/dev/null)
    # go test -c writes nothing for a package without test files.
    [ -f "$bin" ] && echo "$bin $dir" >>"$WORK/$side.list"
  done < <(cd "$tree" && go list -f '{{.ImportPath}} {{.Dir}}' ./...)
}

log "building $BASE_REF"
build base "$BASE_DIR"
log "building the working tree"
build head "$HEAD_DIR"

# run <side>: runs every benchmark of <side> once, from its package directory
# so that benchmarks can read testdata, and appends the output to <side>.txt.
run() {
  local side=$1 bin dir
  while read -r bin dir; do
    (cd "$dir" && "$bin" -test.run '^$' -test.bench . -test.benchmem \
      -test.count 1) >>"$OUT/$side.txt"
  done <"$WORK/$side.list"
}

: >"$OUT/base.txt"
: >"$OUT/head.txt"
for i in $(seq "$COUNT"); do
  log "run $i of $COUNT"
  run base
  run head
done

# The labels name the columns of benchstat's tables.
benchstat() {
  go -C "$HEAD_DIR" tool benchstat "$@" base="$OUT/base.txt" head="$OUT/head.txt"
}

benchstat >"$OUT/benchstat.txt"

# In the CSV, a row of a table is: benchmark, base, CI, head, CI, delta, p.
# A delta of "~" is noise. The unit comes from the row above the first
# benchmark of each table.
benchstat -format csv 2>/dev/null |
  awk -F, -v t="$THRESHOLD" '
    $1 == "" && $2 != "" && $3 == "CI" { unit = $2; next }
    $1 == "" || $1 == "geomean" { next }
    $6 ~ /^[+-][0-9.]+%$/ {
      d = $6; sub(/%$/, "", d); if (d < 0) d = -d
      if (d >= t) printf "%s\t%s\t%s\t%s\t%s\n", $1, unit, $2, $4, $6
    }' >"$OUT/changes.tsv"

cat "$OUT/benchstat.txt"
log "$(wc -l <"$OUT/changes.tsv" | tr -d ' ') significant change(s) of ${THRESHOLD}% or more"
