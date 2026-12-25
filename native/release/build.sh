#!/bin/bash
# Build entirely in a private, versioned directory. This does not activate services.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
if [[ "$(go env GOOS)" != linux || "$(go env CGO_ENABLED)" != 1 ]]; then
    echo "Linux 服务发布包需要 Linux 和 CGO_ENABLED=1" >&2
    exit 1
fi
dest=${1:?Provide a new absolute release directory}
[[ "$dest" = /* && "$dest" != *" "* && ! -e "$dest" ]]
mkdir -m 700 "$dest"
work=$(mktemp -d)
trap 'rm -rf -- "${work:?}"' EXIT
go vet -tags linuxservice ./...
go test -tags linuxservice -race -timeout 90s ./...
go build -tags linuxservice -trimpath -ldflags='-s -w' -o "$dest/node-agent" .
go run ./examples/demo-client "$dest/node-agent"
cp -r desktop "$work/"
make -s -C "$work/desktop"
install -m 700 "$work"/desktop/node-{ui,tray} "$dest/"
install -m 600 desktop/node-autoselect.svg "$dest/"
go run ./release/render "$work" "$dest" "$("$dest/node-agent" --version)"
systemd-analyze verify "$work/"*.service
desktop-file-validate "$dest/"*.desktop
(
 cd "$dest"
 sha256sum node-agent node-ui node-tray node-autoselect.svg ./*.service ./*.desktop > SHA256SUMS
 sha256sum --strict -c SHA256SUMS
)
echo "$dest"
