package inferencebox

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGate records ConfirmRestore calls and runs fn for each.
type fakeGate struct {
	calls atomic.Int32
	fn    func(ctx context.Context) error
}

func (g *fakeGate) RestorePending() bool { return true }

func (g *fakeGate) ConfirmRestore(ctx context.Context) error {
	g.calls.Add(1)
	if g.fn != nil {
		return g.fn(ctx)
	}
	return nil
}

// flagDurable is a durable over an in-memory flag, counting reads.
type flagDurable struct {
	confirmed atomic.Bool
	reads     atomic.Int32
}

func (d *flagDurable) read(context.Context) (bool, error) {
	d.reads.Add(1)
	return d.confirmed.Load(), nil
}

// asRoot and asUID are peerUID seams.
func asUID(uid uint32) func(net.Conn) (uint32, error) {
	return func(net.Conn) (uint32, error) { return uid, nil }
}

// controlEvidence is a captured evidence with a known fingerprint.
func controlEvidence() *Evidence {
	return &Evidence{Reason: ReasonRestored, Fingerprint: "3f9a0c1d2e4b5a69", BoxLabel: "box-a1",
		Heartbeats: map[string]HeartbeatRead{"box-a1": {Missing: true}}}
}

// socketDir is a short 0700 directory for a unix socket (a socket path is
// at most 108 bytes, and t.TempDir's can run longer).
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ic")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// serveControl runs c on a unix socket in a fresh 0700 directory until the
// test ends, and returns a dialer for it.
func serveControl(t *testing.T, c *Control) func(context.Context) (net.Conn, error) {
	t.Helper()
	c.dir = socketDir(t)
	sock := filepath.Join(c.dir, "c.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}
}

// call sends one request over dial and decodes the reply.
func call(t *testing.T, dial func(context.Context) (net.Conn, error), method, path, body string) (int, controlReply) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		DisableKeepAlives: true,
	}}
	req, err := http.NewRequest(method, "http://inference-control"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var r controlReply
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		t.Fatalf("%s %s: decode: %v", method, path, err)
	}
	return resp.StatusCode, r
}

func confirmWith(fp string) string {
	b, _ := json.Marshal(confirmBody{Fingerprint: fp})
	return string(b)
}

func TestControlRefusesNonRoot(t *testing.T) {
	seams := map[string]func(net.Conn) (uint32, error){
		"uid 1000":     asUID(1000),
		"no peer cred": func(net.Conn) (uint32, error) { return 0, errors.New("getsockopt failed") },
	}
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		seams["real SO_PEERCRED"] = peerUID // this test runs as a non-root user
	}
	for name, seam := range seams {
		t.Run(name, func(t *testing.T) {
			gate, durable := &fakeGate{}, &flagDurable{}
			c := NewControl(controlEvidence(), gate, durable.read, "", time.Now)
			c.peerUID = seam
			dial := serveControl(t, c)
			for _, rq := range []struct{ method, path, body string }{
				{http.MethodGet, controlStatusPath, ""},
				{http.MethodPost, controlConfirmPath, confirmWith("3f9a0c1d2e4b5a69")},
				{http.MethodPost, controlConfirmPath, "not json"},
				{http.MethodGet, "/elsewhere", ""},
			} {
				status, r := call(t, dial, rq.method, rq.path, rq.body)
				if status != http.StatusForbidden || r.Error != codeForbidden || r.Evidence != nil {
					t.Fatalf("%s %s: %d %+v, want 403 and nothing else", rq.method, rq.path, status, r)
				}
			}
			if n := gate.calls.Load(); n != 0 {
				t.Fatalf("gate confirmed %d times for a non-root peer", n)
			}
			if n := durable.reads.Load(); n != 0 {
				t.Fatalf("durable read %d times for a non-root peer", n)
			}
		})
	}
}

func TestConfirmBindsToTheFingerprint(t *testing.T) {
	durable := &flagDurable{}
	gate := &fakeGate{fn: func(context.Context) error { durable.confirmed.Store(true); return nil }}
	c := NewControl(controlEvidence(), gate, durable.read, "", time.Now)
	c.peerUID = asUID(0)
	dial := serveControl(t, c)

	for _, fp := range []string{"0000000000000000", "3F9A0C1D2E4B5A69", "3f9a0c1d2e4b5a6", "", "3f9a0c1d2e4b5a69 "} {
		status, r := call(t, dial, http.MethodPost, controlConfirmPath, confirmWith(fp))
		if status != http.StatusConflict || r.Error != codeMismatch || !isTrue(r.Pending) {
			t.Fatalf("fingerprint %q: %d %+v, want 409 %s", fp, status, r, codeMismatch)
		}
	}
	if status, r := call(t, dial, http.MethodGet, controlStatusPath, ""); status != http.StatusOK || !isTrue(r.Pending) {
		t.Fatalf("after mismatches: %d %+v, want still pending", status, r)
	}
	if n := gate.calls.Load(); n != 0 {
		t.Fatalf("ConfirmRestore ran %d times on a mismatch", n)
	}

	status, r := call(t, dial, http.MethodPost, controlConfirmPath, confirmWith("3f9a0c1d2e4b5a69"))
	if status != http.StatusOK || !isTrue(r.Confirmed) || r.RecoveryError != "" {
		t.Fatalf("right fingerprint: %d %+v, want 200 confirmed", status, r)
	}
	if n := gate.calls.Load(); n != 1 {
		t.Fatalf("ConfirmRestore ran %d times, want once", n)
	}
	status, r = call(t, dial, http.MethodPost, controlConfirmPath, confirmWith("3f9a0c1d2e4b5a69"))
	if status != http.StatusConflict || r.Error != codeNotPending {
		t.Fatalf("second confirm: %d %+v, want 409 %s", status, r, codeNotPending)
	}
	if n := gate.calls.Load(); n != 1 {
		t.Fatalf("ConfirmRestore ran %d times, want once", n)
	}
}

// TestControlConfirmsOnce: concurrent confirms run ConfirmRestore once; the
// rest read the store confirmed and answer 409.
func TestControlConfirmsOnce(t *testing.T) {
	durable := &flagDurable{}
	gate := &fakeGate{fn: func(context.Context) error { durable.confirmed.Store(true); return nil }}
	c := NewControl(controlEvidence(), gate, durable.read, "", time.Now)
	c.peerUID = asUID(0)
	dial := serveControl(t, c)
	var wg sync.WaitGroup
	var ok, conflict atomic.Int32
	for range 8 {
		wg.Go(func() {
			status, _ := call(t, dial, http.MethodPost, controlConfirmPath, confirmWith("3f9a0c1d2e4b5a69"))
			switch status {
			case http.StatusOK:
				ok.Add(1)
			case http.StatusConflict:
				conflict.Add(1)
			}
		})
	}
	wg.Wait()
	if gate.calls.Load() != 1 || ok.Load() != 1 || conflict.Load() != 7 {
		t.Fatalf("calls %d, 200s %d, 409s %d; want 1, 1, 7", gate.calls.Load(), ok.Load(), conflict.Load())
	}
}

// pendingDB is a real plan 1 store, new and so pending, at a temp path.
func pendingDB(t *testing.T) (string, func(context.Context) (bool, error)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "inference.db")
	return path, func(ctx context.Context) (bool, error) { return Confirmed(ctx, path) }
}

func TestConfirmFailureStaysPending(t *testing.T) {
	path, durable := pendingDB(t)
	st := openStore(t, path)
	defer closeStore(t, st)
	gate := &fakeGate{fn: func(context.Context) error { return errors.New("inference: confirm restore: disk full") }}
	c := NewControl(controlEvidence(), gate, durable, "", time.Now)
	c.peerUID = asUID(0)
	dial := serveControl(t, c)

	status, r := call(t, dial, http.MethodPost, controlConfirmPath, confirmWith("3f9a0c1d2e4b5a69"))
	if status != http.StatusServiceUnavailable || !isFalse(r.Confirmed) || !strings.Contains(r.Error, "disk full") || r.State != "" {
		t.Fatalf("%d %+v, want 503 confirmed:false with the error", status, r)
	}
	mustConfirmed(t, path, false)
	if status, r := call(t, dial, http.MethodGet, controlStatusPath, ""); status != http.StatusOK || !isTrue(r.Pending) {
		t.Fatalf("GET after the failure: %d %+v, want pending", status, r)
	}
}

// TestConfirmRecoveryFailsAfterDurableConfirm (P2-4): the store confirms,
// then recovery fails, as Server.ConfirmRestore's second step can. The
// answer re-reads the store: confirmed, with the recovery error.
func TestConfirmRecoveryFailsAfterDurableConfirm(t *testing.T) {
	path, durable := pendingDB(t)
	st := openStore(t, path)
	defer closeStore(t, st)
	errRecover := errors.New("inference: recover: settle hold: vendor timeout")
	gate := &fakeGate{fn: func(ctx context.Context) error {
		if err := st.ConfirmRestore(ctx); err != nil {
			return err
		}
		return errRecover
	}}
	c := NewControl(controlEvidence(), gate, durable, "", time.Now)
	c.peerUID = asUID(0)
	dial := serveControl(t, c)

	status, r := call(t, dial, http.MethodPost, controlConfirmPath, confirmWith("3f9a0c1d2e4b5a69"))
	if status != http.StatusOK || !isTrue(r.Confirmed) || r.RecoveryError != errRecover.Error() {
		t.Fatalf("%d %+v, want 200 confirmed with recovery_error", status, r)
	}
	mustConfirmed(t, path, true)
	status, r = call(t, dial, http.MethodPost, controlConfirmPath, confirmWith("3f9a0c1d2e4b5a69"))
	if status != http.StatusConflict || r.Error != codeNotPending {
		t.Fatalf("second confirm: %d %+v, want 409 %s", status, r, codeNotPending)
	}
	if n := gate.calls.Load(); n != 1 {
		t.Fatalf("ConfirmRestore ran %d times, want once", n)
	}
}

func TestConfirmDurableUnknown(t *testing.T) {
	var reads atomic.Int32
	durable := func(context.Context) (bool, error) {
		if reads.Add(1) == 1 {
			return false, nil
		}
		return false, errors.New("inference store: check: database is locked")
	}
	gate := &fakeGate{fn: func(context.Context) error { return errors.New("inference: confirm restore: boom") }}
	c := NewControl(controlEvidence(), gate, durable, "", time.Now)
	c.peerUID = asUID(0)
	dial := serveControl(t, c)
	status, r := call(t, dial, http.MethodPost, controlConfirmPath, confirmWith("3f9a0c1d2e4b5a69"))
	if status != http.StatusServiceUnavailable || r.State != stateUnknown || r.Confirmed != nil ||
		!strings.Contains(r.Error, "boom") || !strings.Contains(r.Error, "locked") {
		t.Fatalf("%d %+v, want 503 state:unknown naming both errors", status, r)
	}
	// A durable error before the confirm answers the same, and confirms
	// nothing.
	gate2 := &fakeGate{}
	c2 := NewControl(controlEvidence(), gate2, func(context.Context) (bool, error) { return false, errors.New("io") }, "", time.Now)
	c2.peerUID = asUID(0)
	dial2 := serveControl(t, c2)
	for _, rq := range [][2]string{{http.MethodPost, controlConfirmPath}, {http.MethodGet, controlStatusPath}} {
		status, r := call(t, dial2, rq[0], rq[1], confirmWith("3f9a0c1d2e4b5a69"))
		if status != http.StatusServiceUnavailable || r.State != stateUnknown || r.Pending != nil {
			t.Fatalf("%s: %d %+v, want 503 state:unknown", rq[0], status, r)
		}
	}
	if gate2.calls.Load() != 0 {
		t.Fatal("confirmed while the flag could not be read")
	}
}

func TestConfirmWhenNotPending(t *testing.T) {
	durable := &flagDurable{}
	durable.confirmed.Store(true)
	gate := &fakeGate{}
	c := NewControl(nil, gate, durable.read, "", time.Now)
	c.peerUID = asUID(0)
	dial := serveControl(t, c)
	status, r := call(t, dial, http.MethodPost, controlConfirmPath, confirmWith("3f9a0c1d2e4b5a69"))
	if status != http.StatusConflict || r.Error != codeNotPending || !isFalse(r.Pending) {
		t.Fatalf("%d %+v, want 409 %s", status, r, codeNotPending)
	}
	status, r = call(t, dial, http.MethodGet, controlStatusPath, "")
	if status != http.StatusOK || !isFalse(r.Pending) || r.Evidence != nil {
		t.Fatalf("GET: %d %+v, want pending:false", status, r)
	}
	if gate.calls.Load() != 0 {
		t.Fatal("ConfirmRestore ran on a confirmed database")
	}
}

func TestControlStatus(t *testing.T) {
	durable := &flagDurable{}
	c := NewControl(controlEvidence(), &fakeGate{}, durable.read, "", time.Now)
	c.peerUID = asUID(0)
	dial := serveControl(t, c)
	status, r := call(t, dial, http.MethodGet, controlStatusPath, "")
	if status != http.StatusOK || !isTrue(r.Pending) || r.Evidence == nil || r.Evidence.Fingerprint != "3f9a0c1d2e4b5a69" {
		t.Fatalf("%d %+v, want pending with the evidence", status, r)
	}

	// Pending with no evidence captured (the store opened confirmed, and
	// the file changed under the gateway): never a confirm, an error.
	c2 := NewControl(nil, &fakeGate{}, (&flagDurable{}).read, "", time.Now)
	c2.peerUID = asUID(0)
	dial2 := serveControl(t, c2)
	status, r = call(t, dial2, http.MethodGet, controlStatusPath, "")
	if status != http.StatusServiceUnavailable || r.State != stateUnknown || r.Error != errNoEvidence.Error() {
		t.Fatalf("no evidence: %d %+v", status, r)
	}
	status, r = call(t, dial2, http.MethodPost, controlConfirmPath, confirmWith(""))
	if status != http.StatusConflict || r.Error != codeMismatch {
		t.Fatalf("no evidence, empty fingerprint: %d %+v, want 409 %s", status, r, codeMismatch)
	}
}

func TestControlBadRequest(t *testing.T) {
	gate := &fakeGate{}
	c := NewControl(controlEvidence(), gate, (&flagDurable{}).read, "", time.Now)
	c.peerUID = asUID(0)
	dial := serveControl(t, c)
	for _, body := range []string{
		"", "{", `{"fingerprint":"3f9a0c1d2e4b5a69","extra":1}`,
		`{"fingerprint":"3f9a0c1d2e4b5a69"} {}`, `{"fingerprint":"` + strings.Repeat("a", 2000) + `"}`,
	} {
		status, r := call(t, dial, http.MethodPost, controlConfirmPath, body)
		if status != http.StatusBadRequest || r.Error != codeBadRequest {
			t.Fatalf("body %.40q: %d %+v, want 400", body, status, r)
		}
	}
	if status, _ := call(t, dial, http.MethodDelete, controlStatusPath, ""); status != http.StatusNotFound {
		t.Fatalf("DELETE: %d, want 404", status)
	}
	if gate.calls.Load() != 0 {
		t.Fatal("a bad request confirmed")
	}
}

func TestControlServeRefusesItsSocket(t *testing.T) {
	durable := &flagDurable{}
	// Already cancelled: a Serve that skipped its checks would start, see
	// the cancel and return nil at once, so the test fails rather than hangs.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	listen := func(t *testing.T, dir string) net.Listener {
		ln, err := net.Listen("unix", filepath.Join(dir, "c.sock"))
		if err != nil {
			t.Fatal(err)
		}
		return ln
	}
	open := socketDir(t)
	if err := os.Chmod(open, 0o750); err != nil {
		t.Fatal(err)
	}
	c := NewControl(nil, &fakeGate{}, durable.read, open, time.Now)
	if err := c.Serve(ctx, listen(t, open)); err == nil {
		t.Fatal("served in a directory its group can enter")
	}
	closed, other := socketDir(t), socketDir(t)
	c = NewControl(nil, &fakeGate{}, durable.read, closed, time.Now)
	if err := c.Serve(ctx, listen(t, other)); err == nil {
		t.Fatal("served a socket outside its directory")
	}
	c = NewControl(nil, nil, durable.read, closed, time.Now)
	if err := c.Serve(ctx, listen(t, closed)); err == nil {
		t.Fatal("served with no gate")
	}
}

// post sends a confirm and returns its status, or an error; it is safe to
// call from a goroutine (no t.Fatal).
func post(dial func(context.Context) (net.Conn, error), fp string) (int, error) {
	client := &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) },
		DisableKeepAlives: true,
	}}
	resp, err := client.Post("http://inference-control"+controlConfirmPath, "application/json",
		strings.NewReader(confirmWith(fp)))
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// TestControlShutdownJoinsConfirms: shutting the control server down
// cancels a confirm in flight and waits for it, and a confirm queued
// behind it never starts, so Serve returns only once no confirm can still
// touch the store (Task 4 closes the store after Serve returns).
func TestControlShutdownJoinsConfirms(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan struct{})
	// letGo ends the confirm's work after its ctx is cancelled, as a store
	// write finishing its rollback would; release ends it for a Serve
	// that never cancels.
	letGo := make(chan struct{})
	release := make(chan struct{})
	gateReturned := make(chan struct{})
	gate := &fakeGate{fn: func(ctx context.Context) error {
		defer close(gateReturned)
		close(started)
		select {
		case <-ctx.Done():
			close(cancelled)
			<-letGo
			return ctx.Err()
		case <-release:
			return nil
		}
	}}
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	durable := &flagDurable{}
	c := NewControl(controlEvidence(), gate, durable.read, socketDir(t), time.Now)
	c.peerUID = asUID(0)
	c.grace = 0 // connections are closed at once; only the join holds Serve
	queued := make(chan struct{}, 1)
	c.queued = func() { queued <- struct{}{} }
	sock := filepath.Join(c.dir, "c.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	dial := func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "unix", sock) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- c.Serve(ctx, ln) }()

	first := make(chan struct{})
	go func() { post(dial, "3f9a0c1d2e4b5a69"); close(first) }()
	<-started
	<-queued // the first confirm's own turn
	second := make(chan struct{})
	go func() { post(dial, "3f9a0c1d2e4b5a69"); close(second) }()
	<-queued // the second waits behind the first

	cancel()
	select {
	case <-cancelled: // shutdown cancelled the confirm in flight
	case <-served:
		t.Fatal("Serve returned before the confirm in flight saw its ctx end")
	case <-time.After(30 * time.Second):
		t.Fatal("shutdown did not cancel the confirm in flight")
	}
	// The confirm is still working: Serve must not have returned. A Serve
	// that skips the join returns at once (grace 0), well inside this
	// bound; a correct one never returns here, whatever the timing.
	select {
	case <-served:
		t.Fatal("Serve returned while ConfirmRestore was still running")
	case <-time.After(200 * time.Millisecond):
	}
	close(letGo)
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Serve did not return after the confirm ended")
	}
	select {
	case <-gateReturned:
	default:
		t.Fatal("Serve returned while ConfirmRestore was still running")
	}
	if n := gate.calls.Load(); n != 1 {
		t.Fatalf("ConfirmRestore ran %d times; the queued confirm must not start after shutdown", n)
	}
	close(release)
	<-first
	<-second
	if n := gate.calls.Load(); n != 1 {
		t.Fatalf("ConfirmRestore ran %d times after Serve returned", n)
	}
}
