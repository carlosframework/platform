package instancectl

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The on-disk evidence of a slice's allow (Task 15 review, ruling on
// finding 1): `systemctl set-property --runtime <slice> IPAddressAllow=...`
// makes systemd write <RuntimeControlDir>/<slice>.d/50-IPAddressAllow.conf
// (the name Task 14 saw systemd give the nudge's drop-in on a real box),
// and it stays there until reboot, whatever happens to the control
// service. A start path whose read of the slice fails, with nothing
// wanted, reads it to learn whether the slice may still hold an allow a
// control service before this one wrote (AssertStart).
const (
	allowDropinName = "50-IPAddressAllow.conf"
	maxAllowDropin  = 64 << 10
)

// RuntimeControlDir is where systemd keeps the drop-ins `systemctl
// set-property --runtime` writes, one directory per unit or slice,
// <name>.d, until reboot.
const RuntimeControlDir = "/run/systemd/system.control"

// TrustedDropinReader reads a drop-in under a systemd control directory
// as a trusted root file: no component of its path is followed through a
// symlink (O_NOFOLLOW at each step from /), the control directory and the
// unit's or slice's directory are directories, and the drop-in a regular
// file with one link, each owned by Owner and not group- or
// world-writable. Unlike rootstate's trusted open, it takes a directory
// name as systemd escapes it (carlos-instance@shop\x2da.example.com.service.d).
// A missing component matches fs.ErrNotExist. Root's egress start check
// and the host's claim checks share it (Task 15 review).
type TrustedDropinReader struct {
	ControlDir string // "" is RuntimeControlDir
	Owner      uint32 // root, 0, in production; a test's own uid in tests
}

// Read reads <ControlDir>/<sub>/<name>; sub and name are one component
// each.
func (r TrustedDropinReader) Read(sub, name string) ([]byte, error) {
	dir := r.ControlDir
	if dir == "" {
		dir = RuntimeControlDir
	}
	return readTrustedDropin(dir, sub, name, r.Owner)
}

// ReadPath is Read for a path that must be exactly
// <ControlDir>/<sub>/<name>, clean and absolute.
func (r TrustedDropinReader) ReadPath(path string) ([]byte, error) {
	dir := r.ControlDir
	if dir == "" {
		dir = RuntimeControlDir
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(filepath.Dir(path)) != dir {
		return nil, os.ErrPermission
	}
	return r.Read(filepath.Base(filepath.Dir(path)), filepath.Base(path))
}

// sliceAllowOnDisk reports whether slice's runtime IPAddressAllow drop-in
// sets a non-empty allow. No drop-in (no file, or no directory) is false.
// A drop-in that cannot be read as a trusted root file (a symlink, another
// owner, group- or world-writable, more than one link, not a regular
// file), or whose content is not a [Slice] section of IPAddressAllow=
// lines, is an error: the caller refuses on it.
func (e *EgressAsserter) sliceAllowOnDisk(slice string) (bool, error) {
	read := e.readDropin
	if read == nil {
		read = TrustedDropinReader{}.Read
	}
	body, err := read(slice+".d", allowDropinName)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return dropinAllowHeld(body)
}

// dropinAllowHeld applies a drop-in's IPAddressAllow= lines in order, as
// systemd does (an empty assignment resets the list), and reports whether
// a list is left. Comments and blank lines aside, it accepts only the
// [Slice] header and IPAddressAllow= lines.
func dropinAllowHeld(body []byte) (bool, error) {
	if len(body) > maxAllowDropin {
		return false, errors.New("the drop-in is too large")
	}
	held, section := false, false
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
		case line == "[Slice]":
			section = true
		case section && strings.HasPrefix(line, "IPAddressAllow="):
			held = strings.TrimSpace(strings.TrimPrefix(line, "IPAddressAllow=")) != ""
		default:
			return false, fmt.Errorf("unexpected drop-in line %q", line)
		}
	}
	return held, nil
}
