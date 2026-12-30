package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// A managed box's own status tick names the instances with an unfinished last
// save, read after its routes; no other box says anything (#457).
func TestStatusTickNamesOpenSaves(t *testing.T) {
	was := managedBoxHere
	t.Cleanup(func() { managedBoxHere = was })
	managed := false
	managedBoxHere = func() bool { return managed }
	data := t.TempDir()
	t.Setenv("CARLOS_DATA_DIR", data)
	marks := filepath.Join(data, ".open-saves")
	t.Cleanup(lease.SetOpenSaveDirForTest(""))

	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	store := release.NewDirStore(t.TempDir())
	var running func() int
	tick := func() *status.OpenSaves {
		t.Helper()
		if err := statusTick(context.Background(), store, reg, status.Probes{MachineID: "test-machine", InstancesRunning: running}, true, ""); err != nil {
			t.Fatal(err)
		}
		raw, _, err := store.Get(context.Background(), "status/boxes/"+status.Label("test-machine")+".json")
		if err != nil {
			t.Fatal(err)
		}
		var b status.Box
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatal(err)
		}
		return b.ManagedOpenSaves
	}
	if got := tick(); got != nil {
		t.Fatalf("a box that is not managed says %+v", got)
	}
	managed = true
	if got := tick(); got == nil || !got.Unread {
		t.Fatalf("a managed box with no marks says %+v, want unread", got)
	}
	if err := lease.SetOpenSaveDir(marks); err != nil {
		t.Fatal(err)
	}
	if got := tick(); got == nil || got.Unread || len(got.Instances) != 0 {
		t.Fatalf("nothing open: %+v", got)
	}

	// The save opens after the routes were read and the running counted.
	db := filepath.Join(data, "shop.example.com.db")
	running = func() int {
		if err := os.WriteFile(db, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := lease.ProtectStart(db); err != nil {
			t.Fatal(err)
		}
		return 3
	}
	got := tick()
	if got == nil || got.Unread || got.Running != 3 || len(got.Instances) != 1 || got.Instances["shop.example.com"].IsZero() {
		t.Fatalf("an open save: %+v", got)
	}
	pub, _, err := store.Get(context.Background(), "status/fleet.json")
	if err != nil {
		t.Fatal(err)
	}
	if leaks := status.ScanForLeaks(pub, []string{"shop.example.com", "open_saves"}); len(leaks) != 0 {
		t.Fatalf("the public feed names %v", leaks)
	}
	running = nil
	if err := os.Remove(db); err != nil {
		t.Fatal(err)
	}
	if got := tick(); got == nil || len(got.Instances) != 0 {
		t.Fatalf("a database that is gone: %+v", got)
	}
}

// An agent run as root reads nothing the agent user can write: no marks are
// kept or looked for, and its report is unread, never none.
func TestRootRunAgentKeepsNoOpenSaves(t *testing.T) {
	was, wasEuid := managedBoxHere, agentEuid
	t.Cleanup(func() { managedBoxHere, agentEuid = was, wasEuid })
	managedBoxHere = func() bool { return true }
	t.Cleanup(lease.SetOpenSaveDirForTest(""))
	for _, euid := range []int{0, 1000} {
		lease.SetOpenSaveDirForTest("")
		agentEuid = func() int { return euid }
		data := t.TempDir()
		setOpenSaves(data)
		_, err := os.Stat(filepath.Join(data, ".open-saves"))
		if made := err == nil; made != (euid != 0) {
			t.Fatalf("uid %d: the marks' directory was made: %v", euid, made)
		}
		if got := managedOpenSaves(nil); got == nil || got.Unread != (euid == 0) {
			t.Fatalf("uid %d: %+v", euid, got)
		}
	}
}
