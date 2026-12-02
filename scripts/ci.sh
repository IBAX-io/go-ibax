#!/usr/bin/env bash
# Local run of the checks in .github/workflows (go.yml and crypto.yml), with
# the same commands, so a pass does not depend on hosted runners. Both
# workflow files stay in the repo; when a step changes there, change it here.
#
# Differences from the workflows:
#   - crypto.yml runs its test job under Go 1.27 and the current stable
#     release; this script uses the go in PATH once and prints its version.
#   - every job runs here regardless of which paths a change touches.
#
# Usage: scripts/ci.sh   (from anywhere; it cds to the repo root)
set -euo pipefail

cd "$(dirname "$0")/.."

step() { echo; echo "=== $1 ==="; }

# A pass must measure the committed code exactly. The checks run on a clean
# export of HEAD (git archive), so neither uncommitted edits nor untracked
# .go files in the working tree, which go build/test would compile into
# their packages, can change the result.
if [ "${GOIBAX_CI_INNER:-}" != "1" ]; then
  step "environment"
  echo "host: $(hostname)  date: $(date '+%F %T %Z')"
  echo "commit: $(git rev-parse HEAD)  branch: $(git branch --show-current 2>/dev/null || echo '?')"
  if [ -n "$(git status --porcelain --untracked-files=normal 2>/dev/null)" ]; then
    echo "NOTE: the working tree has uncommitted or untracked changes; they are NOT tested (checks run on HEAD)."
  fi
  SRC="$(mktemp -d)"
  trap 'rm -rf "$SRC"' EXIT
  git archive HEAD | tar -x -C "$SRC"
  ( cd "$SRC" && GOIBAX_CI_INNER=1 bash scripts/ci.sh )
  exit $?
fi
go version

# go.yml, job test
step "go.yml: build"
go build ./...

step "go.yml: vet"
go vet ./...

step "go.yml: test"
go test -count=1 ./...

# crypto.yml, job test
step "crypto.yml: sign and verify under every suite"
go test -count=1 ./packages/common/crypto/...

step "crypto.yml: golden vectors match what the node computes"
go test -count=1 ./tools/cryptovectors/...

# crypto.yml, job fips: built against a frozen Go Cryptographic Module, run
# with fips140=only so that any non-approved primitive fails.
for module in v1.0.0-c2097c7c v1.26.0; do
  step "crypto.yml: fips $module: build the node against the module"
  GOFIPS140="$module" go build ./...

  step "crypto.yml: fips $module: approved suites run, others are refused, genesis and TLS checks hold"
  GOFIPS140="$module" GODEBUG=fips140=only \
    go test -count=1 -run 'FIPS|Algos|Genesis|TLS|PIV|RSA' -v \
      ./packages/common/crypto/ ./packages/block/ ./packages/chain/ ./packages/conf/syspar/
done

step "ALL CHECKS PASSED"
