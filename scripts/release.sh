#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."

if [[ $# -ne 1 || ! "$1" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    printf 'usage: bash scripts/release.sh VERSION\n' >&2
    exit 2
fi
version=$1
release_dir="dist/au-guard-$version"
if [[ -e "$release_dir" || -L "$release_dir" ]]; then
    printf 'release: каталог выпуска уже существует: %s\n' "$release_dir" >&2
    exit 1
fi
if [[ -n "$(git status --porcelain)" ]]; then
    printf 'release: рабочее дерево изменено\n' >&2
    exit 1
fi

export GOENV=off GOWORK=off GOTOOLCHAIN=local GOFLAGS=-mod=vendor
export GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=1
export GOPROXY=off GOSUMDB=off GOTELEMETRY=off
unset GOROOT GOEXPERIMENT
if [[ "$(go version)" != "$(cat toolchain.txt)" ]]; then
    printf 'release: unexpected Go toolchain\n' >&2
    exit 1
fi
revision=$(git rev-parse HEAD)
bash scripts/gate.sh

build_dir=$(mktemp -d)
stage=
cleanup() {
    rm -rf -- "$build_dir"
    if [[ -n "$stage" ]]; then
        rm -rf -- "$stage"
    fi
}
trap cleanup EXIT
mkdir -p "$build_dir/cache1" "$build_dir/cache2"
ldflags="-X example.org/auguard/internal/buildinfo.Version=$version"
ldflags+=" -X example.org/auguard/internal/buildinfo.Revision=$revision"
for n in 1 2; do
    printf 'release: build %d from %s with fresh cache\n' "$n" "$revision"
    GOCACHE="$build_dir/cache$n" go build -trimpath -buildvcs=false \
        -ldflags "$ldflags" -o "$build_dir/au-guard-$n" ./cmd/au-guard
done
cmp "$build_dir/au-guard-1" "$build_dir/au-guard-2"
printf 'release: internal cmp OK\n'
sha256sum "$build_dir/au-guard-1" "$build_dir/au-guard-2"
if [[ "$(git rev-parse HEAD)" != "$revision" || -n "$(git status --porcelain)" ]]; then
    printf 'release: revision or sources changed during build\n' >&2
    exit 1
fi

mkdir -p dist
stage=$(mktemp -d "dist/.au-guard-$version.XXXXXX")
install -m 0755 "$build_dir/au-guard-1" "$stage/au-guard"
(
    cd "$stage"
    ./au-guard version > version.json
    go version -m ./au-guard > build.txt
    rpm -q golang git-core gcc glibc-devel glibc-core > packages.txt
    sha256sum au-guard > SHA256SUMS
)
mv -T --no-clobber -- "$stage" "$release_dir"
if [[ -d "$stage" ]]; then
    printf 'release: каталог выпуска появился во время сборки: %s\n' "$release_dir" >&2
    exit 1
fi
stage=
printf 'RELEASE OK %s\n' "$release_dir"
