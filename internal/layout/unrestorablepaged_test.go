package layout

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
)

// The activator's unrestorable-backup page stamps (#2053, review round 2),
// and the owed pages beneath them (round 9), are the platform's own: under the data directory, never reported as an
// entry no host owns, never among a host's flat leftovers an offline move
// would refuse to carry, and never holding up an import of another host.
//
// So is the directory of a staged copy's trial restore (#2053, round 5),
// which a crash could leave behind with a file in it.
func TestUnrestorablePageStampsAreThePlatforms(t *testing.T) {
	for _, name := range []string{activator.UnrestorablePagedDir, activator.PromoteProofDir} {
		t.Run(name, func(t *testing.T) { platformDirIsThePlatforms(t, name) })
	}
}

func platformDirIsThePlatforms(t *testing.T, name string) {
	dd := t.TempDir()
	host, other := "shop.example.com", "new.example.com"
	dir := filepath.Join(dd, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A file one level down too: the hosts owed a page (round 9) live in
	// the stamps' directory's owed/.
	if err := os.MkdirAll(filepath.Join(dir, "owed"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(dir, "0123456789abcdef0123456789abcdef"), filepath.Join(dir, "owed", "0123456789abcdef0123456789abcdef"), filepath.Join(dd, host+".db")} {
		if err := os.WriteFile(f, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if un := UnattributedEntries(dd, []string{host}); len(un) > 0 {
		t.Fatalf("UnattributedEntries = %v, want none", un)
	}
	for _, p := range FlatLeftovers(dd, host, nil) {
		if name := filepath.Base(p); !IsNestedPlatformName(host, name) && name != host {
			t.Fatalf("FlatLeftovers holds %s, which an offline move would refuse", p)
		}
	}
	if clear, err := ImportPathsClear(dd, other); err != nil || !clear {
		t.Fatalf("ImportPathsClear(%s) = %v, %v; want clear", other, clear, err)
	}
}
