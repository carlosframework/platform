//go:build linux

package pusher

import (
	"errors"
	"io"
	"os"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
)

// The peer rule is instancectl's, as the mailer's (design decision 3): uid
// carlos AND the MainPID of carlos-edge.service, read through SO_PEERCRED.
// These run the real rule over a real socket with the test process standing
// in for the agent: its own uid is "carlos" and its own pid is "the edge's
// MainPID", or not, per case (test 8.3).

func mainPIDIs(pid int) func() (int, error) { return func() (int, error) { return pid, nil } }

// A uid-carlos process that is not the edge's main process (a flat exec
// child of the agent, which shares the uid) is refused before a byte is
// read.
func TestPusherPeerRefusesNonAgentPid(t *testing.T) {
	var seen atomic.Int32
	rule := instancectl.EdgePeerRuleFor(os.Getuid(), mainPIDIs(os.Getpid()+1))
	sock, logs := serveOn(t, rule, countingHandler(&seen))
	if got := rawExchange(t, sock); got != "" {
		t.Fatalf("a non-agent pid read %q", got)
	}
	if seen.Load() != 0 || logs.n.Load() == 0 {
		t.Fatalf("handler ran %d times, %d log lines", seen.Load(), logs.n.Load())
	}
}

// Any other uid is refused, even as the edge's main pid (a nested instance
// runs under its own uid).
func TestPusherPeerRefusesOtherUid(t *testing.T) {
	var seen atomic.Int32
	rule := instancectl.EdgePeerRuleFor(os.Getuid()+1, mainPIDIs(os.Getpid()))
	sock, _ := serveOn(t, rule, countingHandler(&seen))
	if got := rawExchange(t, sock); got != "" || seen.Load() != 0 {
		t.Fatalf("another uid was admitted: %q", got)
	}
}

// With no MainPID (the edge restarting), everyone is refused.
func TestPusherPeerRefusesWhenEdgeHasNoMainPID(t *testing.T) {
	var seen atomic.Int32
	rule := instancectl.EdgePeerRuleFor(os.Getuid(), func() (int, error) { return 0, errors.New("no unit") })
	sock, _ := serveOn(t, rule, countingHandler(&seen))
	if got := rawExchange(t, sock); got != "" || seen.Load() != 0 {
		t.Fatalf("admitted with no MainPID: %q", got)
	}
}

// The agent itself (uid carlos, the edge's MainPID) is admitted.
func TestPusherPeerAdmitsAgent(t *testing.T) {
	var seen atomic.Int32
	rule := instancectl.EdgePeerRuleFor(os.Getuid(), mainPIDIs(os.Getpid()))
	sock, _ := serveOn(t, rule, countingHandler(&seen))
	resp, err := sockClient(sock).Get("http://pusher/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	// NewHandler(nil, nil) has no health check, so it answers 503; what
	// matters is that the agent reached the handler at all.
	if resp.StatusCode == 0 || seen.Load() != 1 {
		t.Fatalf("the agent got %d, handler ran %d times", resp.StatusCode, seen.Load())
	}
}
