//go:build linux

package layout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// The naming rules of extras.go: an entry is a host's when it is the host
// or the host plus a dot or dash suffix (or the activator's prefix form),
// and when two hosts on the box both match, the longer one owns it.
func TestExtraOwnershipIsTheLongestMatchingHost(t *testing.T) {
	hosts := []string{"a.b.oncarlos.com", "a.b.oncarlos.com-x", "other.example.com"}
	for name, want := range map[string]string{
		"a.b.oncarlos.com":                          "a.b.oncarlos.com",
		"a.b.oncarlos.com-blobs":                    "a.b.oncarlos.com",
		"a.b.oncarlos.com.cache":                    "a.b.oncarlos.com",
		".activator-a.b.oncarlos.com.db-litestream": "a.b.oncarlos.com",
		"a.b.oncarlos.com-x":                        "a.b.oncarlos.com-x",
		"a.b.oncarlos.com-x-blobs":                  "a.b.oncarlos.com-x",
		"a.b.oncarlos.com-x.db":                     "a.b.oncarlos.com-x",
		"a.b.oncarlos.comx":                         "",
		"blobs":                                     "",
		"registry.db":                               "",
	} {
		if got := ownerOf(name, hosts); got != want {
			t.Errorf("ownerOf(%q) = %q, want %q", name, got, want)
		}
	}
}

// A journal's extra names pass the scan's own rule or the journal is
// refused: one path element, not one of the plan's own names, named for
// the host, and never absent. Journals from before #256 have no extras.
func TestValidateJudgesTheJournalsExtraNames(t *testing.T) {
	dd, rd := t.TempDir(), t.TempDir()
	good := func() *Journal {
		p, _ := PlanFor(dd, rd, host, ModeNested)
		present := make([]bool, len(artifactNames))
		present[0] = true
		return p.Journal(present)
	}
	row := registry.Route{Host: host, DBPath: good().From.DB, Socket: good().From.Socket}
	j := good()
	j.Extra = []JournalArtifact{{Name: host, Present: true}, {Name: host + "-blobs", Present: true}}
	if _, err := Validate(j, dd, rd, row); err != nil {
		t.Fatalf("two good extras: %v", err)
	}
	for name, extra := range map[string]JournalArtifact{
		"a path":          {Name: "../" + host, Present: true},
		"a fixed name":    {Name: host + ".db", Present: true},
		"another host's":  {Name: replica + "-blobs", Present: true},
		"the data dir":    {Name: ".", Present: true},
		"recorded absent": {Name: host + "-blobs", Present: false},
	} {
		j := good()
		j.Extra = []JournalArtifact{extra}
		if _, err := Validate(j, dd, rd, row); err == nil || !strings.HasSuffix(err.Error(), "not acting") {
			t.Errorf("%s (%q): Validate = %v, want a refusal ending in not acting", name, extra.Name, err)
		}
	}
	j = good()
	j.Extra = []JournalArtifact{{Name: host, Present: true}, {Name: host, Present: true}}
	if _, err := Validate(j, dd, rd, row); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("a name twice: Validate = %v", err)
	}
	// The wire shape is additive: a journal without the field reads as
	// one with no extras, and one with the field round-trips.
	j = good()
	j.Extra = []JournalArtifact{{Name: host + "-blobs", Present: true}}
	if err := WriteJournal(dd, j); err != nil {
		t.Fatal(err)
	}
	back, found, err := ReadJournal(dd, host)
	if err != nil || !found || len(back.Extra) != 1 || back.Extra[0].Name != host+"-blobs" {
		t.Fatalf("round trip = %+v %v %v", back, found, err)
	}
}

// UnattributedEntries names what no host on the box owns and the
// platform did not make: the shared directories a flat app with cwd /
// wrote, which no move can take.
func TestUnattributedEntriesSkipsHostsAndPlatformNames(t *testing.T) {
	dd := t.TempDir()
	for _, name := range []string{"blobs", "registry.db", "layout", ".instances", "instances", host, host + "-blobs", "cache.tmp"} {
		if err := os.MkdirAll(filepath.Join(dd, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := UnattributedEntries(dd, []string{host, replica})
	want := []string{filepath.Join(dd, "blobs"), filepath.Join(dd, "cache.tmp")}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("UnattributedEntries = %v, want %v", got, want)
	}
}
