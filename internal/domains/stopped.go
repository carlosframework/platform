package domains

import "fmt"

// Stopped is the error of a pass that couldn't do all of its work. It ended
// before its last step because a route write failed, a row was no longer as
// listed, or an account manifest couldn't be read or believed. Or it got to the
// end, but passed over a damaged row, or changed no route because it couldn't
// read the import journal. The pass has logged it, and the next one
// starts from a fresh list. It matters when it keeps happening, because that
// work waits.
type Stopped struct {
	At  string // the hostname, the manifest's key, or "the import journal"
	Why string
}

func (s *Stopped) Error() string { return fmt.Sprintf("the pass stopped at %s: %s", s.At, s.Why) }

// rowChanged is Why when another writer got there first.
const rowChanged = "the route changed while the pass was running"

// journalUnread is Why when no route could be told from an import's.
const journalUnread = "it can't be read, so the pass changed no route: any of them could be an import's" // copy: approved
