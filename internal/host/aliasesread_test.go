package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// TestStatusTickSetsAliasesReadOnlySuccess (#447, ruling 5a): the heartbeat
// statusTick writes carries "aliases_read":true only when its alias read
// succeeded, even with no alias rows at all, and never when the read failed,
// whatever the caller's Probes said.
func TestStatusTickSetsAliasesReadOnlySuccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "static", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	store := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := "status/boxes/" + status.Label("test-machine") + ".json"
	tick := func() (string, bool) {
		t.Helper()
		if err := statusTick(ctx, store, reg, status.Probes{MachineID: "test-machine", AliasesRead: true}, false, ""); err != nil {
			t.Fatalf("statusTick: %v", err)
		}
		raw, _, err := store.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		var box status.Box
		if err := json.Unmarshal(raw, &box); err != nil {
			t.Fatal(err)
		}
		return string(raw), box.Metrics != nil && box.Metrics.AliasesRead
	}

	if raw, read := tick(); !read {
		t.Fatalf("a healthy registry with no alias rows wrote no aliases_read: %s", raw)
	}

	// The alias read fails, every other read still works: the table is
	// dropped through a second handle on the same file.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE route_aliases"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.ListAliases(); err == nil {
		t.Fatal("ListAliases still reads after the table was dropped")
	}
	if raw, read := tick(); read || strings.Contains(raw, "aliases_read") {
		t.Fatalf("a failed alias read wrote aliases_read: %s", raw)
	}
}
