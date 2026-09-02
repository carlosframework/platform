package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// TestBootstrapCreatesRegistryBeforeArmingUnits is the fence for discussion
// #8. Four of the units bootstrap arms run `carlos adopt` as ROOT and open
// /data/registry.db; the edge that also opens it runs as the service user.
// Whoever creates the file owns it, so on a fresh box the file must exist
// before anything is armed — created inside the /data tree that
// privilegedPlan then chowns to the service user.
func TestBootstrapCreatesRegistryBeforeArmingUnits(t *testing.T) {
	root := t.TempDir()
	if err := bootstrap(root, nil); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	reg := filepath.Join(root, "data", "registry.db")
	fi, err := os.Stat(reg)
	if err != nil {
		t.Fatalf("bootstrap did not create the registry: %v", err)
	}
	if fi.IsDir() {
		t.Fatalf("%s is a directory", reg)
	}
	// It is inside the tree privilegedPlan hands to the service user — the
	// step that makes creating it here worth anything at all.
	var chowned bool
	for _, args := range privilegedPlan(nil) {
		if args[0] == "chown" && args[len(args)-1] == "/data" {
			chowned = true
		}
	}
	if !chowned {
		t.Error("privilegedPlan no longer chowns /data — the registry bootstrap creates would stay root-owned")
	}
}

// TestBootstrapRegistryIsAnOpenableRegistry: the file bootstrap leaves behind
// is an empty SQLite database, not a placeholder the first real opener has to
// delete. Zero length is a valid empty database; migrations run into it.
func TestBootstrapRegistryIsAnOpenableRegistry(t *testing.T) {
	root := t.TempDir()
	if err := bootstrap(root, nil); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	reg, err := registry.Open(filepath.Join(root, "data", "registry.db"))
	if err != nil {
		t.Fatalf("open the registry bootstrap created: %v", err)
	}
	defer reg.Close()
	if _, err := reg.List(); err != nil {
		t.Fatalf("list routes: %v", err)
	}
}

// TestBootstrapKeepsAnExistingRegistry: bootstrap re-runs over live boxes
// (that is how a unit refresh happens), and the running edge holds this file
// open. A re-run must not truncate it or touch its schema.
func TestBootstrapKeepsAnExistingRegistry(t *testing.T) {
	root := t.TempDir()
	if err := bootstrap(root, nil); err != nil {
		t.Fatalf("first bootstrap: %v", err)
	}
	regPath := filepath.Join(root, "data", "registry.db")
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := reg.Upsert(registry.Route{Host: "app.example.com", Kind: "static"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := reg.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if err := bootstrap(root, nil); err != nil {
		t.Fatalf("second bootstrap: %v", err)
	}

	reg2, err := registry.Open(regPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reg2.Close()
	routes, err := reg2.List()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(routes) != 1 || routes[0].Host != "app.example.com" {
		t.Fatalf("re-running bootstrap lost the registry contents: %+v", routes)
	}
}

// TestChownRegistryToServiceIsANoopOffRoot: the helper runs on every adoption
// pass, and the tests (and any developer box) are not root. It must do
// nothing at all there rather than log or fail.
func TestChownRegistryToServiceIsANoopOffRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: this test pins the non-root path")
	}
	path := filepath.Join(t.TempDir(), "registry.db")
	if err := os.WriteFile(path, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	chownRegistryToService(path) // must not panic, must not change anything
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	buid, bgid, ok := fileOwner(before)
	auid, agid, ok2 := fileOwner(after)
	if ok != ok2 || buid != auid || bgid != agid {
		t.Errorf("ownership moved off root: %d:%d -> %d:%d", buid, bgid, auid, agid)
	}
}

// TestRegistryFilesCoversTheWALSidecars: a carlos-owned database with a
// root-owned -wal is exactly as unwritable as a root-owned database, and the
// sidecars are what a root pass re-creates after a hand chown. Two of the
// three boxes in #8 needed the chown twice for this reason.
func TestRegistryFilesCoversTheWALSidecars(t *testing.T) {
	got := registryFiles("/data/registry.db")
	want := []string{"/data/registry.db", "/data/registry.db-wal", "/data/registry.db-shm"}
	if len(got) != len(want) {
		t.Fatalf("registryFiles = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("registryFiles[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestRegistryOpenHintNamesOwnership is the cheap fence #8 asked for:
// "attempt to write a readonly database (8)" is SQLite's words, and they sent
// the operator looking at disk space and mount options. The hint has to name
// ownership, the service user, and the command that fixes it.
func TestRegistryOpenHintNamesOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	if err := os.WriteFile(path, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	hint := registryOpenHint(path, errors.New("attempt to write a readonly database (8)"))
	if hint == "" {
		t.Fatal("no hint for the readonly-database error")
	}
	for _, want := range []string{serviceUser, "chown", path, "owned by"} {
		if !strings.Contains(hint, want) {
			t.Errorf("hint does not mention %q:\n%s", want, hint)
		}
	}
}

// TestRegistryOpenHintSilentOnOtherErrors: a genuinely full disk or a missing
// directory must still read as itself. The hint is only for the one error it
// can actually explain.
func TestRegistryOpenHintSilentOnOtherErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	for _, err := range []error{
		nil,
		errors.New("database or disk is full (13)"),
		errors.New("unable to open database file"),
	} {
		if hint := registryOpenHint(path, err); hint != "" {
			t.Errorf("registryOpenHint(%v) = %q, want no hint", err, hint)
		}
	}
}
