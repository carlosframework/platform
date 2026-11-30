package edge

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/consolefleet"
	"github.com/carlosframework/platform/internal/registry"
)

// fleetSocketFixture is a console listening on a unix socket in a
// directory shaped like /run/carlos-console, and the edge wired to it.
type fleetSocketFixture struct {
	dir, socket string
	hits        atomic.Int32
	code        atomic.Int32 // the console's answer; 0 = 200
	early       atomic.Bool  // answer 103 Early Hints before the final status
	record      atomic.Pointer[consolefleet.Record]
	recordErr   atomic.Pointer[error]
	srv         *http.Server
	ln          net.Listener
}

func newFleetSocketFixture(t *testing.T) *fleetSocketFixture {
	t.Helper()
	f := &fleetSocketFixture{}
	f.dir = filepath.Join(t.TempDir(), "carlos-console")
	if err := os.Mkdir(f.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f.socket = filepath.Join(f.dir, "fleet.sock")
	ln, err := net.Listen("unix", f.socket)
	if err != nil {
		t.Fatal(err)
	}
	// Closing the server leaves the socket file, as a console that dies
	// without unlinking it would: the edge then dials a dead path.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	f.ln = ln
	f.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if r.Header.Get("Authorization") != "Bearer fleet-token" || r.URL.Path != "/api/fleet/replicas/a/app/h/coordinator" {
			t.Errorf("socket console got %s %v", r.URL, r.Header)
		}
		// Read the call before answering. The edge's request says
		// Connection: close and its body follows the headers in a second
		// write; a server that answers unread closes at once, and if that
		// close beats the body's write and the edge reads the write's
		// EPIPE before the answer, the call is a 502 (seen in CI).
		_, _ = io.Copy(io.Discard, r.Body)
		if f.early.Load() {
			w.WriteHeader(http.StatusEarlyHints)
		}
		if c := f.code.Load(); c != 0 {
			w.WriteHeader(int(c))
		}
		_, _ = io.WriteString(w, "socket")
	})}
	go func() { _ = f.srv.Serve(ln) }()
	t.Cleanup(func() { _ = f.srv.Close() })
	f.record.Store(&consolefleet.Record{Schema: 1, Outcome: consolefleet.OutcomeUnchanged, Exclusive: true, ConsoleUID: os.Getuid()})
	return f
}

func (f *fleetSocketFixture) source() consoleFleetSource {
	return consoleFleetSource{
		record: func() (consolefleet.Record, error) {
			if err := f.recordErr.Load(); err != nil {
				return consolefleet.Record{}, *err
			}
			return *f.record.Load(), nil
		},
		dir:    f.dir,
		socket: f.socket,
	}
}

// socketEdge is an edge with tunnels armed, the fixture's socket wired in,
// and a live system console route the route scan would pick, counting its
// hits, so every test can show where a token did NOT go.
func socketEdge(t *testing.T, f *fleetSocketFixture) (*Edge, *atomic.Int32) {
	t.Helper()
	var routeHits atomic.Int32
	routeConsole := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routeHits.Add(1)
		_, _ = io.WriteString(w, "route")
	}))
	t.Cleanup(routeConsole.Close)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "console.test", App: "console", Unit: "console.service", Kind: "instance", Addr: routeConsole.Listener.Addr().String(), Status: "ready", Version: "route-version"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.withConsoleFleet(f.source())
	e.EnableTunnels(NewTunnelHub("tunnel.test", nil))
	return e, &routeHits
}

func postBoxCall(t *testing.T, e *Edge) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "https://tunnel.test/api/fleet/replicas/a/app/h/coordinator", strings.NewReader(`{"op":"acquire"}`))
	req.Header.Set("Authorization", "Bearer fleet-token")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

// TestReplicaConsoleSocketRefusals: every reason the socket is not used
// falls to today's route scan, and the socket gets nothing.
func TestReplicaConsoleSocketRefusals(t *testing.T) {
	for name, mutate := range map[string]func(t *testing.T, f *fleetSocketFixture){
		"record missing": func(t *testing.T, f *fleetSocketFixture) {
			err := error(os.ErrNotExist)
			f.recordErr.Store(&err)
		},
		"record malformed": func(t *testing.T, f *fleetSocketFixture) {
			_, err := consolefleet.DecodeRecord([]byte(`{"schema":1,"outcome":"unchanged","exclusive":true,"addr":"x"}`))
			f.recordErr.Store(&err)
		},
		"not exclusive": func(t *testing.T, f *fleetSocketFixture) {
			f.record.Store(&consolefleet.Record{Schema: 1, Outcome: consolefleet.OutcomeUnchanged, Reason: "a capability drop-in for x also claims it"})
		},
		"directory a symlink": func(t *testing.T, f *fleetSocketFixture) {
			real := f.dir + "-real"
			if err := os.Rename(f.dir, real); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, f.dir); err != nil {
				t.Fatal(err)
			}
		},
		"directory writable by others": func(t *testing.T, f *fleetSocketFixture) {
			if err := os.Chmod(f.dir, 0o777); err != nil {
				t.Fatal(err)
			}
		},
		"socket a regular file": func(t *testing.T, f *fleetSocketFixture) {
			_ = f.ln.Close()
			_ = os.Remove(f.socket)
			if err := os.WriteFile(f.socket, nil, 0o666); err != nil {
				t.Fatal(err)
			}
		},
		"directory not the console user's": func(t *testing.T, f *fleetSocketFixture) {
			// Task 3 review R1 P1: root recorded the console's uid, and the
			// directory belongs to someone else.
			f.record.Store(&consolefleet.Record{Schema: 1, Outcome: consolefleet.OutcomeUnchanged, Exclusive: true, ConsoleUID: os.Getuid() + 1})
		},
		"no directory": func(t *testing.T, f *fleetSocketFixture) {
			_ = f.ln.Close()
			if err := os.RemoveAll(f.dir); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFleetSocketFixture(t)
			e, routeHits := socketEdge(t, f)
			mutate(t, f)
			w := postBoxCall(t, e)
			if w.Code != 200 || w.Body.String() != "route" || f.hits.Load() != 0 || routeHits.Load() != 1 {
				t.Fatalf("%d %q socket %d route %d", w.Code, w.Body.String(), f.hits.Load(), routeHits.Load())
			}
			if c := e.LastReplicaConsoleCall(); c == nil || c.Source != ReplicaConsoleSourceRouteScan || c.Result != "ok" {
				t.Fatalf("last call %+v", c)
			}
			if e.ConsoleFleetSocketReady() == nil {
				t.Fatal("ready reported nil")
			}
		})
	}
}

// TestReplicaConsoleEnvWinsOverSocket: the operator's endpoint takes the
// call even with the socket ready, and is recorded as env; a socket that is
// not ready changes nothing about an env call.
func TestReplicaConsoleEnvWinsOverSocket(t *testing.T) {
	var envHits atomic.Int32
	envConsole := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		envHits.Add(1)
		_, _ = io.WriteString(w, "env")
	}))
	defer envConsole.Close()
	f := newFleetSocketFixture(t)
	e, routeHits := socketEdge(t, f)
	addr, err := parseReplicaConsoleAddr(envConsole.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	WithReplicaConsoleAddr(addr)(e)
	for _, exclusive := range []bool{true, false} {
		f.record.Store(&consolefleet.Record{Schema: 1, Outcome: consolefleet.OutcomeUnchanged, Exclusive: exclusive})
		w := postBoxCall(t, e)
		if w.Code != 200 || w.Body.String() != "env" || f.hits.Load() != 0 || routeHits.Load() != 0 {
			t.Fatalf("exclusive=%v: %d %q socket %d route %d", exclusive, w.Code, w.Body.String(), f.hits.Load(), routeHits.Load())
		}
		if c := e.LastReplicaConsoleCall(); c == nil || c.Source != ReplicaConsoleSourceEnv || c.Result != "ok" {
			t.Fatalf("last call %+v", c)
		}
	}
	if envHits.Load() != 2 {
		t.Fatalf("env hits %d", envHits.Load())
	}
}

// TestReplicaConsoleProductionRecordReader: the edge's production reader is
// rootstate's trusted public store, so a record in a directory anyone but
// root could write (any test temp directory) is refused, however well
// formed. rootstate's own tests cover each refusal (ownership, modes,
// links); this pins that the edge does not read the record any other way.
func TestReplicaConsoleProductionRecordReader(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, consolefleet.StatusFile), []byte(`{"schema":1,"outcome":"unchanged","exclusive":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readConsoleFleetRecordIn(dir); err == nil {
		t.Fatal("a record in an untrusted directory was accepted")
	}
	if _, err := readConsoleFleetRecordIn(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing store was accepted")
	}
	if src := productionConsoleFleet(); src.dir != consolefleet.Dir || src.socket != consolefleet.Socket {
		t.Fatalf("production source %+v", src)
	}
}

// TestConsoleFleetSocketReadyIndependentOfSource: with root's record
// exclusive and an env call succeeding, readiness reports the socket as it
// is, present or absent; the source that served the call says nothing
// about it.
func TestConsoleFleetSocketReadyIndependentOfSource(t *testing.T) {
	f := newFleetSocketFixture(t)
	e, _ := socketEdge(t, f)
	WithReplicaConsoleAddr("127.0.0.1:1")(e)
	if err := e.ConsoleFleetSocketReady(); err != nil {
		t.Fatalf("socket present: %v", err)
	}
	_ = f.srv.Close()
	if err := os.Remove(f.socket); err != nil {
		t.Fatal(err)
	}
	if e.ConsoleFleetSocketReady() == nil {
		t.Fatal("socket absent, reported ready")
	}
}

// TestReplicaCallStatusUnwraps: the proxy's flushes reach the connection
// through the recording wrapper (task 4 review R1 P2-1).
func TestReplicaCallStatusUnwraps(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &replicaCallStatus{ResponseWriter: rec}
	if err := http.NewResponseController(w).Flush(); err != nil || !rec.Flushed {
		t.Fatalf("flush through the wrapper: %v flushed %v", err, rec.Flushed)
	}
	w.WriteHeader(http.StatusSwitchingProtocols)
	if w.result() != "101" {
		t.Fatalf("101 result %q", w.result())
	}
}

// newBoxCallRequest is postBoxCall's request.
func newBoxCallRequest() *http.Request {
	req := httptest.NewRequest("POST", "https://tunnel.test/api/fleet/replicas/a/app/h/coordinator", strings.NewReader(`{"op":"acquire"}`))
	req.Header.Set("Authorization", "Bearer fleet-token")
	return req
}

// TestRouteScanTakesNoSocketRoute: the route scan's last release accepts
// only loopback TCP console routes (Paul's cut after task 3 review round
// 4, 2026-11-24): an accountless console.service route on a socket answers
// replica-console-missing and its listener gets nothing.
func TestRouteScanTakesNoSocketRoute(t *testing.T) {
	dir, err := os.MkdirTemp("", "cfs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "console.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "console.test", App: "console", Unit: "console.service", Kind: "instance", Socket: sock, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.withConsoleFleet(consoleFleetSource{record: func() (consolefleet.Record, error) { return consolefleet.Record{}, os.ErrNotExist }})
	e.EnableTunnels(NewTunnelHub("tunnel.test", nil))
	w := postBoxCall(t, e)
	if w.Code != http.StatusServiceUnavailable || hits.Load() != 0 {
		t.Fatalf("%d, socket route hits %d", w.Code, hits.Load())
	}
}
