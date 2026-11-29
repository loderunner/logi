#!/usr/bin/env bash
# Sets up a Linux dev machine for logi: go-task, golangci-lint, gh with the
# gh-stack extension, a C toolchain (DuckDB uses cgo) and the Go modules. Idempotent: every step checks before it
# acts, so re-running is safe and fast. The cloud environment's setup script
# calls this file, so this is the single source of truth.
#
# Tools come from Nix (nixpkgs), which carries golangci-lint v2 matching CI.
# The gh CLI comes from Nix too, and the gh-stack extension from GitHub releases.
# Go itself fetches the toolchain named in go.mod (GOTOOLCHAIN=auto).
set -euo pipefail

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
TOOLS=/opt/logi-tools # GC roots for the nix builds, so they survive nix GC
BIN=/usr/local/bin
SUDO=
[ "$(id -u)" -eq 0 ] || SUDO=sudo

log() { printf '==> %s\n' "$*" >&2; }
nix_() { nix --extra-experimental-features 'nix-command flakes' "$@"; }

command -v nix >/dev/null || {
  echo "nix is not installed; install it first (https://nixos.org/download)" >&2
  exit 1
}

if ! command -v gcc >/dev/null || ! command -v g++ >/dev/null; then
  log "installing build-essential"
  $SUDO apt-get update -qq
  $SUDO apt-get install -y -qq build-essential
fi

# nix_install <command> <nixpkgs attr>: build, keep a GC root, link into PATH.
nix_install() {
  local cmd=$1 attr=$2 out
  $SUDO mkdir -p "$TOOLS"
  $SUDO "$(command -v nix)" --extra-experimental-features 'nix-command flakes' \
    build --out-link "$TOOLS/$attr" "nixpkgs#$attr"
  out=$TOOLS/$attr/bin/$cmd
  $SUDO ln -sf "$out" "$BIN/$cmd"
  log "$cmd -> $(readlink -f "$out")"
}

command -v go >/dev/null || nix_install go go
nix_install task go-task
nix_install golangci-lint golangci-lint
command -v gh >/dev/null || nix_install gh gh

# `gh stack` (stacked PRs) is a binary extension downloaded from GitHub
# releases, so it needs network access to github.com and api.github.com, and a
# token (GH_TOKEN or GITHUB_TOKEN) to avoid anonymous rate limits. It is not
# needed to build or test, so a failure warns instead of blocking the session.
if gh extension list 2>/dev/null | grep -q 'github/gh-stack'; then
  log "gh stack already installed"
elif gh extension install github/gh-stack >&2; then
  log "installed gh stack"
else
  log "WARNING: could not install gh stack; check network access and GH_TOKEN"
fi

# Project dependencies; also fetches the go.mod toolchain.
log "downloading Go modules in $REPO"
(cd "$REPO" && task download)

log "done: $(go version), task $(task --version), $(golangci-lint version 2>&1 | head -1), $(gh --version | head -1)"
