#!/bin/bash
# One new HOME, session bus and X server per scenario, with a standalone Go test binary.
set -euo pipefail
umask 077
cd -- "$(dirname -- "$0")"
test -x ./node-ui
unset CLASH_NODE_TRAY_UNIT
work=$(mktemp -d)
work=$(cd -- "$work" && pwd -P)
trap 'rm -rf -- "${work:?}"' EXIT
make -s bench BENCH_BIN="$work/desktop.test"
run_case() (
    printf '=== %s ===\n' "$1"
    temp_home=$(mktemp -d "$work/home-XXXXXXXX")
    export HOME="$temp_home"
    touch "$HOME/.desktop-bench"
    export LC_ALL=C.UTF-8 DBUS_SYSTEM_BUS_ADDRESS="unix:path=$HOME/no-system-bus" GDK_SCALE=1 GDK_DPI_SCALE=1
    trap 'rm -rf -- "${temp_home:?}"' EXIT
    export NODE_UI_BENCH=1 XDG_CONFIG_HOME="$HOME/config" XDG_CACHE_HOME="$HOME/cache" XDG_DATA_HOME="$HOME/data" XDG_RUNTIME_DIR="$HOME" NODE_SOCKET="$HOME/sock" GSETTINGS_BACKEND=memory GTK_THEME=Adwaita GIO_USE_VFS=local GTK_USE_PORTAL=0 NO_AT_BRIDGE=1 GDK_BACKEND=x11
    unset SESSION_MANAGER DBUS_SESSION_BUS_ADDRESS XAUTHORITY DISPLAY WAYLAND_DISPLAY
    # Keep Xvfb ready when the last xdotool client disconnects during GTK startup.
    dbus-run-session --config-file="$PWD/test-session.conf" -- xvfb-run -a -n "$((1000 + BASHPID % 20000))" -s "-screen 0 1024x790x24 -nolisten tcp -noreset" "$work/desktop.test" -test.v -test.timeout=100s -test.run="^Test${1^}$" || exit "$?"
    printf 'PASS %s\n' "$1"
)

cases=()
if (($# == 0)); then set -- all; fi
for arg in "$@"; do
    case "$arg" in
        --full|--all|all)
            if [[ "$arg" == --full ]]; then cases+=(timeout); fi
            cases+=(lifecycle operations dashboard keys filters rates health errors menu pool probes)
            if [[ -x ./fixture ]]; then cases+=(backend); fi ;;
        --with-fixture) cases+=(backend) ;;
        --long) cases+=(timeout) ;;
        *)
            name=${arg#bench-}
            if [[ "$name" == operations && "${TEST_OPERATION_TIMEOUT:-}" == 1 ]]; then name=timeout; fi
            case "$name" in
                dashboard|keys|filters|rates|health|errors|menu|pool|probes|supervised|lifecycle|operations|backend|timeout) cases+=("$name") ;;
                *) echo "Unknown desktop scenario: $arg" >&2; exit 2 ;;
            esac ;;
    esac
done

for name in "${cases[@]}"; do
    if [[ "$name" == backend && ! -x ./fixture ]]; then
        echo 'backend requires ./fixture' >&2
        exit 2
    fi
done
# Keep serial timing by default. Parallel sessions never share sockets or displays.
jobs=${BENCH_JOBS:-1}
[[ "$jobs" =~ ^[1-9][0-9]*$ ]] || exit 2
active=0
failed=0
for name in "${cases[@]}"; do
    run_case "$name" &
    active=$((active+1))
    if ((active >= jobs)); then
        wait -n || failed=1
        active=$((active-1))
    fi
done
while ((active)); do
    wait -n || failed=1
    active=$((active-1))
done
exit "$failed"
