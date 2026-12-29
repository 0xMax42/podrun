package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const fakePodman = `#!/bin/sh
set -eu
base=${0%/*}
test "${PODRUN_TEST_SECRET+x}" != x || exit 99
test "$1" = --remote=false || exit 99
shift
case "$1" in
image)
    test "$2" = exists && test "$3" = -- && test "$4" = system.local/demo:1.2.3 || exit 99
    echo exists >> "$base/events"
    test ! -f "$base/storage-error" || exit 125
    test -f "$base/image"
    ;;
run)
    shift
    cid=
    remove=no
    pull=
    interactive=no
    network=
    detach=default
    while [ "$1" != -- ]; do
        case "$1" in
            --cidfile=*) cid=${1#*=} ;;
            --rm) remove=yes ;;
            --pull=*) pull=${1#*=} ;;
            --interactive=true) interactive=yes ;;
            --network=*) network=${1#*=} ;;
            --detach-keys=*) detach=${1#*=} ;;
        esac
        shift
    done
    shift
    test "$1" = system.local/demo:1.2.3 || exit 99
    shift
    test "$remove" = yes && test "$pull" = never && test -n "$cid" &&
        test "$interactive" = yes && test "$network" = none && test -z "$detach" || exit 99
    echo run >> "$base/events"
    if [ -f "$base/interrupted-run" ]; then
        trap 'exit 125' TERM
        touch "$base/ready"
        for i in 1 2 3 4 5 6 7 8 9 10; do sleep 0.2; done
        exit 99
    fi
    if [ -f "$base/watch-lost" ]; then
        rm -rf "${cid%/*}"
        exit 125
    fi
    test -f "$base/image" || exit 125
    test ! -f "$base/no-cid" || exit 125
    printf cid > "$cid"
    echo application >> "$base/events"
    test "$1" = '--literal argument' && test "$2" = -- && test "$3" = --rm=false || exit 99
    cat
    rm "$cid"
    if [ -f "$base/application-error" ]; then
        # The application has run, and the image is now absent. Retrying
        # solely on exit 125 and a missing image would execute it twice.
        rm "$base/image"
        exit 125
    fi
    ;;
*) exit 99 ;;
esac
`

const fakeSystemctl = `#!/bin/sh
set -eu
base=${0%/*}
test "${PODRUN_TEST_SECRET+x}" != x || exit 99
test "$1" = --user && test "$2" = --no-ask-password && test "$3" = start &&
    test "$4" = -- && test "$5" = independently-named-build.service || exit 99
echo build >> "$base/events"
printf 'build output must not reach application stdout\n'
test ! -f "$base/build-error" || exit 1
test ! -f "$base/build-skipped" || exit 0
# A build must not consume the application's stdin.
if read -r line; then
    exit 99
fi
touch "$base/image"
`

func TestRecovery(t *testing.T) {
	payload := []byte{0, 0xff, 0x10, 0x11, 0x7f, '\n', 1}
	for _, tc := range []struct {
		name     string
		markers  []string
		code     int
		runs     int
		builds   int
		checks   int
		executed bool
	}{
		{"warm", []string{"image"}, 0, 1, 0, 0, true},
		{"cold", nil, 0, 2, 1, 2, true},
		{"application 125 after CID deletion and image loss", []string{"image", "application-error"}, 125, 1, 0, 0, true},
		{"other Podman failure", []string{"image", "no-cid"}, 125, 1, 0, 1, false},
		{"invalidated watch", []string{"watch-lost"}, 125, 1, 0, 0, false},
		{"storage error", []string{"storage-error"}, 125, 1, 0, 1, false},
		{"failed build", []string{"build-error"}, 125, 1, 1, 1, false},
		{"skipped build without requested image", []string{"build-skipped"}, 125, 1, 1, 2, false},
		{"retry fails before CID", []string{"no-cid"}, 125, 2, 1, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, "podman", fakePodman, 0700)
			writeFixture(t, dir, "systemctl", fakeSystemctl, 0700)
			writeFixture(t, dir, "VERSION", "VERSION=1.2.3\nBUILD_TIMESTAMP=1735689600\n", 0600)
			for _, marker := range tc.markers {
				writeFixture(t, dir, marker, "", 0600)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			t.Setenv("PODRUN_TEST_SECRET", "not-for-child-processes")

			stdin := fixtureFile(t, dir, "stdin")
			if _, err := stdin.Write(payload); err != nil {
				t.Fatal(err)
			}
			if _, err := stdin.Seek(0, 0); err != nil {
				t.Fatal(err)
			}
			stdout := fixtureFile(t, dir, "stdout")
			stderr := fixtureFile(t, dir, "stderr")
			r := runner{stdin: stdin, stdout: stdout, stderr: stderr}
			args := []string{"--version-file", filepath.Join(dir, "VERSION"), "--build-unit", "independently-named-build.service",
				"--", "-i", "--network=none", "--", "system.local/demo", "--literal argument", "--", "--rm=false"}

			code := r.run(args)
			if code != tc.code {
				t.Fatalf("exit %d, want %d; diagnostic: %s", code, tc.code, readFixture(t, dir, "stderr"))
			}
			events := strings.Fields(string(readFixture(t, dir, "events")))
			count := func(event string) int {
				n := 0
				for _, got := range events {
					if got == event {
						n++
					}
				}
				return n
			}
			if count("run") != tc.runs || count("build") != tc.builds || count("exists") != tc.checks {
				t.Fatalf("unexpected execution effects: %v", events)
			}
			want := []byte(nil)
			executions := 0
			if tc.executed {
				want = payload
				executions = 1
			}
			if count("application") != executions || !bytes.Equal(readFixture(t, dir, "stdout"), want) {
				t.Fatalf("application execution or binary stream changed: events=%v", events)
			}
		})
	}
}

func TestRejectUnsafeInvocation(t *testing.T) {
	for _, options := range [][]string{
		{"--rm=false"}, {"--cidfile=/tmp/other"}, {"--pull=always"}, {"--detach"}, {"-id"},
		{"--rootfs"}, {"--rmi"}, {"--replace"}, {"--restart=always"}, {"--remote"},
		{"--env", "TOKEN"}, {"--env-file=/dev/stdin"}, {"--network"}, {"other.image/app"},
		{"--detach-keys=ctrl-a"}, {"--platform=linux/arm64"}, {"--arch=arm64"}, {"--os=linux"}, {"--variant=v8"},
		{"--network", "--rm=false"}, {"-v", "--cidfile=/tmp/other"},
	} {
		args := []string{"--version-file", "/usr/lib/example/VERSION", "--build-unit", "example-build.service", "--"}
		args = append(args, options...)
		args = append(args, "--", "system.local/example")
		if _, err := parseInvocation(args); err == nil {
			t.Errorf("accepted unsafe or ambiguous options %q", options)
		}
	}
	for _, image := range []string{"example", "system.local/example:latest", "system.local/example@sha256:0123"} {
		args := []string{"--version-file", "VERSION", "--build-unit", "example.service", "--", "--", image}
		if _, err := parseInvocation(args); err == nil {
			t.Errorf("accepted invalid repository %s", image)
		}
	}
}

func TestVersionFile(t *testing.T) {
	dir := t.TempDir()
	for _, content := range []string{"VERSION=latest", "1.2.3", "VERSION=1.2.3\nVERSION=2.0.0", "VERSION=\"1.2.3\"", "VERSION=$(echo 1.2.3)", "VERSION=1.2.3\nVERSION =2.0.0", "VERSION=1.2.3\u00a0"} {
		writeFixture(t, dir, "VERSION", content, 0600)
		if _, err := readVersion(filepath.Join(dir, "VERSION")); err == nil {
			t.Errorf("accepted ambiguous version file %q", content)
		}
	}
	if _, err := readVersion("/dev/null"); err == nil {
		t.Fatal("accepted a non-regular version file")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readVersion(fifo); err == nil {
		t.Fatal("accepted FIFO as version file")
	}
	writeFixture(t, dir, "VERSION", "VERSION=1.2.3\n#"+strings.Repeat("x", 64*1024), 0600)
	if _, err := readVersion(filepath.Join(dir, "VERSION")); err == nil {
		t.Fatal("accepted oversized version file")
	}
	writeFixture(t, dir, "VERSION", "VERSION=0.4.00-pre.6\nBUILD_TIMESTAMP=1735689600\n", 0600)
	if tag, err := readVersion(filepath.Join(dir, "VERSION")); err != nil || tag != "0.4.00-pre.6" {
		t.Fatalf("read version = %q, %v", tag, err)
	}
}

// A direct signal reaching Podrun before a CID is created must be forwarded
// to the active child, and must not trigger a build if it exits with 125.
func TestInterruptPreventsRecovery(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "podman", fakePodman, 0700)
	writeFixture(t, dir, "systemctl", fakeSystemctl, 0700)
	writeFixture(t, dir, "VERSION", "VERSION=1.2.3\nBUILD_TIMESTAMP=1735689600\n", 0600)
	writeFixture(t, dir, "interrupted-run", "", 0600)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	signals := make(chan os.Signal, 1)
	r := runner{stdin: fixtureFile(t, dir, "stdin"), stdout: fixtureFile(t, dir, "stdout"),
		stderr: fixtureFile(t, dir, "stderr"), signals: signals}
	args := []string{"--version-file", filepath.Join(dir, "VERSION"), "--build-unit", "independently-named-build.service",
		"--", "-i", "--network=none", "--", "system.local/demo"}
	done := make(chan int, 1)
	go func() { done <- r.run(args) }()
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case code := <-done:
			t.Fatalf("child exited before interruption: %d", code)
		case <-deadline:
			t.Fatal("child did not become ready")
		case <-ticker.C:
			if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
				signals <- syscall.SIGTERM
				select {
				case code := <-done:
					if code != 125 {
						t.Fatalf("exit %d, want the child's exit 125", code)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("child did not receive termination")
				}
				if got := strings.Fields(string(readFixture(t, dir, "events"))); len(got) != 1 || got[0] != "run" {
					t.Fatalf("interrupted run initiated recovery: %v", got)
				}
				return
			}
		}
	}
}

// The public short forms have the same meaning as their long counterparts.
func TestRunOptionForms(t *testing.T) {
	got, err := parseRunOptions([]string{"-it=false", "-v/tmp:/data:ro", "-e", "FOO=a=b", "--pids-limit=-1", "--entrypoint="})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--interactive=true", "--tty=false", "--volume=/tmp:/data:ro", "--env=FOO=a=b", "--pids-limit=-1", "--entrypoint="}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("option meanings changed: %q", got)
	}
}

func writeFixture(t *testing.T, dir, name, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readFixture(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func fixtureFile(t *testing.T, dir, name string) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}
