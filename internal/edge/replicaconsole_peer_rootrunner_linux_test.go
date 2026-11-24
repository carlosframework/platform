//go:build linux && rootrunner

package edge

import (
	"net/http"
	"os"
	"testing"

	"github.com/carlosframework/platform/internal/consolefleet"
)

// TestReplicaConsoleForeignListenerSurvivesChown is task 3 review R2 P1's
// case: a process binds fleet.sock in the directory, then systemd starts
// the console and re-chowns the directory and everything in it to the
// console's user. Root's record and the directory's owner both say
// "console" now; the listener is still the other process's. The peer
// check refuses it: 502, nothing reaches the listener. Root only: it needs
// a listener under one uid and a directory under another.
func TestReplicaConsoleForeignListenerSurvivesChown(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	const consoleUID = 1000
	f := newFleetSocketFixture(t) // the listener: created by this process, uid 0
	for _, p := range []string{f.dir, f.socket} {
		if err := os.Chown(p, consoleUID, consoleUID); err != nil {
			t.Fatal(err)
		}
	}
	f.record.Store(&consolefleet.Record{Schema: 1, Outcome: consolefleet.OutcomeUnchanged, Exclusive: true, ConsoleUID: consoleUID})
	e, routeHits := socketEdge(t, f)
	if err := e.ConsoleFleetSocketReady(); err != nil {
		t.Fatalf("the directory checks should pass here, so only the peer check stands between: %v", err)
	}
	w := postBoxCall(t, e)
	if w.Code != http.StatusBadGateway || w.Header().Get("X-Carlos-Version") != "" || f.hits.Load() != 0 || routeHits.Load() != 0 {
		t.Fatalf("%d version %q listener hits %d route hits %d", w.Code, w.Header().Get("X-Carlos-Version"), f.hits.Load(), routeHits.Load())
	}
	if c := e.LastReplicaConsoleCall(); c == nil || c.Source != ReplicaConsoleSourceSocket || c.Result != "502" {
		t.Fatalf("last call %+v", c)
	}
}
