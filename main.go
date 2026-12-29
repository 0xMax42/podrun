//go:build linux

package main

import (
	_ "embed"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

//go:embed VERSION
var version string

const usage = "Usage: podrun --version-file FILE --build-unit UNIT -- [PODMAN-OPTIONS...] -- IMAGE [APPLICATION-ARGS...]"

func main() {
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	r := runner{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, signals: signals}
	code := r.run(os.Args[1:])
	signal.Stop(signals)
	os.Exit(code)
}

func (r *runner) run(args []string) int {
	if len(args) == 1 {
		switch args[0] {
		case "--help", "-h":
			fmt.Fprintln(r.stdout, usage)
			printRunOptions(r.stdout)
			return 0
		case "--version":
			fmt.Fprintln(r.stdout, strings.TrimSpace(version))
			return 0
		}
	}

	cfg, err := parseInvocation(args)
	if err != nil {
		fmt.Fprintln(r.stderr, "podrun:", err)
		fmt.Fprintln(r.stderr, usage)
		return 2
	}
	tag, err := readVersion(cfg.versionFile)
	if err != nil {
		return r.fail(err)
	}
	image := cfg.repository + ":" + tag

	// The normal path never calls image exists or starts a build service.
	code, mayCheckImage := r.watchedRun(cfg, image)
	if !mayCheckImage || r.cancelled() {
		return code
	}

	// 125 alone does not distinguish an application exit from a Podman error.
	// Only a clean negative CID observation and a missing image permit recovery.
	exists, err := r.podman(nil, r.stderr, "image", "exists", "--", image)
	if err != nil {
		return r.fail(err)
	}
	if r.cancelled() {
		return r.interruptCode()
	}
	switch exists {
	case 0:
		return code
	case 1:
		// The requested image was confirmed absent.
	default:
		return r.fail(fmt.Errorf("cannot verify image %s (status %d)", image, exists))
	}

	fmt.Fprintf(r.stderr, "podrun: building %s via %s\n", image, cfg.unit)
	built, err := r.process(nil, r.stderr, "systemctl", "--user", "--no-ask-password", "start", "--", cfg.unit)
	if err != nil {
		return r.fail(err)
	}
	if r.cancelled() {
		return r.interruptCode()
	}
	if built != 0 {
		return r.fail(fmt.Errorf("build unit %s failed (status %d)", cfg.unit, built))
	}

	// A successful systemctl start can also mean a skipped or already active
	// oneshot. Verify the exact tag resolved before the first run, never latest.
	exists, err = r.podman(nil, r.stderr, "image", "exists", "--", image)
	if err != nil {
		return r.fail(err)
	}
	if r.cancelled() {
		return r.interruptCode()
	}
	if exists != 0 {
		return r.fail(fmt.Errorf("build did not provide %s (image check status %d)", image, exists))
	}

	code, _ = r.watchedRun(cfg, image)
	return code // At most one retry, even if it also fails before creating a CID.
}

func (r *runner) fail(err error) int {
	fmt.Fprintln(r.stderr, "podrun:", err)
	return 125
}
