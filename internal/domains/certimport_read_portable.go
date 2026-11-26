//go:build !(linux || darwin)

package domains

import "os"

// openImportEntry refuses every entry on systems without O_NOFOLLOW and
// O_NONBLOCK. No box agent or edge runs on them (only the CLI does, and it
// never reads an edge's cert cache), and an Lstat-then-Open opener cannot
// refuse a file renamed away and replaced by a symlink to it (Astra, census
// re-check, #1429). So no imported certificate is ever read here.
func openImportEntry(string) (*os.File, bool) { return nil, false }
