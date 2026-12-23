package activator

import (
	"errors"
	"log"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/safefile"
)

// SweepPromoteProofs removes what a staged copy's trial restore left in
// dataDir's PromoteProofDir (#2053, round 6): a database and its .tmp,
// -wal and -shm files, when the agent stopped mid-proof. A whole tenant
// database must not outlive the wake that proved it. The agent calls it
// once at start, before any wake can run (internal/host's armMovesPass,
// in the activator's Configure, before the startup latch opens).
//
// Through safefile, following no link: the directory is opened without
// following one, and each entry is unlinked by name in it, so a link is
// removed, never what it names. Nothing but files is expected there; a
// directory is logged and left. Each removal is logged, and so is each
// failure, which does not stop the agent: the next proof of the same host
// clears its own name again before it writes.
func SweepPromoteProofs(dataDir string) {
	if dataDir == "" {
		return
	}
	dir := filepath.Join(dataDir, PromoteProofDir)
	d, err := safefile.OpenDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		log.Printf("activator: sweep leftover trial restores in %s: %v", dir, err)
		return
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		log.Printf("activator: sweep leftover trial restores in %s: %v", dir, err)
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			log.Printf("activator: sweep leftover trial restores: %s is a directory, left in place", p)
			continue
		}
		if err := safefile.Remove(p); err != nil {
			log.Printf("activator: sweep leftover trial restores: %v", err)
			continue
		}
		log.Printf("activator: removed a leftover trial restore file %s", p)
	}
}
