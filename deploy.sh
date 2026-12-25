#!/usr/bin/env bash
# Build in private storage and preserve the caller's working directory.
set -euo pipefail
umask 077
root="$(cd -- "$(dirname -- "$0")" && pwd)"
case "${1:-}" in
    --native) shift ;;
    ""|-h|--help) set -- --help ;;
    *) echo "请使用 ./deploy.sh --native --help 查看原生升级和回退命令。" >&2; exit 2 ;;
esac
export LC_ALL=C.UTF-8 NODE_DEPLOY_SOURCE="$root" GOTOOLCHAIN=local GOPROXY=off
if ! command -v go >/dev/null; then
    echo '需要 Go 1.25 或更高版本，请将 go 加入 PATH。' >&2
    exit 1
fi
work=$(mktemp -d)
trap 'rm -rf -- "${work:?}"' EXIT
go -C "$root" build -trimpath -o "$work/deploy" ./native/release/deploy
"$work/deploy" "$@"
