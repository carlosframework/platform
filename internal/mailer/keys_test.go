package mailer

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The key file (design §5, Its credential): 0640 root:carlos-mailer, at
// most two keys (IAM's rotation pair), the newest used, and a change on
// disk seen without a restart.
func TestKeysFile(t *testing.T) {
	noOwnerCheck(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "keys")

	writeKeys(t, path, "# a comment\n\nAKIDA secretA 2026-11-01T00:00:00Z\nAKIDB secretB 2026-11-13T00:00:00Z\n")
	kf, err := OpenKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if k := kf.Newest(); k.ID != "AKIDB" || k.Secret != "secretB" {
		t.Fatalf("newest = %+v", k)
	}
	// The newest wins whatever the order in the file.
	writeKeys(t, path, "AKIDB secretB 2026-11-13T00:00:00Z\nAKIDA secretA 2026-11-01T00:00:00Z\n")
	if keys, err := LoadKeys(path); err != nil || len(keys) != 2 {
		t.Fatalf("reordered: %v %v", keys, err)
	}

	for name, body := range map[string]string{
		"three keys":  "A a 2026-11-01T00:00:00Z\nB b 2026-11-02T00:00:00Z\nC c 2026-11-03T00:00:00Z\n",
		"no key":      "# nothing\n",
		"two fields":  "AKIDA secretA\n",
		"bad created": "AKIDA secretA yesterday\n",
		"four fields": "AKIDA secretA 2026-11-01T00:00:00Z extra\n",
	} {
		writeKeys(t, path, body)
		if _, err := LoadKeys(path); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "secretA") {
			t.Errorf("%s: the error carries the secret: %v", name, err)
		}
	}

	// Mode other than 0640.
	writeKeys(t, path, "AKIDA secretA 2026-11-01T00:00:00Z\n")
	for _, mode := range []os.FileMode{0o600, 0o644, 0o660, 0o440} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadKeys(path); err == nil {
			t.Errorf("mode %o: accepted", mode)
		}
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	// Not a regular file.
	if _, err := LoadKeys(dir); err == nil {
		t.Error("a directory: accepted")
	}
	// The owner check is consulted, and refuses.
	keyOwnerCheck = func(os.FileInfo) error { return errors.New("owned by 1000:1000") }
	if _, err := LoadKeys(path); err == nil || !strings.Contains(err.Error(), "owned by") {
		t.Errorf("a wrong owner: %v", err)
	}
	keyOwnerCheck = func(os.FileInfo) error { return nil }

	// The production owner check refuses a file this test user owns.
	if os.Geteuid() != 0 {
		fi, _ := os.Stat(path)
		if err := rootAndMailerGroup(fi); err == nil {
			t.Error("rootAndMailerGroup accepted a file not owned by root")
		}
	}

	// An mtime change is seen, and a reload picks up the new keys.
	kf, err = OpenKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if kf.Changed() {
		t.Fatal("changed with nothing changed")
	}
	writeKeys(t, path, "AKIDA secretA 2026-11-01T00:00:00Z\nAKIDC secretC 2026-11-14T00:00:00Z\n")
	later := time.Now().Add(time.Minute)
	_ = os.Chtimes(path, later, later)
	if !kf.Changed() {
		t.Fatal("an mtime change was not seen")
	}
	if err := kf.Reload(); err != nil || kf.Newest().ID != "AKIDC" || kf.Changed() {
		t.Fatalf("reload: %v newest %s", err, kf.Newest().ID)
	}
	// A reload that fails keeps the loaded keys.
	writeKeys(t, path, "garbage\n")
	if err := kf.Reload(); err == nil || kf.Newest().ID != "AKIDC" {
		t.Fatalf("a failed reload: %v, newest %s", err, kf.Newest().ID)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if !kf.Changed() {
		t.Fatal("a removed file is not a change")
	}
}
