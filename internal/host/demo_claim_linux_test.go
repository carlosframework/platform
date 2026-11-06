//go:build linux

package host

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// The existing witness copies this already-built test binary into its idle,
// disposable systemd sandbox. It never compiles on the demo box. This covers
// freeze and source descriptor refusal only, not the pending snapshot unit.
func TestDemoClaimFreezeDevWitness(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_CLAIM_DEV_WITNESS") != "1" {
		t.Skip("R6: real cgroup/freeze/no-follow witness not run; requires a designated disposable systemd sandbox and a prebuilt test binary")
	}
	t.Setenv("CARLOS_DEMO_KERNEL_WITNESS", "1")
	demoKernelAppWitness(t, func(t *testing.T, s *instancectl.Server, host string) {
		op, err := demobuild.NewJobID()
		if err != nil {
			t.Fatal(err)
		}
		identity, err := demo.NewIdentity(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		d := demo.Descriptor{ID: identity.ID, Host: host, Lifetime: "witness", ExpiresAt: time.Now().Add(time.Hour).Unix()}
		name, _, _ := strings.Cut(host, ".")
		s.DemoConfig = demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}
		s.DemoPurgeGuard = instanceDemoPurgeGuard
		s.HostDemo = func(h string) (*registry.Route, error) {
			if h != host {
				t.Fatal("foreign lookup")
			}
			return &registry.Route{Host: host, Account: "shop", App: demo.AppPrefix + name, DemoID: d.ID, DemoHost: host, DemoLifetime: d.Lifetime, DemoExpiresAt: d.ExpiresAt, Status: "moving", HoldOp: "demo-claim/" + op}, nil
		}
		dir := filepath.Join("/data/instances", provision.InstanceID(host))
		base := "claim-witness.db"
		f, err := os.OpenFile(filepath.Join(dir, base), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte("retained source")); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(filepath.Join(dir, base)); os.Remove(filepath.Join(dir, base+"-wal")) })
		for i := 0; i < 2; i++ {
			raw, _ := json.Marshal(instancectl.DemoFreezeRequest{Demo: d, OperationID: op})
			out := httptest.NewRecorder()
			s.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/demo-freeze", bytes.NewReader(raw)).WithContext(t.Context()))
			if out.Code != 204 {
				t.Fatalf("real freeze: %d %s", out.Code, out.Body.String())
			}
		}
		b, err := os.ReadFile(filepath.Join(dir, base))
		if err != nil || string(b) != "retained source" {
			t.Fatal("freeze removed or changed source")
		}
		for _, query := range []string{"", "&gen=7", "&gen=8"} {
			out := httptest.NewRecorder()
			s.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/start?host="+host+"&role=run"+query, nil))
			if out.Code != 409 {
				t.Fatalf("held start: %d", out.Code)
			}
		}
		if err = os.Symlink(base, filepath.Join(dir, base+"-wal")); err != nil {
			t.Fatal(err)
		}
		if source, err := democlaim.OpenSource(dir, base); err == nil {
			source.Close()
			t.Fatal("WAL symlink opened")
		}
	})
}
