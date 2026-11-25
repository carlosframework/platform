//go:build linux && rootrunner

package managedboot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/managedboot/boottest"
)

// TestManagedCloudInitRootOwnership runs the rendered script and its
// helpers as real uid 0, where the expected owner is root:root (no owner
// variable), and checks that files owned by the service uid are refused.
// Root runner only (the rootrunner build tag): it fails, never skips,
// without uid 0.
func TestManagedCloudInitRootOwnership(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("this witness must run as uid 0")
	}
	seed := []byte("#!/bin/false\nroot runner seed\n")
	digest := sha256.Sum256(seed)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/fleet/enrol/seed" {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(seed)
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	in := goldenInput()
	// The script honours the token's expiry; the golden one is long past.
	in.Expires = time.Now().Add(30 * time.Minute).UTC().Truncate(time.Second)
	in.Frozen.ConsoleOrigin = srv.URL
	in.Frozen.SeedSHA256 = hex.EncodeToString(digest[:])
	script, err := RenderUserData(in)
	if err != nil {
		t.Fatal(err)
	}
	// A root prefix and no owner variable: root:root is the expected owner.
	h := boottest.New(t, script, "", ca)
	if out, err := h.Run(t); err != nil {
		t.Fatalf("root run failed: %v\n%s", err, h.Explain(t, out))
	}
	work := h.Path(BootDir)
	for name, mode := range map[string]os.FileMode{"seed": 0o700, "seed.sha256": 0o600, "boot-input.json": 0o600, "verify.py": 0o600} {
		st, err := os.Lstat(filepath.Join(work, name))
		if err != nil {
			t.Fatal(err)
		}
		sys := st.Sys().(*syscall.Stat_t)
		if sys.Uid != 0 || sys.Gid != 0 || st.Mode().Perm() != mode || !st.Mode().IsRegular() {
			t.Fatalf("%s: %v %d:%d", name, st.Mode(), sys.Uid, sys.Gid)
		}
	}
	verify := func() (string, error) {
		cmd := exec.Command("python3", "-I", filepath.Join(work, "verify.py"), "seed")
		cmd.Env = []string{"PATH=/usr/bin:/bin", "CARLOS_MANAGED_BOOT_ROOT=" + h.Root}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := verify(); err != nil {
		t.Fatalf("root:root seed refused: %v %s", err, out)
	}
	service, _ := strconv.Atoi(boottest.ServiceUID)
	for _, path := range []string{filepath.Join(work, "seed"), filepath.Join(work, "seed.sha256"), work} {
		if err := os.Lchown(path, service, service); err != nil {
			t.Fatal(err)
		}
		if out, err := verify(); err == nil {
			t.Fatalf("%s owned by the service uid accepted: %s", path, out)
		}
		if err := os.Lchown(path, 0, 0); err != nil {
			t.Fatal(err)
		}
		if out, err := verify(); err != nil {
			t.Fatalf("restored %s refused: %v %s", path, err, out)
		}
	}
	// The directory walk refuses a service-owned ancestor of the boot dir.
	walk := filepath.Join(t.TempDir(), "walk.py")
	if err := os.WriteFile(walk, []byte(boottest.Heredoc(script, "PYDIR")), 0o600); err != nil {
		t.Fatal(err)
	}
	lib := h.Path("/var/lib")
	if err := os.Lchown(lib, service, service); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", "-I", walk)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "CARLOS_MANAGED_BOOT_ROOT=" + h.Root}
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "managed_boot_directory") {
		t.Fatalf("service-owned ancestor accepted: %v %s", err, out)
	}
}
