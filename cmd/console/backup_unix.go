//go:build !windows

package main

import (
	"os"
	"os/user"
	"strconv"
	"syscall"
)

// otherOwner names dir's owner when this process is root and the owner is
// not: what root writes there, the console could not open. "" otherwise.
func otherOwner(dir string) string {
	if os.Geteuid() != 0 {
		return ""
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return ""
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid == 0 {
		return ""
	}
	uid := strconv.FormatUint(uint64(st.Uid), 10)
	if u, err := user.LookupId(uid); err == nil {
		return u.Username
	}
	return "user " + uid
}
