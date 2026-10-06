//go:build linux

package layout

import "golang.org/x/sys/unix"

// syscallNofollow and syscallNonblock make ReadJournal refuse a symlink or
// a special file planted at the journal path instead of following it or
// blocking on it (a flat tenant shares the agent's uid during the
// transition). Only meaningful on the platform the agent actually runs on;
// see journal_other.go for why the build still needs a definition
// everywhere.
const (
	syscallNofollow = unix.O_NOFOLLOW
	syscallNonblock = unix.O_NONBLOCK
)
