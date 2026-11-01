package main

// carlos devbox serve --env-file: the service's settings, read by the
// service itself. On macOS launchd would pass them from the plist, and every
// account can read a plist, so the DNS credential lives in a file only the
// service user can open (macOS plan #488). Linux's unit uses systemd's
// EnvironmentFile and does not need this, but it works there too.
//
// The rules: the file belongs to the user the service runs as, and no other
// account may read or change it, by its mode or (on macOS) by an ACL; every line is KEY=VALUE, a # comment or
// blank (judged by its first byte that is not a space or tab); a key
// appears once; a value is everything after the first '=' exactly as
// written, less a CRLF file's \r; and a setting in the file replaces one
// already in the environment. Nothing is set unless the whole file passes. No
// refusal repeats a value, or any part of a line that is not a setting.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/fileacl"
)

// devboxEnvFileMax bounds the read: an environment file is a few lines.
const devboxEnvFileMax = 1 << 20

// loadDevboxEnvFile reads path and sets each of its settings in this
// process's environment. euid is the user the file must belong to (the
// caller passes os.Geteuid(); a test passes another).
func loadDevboxEnvFile(path string, euid int) error {
	f, err := openDevboxEnvFile(path)
	if err != nil {
		return errors.Join(errors.New(devboxEnvUnreadable(path)), err)
	}
	defer f.Close()
	// The checks are on the file that was opened, not on the path again.
	fi, err := f.Stat()
	if err != nil {
		return errors.Join(errors.New(devboxEnvUnreadable(path)), err)
	}
	if !fi.Mode().IsRegular() {
		return errors.Join(errors.New(devboxEnvUnreadable(path)), fmt.Errorf("%s is not a regular file", path))
	}
	if uid, ok := fileOwner(fi); !ok || uid != euid {
		return errors.New(devboxEnvOwner(path))
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return errors.New(devboxEnvOpen(path))
	}
	// On macOS an ACL can grant another account access that the mode
	// does not show, so a file with one is refused (fileacl reports none
	// on Linux, where the mode check already bounds a POSIX ACL). A
	// failure to read the ACL refuses too.
	if acl, err := fileacl.Extended(f); err != nil {
		return errors.Join(errors.New(devboxEnvUnreadable(path)), err)
	} else if acl {
		return errors.New(devboxEnvACL(path))
	}
	raw, err := io.ReadAll(io.LimitReader(f, devboxEnvFileMax+1))
	if err != nil {
		return errors.Join(errors.New(devboxEnvUnreadable(path)), err)
	}
	if len(raw) > devboxEnvFileMax {
		return errors.Join(errors.New(devboxEnvUnreadable(path)), fmt.Errorf("%s is over %d bytes", path, devboxEnvFileMax))
	}

	type setting struct {
		key, value string
	}
	var settings []setting
	seen := map[string]int{}
	for i, line := range strings.Split(string(raw), "\n") {
		n := i + 1
		// A CRLF file's \r is the line ending, not part of the value.
		// Everything else after the first '=' is the value as written,
		// spaces and all.
		line = strings.TrimSuffix(line, "\r")
		lead := strings.TrimLeft(line, " \t")
		if lead == "" || strings.HasPrefix(lead, "#") {
			continue
		}
		key, value, ok := strings.Cut(lead, "=")
		if !ok || !devboxEnvKey(key) {
			return errors.New(devboxEnvBadLine(n, path))
		}
		if first, dup := seen[key]; dup {
			return errors.New(devboxEnvDuplicate(key, path, first, n))
		}
		seen[key] = n
		settings = append(settings, setting{key, value})
	}
	for _, s := range settings {
		if err := os.Setenv(s.key, s.value); err != nil {
			// The key passed devboxEnvKey, so only a value the OS refuses
			// (a NUL byte) gets here; say which line, not what it holds.
			return fmt.Errorf("devbox serve: %s line %d: the value cannot be set in the environment", path, seen[s.key])
		}
	}
	return nil
}

// devboxEnvKey reports whether k is a variable name: letters, digits and
// underscores, not starting with a digit.
func devboxEnvKey(k string) bool {
	if k == "" || (k[0] >= '0' && k[0] <= '9') {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
