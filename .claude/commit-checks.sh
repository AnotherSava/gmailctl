#!/usr/bin/env bash
# What /yolo and /wrap-up run before they commit here, and what the shared push step runs over the
# tree a push would publish. The fork commits straight to master, and its GitHub Actions do not run
# until they are enabled on the fork, so nothing else checks a change on its way in.
#
# Steps:
#   conventions  `check.py`, the rules this repo took on through /adopt.
#   build  `go build ./...`.
#   vet    `go vet ./...`.
#   test   `go test` over ./cmd/... and ./internal/..., the packages the fork's work lives in.
#   lint   revive with revive.toml, excluding ./internal/graph/..., as .github/workflows/go.yml does.
#
# What a pass does not cover: the root package's integration tests, which read testdata/valid
# files that are git symlinks and so fail on a Windows checkout without core.symlinks.
#
# Prerequisites: go and revive on PATH (`go install github.com/mgechev/revive@latest`). An absent
# one fails rather than skips: a check that cannot tell "passed" from "never ran" turns an open
# problem into a closed-looking one.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 2

command -v go >/dev/null || { echo "==> go — FAILED: no go on PATH"; exit 1; }
command -v revive >/dev/null || { echo "==> revive — FAILED: no revive on PATH"; exit 1; }

status=0

# Buffer each step and print its output only when it fails, so a pass is one line.
run() {
  local label="$1" out
  shift
  out="$(mktemp)"
  if "$@" >"$out" 2>&1; then
    echo "==> $label — ok"
  else
    echo "==> $label — FAILED"
    cat "$out"
    status=1
  fi
  rm -f "$out"
}

run "conventions" python3 ~/.claude/conventions/check.py .
run "go build" go build ./...
run "go vet" go vet ./...
run "go test (cmd, internal)" go test ./cmd/... ./internal/...
run "revive" revive -config revive.toml -exclude ./internal/graph/... ./...

exit "$status"
