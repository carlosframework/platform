package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// rootfsWireControl is the instance-control channel as the agent's
// ExecBackend sees it, binary and rootfs halves, recording every verb.
type rootfsWireControl struct {
	mu    sync.Mutex
	calls []string
}

func (c *rootfsWireControl) rec(s string) { c.mu.Lock(); c.calls = append(c.calls, s); c.mu.Unlock() }
func (c *rootfsWireControl) list() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}
func (c *rootfsWireControl) Start(_ context.Context, host string, role instancectl.Role, _ int64) (instancectl.StartResponse, error) {
	c.rec("start " + host + " " + string(role))
	return instancectl.StartResponse{Unit: instancectl.UnitName(role, host), Sandbox: "systemd", InvocationID: ""}, errors.New("not in this test")
}
func (c *rootfsWireControl) Seed(context.Context, string, int64) (instancectl.SeedResponse, error) {
	c.rec("seed")
	return instancectl.SeedResponse{}, errors.New("not in this test")
}
func (c *rootfsWireControl) Cmd(_ context.Context, host string, _ int64) (instancectl.StartResponse, error) {
	c.rec("cmd")
	return instancectl.StartResponse{Unit: instancectl.UnitName(instancectl.RoleCmd, host), Sandbox: "systemd", InvocationID: ""}, errors.New("not in this test")
}
func (c *rootfsWireControl) CmdStatus(context.Context, string, string) (instancectl.CmdStatus, error) {
	c.rec("cmdstatus")
	return instancectl.CmdStatus{}, nil
}
func (c *rootfsWireControl) Stop(_ context.Context, host string, role instancectl.Role) error {
	c.rec("stop " + host + " " + string(role))
	return nil
}
func (c *rootfsWireControl) Reset(context.Context, string, instancectl.Role) error { return nil }
func (c *rootfsWireControl) Sweep(context.Context) (instancectl.SweepResponse, error) {
	return instancectl.SweepResponse{}, nil
}
func (c *rootfsWireControl) Ready(context.Context) error { c.rec("ready"); return nil }
func (c *rootfsWireControl) StartRootfs(_ context.Context, host string, gen uint64, _ int64, _ instancectl.StagedImage) (instancectl.StartResponse, error) {
	c.rec(fmt.Sprintf("start-rootfs %s gen=%d", host, gen))
	return instancectl.StartResponse{Unit: rootfsTestUnit(host, gen), Sandbox: "systemd", InvocationID: ""}, errors.New("not in this test")
}
func (c *rootfsWireControl) StartRootfsWorker(_ context.Context, host string, name string, _ int64, _ instancectl.StagedImage) (instancectl.StartResponse, error) {
	c.rec("start-rootfs-worker")
	return instancectl.StartResponse{Unit: instancectl.WorkerUnitName(host, name), Sandbox: "systemd", InvocationID: ""}, errors.New("not in this test")
}
func (c *rootfsWireControl) StopRootfs(context.Context, string, instancectl.Role, uint64, string, bool) error {
	c.rec("stop-rootfs")
	return nil
}
func (c *rootfsWireControl) CmdRootfs(_ context.Context, host string, _ int64, _ instancectl.StagedImage) (instancectl.StartResponse, error) {
	c.rec("cmd-rootfs")
	return instancectl.StartResponse{Unit: instancectl.RootfsUnitName(instancectl.RoleCmd, host), Sandbox: "systemd", InvocationID: ""}, errors.New("not in this test")
}
func (c *rootfsWireControl) CmdStatusRootfs(context.Context, string, string) (instancectl.CmdStatus, error) {
	c.rec("cmdstatus-rootfs")
	return instancectl.CmdStatus{}, nil
}
func (c *rootfsWireControl) ReadyRootfs(context.Context) error { c.rec("ready-rootfs"); return nil }

// Task 8's carry, through the agent's own wiring (agentRootfs.arm, as
// RunAgent calls it) and the real ExecBackend.Start: on a shared box a
// rootfs row is refused with RFS-2-C03 before root is asked to start or
// stage anything (the live link is never materialized); on a
// single-tenant box the same row passes the gates and reaches the start
// path. A binary row's placement reads no fact at all.
func TestArmedRootfsGatesRefuseARootfsStartOnASharedBox(t *testing.T) {
	t.Parallel()
	run, err := os.MkdirTemp("", "rw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	ctl := &rootfsWireControl{}
	nestedAsked := 0
	eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, Cfg: activator.Config{Bucket: "test-bucket", Idle: time.Hour},
		OptDir: t.TempDir(), DataDir: t.TempDir(), RunDirOverride: run, Control: ctl,
		NestedOK: func() error { nestedAsked++; return nil }}
	rf := &agentRootfs{nested: eb.NestedOK, control: ctl, overlap: true}
	rf.arm(eb)

	binary := registry.Route{Host: "blog.example.com", Kind: "instance", Hibernate: true}
	if err := eb.RootfsPlacement(context.Background(), binary); err != nil {
		t.Fatalf("a binary row's placement: %v", err)
	}
	if nestedAsked != 0 || len(ctl.list()) != 0 {
		t.Fatalf("a binary row's placement read the box's facts: nested %d, calls %v", nestedAsked, ctl.list())
	}

	host := "shop.example.com"
	rt := registry.Route{Host: host, Kind: "instance", Hibernate: true, Runtime: registry.RuntimeRootfsV1, App: "shop", Account: "acme",
		DBPath: provision.NestedDBPath(eb.DataDir, host), Socket: filepath.Join(run, "instances", provision.InstanceID(host), "app.sock")}
	materialized := 0
	eb.Materialize = func(context.Context, string) error { materialized++; return errors.New("no stage in this test") }
	_, _, err = eb.Start(context.Background(), rt)
	if !errors.Is(err, ErrRootfsPlacement) || !strings.Contains(err.Error(), rootfsSharedBoxText) {
		t.Fatalf("Start on a shared box = %v, want RFS-2-C03", err)
	}
	for _, c := range ctl.list() {
		if c != "ready-rootfs" {
			t.Errorf("root was asked %q before the placement refusal", c)
		}
	}
	if materialized != 0 {
		t.Errorf("the live link was materialized %d times on a refused start", materialized)
	}

	rf.single = true
	if _, _, err := eb.Start(context.Background(), rt); err == nil || !strings.Contains(err.Error(), "no stage in this test") || materialized != 1 {
		t.Fatalf("Start on a single-tenant box = %v (materialized %d); want it past the gates, at the live link", err, materialized)
	}
}
