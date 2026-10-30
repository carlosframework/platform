package activator

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/release"
)

// A rootfs instance's output reaches `carlos logs` naming the process that
// wrote it (#366 Task 11 follow-up): web through the generation's log
// listener, a worker through its own, the release through releaseAppLog.
// Each line goes in at the socket or writer production hands the unit, and
// comes out of a real applog.Sink, so the wiring at each capture site is
// what is checked. A process key in the app's own JSON loses to the
// platform's.
func TestRootfsAppLinesNameTheirProcess(t *testing.T) {
	t.Parallel()
	b, ctl, rt, units := newWorkerBackend(t)
	sink := applog.NewSink("box1", time.Now)
	b.Logs = sink
	web, g := startWorkerWeb(t, b, ctl, rt, units, "")
	units.set(instancectl.WorkerUnitName(rt.Host, "jobs"), "active", "inv1", true)
	wp, err := b.LaunchRootfsWorker(context.Background(), rt, "jobs", g, web)
	if err != nil {
		t.Fatalf("LaunchRootfsWorker: %v", err)
	}
	t.Cleanup(func() { stopWorker(t, wp) })

	writeUnitLine(t, b.logSocketFor(rt.Host, instancectl.RoleRun, g.N), `{"msg":"web line","process":"spoof"}`)
	writeUnitLine(t, b.workerLogSocket(rt.Host, "jobs"), "worker line")
	a := &Service{Logs: sink}
	if _, err := a.releaseAppLog(rt).Write([]byte("release line")); err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	for _, r := range drainAppLines(t, sink, 3) {
		got[r.Msg] = r.Fields["process"]
		if r.Stream != applog.StreamApp {
			t.Errorf("%q is on stream %q, want app", r.Msg, r.Stream)
		}
	}
	want := map[string]string{"web line": release.ProcessWeb, "worker line": "jobs", "release line": release.ProcessRelease}
	for msg, p := range want {
		if got[msg] != p {
			t.Errorf("%q has process %q, want %q (all: %v)", msg, got[msg], p, got)
		}
	}
}

// A binary instance's nested run role is unchanged: its lines carry no
// process field.
func TestBinaryAppLinesNameNoProcess(t *testing.T) {
	t.Parallel()
	b, _ := newRootfsBackend(t)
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
	writeUnitLine(t, b.logSocketFor(rt.Host, instancectl.RoleRun, 0), "binary line")
	for _, r := range drainAppLines(t, sink, 1) {
		if p, ok := r.Fields["process"]; ok {
			t.Errorf("%q carries process %q, want none", r.Msg, p)
		}
	}
}

// writeUnitLine is a unit's stdout: one connection to its log socket, one
// line, closed.
func writeUnitLine(t *testing.T, sock, line string) {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatalf("dial %s: %v", sock, err)
	}
	defer c.Close()
	if _, err := c.Write([]byte(line + "\n")); err != nil {
		t.Fatal(err)
	}
}

// drainAppLines drains sink until n app-stream records have arrived.
func drainAppLines(t *testing.T, sink *applog.Sink, n int) []applog.Record {
	t.Helper()
	var out []applog.Record
	for deadline := time.Now().Add(5 * time.Second); len(out) < n && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		for _, recs := range sink.Drain() {
			for _, r := range recs {
				if r.Stream == applog.StreamApp {
					out = append(out, r)
				}
			}
		}
	}
	if len(out) != n {
		t.Fatalf("%d app lines arrived, want %d: %+v", len(out), n, out)
	}
	return out
}
