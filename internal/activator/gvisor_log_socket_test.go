package activator

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

// The gVisor run unit (instancectl gvisorDropIn) runs ExecStartPre=-runsc
// delete -force before ExecStart=runsc run, and systemd opens the unit's
// StandardOutput=file: socket afresh for each command. So the log socket
// sees ExecStartPre's connection first, empty and closed at once, and only
// then the main process's.
//
// Under the one-connection listener the main process's connection was the
// refused one: the guest's first log write got EPIPE, SIGPIPE killed it
// (status 141, a SuccessExitStatus, so systemd said "Deactivated
// successfully"), and every Rastrillo demo on dev demo box-1 died right
// after binding app.sock ("rastrillo: serving" is its first write).
//
// This drives the listener production's prepare binds for a gVisor box's
// run role, through the real socket, in the unit's connection order.
func TestGVisorRunLogListenerTeesTheMainProcessAfterExecStartPre(t *testing.T) {
	t.Parallel()
	b, _ := newRootfsBackend(t)
	b.SandboxEffective = execsandbox.EffectiveGVisor
	rt := rootfsRoute(b)
	rt.Runtime = ""
	sink := applog.NewSink("box1", time.Now)
	b.Logs = sink
	_, ctl, logs, _, _, err := b.prepareKeyedAt(rt, instancectl.RoleRun, rt.Socket, 0, nil)
	if err != nil {
		t.Fatalf("prepareKeyedAt: %v", err)
	}
	if ctl != nil {
		t.Cleanup(func() { ctl.Close() })
	}
	t.Cleanup(func() { logs.Close() })
	sock := b.logSocketFor(rt.Host, instancectl.RoleRun, 0)

	// ExecStartPre: runsc delete -force of a container that is not there
	// connects, writes nothing and exits.
	pre, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("ExecStartPre dial: %v", err)
	}
	pre.Close()

	// ExecStart: runsc run, whose guest logs once it has bound its socket.
	main, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("ExecStart dial: %v", err)
	}
	defer main.Close()
	if _, err := main.Write([]byte("INFO rastrillo: serving\n")); err != nil {
		t.Fatal(err)
	}
	// The connection must still be open for the guest's later writes: a
	// closed one is what killed it.
	main.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, err := main.Read(make([]byte, 1)); err == nil || !isTimeout(err) {
		t.Fatalf("the main process's log connection was closed under it (read: %v)", err)
	}
	if _, err := main.Write([]byte("second line\n")); err != nil {
		t.Fatalf("second write: %v", err)
	}
	got := drainAppLines(t, sink, 2)
	if got[0].Msg != "INFO rastrillo: serving" || got[1].Msg != "second line" {
		t.Fatalf("app lines = %q, %q", got[0].Msg, got[1].Msg)
	}
}

// The systemd family is unchanged: its ExecStart is the unit's first
// command, so a second connection in the same invocation (an ExecStop's,
// or anything else) is still closed unread.
func TestSystemdRunLogListenerStillRefusesASecondConnection(t *testing.T) {
	t.Parallel()
	b, _ := newRootfsBackend(t)
	b.SandboxEffective = execsandbox.EffectiveSystemd
	rt := rootfsRoute(b)
	rt.Runtime = ""
	_, ctl, logs, _, _, err := b.prepareKeyedAt(rt, instancectl.RoleRun, rt.Socket, 0, nil)
	if err != nil {
		t.Fatalf("prepareKeyedAt: %v", err)
	}
	if ctl != nil {
		t.Cleanup(func() { ctl.Close() })
	}
	t.Cleanup(func() { logs.Close() })
	sock := b.logSocketFor(rt.Host, instancectl.RoleRun, 0)
	first, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	second.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := second.Read(make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatalf("second connection was not closed unread (read: %v)", err)
	}
}

// listenLogsEach still bounds an invocation's connections.
func TestLogListenerEachRefusesPastItsBound(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "h.run.sock")
	l, err := listenLogsEach(path, nil)
	if err != nil {
		t.Skipf("cannot bind here (%v); run with TMPDIR=/tmp/g outside the sandbox", err)
	}
	defer l.Close()
	var conns []net.Conn
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for i := 0; i < logEachMax; i++ {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	extra, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer extra.Close()
	extra.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := extra.Read(make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatalf("connection %d past the bound was not closed (read: %v)", logEachMax+1, err)
	}
	// The bounded ones stay open until Close.
	conns[logEachMax-1].SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := conns[logEachMax-1].Read(make([]byte, 1)); !isTimeout(err) {
		t.Fatalf("connection %d inside the bound was closed (read: %v)", logEachMax, err)
	}
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}

// Admission stops at its limit and stays stopped: a refused connection
// never moves the count, so no number of connections can wrap it back
// under the limit (Astra census review of gvisor-empty-execstart, P2: an
// int32 counted every connection and turned negative after 2^31).
func TestLogListenerAdmissionStaysExhausted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		each  bool
		limit int
	}{{"listenLogs", false, 1}, {"listenLogsEach", true, logEachMax}} {
		l := &logListener{each: tc.each}
		for i := 0; i < tc.limit; i++ {
			if !l.admit() {
				t.Fatalf("%s: connection %d refused, want admitted up to %d", tc.name, i+1, tc.limit)
			}
		}
		for i := 0; i < 1_000_000; i++ {
			if l.admit() {
				t.Fatalf("%s: connection %d admitted after the limit %d", tc.name, tc.limit+i+1, tc.limit)
			}
		}
		if l.admitted != tc.limit {
			t.Fatalf("%s: admitted = %d after refusals, want it held at %d", tc.name, l.admitted, tc.limit)
		}
	}
}
