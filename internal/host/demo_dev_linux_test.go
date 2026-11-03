//go:build linux

package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// Run only on the disposable, idle linux-arm64 systemd sandbox described by
// TestDemoDenyAllKernel and TestDemoBuildKernel. No resource is provisioned.
// Each component must run: a nested skip is a failed acceptance witness.
func TestDemoDevKernelAndPurge(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_DEV_WITNESS") != "1" {
		t.Skip("R6: dev kernel/purge witness outstanding: needs an explicitly designated linux-arm64 systemd sandbox (not evidence)")
	}
	if os.Geteuid() != 0 || runtime.GOARCH != "arm64" {
		t.Fatal("designated witness needs root on linux-arm64")
	}
	if os.Getenv("CARLOS_DEMO_TOOLCHAIN_DIR") == "" {
		t.Fatal("designated witness needs the verified toolchain bundle")
	}
	t.Setenv("CARLOS_DEMO_KERNEL_WITNESS", "1")
	if !t.Run("application-and-root-purge", func(t *testing.T) { demoKernelAppWitness(t, demoDevPurgeRunning) }) {
		return
	}
	// This witness builds in the real offline disposable service and challenges
	// outbound IP, resolver sockets, credentials and cgroup cleanup.
	t.Run("builder", TestDemoBuildIsolation)
	// The console clock is injectable; no public API lifetime override exists.
	// These are local protocol/storage witnesses even when run on the dev box.
	for _, test := range []struct{ pkg, pattern string }{
		{"../console", "^TestDemo(ExpiryRaces|PurgeRecovery)$"},
		{"../activator", "^TestDemo(LeaseWithoutReplication|DatabaseServiceSleepWakeAndAdoption)$"},
	} {
		t.Run(filepath.Base(test.pkg), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, "nice", "-n", "10", "go", "test", ".", "-run", test.pattern, "-count=1", "-v")
			cmd.Dir = test.pkg
			// This subprocess exercises the injectable lifecycle clock locally.
			cmd.Env = os.Environ()
			out, err := cmd.CombinedOutput()
			if err != nil || bytes.Contains(out, []byte("--- SKIP:")) {
				t.Fatalf("witness incomplete: %s %v", out, err)
			}
			t.Log(string(out))
		})
	}
}

func demoDevPurgeRunning(t *testing.T, s *instancectl.Server, host string) {
	t.Helper()
	identity, err := demo.NewIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	name, _, _ := strings.Cut(host, ".")
	d := demo.Descriptor{ID: identity.ID, Host: host, Lifetime: "witness", ExpiresAt: time.Now().Unix()}
	id := provision.InstanceID(host)
	s.DemoConfig = demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}
	s.DataRoot = "/data/instances"
	s.DemoRunRoot = "/run/carlos/instances"
	// Use the running root release/adoption gate, not a permissive callback.
	s.DemoPurgeGuard = instanceDemoPurgeGuard
	s.HostDemo = func(h string) (*registry.Route, error) {
		if h != host {
			t.Fatal("foreign root lookup")
		}
		return &registry.Route{Host: host, Account: "shop", App: demo.AppPrefix + name, DemoID: d.ID, DemoHost: host, DemoLifetime: d.Lifetime, DemoExpiresAt: d.ExpiresAt, Status: "releasing", HoldOp: "demo-retire/" + d.ID}, nil
	}
	for _, suffix := range []string{".db", ".db-wal", ".db-shm", ".db.demo-init-pending"} {
		p := filepath.Join(s.DataRoot, id, host+suffix)
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte("purge witness")); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(instancectl.DemoPurgeRequest{Demo: d})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	s.Handler().ServeHTTP(response, httptest.NewRequest("POST", "/demo-purge", bytes.NewReader(raw)).WithContext(t.Context()))
	if response.Code != 204 {
		t.Fatalf("root purge of running generation: %d %s", response.Code, response.Body)
	}
	for _, root := range []string{s.DataRoot, s.DemoRunRoot, s.ExeRoot} {
		if _, err := os.Lstat(filepath.Join(root, id)); !os.IsNotExist(err) {
			t.Fatalf("purge retained %s: %v", root, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(s.ExeRoot, instancectl.GenKey(host, 7))); !os.IsNotExist(err) {
		t.Fatalf("generation executable retained: %v", err)
	}
}

func TestDemoDisabledCompatibility(t *testing.T) {
	root := t.TempDir()
	if err := installDemoUnits(root, demo.Config{}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("disabled demo installed files", entries, err)
	}
	for _, name := range []string{"carlos-instance@.service", "carlos-instance-gen@.service", claimControlUnit} {
		original, err := unitsFS.ReadFile("units/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if got := claimUnitContent(name, original, claimUnitSettings{}); !bytes.Equal(got, original) {
			t.Fatalf("ordinary unit changed: %s", name)
		}
	}
}
