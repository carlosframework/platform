package appconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderDropInHasMarkerResetAndFile(t *testing.T) {
	got := string(renderDropIn("/etc/carlos/apps", "/etc/carlos/units", "relay.service", "relay.example.com"))
	want := dropInMarker + "\n" +
		"# Edit the route's config with `carlos env` / `carlos secrets`, not this file.\n" +
		"[Service]\n" +
		"EnvironmentFile=\n" +
		"EnvironmentFile=-/etc/carlos/units/relay.service.base.env\n" +
		"EnvironmentFile=-/etc/carlos/apps/relay.example.com.env\n"
	if got != want {
		t.Fatalf("renderDropIn =\n%s\nwant\n%s", got, want)
	}
}

// dropInOps anchors the trusted reader at root, which the test owns; the
// anchor is 0755 as provisioning leaves "/".
func dropInOps(root string) *UnitOps {
	_ = os.Chmod(root, 0o755)
	return &UnitOps{DropInRoot: root, trustedRoot: root}
}

func TestWriteReadAndMarkDropIn(t *testing.T) {
	root := t.TempDir()
	if err := ensureDropInDir(dropInOps(root), "relay.service"); err != nil {
		t.Fatalf("ensureDropInDir: %v", err)
	}
	if _, exists, _, err := readDropIn(dropInOps(root), "relay.service"); err != nil || exists {
		t.Fatalf("readDropIn before write: exists=%v err=%v", exists, err)
	}
	body := renderDropIn("/etc/carlos/apps", "/etc/carlos/units", "relay.service", "relay.example.com")
	if err := writeDropIn(root, "relay.service", body); err != nil {
		t.Fatalf("writeDropIn: %v", err)
	}
	cur, exists, marked, err := readDropIn(dropInOps(root), "relay.service")
	if err != nil || !exists || !marked || string(cur) != string(body) {
		t.Fatalf("readDropIn after write: exists=%v marked=%v err=%v", exists, marked, err)
	}
	st, _ := os.Stat(filepath.Join(root, "relay.service.d", DropInFile))
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("drop-in mode = %o, want 0644", st.Mode().Perm())
	}
	if hasPending(root, "relay.service") {
		t.Fatal("pending marker present before writePending")
	}
	if err := writePending(root, "relay.service"); err != nil {
		t.Fatalf("writePending: %v", err)
	}
	if !hasPending(root, "relay.service") {
		t.Fatal("pending marker absent after writePending")
	}
	if got := listPending(root); len(got) != 1 || got[0] != "relay.service" {
		t.Fatalf("listPending = %v", got)
	}
	if err := removePending(root, "relay.service"); err != nil || hasPending(root, "relay.service") {
		t.Fatalf("removePending: err=%v still pending=%v", err, hasPending(root, "relay.service"))
	}
	if err := removePending(root, "relay.service"); err != nil {
		t.Fatalf("removePending twice must be a no-op, got %v", err)
	}
}

func TestReadDropInSeesAnUnmarkedFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "relay.service.d")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, DropInFile), []byte("[Service]\nEnvironmentFile=/x\n"), 0o644)
	_, exists, marked, err := readDropIn(dropInOps(root), "relay.service")
	if err != nil || !exists || marked {
		t.Fatalf("exists=%v marked=%v err=%v, want an existing unmarked file", exists, marked, err)
	}
	units, _, unreadable := listMarkedDropIns(dropInOps(root))
	if len(units) != 0 {
		t.Fatalf("listMarkedDropIns = %v, want none for an unmarked file", units)
	}
	if len(unreadable) != 0 {
		t.Fatalf("unreadable = %v, want none for a plain unmarked file", unreadable)
	}
}

func TestEnsureDropInDirRefusesSymlinkAndFile(t *testing.T) {
	root := t.TempDir()
	elsewhere := t.TempDir()
	os.Symlink(elsewhere, filepath.Join(root, "linked.service.d"))
	if err := ensureDropInDir(dropInOps(root), "linked.service"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("ensureDropInDir(symlink) = %v, want a symlink refusal", err)
	}
	os.WriteFile(filepath.Join(root, "file.service.d"), []byte("x"), 0o644)
	if err := ensureDropInDir(dropInOps(root), "file.service"); err == nil {
		t.Fatal("ensureDropInDir(regular file) accepted")
	}
	if err := ensureDropInDir(dropInOps(root), "fresh.service"); err != nil {
		t.Fatalf("ensureDropInDir(fresh) = %v", err)
	}
	st, _ := os.Lstat(filepath.Join(root, "fresh.service.d"))
	if !st.IsDir() || st.Mode().Perm() != 0o755 {
		t.Fatalf("fresh dir mode = %v", st.Mode())
	}
}

func TestListMarkedDropInsSkipsSymlinkedDirs(t *testing.T) {
	root := t.TempDir()
	elsewhere := t.TempDir()
	os.WriteFile(filepath.Join(elsewhere, DropInFile), renderDropIn("/e", "/b", "x.service", "h"), 0o644)
	os.Symlink(elsewhere, filepath.Join(root, "retired.service.d"))
	os.MkdirAll(filepath.Join(root, "real.service.d"), 0o755)
	os.WriteFile(filepath.Join(root, "real.service.d", DropInFile), renderDropIn("/e", "/b", "x.service", "h"), 0o644)
	units, skipped, unreadable := listMarkedDropIns(dropInOps(root))
	if len(units) != 1 || units[0] != "real.service" {
		t.Fatalf("units = %v, want [real.service]", units)
	}
	if len(skipped) != 1 || skipped[0] != "retired.service" {
		t.Fatalf("skipped = %v, want [retired.service]", skipped)
	}
	if len(unreadable) != 0 {
		t.Fatalf("unreadable = %v, want none", unreadable)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, DropInFile)); err != nil {
		t.Fatal("the file behind the symlink must be untouched")
	}
}

func TestListMarkedDropInsReportsAnUnreadableFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "relay.service.d")
	os.MkdirAll(dir, 0o755)
	// A directory where the drop-in file should be: os.ReadFile fails with
	// something other than IsNotExist, which is the shape this covers —
	// permission-denied on a real box reads the same way to the caller.
	os.MkdirAll(filepath.Join(dir, DropInFile), 0o755)
	units, skipped, unreadable := listMarkedDropIns(dropInOps(root))
	if len(units) != 0 {
		t.Fatalf("units = %v, want none for an unreadable drop-in", units)
	}
	if len(skipped) != 0 {
		t.Fatalf("skipped = %v, want none: the directory itself is plain", skipped)
	}
	if err, ok := unreadable["relay.service"]; !ok || err == nil {
		t.Fatalf("unreadable = %v, want relay.service with a non-nil error", unreadable)
	}
}

func TestRemoveDropIn(t *testing.T) {
	root := t.TempDir()
	ensureDropInDir(dropInOps(root), "relay.service")
	writeDropIn(root, "relay.service", renderDropIn("/e", "/b", "x.service", "h"))
	if err := removeDropIn(root, "relay.service"); err != nil {
		t.Fatalf("removeDropIn: %v", err)
	}
	if _, exists, _, _ := readDropIn(dropInOps(root), "relay.service"); exists {
		t.Fatal("drop-in still present")
	}
	if _, err := os.Stat(filepath.Join(root, "relay.service.d")); err != nil {
		t.Fatal("the directory must never be removed")
	}
}
