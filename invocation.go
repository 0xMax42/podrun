package main

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

type invocation struct {
	versionFile string
	unit        string
	repository  string
	runOptions  []string
	appArgs     []string
}

var (
	tagPattern        = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	assignmentPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=[A-Za-z0-9_.+-]*$`)
	repositoryPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(:[0-9]+)?(/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*)+$`)
	unitPattern       = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:@-]*\.service$`)
	envNamePattern    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func parseInvocation(args []string) (invocation, error) {
	var cfg invocation
	first := slices.Index(args, "--")
	if first < 0 {
		return cfg, fmt.Errorf("missing Podrun option separator")
	}
	second := slices.Index(args[first+1:], "--")
	if second < 0 {
		return cfg, fmt.Errorf("missing image separator")
	}
	second += first + 1
	for i := 0; i < first; i++ {
		name, value, assigned := strings.Cut(args[i], "=")
		var dest *string
		switch name {
		case "--version-file":
			dest = &cfg.versionFile
		case "--build-unit":
			dest = &cfg.unit
		default:
			return cfg, fmt.Errorf("unknown Podrun option %q", name)
		}
		if *dest != "" {
			return cfg, fmt.Errorf("duplicate Podrun option %s", name)
		}
		if !assigned {
			i++
			if i >= first {
				return cfg, fmt.Errorf("missing value for %s", name)
			}
			value = args[i]
		}
		if value == "" || strings.HasPrefix(value, "-") {
			return cfg, fmt.Errorf("invalid value for %s", name)
		}
		*dest = value
	}
	if cfg.versionFile == "" || !unitPattern.MatchString(cfg.unit) {
		return cfg, fmt.Errorf("a version file and an exact .service build unit are required")
	}
	if second+1 == len(args) {
		return cfg, fmt.Errorf("missing image repository")
	}
	cfg.repository = args[second+1]
	registry, _, _ := strings.Cut(cfg.repository, "/")
	if !repositoryPattern.MatchString(cfg.repository) ||
		(registry != "localhost" && !strings.ContainsAny(registry, ".:")) {
		return cfg, fmt.Errorf("use a fully qualified image repository without a tag or digest")
	}
	cfg.appArgs = args[second+2:]
	var err error
	cfg.runOptions, err = parseRunOptions(args[first+1 : second])
	return cfg, err
}

// Read the simple, unquoted KEY=VALUE format shipped with the build inputs.
// Reject ambiguous systemd environment-file syntax rather than interpreting it
// differently from the build unit.
func readVersion(path string) (string, error) {
	// Do not block opening a FIFO or read an unbounded pseudo-file supplied
	// in place of a package version file.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s: VERSION must be a regular file", path)
	}
	const maxVersionFileSize = 64 * 1024
	data, err := io.ReadAll(io.LimitReader(file, maxVersionFileSize+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxVersionFileSize {
		return "", fmt.Errorf("%s: VERSION file is too large", path)
	}
	var tag string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.Trim(line, " \t\r")
		if strings.HasSuffix(line, "\\") {
			return "", fmt.Errorf("%s: line continuations are not supported", path)
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if !assignmentPattern.MatchString(line) {
			return "", fmt.Errorf("%s: expected unquoted KEY=VALUE assignment", path)
		}
		if value, ok := strings.CutPrefix(line, "VERSION="); ok {
			if tag != "" || !tagPattern.MatchString(value) || value == "latest" {
				return "", fmt.Errorf("%s: invalid or duplicate VERSION", path)
			}
			tag = value
		}
	}
	if tag == "" {
		return "", fmt.Errorf("%s: VERSION not found", path)
	}
	return tag, nil
}
