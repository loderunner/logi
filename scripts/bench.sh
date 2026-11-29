#!/usr/bin/env bash
# Usage: scripts/bench.sh <base-ref> <out-dir>
#
# Compares the benchmarks of the working tree with those of <base-ref>, and
# writes into <out-dir>:
#
#   base.txt, head.txt  the benchmark output of each side
#   benchstat.txt       benchstat's comparison
#   settings            the settings below, as shell variables
#   changes.tsv         a line per change in time or memory that is
#                       significant (p < BENCH_ALPHA) and at least
#                       BENCH_THRESHOLD percent: benchmark, unit, base, head,
#                       delta. Empty when nothing changed.
#
# The page queries vary by up to 30% from one process to the next, while they
# vary little within one. So each sample is its own process: the script runs
# each side's test binaries once per round, for BENCH_COUNT rounds, and swaps
# which side goes first every round, so that a slow spell on the machine hits
# both sides alike. The alpha is lower than benchstat's 0.05 because the
# comparison tests dozens of benchmarks at once, and at 0.05 most runs would
# report a change that is only noise.
set -euo pipefail

if [ $# -ne 2 ]; then
  echo "usage: $0 <base-ref> <out-dir>" >&2
  exit 2
fi

BASE_REF=$1
OUT=$(mkdir -p "$2" && cd "$2" && pwd)
COUNT=${BENCH_COUNT:-10}
TIME=${BENCH_TIME:-500ms}
ALPHA=${BENCH_ALPHA:-0.01}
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
    go -C "$tree" test -c -o "$bin" "$pkg" >/dev/null
    # go test -c writes nothing for a package without test files.
    if [ -f "$bin" ]; then
      echo "$bin $dir" >>"$WORK/$side.list"
    fi
  done < <(go -C "$tree" list -f '{{.ImportPath}} {{.Dir}}' ./...)
}

# run <side>: runs every benchmark of <side> once, from its package directory
# so that benchmarks can read testdata, and appends the output to <side>.txt.
run() {
  local side=$1 bin dir
  while read -r bin dir; do
    (cd "$dir" && "$bin" -test.run '^$' -test.bench . -test.benchmem \
      -test.benchtime "$TIME" -test.count 1) >>"$OUT/$side.txt"
  done <"$WORK/$side.list"
}

log "building $BASE_REF"
build base "$BASE_DIR"
log "building the working tree"
build head "$HEAD_DIR"

: >"$OUT/base.txt"
: >"$OUT/head.txt"
for i in $(seq "$COUNT"); do
  log "round $i of $COUNT"
  if [ $((i % 2)) -eq 1 ]; then
    run base
    run head
  else
    run head
    run base
  fi
done

# benchstat compares the two sides, which its labels name in the tables.
benchstat() {
  go -C "$HEAD_DIR" tool benchstat -alpha "$ALPHA" "$@" \
    base="$OUT/base.txt" head="$OUT/head.txt"
}

benchstat >"$OUT/benchstat.txt"
printf 'COUNT=%q\nALPHA=%q\nTHRESHOLD=%q\n' "$COUNT" "$ALPHA" "$THRESHOLD" \
  >"$OUT/settings"

# In the CSV, a table starts with a row that names its unit, and each row after
# it is: benchmark, base, CI, head, CI, delta, p. A delta of "~" is noise.
# Throughputs such as B/s are left out, because each restates a sec/op.
benchstat -format csv 2>/dev/null |
  awk -F, -v t="$THRESHOLD" '
    # human writes v with a prefix, as benchstat does: binary prefixes for
    # bytes, decimal ones for the rest, and m, µ and n for times under 1s.
    function human(v, unit,   base, i, p) {
      if (unit == "sec/op") {
        split(",m,µ,n", p, ",")
        for (i = 1; v < 1 && i < 4; i++) v *= 1000
        return sprintf("%.4g%ss", v, p[i])
      }
      base = unit ~ /^B\// ? 1024 : 1000
      split(base == 1024 ? ",Ki,Mi,Gi,Ti" : ",k,M,G,T", p, ",")
      for (i = 1; v >= base && i < 5; i++) v /= base
      return sprintf("%.4g%s", v, p[i])
    }
    $1 == "" && $3 == "CI" { unit = $2; next }
    unit !~ /^(sec|B|allocs)\/op$/ { next }
    $1 == "" || $1 == "geomean" { next }
    $6 ~ /^[+-][0-9.]+%$/ {
      d = substr($6, 1, length($6) - 1) + 0
      if (d < 0) d = -d
      if (d >= t) printf "%s\t%s\t%s\t%s\t%s\n", $1, unit,
        human($2, unit), human($4, unit), $6
    }' >"$OUT/changes.tsv"

cat "$OUT/benchstat.txt"
log "$(wc -l <"$OUT/changes.tsv" | tr -d ' ') significant change(s)"
