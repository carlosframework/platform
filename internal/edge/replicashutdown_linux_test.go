package edge

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

func TestReplicaEdgeShutdown(t *testing.T) {
	if os.Getenv("CARLOS_TEST_REPLICA_SHUTDOWN") == "1" {
		path := filepath.Join(os.Getenv("CARLOS_DATA_DIR"), "registry.db")
		reg, err := registry.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: "bab", Bucket: "pi-data"}); err != nil {
			t.Fatal(err)
		}
		rt := registry.Route{Host: "shop.example.com", Account: "bab", App: "shop", Kind: "instance", Status: "ready", Region: "fleet/pi", Stateless: true, FleetBoxes: `["box-00"]`, Copies: 2, ReplicaRevision: 1, ReplicaIncarnation: "life"}
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
		if err := reg.Close(); err != nil {
			t.Fatal(err)
		}
		started := make(chan struct{})
		var once sync.Once
		var running *Edge
		var job *replicaJob
		RunWithActivatorReady([]string{"-dev", "-registry", path, "-http", "127.0.0.1:0"}, nil, nil, func(e *Edge) {
			running = e
			if e.replicaProbes == nil {
				t.Fatal("production Reload created no prober")
			}
			e.replicaProbes.mu.Lock()
			job = e.replicaProbes.jobs[replicaSlot{rt.Host, "box-00"}]
			e.replicaProbes.mu.Unlock()
			if job == nil {
				t.Fatal("production Reload created no job")
			}
			replicaConnect(e.tunnels, "pi/box-00")
			select {
			case <-started:
			case <-time.After(4 * time.Second):
				t.Fatal("production prober never started")
			}
			process, err := os.FindProcess(os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			if err := process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
		}, func(e *Edge) {
			e.ReplicaProbe = func(ctx context.Context, _, _ string) (replicas.Copy, error) {
				once.Do(func() { close(started) })
				<-ctx.Done()
				return replicas.Copy{}, ctx.Err()
			}
		})
		// Returning from the real listener/drain path must cancel and join the job.
		if running == nil || job == nil {
			t.Fatal("edge did not run")
		}
		select {
		case <-job.done:
		default:
			t.Fatal("edge shutdown did not join replica job")
		}
		if job.ctx.Err() == nil {
			t.Fatal("edge shutdown did not cancel replica job")
		}
		running.replicaProbes.mu.Lock()
		stopped := running.replicaProbes.stopped
		remaining := len(running.replicaProbes.jobs)
		running.replicaProbes.mu.Unlock()
		if !stopped || remaining != 0 || len(running.ReplicaSnapshots()) != 0 {
			t.Fatal("edge shutdown retained replica probes")
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestReplicaEdgeShutdown$", "-test.timeout=10s")
	dd := t.TempDir()
	cmd.Dir = dd
	cmd.Env = []string{"HOME=" + dd, "TMPDIR=" + os.TempDir(), "CARLOS_DATA_DIR=" + dd, "CARLOS_TEST_REPLICA_SHUTDOWN=1", "CARLOS_TUNNEL_HOST=tunnel.example.com"}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("edge shutdown child: %v\n%s", err, output)
	}
	t.Logf("production shutdown child:\n%s", output)
}
