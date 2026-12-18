package host

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

func mintTestClient(t *testing.T, server *instancectl.Server) *instancectl.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "mint")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "c.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	if server != nil {
		server.PeerOK = func(net.Conn) error { return nil }
		go func() { done <- server.Serve(ctx, ln) }()
		t.Cleanup(func() { cancel(); <-done })
	} else {
		old := &http.Server{Handler: http.NotFoundHandler()}
		go func() { done <- old.Serve(ln) }()
		t.Cleanup(func() { cancel(); old.Close(); <-done })
	}
	return instancectl.NewClient(sock)
}

func TestMintGuardBeforeNewConfig(t *testing.T) {
	_, legs := newConfigWorld(t)
	const host = "shop.example.com"
	unit := instancectl.UnitName(instancectl.RoleSidecar, host)
	var stops atomic.Int32
	server := &instancectl.Server{Systemctl: func(ctx context.Context, args ...string) (string, error) {
		if strings.Join(args, " ") != "stop "+unit {
			return "", errors.New("unexpected command")
		}
		stops.Add(1)
		return "", nil
	}}
	c := mintTestClient(t, server)
	svc := activator.New(activator.Config{}, nil, nil)
	state := "active"
	g := &mintGuard{svc: svc, reg: legs.reg, control: c, swept: func() bool { return true },
		query: func(ctx context.Context, args ...string) (string, error) {
			if args[0] == "list-jobs" {
				if state == "job" {
					return "53 " + unit + " start waiting", nil
				}
				return "", nil
			}
			if state == "unreadable" {
				return "", errors.New("bus down")
			}
			return unit + " loaded " + state + " running test", nil
		}}
	prior := armedMintGuard.Swap(g)
	defer armedMintGuard.Store(prior)
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	for _, phase := range []string{"active", "job", "unreadable"} {
		state = phase
		legs.full(t.Context())
		if row, err := legs.reg.Get(host); err != nil || row != nil {
			t.Fatalf("%s: row %v, %v", state, row, err)
		}
		if _, err := os.Stat(provision.InstanceDir(legs.dd, host)); !os.IsNotExist(err) {
			t.Fatalf("directory touched during %s: %v", state, err)
		}
		if svc.Fenced(host) {
			t.Fatal("leaked fence")
		}
		if phase == "active" {
			if _, err := os.Stat(configFileOf(legs.dd, "cafe.example.com")); err != nil {
				t.Fatalf("other host blocked: %v", err)
			}
		}
	}
	if stops.Load() != 2 || !strings.Contains(logs.String(), "host_mint_deferred host="+host+" unit="+unit+" reason=active") || !strings.Contains(logs.String(), "reason=job") || !strings.Contains(logs.String(), "reason=unreadable") {
		t.Fatalf("stops=%d logs=%s", stops.Load(), logs.String())
	}
	state = "inactive"
	legs.full(t.Context())
	if row, err := legs.reg.Get(host); err != nil || row == nil {
		t.Fatalf("retry row %v, %v; %s", row, err, logs.String())
	}
	if b, err := os.ReadFile(configFileOf(legs.dd, host)); err != nil || !strings.Contains(string(b), "APP=shop") {
		t.Fatalf("config after drain: %q, %v", b, err)
	}
}

func TestMintGuardOldControllerAndRacingWriter(t *testing.T) {
	reg := restartTestRegistry(t)
	const host = "race.example.com"
	g := &mintGuard{svc: activator.New(activator.Config{}, nil, nil), reg: reg, control: mintTestClient(t, nil), swept: func() bool { return true }}
	insert := func() error { return reg.InsertRoute(registry.Route{Host: host, App: "new"}) }
	if err := g.guard(t.Context(), host, insert); err == nil || g.svc.Fenced(host) {
		t.Fatalf("old controller: %v", err)
	}
	if row, err := reg.Get(host); row != nil || err != nil {
		t.Fatalf("old controller published: %v %v", row, err)
	}
	g.control = mintTestClient(t, &instancectl.Server{})
	g.query = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "list-units" {
			if err := reg.UpsertUnlessRootfs(registry.Route{Host: host, App: "other"}); err != nil {
				t.Fatal(err)
			}
		}
		return "", nil
	}
	if err := g.guard(t.Context(), host, insert); err == nil || g.svc.Fenced(host) {
		t.Fatalf("racing writer: %v", err)
	}
	if row, err := reg.Get(host); err != nil || row == nil || row.App != "other" {
		t.Fatalf("lost racing writer: %v %v", row, err)
	}
}

func TestMintGuardUnitFamilies(t *testing.T) {
	h := strings.Repeat("long-", 10) + "name.example.com"
	for _, unit := range []string{
		instancectl.UnitName(instancectl.RoleRun, h), instancectl.UnitName(instancectl.RoleSidecar, h),
		instancectl.UnitName(instancectl.RoleSeed, h), instancectl.UnitName(instancectl.RoleCmd, h),
		instancectl.UnitName(instancectl.RoleTTY, h), instancectl.GenUnitName(h, 17), instancectl.GVisorUnitName(h),
		instancectl.RootfsUnitName(instancectl.RoleRun, h), instancectl.RootfsGenUnitName(h, 3),
		instancectl.RootfsUnitName(instancectl.RoleCmd, h), instancectl.RootfsUnitName(instancectl.RoleTTY, h),
		instancectl.WorkerUnitName(h, "worker-one"),
	} {
		g := &mintGuard{query: func(ctx context.Context, args ...string) (string, error) {
			if args[0] == "list-jobs" {
				return "", nil
			}
			return unit + " loaded activating start", nil
		}}
		if got, why := g.busyUnit(t.Context(), h); got != unit || why != "active" {
			t.Errorf("%s: %s %s", unit, got, why)
		}
	}
}

func TestMintGuardBusyController(t *testing.T) {
	const host = "busy.example.com"
	g := &mintGuard{svc: activator.New(activator.Config{}, nil, nil), reg: restartTestRegistry(t),
		control: mintTestClient(t, &instancectl.Server{}), swept: func() bool { return true }}
	held, err := g.control.HoldMintBarrier(t.Context(), host)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	if err := g.guard(t.Context(), host, nil); err == nil || g.svc.Fenced(host) ||
		!strings.Contains(logs.String(), "host_mint_deferred host="+host+" unit=- reason=starting") {
		t.Fatalf("busy controller: %v, %s", err, logs.String())
	}
}

type mintRacingRegistry struct {
	*registry.Registry
	worker registry.Route
}

func (r mintRacingRegistry) Get(host string) (*registry.Route, error) {
	row, err := r.Registry.Get(host)
	if err == nil && row == nil {
		// The first read saw absence, then another writer won.
		err = r.Registry.InsertRoute(r.worker)
	}
	return row, err
}

func TestMintGuardRechecksBeforeWorkerBounce(t *testing.T) {
	reg, svc, _, rt := admissionWorkerFixture(t)
	if err := svc.WakeWorker(rt); err != nil {
		t.Fatal(err)
	}
	if err := reg.Delete(rt.Host); err != nil {
		t.Fatal(err)
	}
	g := &mintGuard{svc: svc, reg: mintRacingRegistry{reg, rt}, swept: func() bool { return true }}
	err := g.guard(t.Context(), rt.Host, nil)
	if err == nil || err.Error() != "host mint deferred: registry" || !svc.HoldsAwake(rt.Host) {
		t.Fatalf("racing worker should still be awake: %v", err)
	}
}
