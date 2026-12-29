package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

type runner struct {
	stdin, stdout, stderr *os.File
	signals               <-chan os.Signal
	interrupted           os.Signal
}

// Preserve an interruption across the entire invocation, including builds
// and image checks. A signal received between attempts must not start a retry.
func (r *runner) cancelled() bool {
	for {
		select {
		case sig, ok := <-r.signals:
			if !ok {
				r.signals = nil
				continue
			}
			if r.interrupted == nil {
				r.interrupted = sig
			}
		default:
			return r.interrupted != nil
		}
	}
}

func (r *runner) interruptCode() int {
	return 128 + int(r.interrupted.(syscall.Signal))
}

func (r *runner) podman(stdin, stdout *os.File, args ...string) (int, error) {
	return r.process(stdin, stdout, "podman", append([]string{"--remote=false"}, args...)...)
}

func (r *runner) process(stdin, stdout *os.File, name string, args ...string) (int, error) {
	if r.cancelled() {
		return r.interruptCode(), nil
	}

	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, r.stderr
	cmd.Env = childEnvironment(name)
	// Without a terminal, isolate the child from group-delivered signals so
	// forwarding from Podrun does not deliver them twice. Interactive children
	// share the foreground group to retain controlling-terminal semantics.
	if !isTerminal(stdin) && !isTerminal(stdout) && !isTerminal(r.stderr) {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	if err := cmd.Start(); err != nil {
		return 125, err
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case sig, ok := <-r.signals:
			if !ok {
				r.signals = nil
				continue
			}
			if r.interrupted == nil {
				r.interrupted = sig
			}
			// Best effort: the process may already have exited or received
			// the same signal from its interactive foreground group.
			_ = cmd.Process.Signal(sig)
		case err := <-done:
			r.cancelled()
			if err == nil {
				return 0, nil
			}
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
					return 128 + int(status.Signal()), nil
				}
				return exit.ExitCode(), nil
			}
			return 125, err
		}
	}
}

func isTerminal(file *os.File) bool {
	if file == nil {
		return false
	}
	var termios syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), syscall.TCGETS, uintptr(unsafe.Pointer(&termios)))
	return errno == 0
}

// Only forward configuration required for local rootless storage, the
// session bus, terminal/locale handling and executable lookup.
func childEnvironment(name string) []string {
	keys := []string{"PATH", "HOME", "USER", "LOGNAME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "LANG", "LANGUAGE", "LC_ALL",
		"LC_CTYPE", "LC_NUMERIC", "LC_TIME", "LC_COLLATE", "LC_MONETARY", "LC_MESSAGES",
		"LC_PAPER", "LC_NAME", "LC_ADDRESS", "LC_TELEPHONE", "LC_MEASUREMENT", "LC_IDENTIFICATION", "TERM", "COLORTERM"}
	if name == "podman" {
		keys = append(keys, "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME",
			"XDG_CONFIG_DIRS", "XDG_DATA_DIRS", "CONTAINERS_CONF", "CONTAINERS_CONF_OVERRIDE", "CONTAINERS_STORAGE_CONF", "TMPDIR")
	}
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}
