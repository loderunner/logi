#!/usr/bin/env bash
# Usage: scripts/bench.sh <base-ref> <out-dir>
#
# Runs the benchmarks of the working tree and of <base-ref>, and writes their
# output to <out-dir>/head.txt and <out-dir>/base.txt, for scripts/benchcomp to
# compare.
#
# The page queries vary by up to 30% from one process to the next, while they
# vary little within one. So each sample is its own process: the script runs
# each side's test binaries once per round, for BENCH_COUNT rounds (default
# 10), and swaps which side goes first every round, so that a slow spell on the
# machine hits both sides alike.
set -euo pipefail

if [ $# -ne 2 ]; then
  echo "usage: $0 <base-ref> <out-dir>" >&2
  exit 2
fi

BASE_REF=$1
OUT=$(mkdir -p "$2" && cd "$2" && pwd)
COUNT=${BENCH_COUNT:-10}
TIME=${BENCH_TIME:-500ms}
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
