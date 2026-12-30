package host

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/status"
)

// managedBoxHere is whether this machine is a managed box. A variable so a
// test can say.
var managedBoxHere = func() bool {
	_, managed, _ := managedIdentityAt("/")
	return managed
}

// setOpenSaves turns on, on a managed box, the marks of which databases may
// hold changes no replica has: the console ends no machine while one does.
func setOpenSaves(dd string) {
	if !managedBoxHere() || !openSavesArmed(agentEuid()) {
		return
	}
	if err := lease.SetOpenSaveDir(filepath.Join(dd, ".open-saves")); err != nil {
		log.Printf("agent: open save marks: %v (nothing starts here until they work)", err)
	}
}

// openSavesArmed reports whether an agent running as euid keeps the open save
// marks. Root does not (as drillRecordsArmed): they and the database paths in
// them are the agent user's to write, and root takes no input from there. Its
// marks are off, so its report is unread and the box is never ended on it.
// The shipped unit runs the agent as carlos.
func openSavesArmed(euid int) bool { return euid != 0 }

// managedOpenSaves is a managed box's report of the instances whose last
// changes may be on this disk alone (lease.OpenSaves), nil on any other box.
// The console ends no machine that names one (#457). Marks that are off here
// or cannot be read are said to be unread, never none. running is asked
// before the marks are read: with none, and a held box starting none, they
// are final.
func managedOpenSaves(running func() int) *status.OpenSaves {
	if !managedBoxHere() {
		return nil
	}
	out := &status.OpenSaves{Instances: map[string]time.Time{}}
	if running != nil {
		out.Running = running()
	}
	open, on, err := lease.OpenSaves()
	if err != nil || !on {
		log.Printf("agent: open saves: marks on %v, %v", on, err)
		return &status.OpenSaves{Unread: true}
	}
	for _, o := range open {
		host := strings.TrimSuffix(filepath.Base(o.DBPath), ".db")
		if !databaseHere(o.DBPath, host) {
			continue // gone with its instance: there is nothing left to lose
		}
		if o.Since.After(out.Instances[host]) {
			out.Instances[host] = o.Since
		}
	}
	return out
}

// databaseHere reports whether host's database is still on this box: where
// its mark says, in the unfinished set-aside of one marked there (a move cut
// short), or where a layout change since then has put it. Any doubt is yes.
func databaseHere(marked, host string) bool {
	for _, p := range []string{marked, filepath.Dir(marked) + ".partial", provision.DefaultDBPath(dataDir(), host), provision.NestedDBPath(dataDir(), host)} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}
