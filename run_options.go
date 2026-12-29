package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// A positive vocabulary is necessary because some podman run flags change
// the image identity or bypass the ordinary foreground/CID contract.
// Keep names, aliases, arity and special validation in one declaration.
type runOption struct {
	name       string
	short      byte
	takesValue bool
	validate   func(string) error
}

var runOptions = []runOption{
	{name: "interactive", short: 'i'},
	{name: "tty", short: 't'},
	{name: "read-only"},
	{name: "init"},
	{name: "privileged"},
	{name: "publish-all", short: 'P'},
	{name: "no-hosts"},
	{name: "no-healthcheck"},
	{name: "oom-kill-disable"},
	{name: "read-only-tmpfs"},
	{name: "quiet", short: 'q'},
	{name: "http-proxy"},
	{name: "name", takesValue: true},
	{name: "network", takesValue: true},
	{name: "network-alias", takesValue: true},
	{name: "volume", short: 'v', takesValue: true},
	{name: "mount", takesValue: true},
	{name: "tmpfs", takesValue: true},
	{name: "env", short: 'e', takesValue: true, validate: validateEnv},
	{name: "env-file", takesValue: true, validate: validateEnvFile},
	{name: "workdir", short: 'w', takesValue: true},
	{name: "user", short: 'u', takesValue: true},
	{name: "userns", takesValue: true},
	{name: "group-add", takesValue: true},
	{name: "entrypoint", takesValue: true},
	{name: "hostname", short: 'h', takesValue: true},
	{name: "add-host", takesValue: true},
	{name: "publish", short: 'p', takesValue: true},
	{name: "cap-add", takesValue: true},
	{name: "cap-drop", takesValue: true},
	{name: "security-opt", takesValue: true},
	{name: "device", takesValue: true},
	{name: "device-cgroup-rule", takesValue: true},
	{name: "shm-size", takesValue: true},
	{name: "shm-size-systemd", takesValue: true},
	{name: "memory", short: 'm', takesValue: true},
	{name: "memory-swap", takesValue: true},
	{name: "memory-reservation", takesValue: true},
	{name: "cpus", takesValue: true},
	{name: "cpu-shares", takesValue: true},
	{name: "cpuset-cpus", takesValue: true},
	{name: "cpuset-mems", takesValue: true},
	{name: "pids-limit", takesValue: true},
	{name: "ulimit", takesValue: true},
	{name: "stop-signal", takesValue: true},
	{name: "stop-timeout", takesValue: true},
	{name: "label", short: 'l', takesValue: true},
	{name: "annotation", takesValue: true},
	{name: "log-driver", takesValue: true},
	{name: "log-opt", takesValue: true},
	{name: "dns", takesValue: true},
	{name: "dns-option", takesValue: true},
	{name: "dns-search", takesValue: true},
	{name: "ipc", takesValue: true},
	{name: "pid", takesValue: true},
	{name: "uts", takesValue: true},
	{name: "cgroupns", takesValue: true},
	{name: "cgroups", takesValue: true},
	{name: "cgroup-parent", takesValue: true},
	{name: "secret", takesValue: true},
	{name: "sysctl", takesValue: true},
	{name: "umask", takesValue: true},
	{name: "storage-opt", takesValue: true},
}

func printRunOptions(w io.Writer) {
	fmt.Fprintln(w, "\nSupported Podman run options:")
	for _, option := range runOptions {
		name := "--" + option.name
		if option.takesValue {
			name += "=VALUE"
		}
		if option.short != 0 {
			name += fmt.Sprintf(" (-%c)", option.short)
		}
		fmt.Fprintln(w, "  "+name)
	}
}

func parseRunOptions(args []string) ([]string, error) {
	var result []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "--") {
			name, value, assigned := strings.Cut(arg[2:], "=")
			index := slices.IndexFunc(runOptions, func(o runOption) bool { return o.name == name })
			if index < 0 {
				return nil, fmt.Errorf("unsupported Podman option --%s", name)
			}
			normalized, err := runOptions[index].normalize(value, assigned, args, &i)
			if err != nil {
				return nil, err
			}
			result = append(result, normalized)
			continue
		}
		if len(arg) < 2 || arg[0] != '-' {
			return nil, fmt.Errorf("unexpected positional argument in Podman options")
		}

		// Boolean aliases may be combined (-it). A value-taking alias,
		// or an explicit boolean assignment, consumes the remaining token.
		for j := 1; j < len(arg); j++ {
			index := slices.IndexFunc(runOptions, func(o runOption) bool { return o.short == arg[j] })
			if index < 0 {
				return nil, fmt.Errorf("unsupported Podman short option -%c", arg[j])
			}
			option := runOptions[index]
			rest := arg[j+1:]
			value, assigned := strings.CutPrefix(rest, "=")
			if option.takesValue && rest != "" {
				assigned = true
			}
			normalized, err := option.normalize(value, assigned, args, &i)
			if err != nil {
				return nil, err
			}
			result = append(result, normalized)
			if option.takesValue || assigned {
				break
			}
		}
	}
	return result, nil
}

func (o runOption) normalize(value string, assigned bool, args []string, index *int) (string, error) {
	if o.takesValue {
		if !assigned {
			*index = *index + 1
			if *index >= len(args) || strings.HasPrefix(args[*index], "-") {
				return "", fmt.Errorf("missing value for --%s (use = for a value starting with -)", o.name)
			}
			value = args[*index]
		}
		if o.validate != nil {
			if err := o.validate(value); err != nil {
				return "", err
			}
		}
	} else {
		if !assigned {
			value = "true"
		}
		if value != "true" && value != "false" {
			return "", fmt.Errorf("invalid boolean value for --%s", o.name)
		}
	}
	// Always send the option with its value in the same argument. Nothing
	// supplied by the caller can consume or replace the managed flags or image.
	return "--" + o.name + "=" + value, nil
}

func validateEnv(value string) error {
	key, _, explicit := strings.Cut(value, "=")
	if !explicit || !envNamePattern.MatchString(key) {
		return fmt.Errorf("--env requires NAME=VALUE; use --env-file for file-based values")
	}
	return nil
}

func validateEnvFile(value string) error {
	info, err := os.Stat(value)
	if value == "-" || value == "/dev/stdin" || err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("--env-file must reference a regular file")
	}
	return nil
}
