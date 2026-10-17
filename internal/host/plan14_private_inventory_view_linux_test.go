package host

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"

	"github.com/carlosframework/platform/internal/hostbox"
	"golang.org/x/sys/unix"
)

func TestPlan14PreparedInventoryPrivateView(t *testing.T) {
	mode := os.Getenv("PLAN14_INVENTORY_VIEW")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if mode == "" {
		root := t.TempDir()
		cmd := exec.Command("unshare", "--user", "--map-root-user", "--mount", binary, "-test.run=^TestPlan14PreparedInventoryPrivateView$", "-test.v")
		cmd.Env = append(os.Environ(), "PLAN14_INVENTORY_VIEW=root", "PLAN14_INVENTORY_ROOT="+root)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("private inventory fixture: %v\n%s", err, out)
		}
		t.Log(string(out))
		return
	}
	root := os.Getenv("PLAN14_INVENTORY_ROOT")
	view := filepath.Join(root, "view")
	if mode == "root" {
		for _, name := range []string{"raw", "view", "other"} {
			if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := unix.Mount(filepath.Join(root, "raw"), view, "", unix.MS_BIND, ""); err != nil {
			t.Fatal(err)
		}
		defer unix.Unmount(view, 0)
		id, err := hostbox.CaptureInventoryIdentity(root, "view")
		if err != nil {
			t.Fatal(err)
		}
		e := hostbox.StopInventoryEntry{RelativePath: "view", Device: id.Device, Inode: id.Inode, Type: unix.S_IFDIR, Identity: id}
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "entry.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary, "-test.run=^TestPlan14PreparedInventoryPrivateView$", "-test.v")
		cmd.Env = append(os.Environ(), "PLAN14_INVENTORY_VIEW=private")
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWNS}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("private child: %v\n%s", err, out)
		}
		t.Log(string(out))
		if err := hostbox.VerifyInventoryIdentity(root, e); err != nil {
			t.Fatal("root mount changed", err)
		}
		return
	}
	raw, err := os.ReadFile(filepath.Join(root, "entry.json"))
	if err != nil {
		t.Fatal(err)
	}
	var e hostbox.StopInventoryEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(root, root, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(root, unix.MNT_DETACH)
	now, err := hostbox.CaptureInventoryIdentity(root, "view")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("root identity=%+v; private identity=%+v", e.Identity, now)
	if err := hostbox.VerifyInventoryIdentity(root, e); err == nil {
		t.Fatal("root verifier admitted added ancestor")
	}
	if err := verifyPreparedStateIdentity(root, e); err != nil {
		t.Fatal("private view refused", err)
	}
	owner := sha256.Sum256([]byte("view.example\x00inc\x001\x00box"))
	e.Kind, e.ManagedRoot, e.Materialization, e.Ownership = "path", "data", "materialized", hex.EncodeToString(owner[:])
	inventory := hostbox.StopInventory{Host: "view.example", Incarnation: "inc", InstallationStamp: 1, Entries: []hostbox.StopInventoryEntry{e}}
	saved, _ := json.Marshal(inventory)
	a := ClaimRoleAssembly{ManagedRoots: map[string]string{"data": root}}
	changedState, err := a.prepareStateInventory(ClaimLaunchInputs{DBPath: filepath.Join(view, "db.sqlite")}, &inventory, hostbox.Actor{Box: "box"})
	after, _ := json.Marshal(inventory)
	if err != nil || changedState || !reflect.DeepEqual(saved, after) {
		t.Fatal("private preparation changed root authority", changedState, err)
	}
	oldBoot := e
	oldBoot.Identity.Boot = "old"
	if err := verifyPreparedStateIdentity(root, oldBoot); err == nil {
		t.Fatal("private-view exception crossed reboot")
	}
	changed := e
	changed.Device++
	if err := verifyPreparedStateIdentity(root, changed); err == nil {
		t.Fatal("changed entry accepted")
	}
	if err := unix.Mount(view, view, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	if err := verifyPreparedStateIdentity(root, e); err == nil {
		t.Fatal("substituted view accepted")
	}
	if err := unix.Unmount(view, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(filepath.Join(root, "other"), view, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	defer unix.Unmount(view, 0)
	if err := verifyPreparedStateIdentity(root, e); err == nil {
		t.Fatal("substituted directory accepted")
	}
}
