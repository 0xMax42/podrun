#!/bin/sh
# Local rootless integration against a real temporary Quadlet. No registry
# pulls, package installation, permanent units or changes to existing images.
set -eu

binary=$1
base=$2
: "${XDG_RUNTIME_DIR:?A running user systemd session is required}"
test -x "$binary"
test "$(id -u)" -ne 0
podman --remote=false image exists "$base"
case "$base" in
    *[!A-Za-z0-9._:/@-]*|'') echo "Invalid base image reference" >&2; exit 1 ;;
esac

fixture=$(mktemp -d /tmp/podrun-smoke.XXXXXXXX)
name="podrun-smoke-$(basename "$fixture" | cut -d. -f2 | tr '[:upper:]' '[:lower:]')"
image="localhost/$name"
unit="$name-build.service"
quadlet_dir="$XDG_RUNTIME_DIR/containers/systemd"
quadlet="$quadlet_dir/$name.build"
owned_unit=no
owned_images=no
child=

cleanup() {
    status=$?
    trap - EXIT INT TERM
    if [ -n "$child" ]; then
        kill -TERM "$child" 2>/dev/null || true
        wait "$child" 2>/dev/null || true
    fi
    if [ "$owned_unit" = yes ]; then
        systemctl --user stop -- "$unit" >/dev/null 2>&1 || true
        rm -f -- "$quadlet"
        systemctl --user daemon-reload || status=1
    fi
    if [ "$owned_images" = yes ]; then
        for tag in 0.1.0 0.2.0; do
            podman --remote=false image rm -- "$image:$tag" >/dev/null 2>&1 || true
        done
    fi
    rm -rf -- "$fixture"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Refuse to touch any pre-existing unit or image under the test names.
for tag in 0.1.0 0.2.0; do
    code=0
    podman --remote=false image exists "$image:$tag" || code=$?
    test "$code" -eq 1
done
owned_images=yes
mkdir -p "$quadlet_dir"
test ! -e "$quadlet"
test "$(systemctl --user show --property=LoadState --value "$unit")" = not-found

write_version() {
    printf 'VERSION=%s\nBUILD_TIMESTAMP=1735689600\n' "$1" > "$fixture/VERSION"
}
write_version 0.1.0
printf 'FROM %s\nCOPY VERSION /VERSION\n' "$base" > "$fixture/Containerfile"
(
    set -C
    cat > "$quadlet" <<UNIT
[Unit]
Description=Podrun integration test

[Service]
EnvironmentFile=$fixture/VERSION
ExecCondition=/bin/sh -c 'test -n "\$\${VERSION}" || exit 255; podman image exists "$image:\$\${VERSION}"; case \$\$? in 0) exit 1 ;; 1) exit 0 ;; *) exit 255 ;; esac'
ExecStartPre=/bin/sh -c 'echo build >> $fixture/builds'

[Build]
File=$fixture/Containerfile
SetWorkingDirectory=$fixture
ImageTag=$image:\${VERSION}
PodmanArgs=--pull=never
PodmanArgs=--timestamp=\${BUILD_TIMESTAMP}
UNIT
)
owned_unit=yes
systemctl --user daemon-reload
test "$(systemctl --user show --property=LoadState --value "$unit")" = loaded

run() {
    "$binary" --version-file "$fixture/VERSION" --build-unit "$unit" \
        -- --network=none -i -- "$image" "$@"
}

# Includes Podman's default detach sequence (Ctrl-P/Ctrl-Q), NUL and non-UTF8.
printf '\000\020\021\377binary\n' > "$fixture/input"
run cat < "$fixture/input" > "$fixture/cold"
cmp "$fixture/input" "$fixture/cold"
run cat < "$fixture/input" > "$fixture/warm"
cmp "$fixture/input" "$fixture/warm"
test "$(wc -l < "$fixture/builds")" -eq 1

code=0
run sh -c 'printf executed; exit 125' </dev/null > "$fixture/exit125" || code=$?
test "$code" -eq 125
test "$(cat "$fixture/exit125")" = executed
test "$(wc -l < "$fixture/builds")" -eq 1

# A new version must build without stopping or resetting the old build unit.
write_version 0.2.0
run cat < "$fixture/input" > "$fixture/updated"
cmp "$fixture/input" "$fixture/updated"
podman --remote=false image exists "$image:0.2.0"
run cat /VERSION </dev/null > "$fixture/container-version"
cmp "$fixture/VERSION" "$fixture/container-version"
test "$(wc -l < "$fixture/builds")" -eq 2

# Send a signal directly to the wrapper PID, not to the process group.
"$binary" --version-file "$fixture/VERSION" --build-unit "$unit" \
    -- --network=none -- "$image" sh -c '
        trap "exit 42" TERM
        echo ready
        for i in $(seq 1 50); do sleep 0.2; done
        exit 99
    ' </dev/null > "$fixture/signal" &
child=$!
for i in $(seq 1 100); do
    if grep -q '^ready$' "$fixture/signal"; then break; fi
    sleep 0.1
done
grep -q '^ready$' "$fixture/signal"
kill -TERM "$child"
code=0
wait "$child" || code=$?
child=
test "$code" -eq 42

printf 'Real Podman/Quadlet integration passed.\n'
