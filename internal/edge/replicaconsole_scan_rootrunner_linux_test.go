//go:build linux && rootrunner

package edge

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/consolefleet"
	"github.com/carlosframework/platform/internal/registry"
)

// TestRouteScanNeverReachesTheFleetSocket is task 3 review R3 P1-1 and R4
// P1: with the socket not trusted (here root's record is not exclusive),
// an accountless console route naming the fleet socket, directly or
// through a symlink, must not reach it. Paul's cut after round 4: the
// route scan takes no socket route at all. Root only: it binds in
// /run/carlos-console.
func TestRouteScanNeverReachesTheFleetSocket(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	if _, err := os.Lstat(consolefleet.Dir); err == nil {
		t.Skip(consolefleet.Dir + " exists on this machine")
	}
	if err := os.Mkdir(consolefleet.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(consolefleet.Dir) })
	ln, err := net.Listen("unix", consolefleet.Socket)
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, "fleet")
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	link := filepath.Join(t.TempDir(), "console.sock")
	if err := os.Symlink(consolefleet.Socket, link); err != nil {
		t.Fatal(err)
	}
	for name, socket := range map[string]string{"direct": consolefleet.Socket, "symlink": link} {
		t.Run(name, func(t *testing.T) {
			reg := openReg(t)
			if err := reg.Upsert(registry.Route{Host: "console.test", App: "console", Unit: "console.service", Kind: "instance", Socket: socket, Status: "ready"}); err != nil {
				t.Fatal(err)
			}
			e, err := New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e.probers.Stop)
			e.withConsoleFleet(consoleFleetSource{
				record: func() (consolefleet.Record, error) {
					return consolefleet.Record{Schema: 1, Outcome: consolefleet.OutcomeUnchanged, Reason: "not exclusive"}, nil
				},
				dir: consolefleet.Dir, socket: consolefleet.Socket,
			})
			e.EnableTunnels(NewTunnelHub("tunnel.test", nil))
			before := hits.Load()
			w := httptest.NewRecorder()
			e.ServeHTTP(w, newBoxCallRequest())
			if hits.Load() != before || w.Code == http.StatusOK {
				t.Fatalf("%s: %d, fleet socket hits %d", name, w.Code, hits.Load()-before)
			}
		})
	}
}
