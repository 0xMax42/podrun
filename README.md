# podrun

Run a packaged, locally built Podman image like a command-line application.
Podrun resolves the image version from the package's installed version file
and starts its systemd build unit only when the requested image is missing.

## Usage

```text
podrun --version-file FILE --build-unit UNIT -- [PODMAN-OPTIONS...] -- IMAGE [APPLICATION-ARGS...]
```

For example:

```sh
podrun \
    --version-file /usr/lib/example/VERSION \
    --build-unit example-build.service \
    -- --network=none -i \
    -- system.local/example --format pdf < input > output
```

The first delimiter separates Podrun options from Podman run options.
The second introduces a fully qualified, untagged image repository followed
by the application arguments. Both delimiters and both Podrun options are
required. The build unit name is not inferred from the repository name.

Use `podrun --help` for the supported Podman option vocabulary and
`podrun --version` for the installed Podrun version.

## Package contract

The installed host-side file uses the unquoted systemd environment assignment
format, for example:

```dotenv
VERSION=1.2.3
BUILD_TIMESTAMP=1735689600
```

Podrun reads `VERSION` once per invocation and uses it verbatim as the image
tag. It does not evaluate shell syntax, perform version discovery, inspect
image labels, or fall back to a floating tag. Quoted values, continuations,
duplicate versions and non-OCI tags are rejected. The version must change
whenever the packaged inputs affecting the image change.

The version file must be a regular file no larger than 64 KiB.

The package owns its Quadlet build definition, including the complete build
context, pinned dependencies and build arguments. The build unit and Podrun
read the same file. A single package may supply several independently named
build units and images.

For example, the rootless `example.build` can contain:

```ini
[Unit]
Description=Build example image

[Service]
EnvironmentFile=/usr/lib/example/VERSION
ExecCondition=/bin/sh -c 'test -n "$${VERSION}" || exit 255; podman image exists "system.local/example:$${VERSION}"; case $$? in 0) exit 1 ;; 1) exit 0 ;; *) exit 255 ;; esac'

[Build]
File=/usr/lib/example/Dockerfile
SetWorkingDirectory=/usr/lib/example
ImageTag=system.local/example:${VERSION}
PodmanArgs=--timestamp=${BUILD_TIMESTAMP}
```

The example shows the shared version contract; any architecture-specific
build inputs belong in the unit as well. Install the Quadlet in a supported
rootless search directory and reload the user systemd manager after package
updates. The build and the run must address the same local Podman storage. The build
service must be rerunnable after it finishes (effective `RemainAfterExit=no`).
Podman 5.3 and newer generate this behavior by default for `.build` units;
Podman 5.2 forces `RemainAfterExit=yes` and is not supported. Podrun deliberately
does not restart active units or disable systemd start-rate limits.

## Execution and recovery

- Podrun runs local Podman directly, with automatic removal, no image pull,
  disabled detach keys and a private CID file watched via Linux inotify.
- The ordinary execution path has no additional image existence check,
  systemd call or persistent cache.
- A run returning 125 may trigger recovery only if the watch provides
  unambiguous evidence that no CID was created and a separate image existence
  check returns 1 (missing).
- Podrun starts the explicitly supplied user service synchronously, verifies
  that the originally resolved image tag exists and retries at most once.
- A CID creation event forbids a retry even if the file or image has already
  been removed. Missing or invalid watch evidence, another Podman failure,
  an interrupted run or a failed build cannot initiate recovery.

The first Podman error on a cold invocation is visible on stderr.
If another process creates the image before the recovery existence check,
the original error is returned rather than speculatively replaying the run.
No assumption is made that an active or skipped systemd unit has built the
desired image. A version change during the build does not change the resolved
tag of an in-progress invocation.

Application stdin, stdout and stderr connect directly to Podman. TTY mode
retains Podman's normal terminal semantics; use non-TTY mode for binary streams. Existence
checks and builds cannot read application stdin, and their diagnostics go to
stderr. The Podman/application exit status is propagated (including 125);
Podrun reports invalid CLI syntax as 2 and its own operational failures as 125.
Interruptions are propagated to the active child and prevent further recovery.
Interactive children share the foreground process group for terminal access;
group-delivered signals may also reach Podman directly. Stopping a systemctl
client does not cancel an already queued systemd build job.
As with other process wrappers, an uncatchable SIGKILL cannot be forwarded.

## Supported scope

Podrun is for ordinary local OCI images supplied by packages and executed in
the foreground. It is not a service manager, remote Podman client, detached
container launcher or checkpoint/restore tool. Checkpoint images, special
execution modes and out-of-band replacement of versioned tags are outside its
contract.

The managed options are `--rm`, `--pull=never`, `--cidfile`,
`--remote=false`, disabled detach keys and signal proxying. They cannot be supplied or overridden
by the caller. Other supported options include interactive/TTY, network,
mounts, resource limits and container security settings. Long options accept
`--option=value` or a separate value (use `=` when a value starts with `-`).
Boolean options accept explicit `=true` or `=false`, and the usual supported
short aliases (such as `-i`, `-t`, `-v` and `-e`) are accepted. Unknown options, positional tokens
in the option segment and incompatible modes are rejected rather than
risking execution outside the retry contract. Image platform/architecture
selection is deliberately excluded: it belongs to the package build definition.

Child processes receive a limited environment for local storage, the user
session bus, terminal/locale settings and executable lookup. Container
environment values must be explicitly supplied via `--env NAME=VALUE` or
a regular `--env-file`; Podrun does not pass arbitrary host credentials or
accept implicit environment-variable forwarding through `--env`. An environment
file is interpreted by Podman; implicit names in such a file can access only
variables in the deliberately limited child environment.

## Build and verification

Requires Linux, Go 1.22 or later, Podman 5.3 or later,
and a running user systemd manager for on-demand builds.

```sh
make build
make test
dist/podrun --version
```

The executable is built statically with CGO disabled. The tests exercise
the Linux CID watch and recovery behavior with controlled external commands,
including a 125 exit after CID and image removal. Actual Podman integration
requires a local rootless Podman installation and a generated build service.
Run the optional real integration test as a normal user with an existing user
systemd manager and a locally available Alpine base image:

```sh
make integration-test BASE_IMAGE=docker.io/library/alpine:3.24
```

It creates a temporary runtime Quadlet and two uniquely named local image
tags, verifies cold and warm runs with binary streams, application exit 125,
a version update and direct SIGTERM forwarding, then removes the fixture.
It does not pull the base image or publish anything.

## Migration from 0.x

Version 1 is intentionally incompatible: callers must supply the version
file, build unit, both argument delimiters and the untagged repository.
Remove caller-provided managed options and replace invariant-hash labels,
hash checks and floating image tags with package versions. Debian packages
using the new interface must depend on `podrun (>= 1.0.0)`.
