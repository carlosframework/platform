//go:build linux && rootrunner

package host

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
)

// The S4 witnesses (hub HA spec §3.6, ruling R12): carlos-edge.service's
// file-descriptor store keeps the edge's :80 and :443 across a restart, and
// only a restart. Every witness runs the SHIPPED carlos-edge.service, its
// hardening (User=carlos, CAP_NET_BIND_SERVICE, ProtectSystem=strict,
// SystemCallFilter, RestrictAddressFamilies ...) and its Restart=always
// unchanged; only deployment dependencies (Requires=, After=, Wants=,
// Upholds=, EnvironmentFile=), ReadWritePaths= (made optional) and
// ExecStart= are replaced. The payload takes its listeners through
// edge.PublicListeners, the agent's own code, as a hub does (store true,
// ruling R16), and serves both ports.
//
// Run as root on the root runner, never on a shared machine: they bind
// :80 and :443 and install carlos-edge.service under /run/systemd/system.
// They fail, never skip, without root, systemd or free ports.
//
//	go test -tags rootrunner ./internal/host/ -run '^TestEdgeFDStore' -count=1 -v

const (
	fdstoreModeEnv    = "CARLOS_FDSTORE_WITNESS"
	fdstoreFixtureEnv = "CARLOS_FDSTORE_FIXTURE"
)

// TestEdgeFDStorePayload is not a witness: it is the process the witness
// units run as ExecStart, and it skips anywhere else. Mode "new" is this
// release: it takes systemd's descriptors first (edge.TakeInheritedListeners,
// as RunAgent does at its entry), takes its listeners through
// edge.PublicListeners (inherited from the store, or bound and stored),
// and on SIGTERM runs the agent's own shutdown, edge.SigtermDrain (stop
// accepting at once, serve what was accepted, then shut down, within
// 10 s). Mode "old" is a release before S4: it binds both ports itself and
// on SIGTERM shuts its servers down as such a release did. Both answer
// "<mode> <pid> <startup line>" on either port.
func TestEdgeFDStorePayload(t *testing.T) {
	mode, dir := os.Getenv(fdstoreModeEnv), os.Getenv(fdstoreFixtureEnv)
	if mode == "" {
		t.Skip("the edge fd-store witnesses' payload")
	}
	var inherited *edge.InheritedListeners
	if mode == "new" {
		inherited = edge.TakeInheritedListeners()
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	var httpLn, httpsLn net.Listener
	var line string
	var err error
	switch mode {
	case "new":
		httpLn, httpsLn, line, err = edge.PublicListeners(inherited, ":80", ":443", true)
	case "old":
		if httpLn, err = net.Listen("tcp", ":80"); err == nil {
			httpsLn, err = net.Listen("tcp", ":443")
		}
		line = "edge: listeners: bound http and https itself (a release before S4)"
	default:
		err = fmt.Errorf("unknown mode %q", mode)
	}
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(line)
	answer := fmt.Sprintf("%s %d %s", mode, os.Getpid(), line)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, answer) })
	plain, secure := &http.Server{Handler: handler}, &http.Server{Handler: handler}
	var drain *edge.SigtermDrain
	if mode == "new" {
		var gated []net.Listener
		drain, gated = edge.NewSigtermDrain([]*http.Server{secure, plain}, httpsLn, httpLn)
		httpsLn, httpLn = gated[0], gated[1]
	}
	go plain.Serve(httpLn)
	go secure.ServeTLS(httpsLn, filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if drain != nil {
		drain.Shutdown(ctx)
		return
	}
	_ = secure.Shutdown(ctx)
	_ = plain.Shutdown(ctx)
}

type fdstoreWitness struct {
	scratch, payload string
	client           *http.Client
}

// served is one answer from the payload.
type served struct {
	mode string
	pid  int
	line string
}

func newFDStoreWitness(t *testing.T) *fdstoreWitness {
	t.Helper()
	egressRootPrereqs(t)
	generationRunnerRegistryUser(t)
	unitPath := filepath.Join("/run/systemd/system", agentUnit)
	if _, err := os.Lstat(unitPath); err == nil {
		t.Fatalf("fixture must not exist: %s", unitPath)
	}
	if state, _ := egressCtl("is-active", agentUnit); state == "active" || state == "activating" {
		t.Fatalf("%s is %s on this runner", agentUnit, state)
	}
	for _, port := range []string{"80", "443"} {
		if c, err := net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second); err == nil {
			c.Close()
			t.Fatalf("port %s is already in use on this runner", port)
		}
	}
	scratch, err := os.MkdirTemp("/var/lib", "carlos-fdstore-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scratch) })
	if err := os.Chmod(scratch, 0755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	w := &fdstoreWitness{scratch: scratch, payload: filepath.Join(scratch, "witness")}
	if err := os.WriteFile(w.payload, image, 0755); err != nil {
		t.Fatal(err)
	}
	cert, key := hairpinRunnerCertificate(t)
	for name, body := range map[string][]byte{"cert.pem": cert, "key.pem": key} {
		if err := os.WriteFile(filepath.Join(scratch, name), body, 0644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		egressCtl("stop", agentUnit)
		os.Remove(unitPath)
		egressCtl("daemon-reload")
		egressCtl("reset-failed", agentUnit)
	})
	// One connection per request: every request goes through the listening
	// socket, which is what a restart puts at risk. 60 s covers a request
	// queued behind the old process's 10 s wait and the new one's start.
	w.client = &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, // the fixture's own self-signed certificate
	}}
	t.Cleanup(w.client.CloseIdleConnections)
	return w
}

// install writes carlos-edge.service and reloads systemd, which is what
// installUnits does with a release's units (a copy, then daemon-reload).
// store false is the unit of a release before S4: the shipped unit
// without FileDescriptorStoreMax= and NotifyAccess=.
func (w *fdstoreWitness) install(t *testing.T, mode string, store bool) {
	t.Helper()
	base, err := unitsFS.ReadFile("units/" + agentUnit)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(base), "\n") {
		switch {
		case strings.HasPrefix(line, "Requires="), strings.HasPrefix(line, "After="), strings.HasPrefix(line, "Wants="),
			strings.HasPrefix(line, "Upholds="), strings.HasPrefix(line, "EnvironmentFile="):
			continue
		case !store && (strings.HasPrefix(line, "FileDescriptorStoreMax=") || strings.HasPrefix(line, "NotifyAccess=")):
			continue
		case strings.HasPrefix(line, "ExecStart="):
			line = "ExecStart=" + w.payload + " -test.run=^TestEdgeFDStorePayload$ -test.v -test.timeout=20m"
		case strings.HasPrefix(line, "ReadWritePaths="):
			line = "ReadWritePaths=-/data -/run/carlos"
		}
		lines = append(lines, line)
	}
	body := strings.Join(lines, "\n") + "\n[Service]\nEnvironment=" + fdstoreModeEnv + "=" + mode + "\nEnvironment=" + fdstoreFixtureEnv + "=" + w.scratch + "\n"
	if store != strings.Contains(body, "\nFileDescriptorStoreMax=2\n") {
		t.Fatalf("the shipped unit's store line is not what this witness expects:\n%s", body)
	}
	if err := os.WriteFile(filepath.Join("/run/systemd/system", agentUnit), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	egressMustCtl(t, "daemon-reload")
}

// restartEdge is the applier's own edge restart (systemapply.go), on a box
// with no group marker; an older applier's is the same two calls.
func (w *fdstoreWitness) restartEdge(t *testing.T) {
	t.Helper()
	a := &systemApplier{etcDir: t.TempDir(), ops: productionSysOps()}
	if err := a.restartEdge(); err != nil {
		t.Fatalf("restartEdge: %v\n%s", err, egressJournal(agentUnit))
	}
}

func (w *fdstoreWitness) get(scheme string) (served, error) {
	resp, err := w.client.Get(scheme + "://127.0.0.1/")
	if err != nil {
		return served{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return served{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return served{}, fmt.Errorf("%s: status %d: %s", scheme, resp.StatusCode, body)
	}
	fields := strings.SplitN(string(body), " ", 3)
	if len(fields) != 3 {
		return served{}, fmt.Errorf("%s: answer %q", scheme, body)
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil {
		return served{}, fmt.Errorf("%s: answer %q", scheme, body)
	}
	return served{mode: fields[0], pid: pid, line: fields[2]}, nil
}

// serving waits until both ports answer from one process other than
// notPID and returns its answer.
func (w *fdstoreWitness) serving(t *testing.T, notPID int) served {
	t.Helper()
	deadline := time.After(30 * time.Second)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var last error
	for {
		h, err := w.get("http")
		if err == nil {
			var s served
			if s, err = w.get("https"); err == nil && h.pid == s.pid && h.pid != notPID {
				return s
			}
			if err == nil {
				err = fmt.Errorf("http pid %d, https pid %d, previous %d", h.pid, s.pid, notPID)
			}
		}
		last = err
		select {
		case <-deadline:
			t.Fatalf("the edge is not serving a new process: %v\n%s", last, egressJournal(agentUnit))
		case <-tick.C:
		}
	}
}

// healthy fails when carlos-edge.service is not active, has failed, or
// has restarted on its own since the witness began (restarts counts the
// automatic restarts the witness itself caused).
func (w *fdstoreWitness) healthy(t *testing.T, restarts int) {
	t.Helper()
	if state := egressShow(t, agentUnit, "ActiveState"); state != "active" {
		t.Fatalf("%s is %s\n%s", agentUnit, state, egressJournal(agentUnit))
	}
	if n := egressShow(t, agentUnit, "NRestarts"); n != strconv.Itoa(restarts) {
		t.Fatalf("%s restarted on its own: NRestarts=%s, want %d\n%s", agentUnit, n, restarts, egressJournal(agentUnit))
	}
	failed, _ := egressCtl("list-units", "--state=failed", "--no-legend", "--plain", "carlos-*")
	if strings.TrimSpace(failed) != "" {
		t.Fatalf("failed units: %s", failed)
	}
}

func wantLine(t *testing.T, s served, mode, how string) {
	t.Helper()
	if s.mode != mode {
		t.Fatalf("mode %s answered, want %s: %s", s.mode, mode, s.line)
	}
	if how != "" && strings.Count(s.line, " "+how) != 2 {
		t.Fatalf("both listeners should be %q: %s", how, s.line)
	}
}

// fdstoreLoad sends 100 requests a second to each port, each on a new
// connection, until stop is called, and returns what it saw.
type fdstoreLoad struct {
	mu        sync.Mutex
	completed int
	failures  []string
	// pids counts completed answers by process and scheme.
	pids map[int]map[string]int
	// changed is closed and replaced at each completed answer.
	changed  chan struct{}
	wg       sync.WaitGroup
	done     chan struct{}
	haltOnce sync.Once
}

// load starts the traffic. It is stopped and joined by stop, or, if the
// witness fails first, by its cleanup, before the unit is torn down.
func (w *fdstoreWitness) load(t *testing.T) *fdstoreLoad {
	l := &fdstoreLoad{pids: map[int]map[string]int{}, changed: make(chan struct{}), done: make(chan struct{})}
	t.Cleanup(l.halt)
	for _, scheme := range []string{"http", "https"} {
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-l.done:
					return
				case <-tick.C:
				}
				l.wg.Add(1)
				go func() {
					defer l.wg.Done()
					s, err := w.get(scheme)
					l.mu.Lock()
					defer l.mu.Unlock()
					if err != nil {
						l.failures = append(l.failures, err.Error())
						return
					}
					l.completed++
					if l.pids[s.pid] == nil {
						l.pids[s.pid] = map[string]int{}
					}
					l.pids[s.pid][scheme]++
					close(l.changed)
					l.changed = make(chan struct{})
				}()
			}
		}()
	}
	return l
}

// halt stops the traffic and waits for every request; idempotent.
func (l *fdstoreLoad) halt() {
	l.haltOnce.Do(func() { close(l.done) })
	l.wg.Wait()
}

func (l *fdstoreLoad) stop(t *testing.T, minPIDs int) {
	t.Helper()
	l.halt()
	if len(l.failures) > 0 {
		t.Fatalf("%d of %d requests did not complete; first: %s\n%s", len(l.failures), len(l.failures)+l.completed, l.failures[0], egressJournal(agentUnit))
	}
	if len(l.pids) < minPIDs {
		t.Fatalf("answers came from %d processes, want at least %d: the restarts did not happen under load", len(l.pids), minPIDs)
	}
	t.Logf("%d requests completed across %d processes, none refused or reset", l.completed, len(l.pids))
}

// answered waits until the load has completed fdstoreAnswered answers
// from pid on each port: the traffic has reached that process, through
// both listeners, before the witness restarts it.
func (l *fdstoreLoad) answered(t *testing.T, pid int) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		l.mu.Lock()
		h, s := l.pids[pid]["http"], l.pids[pid]["https"]
		changed := l.changed
		l.mu.Unlock()
		if h >= fdstoreAnswered && s >= fdstoreAnswered {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("the load completed %d http and %d https answers from pid %d in 30 s, want %d each\n%s", h, s, pid, fdstoreAnswered, egressJournal(agentUnit))
		}
	}
}

// fdstoreAnswered is how many completed answers per port the load must
// see from a process before the witness restarts it.
const fdstoreAnswered = 50

// Proves the point of S4: under 200 requests a second (half HTTP to :80,
// half HTTPS to :443, one connection each), three `systemctl restart
// carlos-edge` through the applier's restartEdge lose nothing: every
// request gets a completed 200, none is refused or reset. The first start
// binds and stores both listeners; every later process inherits them.
func TestEdgeFDStoreHoldsPortsAcrossRestart(t *testing.T) {
	w := newFDStoreWitness(t)
	w.install(t, "new", true)
	egressMustCtl(t, "start", agentUnit)
	first := w.serving(t, 0)
	wantLine(t, first, "new", "bound itself, kept by systemd")
	w.restartEdge(t)
	prev := w.serving(t, first.pid)
	wantLine(t, prev, "new", "inherited from systemd")

	l := w.load(t)
	l.answered(t, prev.pid)
	for range 3 {
		w.restartEdge(t)
		next := w.serving(t, prev.pid)
		wantLine(t, next, "new", "inherited from systemd")
		prev = next
		l.answered(t, prev.pid)
	}
	l.stop(t, 4)
	w.healthy(t, 0)
}

// Proves a stop is a stop: `systemctl stop carlos-edge` releases the
// store, so both ports refuse connections at once, and a connection does
// not start the edge again (no socket unit, nothing to activate): the unit
// stays inactive with no new process. The next start binds afresh.
func TestEdgeFDStoreStopReleasesPorts(t *testing.T) {
	w := newFDStoreWitness(t)
	w.install(t, "new", true)
	egressMustCtl(t, "start", agentUnit)
	first := w.serving(t, 0)
	w.restartEdge(t)
	wantLine(t, w.serving(t, first.pid), "new", "inherited from systemd")

	egressMustCtl(t, "stop", agentUnit)
	// refused reports whether both ports refuse, and fails at once if the
	// stop did not stick (the unit active again, or a process).
	refused := func() bool {
		t.Helper()
		if state := egressShow(t, agentUnit, "ActiveState"); state != "inactive" {
			t.Fatalf("%s is %s after a stop and a connection: something started it\n%s", agentUnit, state, egressJournal(agentUnit))
		}
		if pid := egressShow(t, agentUnit, "MainPID"); pid != "0" {
			t.Fatalf("%s has MainPID %s after the stop", agentUnit, pid)
		}
		for _, port := range []string{"80", "443"} {
			c, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 2*time.Second)
			if err == nil {
				c.Close()
				return false
			}
			if !errors.Is(err, syscall.ECONNREFUSED) {
				t.Fatalf("port %s: %v, want connection refused", port, err)
			}
		}
		return true
	}
	// systemd releases the store as it processes the stopped unit, a moment
	// after `systemctl stop` returns: allow 5 s for that, then 3 s in which
	// both ports must keep refusing and nothing may start the edge.
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	released := time.After(5 * time.Second)
	for !refused() {
		select {
		case <-released:
			t.Fatal("the ports still accept connections 5 s after the stop: the store was kept")
		case <-tick.C:
		}
	}
	window := time.After(3 * time.Second)
	for watching := true; watching; {
		select {
		case <-window:
			watching = false
		case <-tick.C:
			if !refused() {
				t.Fatal("a port accepted a connection again after the stop")
			}
		}
	}

	egressMustCtl(t, "start", agentUnit)
	wantLine(t, w.serving(t, 0), "new", "bound itself, kept by systemd")
	w.healthy(t, 0)
}

// Proves Restart=always keeps the store through a crash. S4 keeps the
// listening sockets, not connections the dying process had accepted, so
// the witness makes sure the connections it tests are still queued: the
// agent is stopped (SIGSTOP, confirmed in /proc) before they connect, so
// it cannot accept any; 25 HTTP and 25 HTTPS connections then complete
// their TCP handshakes in the kernel and send their requests (TLS: the
// ClientHello); the agent is killed with SIGKILL; systemd starts it again
// a second later with both listeners inherited, and every one of the 50
// gets a completed 200 from the new process.
func TestEdgeFDStoreCrashRestartKeepsPorts(t *testing.T) {
	w := newFDStoreWitness(t)
	w.install(t, "new", true)
	egressMustCtl(t, "start", agentUnit)
	first := w.serving(t, 0)
	wantLine(t, first, "new", "bound itself, kept by systemd")

	if err := syscall.Kill(first.pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if processStopped(first.pid) {
			syscall.Kill(first.pid, syscall.SIGKILL)
		}
	})
	stopped := time.After(5 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !processStopped(first.pid) {
		select {
		case <-stopped:
			t.Fatal("the agent did not stop on SIGSTOP")
		case <-tick.C:
		}
	}
	type result struct {
		s   served
		err error
	}
	results := make(chan result, 50)
	var connected sync.WaitGroup
	for i := range 50 {
		scheme := "http"
		if i%2 == 1 {
			scheme = "https"
		}
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+map[string]string{"http": "80", "https": "443"}[scheme], 5*time.Second)
		if err != nil {
			t.Fatalf("connection %d (%s) while the agent is stopped: %v", i, scheme, err)
		}
		t.Cleanup(func() { c.Close() })
		connected.Add(1)
		go func() {
			s, err := queuedRequest(c, scheme, connected.Done)
			results <- result{s, err}
		}()
	}
	connected.Wait() // every request (or ClientHello) is written
	if err := syscall.Kill(first.pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for i := range 50 {
		r := <-results
		if r.err != nil {
			t.Fatalf("queued request %d did not complete across the crash: %v\n%s", i, r.err, egressJournal(agentUnit))
		}
		if r.s.pid == first.pid {
			t.Fatalf("queued request %d was answered by the killed process", i)
		}
		wantLine(t, r.s, "new", "inherited from systemd")
	}
	w.healthy(t, 1)
}

// processStopped is whether pid is in state T (stopped by a signal).
func processStopped(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// pid (comm) S ...: the state follows the last ')'.
	i := strings.LastIndexByte(string(b), ')')
	return i >= 0 && i+2 < len(b) && b[i+2] == 'T'
}

// queuedRequest sends one GET on c, an established connection nobody has
// accepted yet, calling written once the request (for HTTPS, the TLS
// ClientHello, the most a client can send before the server answers) is
// on the wire, and returns the answer.
func queuedRequest(c net.Conn, scheme string, written func()) (served, error) {
	notify := sync.OnceFunc(written)
	defer notify() // a failure before the write must not hold the caller
	c.SetDeadline(time.Now().Add(60 * time.Second))
	conn := c
	if scheme == "https" {
		tc := tls.Client(&writeNotify{Conn: c, written: notify}, &tls.Config{InsecureSkipVerify: true}) // the fixture's own self-signed certificate
		if err := tc.Handshake(); err != nil {
			return served{}, err
		}
		conn = tc
	}
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"); err != nil {
		return served{}, err
	}
	notify()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return served{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return served{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return served{}, fmt.Errorf("status %d: %s", resp.StatusCode, body)
	}
	fields := strings.SplitN(string(body), " ", 3)
	if len(fields) != 3 {
		return served{}, fmt.Errorf("answer %q", body)
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil {
		return served{}, fmt.Errorf("answer %q", body)
	}
	return served{mode: fields[0], pid: pid, line: fields[2]}, nil
}

// writeNotify calls written after its first successful write (the TLS
// ClientHello).
type writeNotify struct {
	net.Conn
	written func() // idempotent
}

func (w *writeNotify) Write(b []byte) (int, error) {
	n, err := w.Conn.Write(b)
	if err == nil {
		w.written()
	}
	return n, err
}

// Proves the first apply onto S4 from a release without it: the older
// release's edge runs under its own unit (no store) and binds the ports
// itself; the new unit is installed and reloaded and the applier's plain
// restart runs (a release before S4 applies with exactly this). That
// first restart is not covered (spec §3.6, ruling R9: S4 acts from the
// next restart), so no traffic runs across it; it must only leave the new
// edge serving, its listeners bound and stored, and nothing failed. The
// next restart then runs under 200 requests a second and drops none.
func TestEdgeFDStoreFirstApplyFromOlderRelease(t *testing.T) {
	w := newFDStoreWitness(t)
	w.install(t, "old", false)
	egressMustCtl(t, "start", agentUnit)
	old := w.serving(t, 0)
	wantLine(t, old, "old", "")

	w.install(t, "new", true)
	w.restartEdge(t)
	first := w.serving(t, old.pid)
	wantLine(t, first, "new", "bound itself, kept by systemd")
	w.healthy(t, 0)

	l := w.load(t)
	l.answered(t, first.pid)
	w.restartEdge(t)
	next := w.serving(t, first.pid)
	wantLine(t, next, "new", "inherited from systemd")
	l.answered(t, next.pid)
	l.stop(t, 2)
	w.healthy(t, 0)
}

// Proves going back: with the store full, an older release's unit (no
// FileDescriptorStoreMax=) is installed and reloaded and the edge
// restarted, which is the systemd half of applying an older release, of a
// rollback (restoreFiles installs carlos.prev's units, then restartEdge)
// and of a recovery run by carlos.prev. The reload drops the store, so
// the older binary binds :80 and :443 itself and serves; the unit does
// not fail or loop on a held port. Rolling forward again starts clean.
func TestEdgeFDStoreOlderReleaseAndRollback(t *testing.T) {
	w := newFDStoreWitness(t)
	w.install(t, "new", true)
	egressMustCtl(t, "start", agentUnit)
	first := w.serving(t, 0)
	w.restartEdge(t)
	held := w.serving(t, first.pid)
	wantLine(t, held, "new", "inherited from systemd")

	w.install(t, "old", false)
	w.restartEdge(t)
	old := w.serving(t, held.pid)
	wantLine(t, old, "old", "")
	w.healthy(t, 0)

	w.install(t, "new", true)
	w.restartEdge(t)
	again := w.serving(t, old.pid)
	wantLine(t, again, "new", "bound itself, kept by systemd")
	w.restartEdge(t)
	wantLine(t, w.serving(t, again.pid), "new", "inherited from systemd")
	w.healthy(t, 0)
}
