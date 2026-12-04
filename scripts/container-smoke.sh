#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077

release_dir=$(realpath -- "${1:-dist/au-guard-0.13.0}")
binary="$release_dir/au-guard"
image=registry.altlinux.org/alt/alt@sha256:9e9d9525ffe8e2931c99008c029afe96d0b8a2d408561e7f6aee71e52fa245e1
crane=tools/bin/crane
port=18083

if [[ $(id -u) -eq 0 ]]; then
    printf 'container: run as a regular user\n' >&2
    exit 1
fi
if [[ $("$crane" version) != v0.20.7 ]]; then
    printf 'container: expected crane v0.20.7 in tools/bin\n' >&2
    exit 1
fi
if [[ -n $(ss -H -ltn "sport = :$port") ]]; then
    printf 'container: TCP port %d already in use\n' "$port" >&2
    exit 1
fi

work=$(mktemp -d)
runner=
child=
cleanup() {
    if [[ -n "$runner" ]]; then
        if [[ -n "$child" ]]; then
            kill -TERM "$child" 2>/dev/null || true
        fi
        kill -TERM "$runner" 2>/dev/null || true
        wait "$runner" 2>/dev/null || true
    fi
    rm -rf -- "$work"
}
trap cleanup EXIT
mkdir -p "$work/root" "$work/data/artifacts" "$work/auth"
(cd "$release_dir" && sha256sum --check SHA256SUMS)
printf 'ALT p11 linux/amd64 image: %s\n' "$image"
printf 'Host uid: %s\n' "$(id -u)"
printf 'Host glibc: %s\n' "$(rpm -q glibc-core)"
printf 'Data and token directory modes: %s %s\n' "$(stat -c %a "$work/data")" "$(stat -c %a "$work/auth")"
"$crane" export "$image" "$work/rootfs.tar"
tar --extract --file "$work/rootfs.tar" --directory "$work/root" --no-same-owner --no-same-permissions --exclude=dev --exclude=./dev
# All bind destinations live in the extracted image, outside the host root.
mkdir -p "$work/root"/{auth,data,proc,dev}
touch "$work/root/au-guard"
sandbox=(
    bwrap --unshare-user --uid 65534 --gid 65534 --cap-drop ALL
    --unshare-ipc --unshare-uts --unshare-pid --as-pid-1 --die-with-parent
    --clearenv --setenv PATH /usr/bin:/bin --setenv HOME /auth
    --ro-bind "$work/root" / --ro-bind "$binary" /au-guard
    --bind "$work/data" /data --proc /proc --dev /dev --chdir /data
)
"${sandbox[@]}" --bind "$work/auth" /auth -- /au-guard token init --out-dir /auth >/dev/null
"${sandbox[@]}" --ro-bind "$work/auth" /auth -- /usr/bin/sh -eu -c '
    test "$EUID" -eq 65534
    printf "Container uid: %s\n" "$EUID"
    printf "Image glibc: "
    rpm -q glibc-core
    root=missing; tokens=missing; data=missing
    while read -r mid pid device source mount options rest; do
        case "$mount" in
            /) root=$options ;;
            /auth) tokens=$options ;;
            /data) data=$options ;;
        esac
    done < /proc/self/mountinfo
    case ",$root," in *,ro,*) ;; *) exit 1 ;; esac
    case ",$tokens," in *,ro,*) ;; *) exit 1 ;; esac
    case ",$data," in *,rw,*) ;; *) exit 1 ;; esac
    printf "Mounts: root=%s auth=%s data=%s\n" "$root" "$tokens" "$data"
'
printf 'Container release version: '
"${sandbox[@]}" --ro-bind "$work/auth" /auth -- /au-guard version
"${sandbox[@]}" --ro-bind "$work/auth" /auth --info-fd 3 -- \
    /au-guard serve --addr "127.0.0.1:$port" --artifact-root /data/artifacts \
    --db /data/state.db --tokens-file /auth/tokens.json 3>"$work/child.json" &
runner=$!
for _ in {1..100}; do
    if curl --silent --fail --max-time 1 --output /dev/null "http://127.0.0.1:$port/readyz"; then
        break
    fi
    kill -0 "$runner"
    sleep 0.1
done
child=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["child-pid"])' "$work/child.json")
[[ "$child" =~ ^[1-9][0-9]*$ ]]
for endpoint in healthz readyz; do
    code=$(curl --silent --show-error --fail --max-time 2 --output /dev/null \
        --write-out '%{http_code}' "http://127.0.0.1:$port/$endpoint")
    [[ "$code" == 200 ]]
    printf '%s: HTTP %s\n' "$endpoint" "$code"
done
test -s "$work/data/state.db"
ss -H -ltn "sport = :$port" | awk -v local="127.0.0.1:$port" '$4 == local { print; count++ } END { exit count != 1 || NR != 1 }'
kill -TERM "$child"
wait "$runner"
runner=
child=
[[ -z $(ss -H -ltn "sport = :$port") ]]
printf 'Graceful stop: SIGTERM, exit=0, TCP %d closed\n' "$port"
