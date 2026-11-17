//go:build linux && rootrunner

package instancectl

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/version"
)

func init() {
	if len(os.Args) != 2 || os.Args[1] != "gvisor-claim-control" {
		return
	}
	if err := rootrunnerClaimControl(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(75)
	}
	os.Exit(0)
}
func rootrunnerClaimControl() error {
	var in struct {
		Route  registry.Route
		Config demo.Config
	}
	b, err := os.ReadFile("/run/carlos-control/task9-claim.json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	var guard sync.Mutex
	s := &Server{Build: version.Build, Statfs: statfsBytes, DemoBuilder: rootrunnerClaimBuilder{}, Logf: func(f string, a ...any) { fmt.Printf(f+"\n", a...) }, DemoBox: true, DemoConfig: in.Config, SandboxEffective: execsandbox.EffectiveGVisor, DemoRunRoot: "/run/carlos/instances", DropInDir: "/run/systemd/system", CgroupRoot: "/sys/fs/cgroup", PeerOK: func(net.Conn) error { return nil },
		HostDemo:       func(string) (*registry.Route, error) { rt := in.Route; return &rt, nil },
		DemoPurgeGuard: func(ctx context.Context, fn func() error) error { guard.Lock(); defer guard.Unlock(); return fn() },
		Systemctl: func(ctx context.Context, args ...string) (string, error) {
			b, e := exec.CommandContext(ctx, "/usr/bin/systemctl", args...).CombinedOutput()
			return string(b), e
		},
		Run: func(ctx context.Context, args ...string) (string, error) {
			b, e := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
			return string(b), e
		},
		Journal: func(ctx context.Context, args ...string) (string, error) {
			b, e := exec.CommandContext(ctx, "journalctl", args...).CombinedOutput()
			return string(b), e
		}}
	s.snapshots = newDemoSnapshotSupervisor(s)
	prepare := s.snapshots.prepare
	s.snapshots.prepare = func(ctx context.Context, id string) error {
		err := prepare(ctx, id)
		fmt.Printf("snapshot prepare: %v\n", err)
		return err
	}
	assert := s.snapshots.assertUnit
	s.snapshots.assertUnit = func(ctx context.Context, id string) error {
		err := assert(ctx, id)
		fmt.Printf("snapshot assert: %v\n", err)
		if err != nil {
			out, e := s.Systemctl(ctx, "show", "--all", snapshotUnit(id))
			fmt.Printf("snapshot readback: %s %v\n", out, e)
		}
		return err
	}

	// Fixture registry/peer data only; the supervisor, mount restrictions,
	// worker, transport, root stop and snapshot verification are production.
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()
	if !s.snapshots.ensureReady(ctx) {
		return fmt.Errorf("snapshot supervisor not ready")
	}
	ln, err := net.Listen("unix", "/run/carlos-control/task9-claim.sock")
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln)
}

// The fixed local transport delegates slot acquisition to the real demobuild
// worker in its test-only adapter. Compilation is not exposed by this fixture.
type rootrunnerClaimBuilder struct{}

func (rootrunnerClaimBuilder) SandboxFamily() execsandbox.Family    { return execsandbox.FamilyGVisor }
func (rootrunnerClaimBuilder) Initialize(ctx context.Context) error { return ctx.Err() }
func (rootrunnerClaimBuilder) Readiness(context.Context) (demobuild.WorkerReady, error) {
	return demobuild.WorkerReady{}, demobuild.ErrBuild
}
func (rootrunnerClaimBuilder) GrantDeadline([]byte) (time.Time, error) {
	return time.Time{}, demobuild.ErrBuild
}
func (rootrunnerClaimBuilder) Build(context.Context, []byte, io.Reader) (demobuild.BuildOutput, error) {
	return demobuild.BuildOutput{}, demobuild.ErrBuild
}
func (rootrunnerClaimBuilder) AcquireSnapshot(ctx context.Context) (func(bool), error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", "/run/carlos-control/task9-slot.sock")
	if err != nil {
		return nil, err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(2 * time.Minute)
	}
	c.SetDeadline(deadline)
	var ack [1]byte
	if _, err = io.ReadFull(c, ack[:]); err != nil || ack[0] != 1 {
		c.Close()
		return nil, demobuild.ErrBuild
	}
	return func(clean bool) {
		defer c.Close()
		value := byte(0)
		if clean {
			value = 1
		}
		if _, err := c.Write([]byte{value}); err != nil {
			fmt.Println("slot release:", err)
			return
		}
		if _, err := io.ReadFull(c, ack[:]); err != nil || ack[0] != 1 {
			fmt.Println("slot release acknowledgment:", err)
		}
	}, nil
}
