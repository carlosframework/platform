package host

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/version"
)

// Review B round 2 P1, the agent's half. The agent is replaced while root
// still serves a start the old agent asked for: the start is parked at a
// systemctl call, so systemd lists nothing of it and no cgroup of it
// exists. The new agent's startup (startActivator, with the real control
// client and the real startupSwept) sweeps: root answers failed, nothing
// is marked swept, and the sweep is tried again. While it keeps failing,
// Recover is told the box is unswept: that value is seedSweptAtStart,
// which is ExecBackend.StartupSwept, and same-box recovery and a pool
// withdrawal with no entry refuse on it (activator's
// TestSameBoxEmptyNeedsTheNestedProof "sweep failed"). Once the start
// has settled, the next try succeeds, and only then is the box swept.
func TestStartupWaitsForAStartRootIsStillServing(t *testing.T) {
	fastSweepRetries(t)
	for _, tc := range []struct {
		name string
		// settleAt is the sweep try before which the parked start is let
		// go; 0 never lets it go while the startup runs.
		settleAt  int
		wantSwept bool
	}{
		{name: "the start settles between tries", settleAt: 3, wantSwept: true},
		{name: "the start never settles in the window", settleAt: 0, wantSwept: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var calls []string
			parked, gate := make(chan struct{}), make(chan struct{})
			var once sync.Once
			ctl := func(ctx context.Context, args ...string) (string, error) {
				mu.Lock()
				calls = append(calls, strings.Join(args, " "))
				mu.Unlock()
				switch args[0] {
				case "list-units", "list-jobs":
					return "", nil // systemd knows nothing of the start yet
				}
				// The old agent's start: held at its first systemctl call.
				once.Do(func() { close(parked) })
				<-gate
				return "", context.Canceled
			}
			root := t.TempDir()
			srv := &instancectl.Server{Systemctl: ctl, PeerOK: func(net.Conn) error { return nil }, CgroupRoot: filepath.Join(root, "cgroup"), Logf: t.Logf, Build: version.Build}
			dir, err := os.MkdirTemp("", "sw")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			sock := filepath.Join(dir, "c.sock")
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Skipf("cannot bind a unix socket here (%v)", err)
			}
			srvCtx, stop := context.WithCancel(context.Background())
			served := make(chan error, 1)
			go func() { served <- srv.Serve(srvCtx, ln) }()
			var release sync.Once
			settle := func() { release.Do(func() { close(gate) }) }
			t.Cleanup(func() {
				settle()
				stop()
				<-served
			})

			// The old agent asks for a start and is gone before root
			// answers.
			started := make(chan struct{})
			go func() {
				defer close(started)
				_, _ = instancectl.NewClient(sock).Start(context.Background(), "shop-a.example.com", instancectl.RoleRun, 536870912)
			}()
			select {
			case <-parked:
			case <-time.After(10 * time.Second):
				t.Fatal("the start never reached systemd")
			}

			// The new agent's startup.
			client := instancectl.NewClient(sock)
			marks := &sweptMarks{}
			tries := 0
			var recovered []bool
			startedActivator := false
			startActivator(context.Background(),
				func(ctx context.Context) error {
					tries++
					if tc.settleAt != 0 && tries == tc.settleAt {
						settle()
						<-started // root has answered the old start
					}
					sw, err := client.Sweep(ctx)
					if err != nil && marks.n != 0 {
						t.Errorf("try %d failed after the box was marked swept", tries)
					}
					return startupSwept(sw, err, marks)
				},
				func(_ context.Context, swept bool) { recovered = append(recovered, swept) },
				func() { startedActivator = true })

			if len(recovered) != 1 || recovered[0] != tc.wantSwept || !startedActivator {
				t.Fatalf("Recover was told %v (started %v), want [%v]", recovered, startedActivator, tc.wantSwept)
			}
			wantTries, wantMarks := 1+len(startupSweepBackoff), 0
			if tc.wantSwept {
				wantTries, wantMarks = tc.settleAt, 1
			}
			if tries != wantTries || marks.n != wantMarks {
				t.Fatalf("%d sweep tries and %d marks, want %d and %d", tries, marks.n, wantTries, wantMarks)
			}
		})
	}
}
