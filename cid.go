package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

const cidName = "container.cid"

// Watch the private parent directory before spawning Podman. With --rm the
// file may already be gone at process exit, but its creation event survives.
func (r *runner) watchedRun(cfg invocation, image string) (int, bool) {
	dir, err := os.MkdirTemp("/tmp", "podrun-")
	if err != nil {
		return r.fail(err), false
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(r.stderr, "podrun: cannot remove temporary CID directory:", err)
		}
	}()
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		return r.fail(err), false
	}
	defer syscall.Close(fd)
	wd, err := syscall.InotifyAddWatch(fd, dir, syscall.IN_CREATE|syscall.IN_MOVED_TO|syscall.IN_DELETE_SELF|syscall.IN_MOVE_SELF|syscall.IN_ONLYDIR)
	if err != nil {
		return r.fail(err), false
	}

	cid := filepath.Join(dir, cidName)
	args := []string{"run", "--rm", "--pull=never", "--cidfile=" + cid, "--sig-proxy=true", "--detach-keys="}
	args = append(args, cfg.runOptions...)
	args = append(args, "--", image)
	args = append(args, cfg.appArgs...)
	code, err := r.podman(r.stdin, r.stdout, args...)
	if err != nil {
		return r.fail(err), false
	}
	if code != 125 || r.cancelled() {
		return code, false
	}

	observed, err := readCIDEvents(fd, wd)
	if err != nil {
		fmt.Fprintln(r.stderr, "podrun: CID observation unavailable; refusing retry:", err)
		return code, false
	}
	if observed {
		return code, false
	}
	// A surviving CID also rules out retry, even if its event was not observed.
	if _, err := os.Lstat(cid); !errors.Is(err, os.ErrNotExist) {
		return code, false
	}
	return code, true
}

// Drain the already registered kernel queue after the child exits. Watch
// invalidation, overflow or malformed events are never negative evidence.
func readCIDEvents(fd, wd int) (bool, error) {
	buf := make([]byte, 4096)
	observed := false
	for {
		n, err := syscall.Read(fd, buf)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if errors.Is(err, syscall.EAGAIN) {
			return observed, nil
		}
		if err != nil {
			return false, err
		}
		if n == 0 {
			return false, errors.New("unexpected end of inotify stream")
		}
		for offset := 0; offset < n; {
			if n-offset < syscall.SizeofInotifyEvent {
				return false, errors.New("truncated inotify header")
			}
			header := buf[offset : offset+syscall.SizeofInotifyEvent]
			eventWD := int32(binary.NativeEndian.Uint32(header[0:4]))
			mask := binary.NativeEndian.Uint32(header[4:8])
			length := binary.NativeEndian.Uint32(header[12:16])
			offset += syscall.SizeofInotifyEvent
			if uint64(length) > uint64(n-offset) {
				return false, errors.New("truncated inotify name")
			}
			name := bytes.TrimRight(buf[offset:offset+int(length)], "\x00")
			offset += int(length)
			if mask&(syscall.IN_Q_OVERFLOW|syscall.IN_IGNORED|syscall.IN_UNMOUNT|syscall.IN_DELETE_SELF|syscall.IN_MOVE_SELF) != 0 || eventWD != int32(wd) {
				return false, errors.New("inotify queue or watch invalidated")
			}
			if mask&(syscall.IN_CREATE|syscall.IN_MOVED_TO) != 0 && string(name) == cidName {
				observed = true
			}
		}
	}
}
