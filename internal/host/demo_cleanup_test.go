package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/provision"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestDemoOfflineRetirement(t *testing.T)        { testDemoRetirement(t, false) }
func TestDemoOperatorRetirementLegacy(t *testing.T) { testDemoRetirement(t, true) }
func TestDemoClaimFreezeRetirement(t *testing.T)    { testDemoRetirement(t, false, true) }
func testDemoRetirement(t *testing.T, legacy bool, claimHeld ...bool) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	id, _ := demo.NewIdentity(rand.Reader)
	cfg := demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}
	d := demo.Descriptor{ID: id.ID, Host: id.Name + ".example.com", Lifetime: "life", ExpiresAt: 1800000000}
	receipt := demobuild.Retirement{Demo: d, Account: "shop", App: id.App, Fleet: "demo", Box: "box", Tombstone: d.ExpiresAt}
	if legacy {
		receipt.Demo.ExpiresAt = time.Now().Add(time.Hour).Unix()
		d = receipt.Demo
		receipt.Reason = "operator"
		receipt.Tombstone = time.Now().Unix()
	}
	wire, err := demobuild.SignRetirement(key, receipt)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	rt := registry.Route{Host: d.Host, Kind: "instance", Account: "shop", App: id.App, Region: "fleet/demo", Assigned: time.Now().UTC().Format(time.RFC3339Nano), FleetBox: "box", DemoID: d.ID, DemoHost: d.Host, DemoLifetime: d.Lifetime, DemoExpiresAt: d.ExpiresAt}
	if legacy {
		rt.FleetBox = ""
	}
	if err = reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if len(claimHeld) > 0 && claimHeld[0] {
		op, _ := demobuild.NewJobID()
		if err := reg.SetHold(rt.Host, "moving", "demo-claim/"+op); err != nil {
			t.Fatal(err)
		}
	}
	store := release.NewDirStore(t.TempDir())
	if _, err = store.Put(t.Context(), release.AppPrefix(receipt.Account, receipt.App)+"demo-retire.json", wire, ""); err != nil {
		t.Fatal(err)
	}
	if err = release.TrashApp(t.Context(), store, receipt.Account, receipt.App, "expiry", time.Unix(receipt.Tombstone, 0)); err != nil {
		t.Fatal(err)
	}
	data := release.NewDirStore(t.TempDir())
	marker := "instances/" + d.Host + "/demo-initialized/" + d.ID + ".json"
	if _, err = data.Put(t.Context(), marker, []byte("proof"), ""); err != nil {
		t.Fatal(err)
	}
	traffic, err := openDemoTraffic(filepath.Join(t.TempDir(), "demo-traffic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer traffic.Close()
	trafficID := demo.TrafficIdentity{ID: d.ID, Lifetime: d.Lifetime, Host: d.Host}
	if !legacy {
		if err = traffic.Initialize(t.Context(), trafficID, demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}); err != nil {
			t.Fatal(err)
		}
	}
	fenced := false
	rootCalls, acks := 0, 0
	fail := true
	var root *instancectl.Server
	var rootData, rootID string
	if legacy {
		rootData = t.TempDir()
		rootID = provision.InstanceID(d.Host)
		run, cg := t.TempDir(), t.TempDir()
		for _, base := range []string{rootData, run} {
			for _, name := range []string{rootID, "sibling"} {
				if err := os.Mkdir(filepath.Join(base, name), 0700); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := os.WriteFile(filepath.Join(rootData, rootID, d.Host+".db"), []byte("private"), 0600); err != nil {
			t.Fatal(err)
		}
		slice := filepath.Join(cg, "carlos.slice", "carlos-instances.slice", instancectl.SliceName(d.Host))
		if err := os.MkdirAll(slice, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(slice, "cgroup.events"), []byte("populated 0\n"), 0600); err != nil {
			t.Fatal(err)
		}
		stopped := false
		root = &instancectl.Server{DemoBox: true, DemoConfig: cfg, DataRoot: rootData, DemoRunRoot: run, CgroupRoot: cg, HostDemo: reg.Get, DemoPurgeGuard: func(ctx context.Context, f func() error) error { return f() }, Systemctl: func(ctx context.Context, args ...string) (string, error) {
			if args[0] == "stop" {
				if _, err := os.Stat(filepath.Join(rootData, rootID, d.Host+".db")); err != nil {
					t.Error("database removed before stop")
				}
				stopped = true
			}
			if args[0] == "show" {
				if !stopped {
					t.Error("state checked before stop")
				}
				return "LoadState=loaded\nActiveState=inactive\nSubState=dead\nMainPID=0\nControlPID=0\nJob=\nControlGroup=\nInvocationID=\n", nil
			}
			return "", nil
		}}
	}
	w := &demoWorker{traffic: traffic, stopTraffic: func(context.Context, demo.TrafficIdentity) error { fenced = true; return nil }, store: store, cfg: cfg, pub: pub, box: "box", reg: reg, data: data, dataPrefix: "instances", complete: func(ctx context.Context, _ []byte) error {
		if _, _, err := data.Get(ctx, marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("remote marker retained after final ack")
		}
		return nil
	},
		purge: func(ctx context.Context, in instancectl.DemoPurgeRequest) error {
			rootCalls++
			if !fenced {
				t.Fatal("root purge before writer fence")
			}
			row, _ := reg.Get(d.Host)
			if rootCalls <= 2 && (row == nil || row.HoldOp != "demo-retire/"+d.ID) {
				t.Fatal("purge before route held")
			}
			if fail {
				return errors.New("cgroup populated")
			}
			if root != nil {
				raw, _ := json.Marshal(in)
				out := httptest.NewRecorder()
				root.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/demo-purge", bytes.NewReader(raw)))
				if out.Code != 204 {
					return errors.New(out.Body.String())
				}
				if _, err := os.Stat(filepath.Join(rootData, rootID)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("root retained retired data")
				}
				if _, err := os.Stat(filepath.Join(rootData, "sibling")); err != nil {
					t.Fatal("root removed sibling")
				}
			}
			return nil
		},
		acknowledge: func(ctx context.Context, b []byte) error {
			acks++
			if err := traffic.Admit(ctx, trafficID); err == nil {
				t.Fatal("ack before counter purge")
			}
			if acks == 1 {
				if _, _, err := data.Get(ctx, marker); err != nil {
					t.Fatal("remote marker removed before local acknowledgment")
				}
			}
			return nil
		}}
	if legacy {
		w.beginDemoServing()
		now := time.Now()
		c := demo.ServingControl{Revision: 1, Probe: w.demoHeartbeat(now).ServingProbe, ValidUntil: now.Add(30 * time.Second).Unix(), Enabled: true, Demos: []demo.ServingDemo{{Identity: trafficID, Caps: demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}, ExpiresAt: d.ExpiresAt, Initialize: true}}}
		if err := w.applyDemoServing(c, now); err != nil {
			t.Fatal(err)
		}
		if _, ok := w.serving.demos[trafficID]; ok {
			t.Fatal("legacy route received allowance")
		}
		var n int
		if err := traffic.db.QueryRow(`SELECT count(*) FROM demo_traffic`).Scan(&n); err != nil || n != 0 {
			t.Fatal("legacy counter backfilled")
		}
	}
	if err = w.retireDemo(t.Context(), wire); err == nil || acks != 0 {
		t.Fatal("ack before local purge")
	}
	fail = false
	if err = w.retireDemo(t.Context(), wire); err != nil {
		t.Fatal(err)
	}
	if acks != 1 || rootCalls != 2 {
		t.Fatalf("calls root=%d ack=%d", rootCalls, acks)
	}
	if row, err := reg.Get(d.Host); err != nil || row != nil {
		t.Fatalf("route retained: %+v %v", row, err)
	}
	if err = w.retireDemo(t.Context(), wire); err != nil || acks != 2 {
		t.Fatalf("lost ack replay: %v", err)
	}
	if err := traffic.Initialize(t.Context(), trafficID, demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}); err == nil {
		t.Fatal("retired lifetime reinitialized")
	}
	receipt.Box = "wrong"
	bad, _ := demobuild.SignRetirement(key, receipt)
	if err = w.retireDemo(t.Context(), bad); err == nil || acks != 2 {
		t.Fatal("wrong box retirement")
	}
	wire[5] ^= 1
	if err = w.retireDemo(t.Context(), wire); err == nil || acks != 2 {
		t.Fatal("bad signature retirement")
	}
	if versionSweepGrace(func(string) string { return "" }) != release.DefaultSweepGrace {
		t.Fatal("ordinary grace changed")
	}
}
