//go:build linux

package activator

// Hunt H3-M6, the fleet file seed route (Astra round 1, P1-3): a seed with
// no replica of its own, placed on a box that still holds another app's
// database at the same host's path (that app's record deleted, its local
// copy left), must not purge that database to make room. Nothing on the
// box says whose it is, so the wake refuses and leaves it where it is, on
// an unlabelled row and a labelled one alike.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/seeds"
)

const otherAppsData = "another app's database, left when its record was deleted"

// leaveOtherAppsDatabase writes a database with no marker at the row's
// path, and optionally a marker naming another seed beside it.
func leaveOtherAppsDatabase(t *testing.T, dbPath, marker string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, []byte(otherAppsData), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath+"-wal", []byte("w"), 0o600); err != nil {
		t.Fatal(err)
	}
	if marker != "" {
		if err := os.WriteFile(dbPath+SeedMarkerSuffix, []byte(marker+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// otherAppsDataSurvives reports whether the leftover's bytes are still on
// the box: at the row's path, or set aside under .superseded.
func otherAppsDataSurvives(t *testing.T, b *ExecBackend, dbPath string) bool {
	t.Helper()
	if got, err := os.ReadFile(dbPath); err == nil && bytes.Equal(got, []byte(otherAppsData)) {
		return true
	}
	found := false
	_ = filepath.WalkDir(filepath.Join(b.DataDir, ".superseded"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if got, rerr := os.ReadFile(p); rerr == nil && bytes.Equal(got, []byte(otherAppsData)) {
				found = true
			}
		}
		return nil
	})
	return found
}

func TestH3M6FleetFileSeedRefusesAnotherAppsLocalDatabase(t *testing.T) {
	for _, c := range []struct {
		name, assigned, marker string
	}{
		{"unlabelled", "", ""},
		{"unlabelled-foreign-marker", "", "sd_bbbbbbbbbbbbbbbbbbbbbbbbbb"},
		{"labelled", "asg-h3m6", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := fleetFileSeedRig(t, false)
			r.rt.Assigned = c.assigned
			leaveOtherAppsDatabase(t, r.rt.DBPath, c.marker)
			_, err := r.b.Restore(context.Background(), r.rt)
			if err == nil {
				t.Fatal("the seed was placed over another app's database; want the wake refused")
			}
			if r.objs.opens != 0 {
				t.Fatalf("snapshot opened %d times; nothing may be fetched over data that is not this seed's", r.objs.opens)
			}
			if !otherAppsDataSurvives(t, r.b, r.rt.DBPath) {
				t.Fatal("the other app's database was deleted")
			}
			if len(r.placed) != 0 {
				t.Fatalf("reported placed: %v", r.placed)
			}
		})
	}
}

// The same rule on a region box: a --from or import seed's first wake over
// a database it cannot attribute refuses, with the member's sentence, and
// keeps the database in place.
func TestH3M6RegionSeedRefusesAnUnattributedDatabase(t *testing.T) {
	noOwnReplica(t)
	b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
	rt, objs, _ := seededRoute(t, b, rt, seeds.StateReady)
	leaveOtherAppsDatabase(t, rt.DBPath, "")
	_, err := b.Restore(context.Background(), rt)
	if err == nil || !strings.Contains(err.Error(), "could not start from its seed: this box already has database files for it with no marker tying them to this seed, so they were kept and the seed was not placed. An operator has to check them.") {
		t.Fatalf("Restore = %v; want the unattributed-data refusal", err)
	}
	if objs.opens != 0 {
		t.Fatalf("snapshot opened %d times", objs.opens)
	}
	if !otherAppsDataSurvives(t, b, rt.DBPath) {
		t.Fatal("the unattributed database was deleted")
	}
	if _, err := os.Stat(rt.DBPath + "-wal"); err != nil {
		t.Fatalf("its WAL was removed: %v", err)
	}
}
