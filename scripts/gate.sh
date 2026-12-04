#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."

export GOENV=off GOWORK=off GOTOOLCHAIN=local GOFLAGS=-mod=vendor CGO_ENABLED=1
export GOPROXY=off
if [[ "$(go version)" != "$(cat toolchain.txt)" ]]; then
    printf 'gate: unexpected Go toolchain\n' >&2
    exit 1
fi

lint=tools/bin/golangci-lint
vuln=tools/bin/govulncheck
if [[ ! -x "$lint" || ! -x "$vuln" ]]; then
    printf 'gate: expected pinned analyzers in tools/bin\n' >&2
    exit 1
fi
lint_version=$("$lint" --version)
vuln_build=$(go version -m "$vuln")
if [[ "$lint_version" != *"version 2.14.0 "* ]] ||
    ! awk -F '\t' '$2=="mod" && $3=="golang.org/x/vuln" && $4=="v1.8.0" { found=1 } END { exit !found }' <<<"$vuln_build"; then
    printf 'gate: unexpected analyzer version\n' >&2
    exit 1
fi
printf '%s\n' "$lint_version" 'govulncheck@v1.8.0'

run_step() {
    local rc
    printf '\n=== %s ===\n' "$*"
    "$@" || {
        rc=$?
        printf 'gate: exit=%d: %s\n' "$rc" "$*" >&2
        exit "$rc"
    }
    printf 'gate: exit=0: %s\n' "$*"
}
run_step go vet ./...
run_step go test -count=1 ./...
run_step go test -race -count=1 ./...
run_step "$lint" run
run_step "$vuln" ./...
printf 'GATE OK\n'
