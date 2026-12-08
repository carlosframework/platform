package edge

// The first box's half of held requests (region HA §25.3 H2, H3; §25.5
// "Release"): a box that forwards an HA request sends it a second time only
// from a whole copy of the body, and only when the draining box answered
// its first attempt with X-Carlos-Handover.
//
// The in-region scene is the forward scene (forwardha_test.go) with a third
// box. Annie is the first box: her activator names betty as the holder.
// Betty is the draining box A: her fake mover gives a replayable hop the
// handover answer naming dora, and any other hop today's answer. Dora is the
// confirmed holder B and serves. Every request is a real client's, through
// annie's real Edge.ServeHTTP over real TLS and HTTP/1.1, and every hop is a
// real signed hop over the forward transport.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/registry"
)

// rpDoraEIP is dora's address as her edges file publishes it. The forward
// dial seam sends it to dora's door and every other address to betty's.
const rpDoraEIP = "127.0.0.3"

// rpMover is a box's activator with MoveState, scripted by mode:
//   - "handover": a replayable hop gets the handover answer naming ref, any
//     other hop today's answer (Task 2's real decision, in short);
//   - "all": every hop gets the handover answer, replayable or not;
//   - "": nothing is moving, and the box serves.
//
// Path /reset is answered by closing the connection with no response.
// Path /slow-close is an ordinary answer that closes its connection and
// streams rpSlowChunks chunks, one every rpSlowEvery, without reading the
// request body.
type rpMover struct {
	*fwAct
	mu   sync.Mutex
	mode string
	ref  string
	asks []MoveAsk
}

var _ HAMover = (*rpMover)(nil)

func (m *rpMover) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, next http.Handler) bool {
	if r.URL.Path == "/reset" {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			if tc, ok := conn.(*tls.Conn); ok {
				if raw, ok := tc.NetConn().(*net.TCPConn); ok {
					raw.SetLinger(0)
				}
			}
			conn.Close()
		}
		return true
	}
	if r.URL.Path == "/slow-close" {
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusOK)
		for i := range rpSlowChunks {
			if i > 0 {
				time.Sleep(rpSlowEvery)
			}
			io.WriteString(w, rpSlowChunk(i))
			http.NewResponseController(w).Flush()
		}
		return true
	}
	return m.fwAct.ServeHTTP(w, r, rt, next)
}

// The /slow-close answer: about 3 s of chunks.
const (
	rpSlowChunks = 31
	rpSlowEvery  = 100 * time.Millisecond
)

func rpSlowChunk(i int) string { return fmt.Sprintf("chunk %02d %s\n", i, strings.Repeat("x", 500)) }

func rpSlowBody() string {
	var b strings.Builder
	for i := range rpSlowChunks {
		b.WriteString(rpSlowChunk(i))
	}
	return b.String()
}

func (m *rpMover) MoveState(_ registry.Route, ask MoveAsk) MoveDecision {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asks = append(m.asks, ask)
	switch {
	case ask.Hop && (m.mode == "all" || m.mode == "handover" && ask.Replayable):
		return MoveDecision{Phase: MoveTaken, Holder: m.ref, Gen: 9}
	case ask.Hop && m.mode == "handover":
		return MoveDecision{Phase: MoveRefused}
	}
	return MoveDecision{}
}

func (m *rpMover) ConfirmMoveHolder(context.Context, registry.Route, func() boxchoice.WakeSnapshot) MoveDecision {
	m.mu.Lock()
	defer m.mu.Unlock()
	return MoveDecision{Phase: MoveTaken, Holder: m.ref, Gen: 9}
}

func (m *rpMover) set(mode, ref string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode, m.ref = mode, ref
}

// marks are the replay marks of the hops this box was asked about, in
// order, and then forgets them.
func (m *rpMover) marks() []bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []bool
	for _, a := range m.asks {
		if a.Hop {
			out = append(out, a.Replayable)
		}
	}
	m.asks = nil
	return out
}

// rpFirst is annie's activator: fwAct, plus the memory-only forward a
// held-stream request uses, counted.
type rpFirst struct {
	*fwAct
	mem atomic.Int64
}

func (a *rpFirst) ForwardTargetFromMemory(registry.Route, func() boxchoice.WakeSnapshot) (ForwardDecision, bool) {
	a.mem.Add(1)
	return ForwardDecision{Ref: a.target, Gen: a.gen}, true
}

type rpScene struct {
	*fwScene
	first   *rpFirst
	drain   *rpMover // betty, the draining box
	dora    *backhaulEdge
	doraAct *rpMover
	doraApp *fwAppServer
	dialMu  sync.Mutex
	dials   []string
}

func newRpScene(t *testing.T) *rpScene { return newRpSceneWith(t, nil) }

// newRpSceneWith is newRpScene with aAct as annie's activator (nil: rpFirst).
func newRpSceneWith(t *testing.T, aAct Activator) *rpScene {
	t.Helper()
	x := &rpScene{
		first: &rpFirst{fwAct: &fwAct{target: "betty"}},
		drain: &rpMover{fwAct: &fwAct{}, mode: "handover", ref: "dora"},
	}
	annie := Activator(x.first)
	if aAct != nil {
		annie = aAct
	}
	x.fwScene = newFwScene(t, fwOpts{aAct: annie, bAct: x.drain, certs: []string{hoAlias}})
	x.aAct = x.first.fwAct
	x.doraApp = fwApp(t, "dora")
	x.doraAct = &rpMover{fwAct: &fwAct{}}
	x.dora = newBackhaulEdgeWith(t, x.bucket, "dora", x.ca, nil, x.doraAct, []registry.Route{{
		Host: fwHost, Kind: "instance", Hibernate: true, Addr: x.doraApp.srv.Listener.Addr().String(), Status: "ready", Account: "abc", App: "shop",
	}})
	if err := x.dora.reg.SetHA(fwHost); err != nil {
		t.Fatal(err)
	}
	for _, be := range []*backhaulEdge{x.a, x.b, x.dora} {
		if err := be.reg.UpsertAlias(registry.RouteAlias{Alias: hoAlias, Host: fwHost, Account: "abc", App: "shop", CreatedAt: 1}); err != nil {
			t.Fatal(err)
		}
		if err := be.edge.Reload(); err != nil {
			t.Fatal(err)
		}
	}
	x.publishDora(t, "ie")
	old := forwardDial
	forwardDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		x.dialMu.Lock()
		x.dials = append(x.dials, addr)
		x.dialMu.Unlock()
		to := x.b.tlsAddr
		if h, _, _ := net.SplitHostPort(addr); h == rpDoraEIP {
			to = x.dora.tlsAddr
		}
		var d net.Dialer
		return d.DialContext(ctx, network, to)
	}
	t.Cleanup(func() { forwardDial = old })
	return x
}

// publishDora writes dora's edges file in region (in view when "ie") and
// folds it on every box.
func (x *rpScene) publishDora(t *testing.T, region string) {
	t.Helper()
	putJSON(t, x.seed, "control/edges/dora.json", fmt.Sprintf(
		`{"v":1,"box":"dora","eip":%q,"region":%q,"placement":"p","generation":%q,"data_bucket":"bkt","secrets_key_fp":"fp","hosts":{}}`,
		rpDoraEIP, region, time.Now().UTC().Format(time.RFC3339)))
	if err := x.dora.mirror.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, be := range []*backhaulEdge{x.a, x.b, x.dora} {
		refreshHomeMap(t, be.homes)
	}
}

// doraOutOfView moves dora's edges file to another region and folds it on
// annie only, so annie no longer has dora in view. It returns errors rather
// than failing, for a call from a handler.
func (x *rpScene) doraOutOfView() error {
	ctx := context.Background()
	key := "control/edges/dora.json"
	_, etag, err := x.seed.Get(ctx, key)
	if err != nil {
		return err
	}
	body := fmt.Sprintf(`{"v":1,"box":"dora","eip":%q,"region":"us","placement":"p","generation":%q,"data_bucket":"bkt","secrets_key_fp":"fp","hosts":{}}`,
		rpDoraEIP, time.Now().UTC().Format(time.RFC3339Nano))
	if _, err := x.seed.Put(ctx, key, []byte(body), etag); err != nil {
		return err
	}
	return x.a.homes.Refresh(ctx)
}

func (x *rpScene) dialled() []string {
	x.dialMu.Lock()
	defer x.dialMu.Unlock()
	d := x.dials
	x.dials = nil
	return d
}

// counts are the requests that reached betty's and dora's doors.
func (x *rpScene) counts(t *testing.T) (betty, dora int64) {
	t.Helper()
	laWaitFor(t, "every edge's handlers to return", func() bool {
		return x.a.served.Load() == x.a.calls.Load() && x.b.served.Load() == x.b.calls.Load() && x.dora.served.Load() == x.dora.calls.Load()
	})
	return x.b.calls.Load(), x.dora.calls.Load()
}

// post sends method to annie with body: of known length, or chunked
// (unknown length) when chunked is set.
func (x *rpScene) post(t *testing.T, method, host, path string, body []byte, chunked bool) (*http.Response, string) {
	t.Helper()
	var rd io.Reader = bytes.NewReader(body)
	if chunked {
		rd = io.MultiReader(bytes.NewReader(body)) // hides the length
	}
	req, err := http.NewRequest(method, "https://"+host+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body == nil {
		req.Body, req.ContentLength = nil, 0
	}
	resp, err := x.a.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s%s: %v", method, host, path, err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

func rpBody(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func rpEcho(box string, body []byte) string {
	sum := sha256.Sum256(body)
	return fmt.Sprintf("%s|%d|%x", box, len(body), sum[:8])
}

// wantToday is today's answer to a request the move did not let through:
// betty's 503, Retry-After: 10, relayed, with no handover header.
func wantToday(t *testing.T, resp *http.Response, body string) {
	t.Helper()
	if resp.StatusCode != 503 || resp.Header.Get("Retry-After") != "10" || resp.Header.Get(HandoverHeader) != "" || !strings.Contains(body, "retry shortly") {
		t.Fatalf("%d %v %q, want today's answer (503, Retry-After: 10, no handover header)", resp.StatusCode, resp.Header, body)
	}
}

func equalMarks(got []bool, want ...bool) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// A body of known length up to 64 KiB, and no body at all, is copied whole
// before the first send, marked replayable, and replayed once to the holder
// the handover answer names, without the mark, byte for byte.
func TestReplayWholeCopyOnce(t *testing.T) {
	x := newRpScene(t)
	for _, tc := range []struct {
		name   string
		method string
		n      int
	}{
		{"POST 64 KiB", http.MethodPost, 64 << 10},
		{"POST 10 bytes", http.MethodPost, 10},
		{"POST empty", http.MethodPost, 0},
		{"GET", http.MethodGet, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b0, d0 := x.counts(t)
			var body []byte
			if tc.n >= 0 {
				body = rpBody(t, tc.n)
			}
			resp, got := x.post(t, tc.method, fwHost, "/echo-body", body, false)
			if resp.StatusCode != 200 || got != rpEcho("dora", body) {
				t.Fatalf("%d %q, want dora's echo %q", resp.StatusCode, got, rpEcho("dora", body))
			}
			if resp.Header.Get(HandoverHeader) != "" {
				t.Fatalf("the handover header reached the client: %v", resp.Header)
			}
			b, d := x.counts(t)
			if b-b0 != 1 || d-d0 != 1 {
				t.Fatalf("betty saw %d, dora %d; want one attempt each", b-b0, d-d0)
			}
			if m := x.drain.marks(); !equalMarks(m, true) {
				t.Fatalf("betty's hop marks %v, want [true]", m)
			}
			if m := x.doraAct.marks(); !equalMarks(m, false) {
				t.Fatalf("dora's hop marks %v, want [false]: the second attempt is never marked", m)
			}
		})
	}
	if n := x.bApp.n.Load(); n != 0 {
		t.Fatalf("betty's app saw %d requests, want none", n)
	}
	// The holder is cached: the first attempt's answer is noted naming dora,
	// then the second attempt's from dora.
	notes := x.first.noted()
	if len(notes) < 2 {
		t.Fatalf("notes %v", notes)
	}
	last := notes[len(notes)-2:]
	if last[0].res.Ref != "betty" || last[0].res.Status != 503 || last[0].res.Holder != "dora" || last[1].res.Ref != "dora" || last[1].res.Status != 200 {
		t.Fatalf("notes %+v, want betty's 503 naming dora, then dora's 200", last)
	}
}

// Over 64 KiB, and of unknown length however small, a body is not copied:
// it streams as today, unmarked, and gets today's answer.
func TestReplayNotWholeGetsTodaysAnswer(t *testing.T) {
	x := newRpScene(t)
	for _, tc := range []struct {
		name    string
		n       int
		chunked bool
	}{
		{"64 KiB + 1", 64<<10 + 1, false},
		{"1 MiB", 1 << 20, false},
		{"10 bytes chunked", 10, true},
		{"1 MiB chunked", 1 << 20, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b0, d0 := x.counts(t)
			resp, body := x.post(t, http.MethodPost, fwHost, "/echo-body", rpBody(t, tc.n), tc.chunked)
			wantToday(t, resp, body)
			b, d := x.counts(t)
			if b-b0 != 1 || d-d0 != 0 {
				t.Fatalf("betty saw %d, dora %d; want one attempt, to betty", b-b0, d-d0)
			}
			if m := x.drain.marks(); !equalMarks(m, false) {
				t.Fatalf("betty's hop marks %v, want [false]", m)
			}
		})
	}
}

// rpRaw sends one raw HTTP/1.1 request to annie's door and returns the
// connection's reader.
func (x *rpScene) rawConn(t *testing.T, host string) (*tls.Conn, *bufio.Reader) {
	t.Helper()
	raw, err := net.DialTimeout("tcp", x.a.tlsAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := tls.Client(raw, &tls.Config{ServerName: host, RootCAs: x.ca.pool, MinVersion: tls.VersionTLS12})
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(15 * time.Second))
	return c, bufio.NewReader(c)
}

// A chunked body with trailers, on the wire: not replayable, today's
// answer.
func TestReplayChunkedWithTrailers(t *testing.T) {
	x := newRpScene(t)
	c, br := x.rawConn(t, fwHost)
	fmt.Fprintf(c, "POST /echo-body HTTP/1.1\r\nHost: %s\r\nTransfer-Encoding: chunked\r\nTrailer: X-Sum\r\n\r\na\r\n0123456789\r\n0\r\nX-Sum: 1\r\n\r\n", fwHost)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	wantToday(t, resp, string(b))
	if _, d := x.counts(t); d != 0 {
		t.Fatalf("dora saw %d requests, want none", d)
	}
	if m := x.drain.marks(); !equalMarks(m, false) {
		t.Fatalf("betty's hop marks %v, want [false]", m)
	}
}

// Expect: 100-continue: annie asks for the body (100 Continue), copies it
// whole, and the replay delivers it byte for byte.
func TestReplayExpectContinue(t *testing.T) {
	x := newRpScene(t)
	body := rpBody(t, 2048)
	c, br := x.rawConn(t, fwHost)
	fmt.Fprintf(c, "POST /echo-body HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\nExpect: 100-continue\r\n\r\n", fwHost, len(body))
	line, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 100") {
		t.Fatalf("interim: %q %v, want 100 Continue", line, err)
	}
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if l == "\r\n" {
			break
		}
	}
	c.Write(body)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(got) != rpEcho("dora", body) {
		t.Fatalf("%d %q, want dora's echo", resp.StatusCode, got)
	}
	if b, d := x.counts(t); b != 1 || d != 1 {
		t.Fatalf("betty saw %d, dora %d", b, d)
	}
}

// No replay after a connection reset, or after any answer but the
// handover answer: the request gets today's answer, from one attempt.
func TestReplayNeverAfterOtherAnswers(t *testing.T) {
	x := newRpScene(t)
	x.drain.set("", "dora")
	for _, tc := range []struct {
		name, path string
		status     int
	}{
		{"connection reset", "/reset", http.StatusBadGateway},
		{"the holder's 503 naming another box", "/platform-held?ref=dora", 503},
		{"an app's 503", "/holder?ref=dora", 503},
		{"a 200", "/echo-body", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b0, d0 := x.counts(t)
			resp, _ := x.post(t, http.MethodPost, fwHost, tc.path, rpBody(t, 100), false)
			if resp.StatusCode != tc.status {
				t.Fatalf("%d, want %d", resp.StatusCode, tc.status)
			}
			b, d := x.counts(t)
			if b-b0 != 1 || d-d0 != 0 {
				t.Fatalf("betty saw %d, dora %d; want one attempt", b-b0, d-d0)
			}
		})
	}
}

// A handover answer to the second attempt gets today's answer, and the
// request is never sent a third time.
func TestReplaySecondAttemptHandoverGetsTodaysAnswer(t *testing.T) {
	x := newRpScene(t)
	x.doraAct.set("all", "betty")
	resp, body := x.post(t, http.MethodPost, fwHost, "/echo-body", rpBody(t, 10), false)
	wantToday(t, resp, body)
	if b, d := x.counts(t); b != 1 || d != 1 {
		t.Fatalf("betty saw %d, dora %d; want exactly two attempts", b, d)
	}
	if dl := x.dialled(); len(dl) != 2 {
		t.Fatalf("dials %v, want two", dl)
	}
}

// A ref naming this box serves the request here, through the ordinary
// local path, with the body intact.
func TestReplayRefNamingThisBoxServesLocally(t *testing.T) {
	x := newRpScene(t)
	x.drain.set("handover", "annie")
	body := rpBody(t, 1000)
	resp, got := x.post(t, http.MethodPost, fwHost, "/echo-body", body, false)
	if resp.StatusCode != 200 || got != rpEcho("annie", body) {
		t.Fatalf("%d %q, want annie's own echo", resp.StatusCode, got)
	}
	if b, d := x.counts(t); b != 1 || d != 0 {
		t.Fatalf("betty saw %d, dora %d", b, d)
	}
	if dl := x.dialled(); len(dl) != 1 {
		t.Fatalf("dials %v, want only betty", dl)
	}
}

// A ref that is not in this box's view, or does not parse, gets today's
// answer.
func TestReplayRefNotInViewGetsTodaysAnswer(t *testing.T) {
	x := newRpScene(t)
	for _, tc := range []struct{ name, ref string }{
		{"unknown box", "zed"},
		{"another region", "dora"},
		{"no ref", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "another region" {
				x.publishDora(t, "us")
				defer x.publishDora(t, "ie")
			}
			x.drain.set("handover", tc.ref)
			b0, d0 := x.counts(t)
			resp, body := x.post(t, http.MethodPost, fwHost, "/echo-body", rpBody(t, 10), false)
			wantToday(t, resp, body)
			b, d := x.counts(t)
			if b-b0 != 1 || d-d0 != 0 {
				t.Fatalf("betty saw %d, dora %d", b-b0, d-d0)
			}
		})
	}
}

// An alias request is replayed like any other, under the alias's name.
func TestReplayAliasRequest(t *testing.T) {
	x := newRpScene(t)
	body := rpBody(t, 300)
	resp, got := x.post(t, http.MethodPost, hoAlias, "/echo-body", body, false)
	if resp.StatusCode != 200 || got != rpEcho("dora", body) {
		t.Fatalf("%d %q, want dora's echo", resp.StatusCode, got)
	}
	if b, d := x.counts(t); b != 1 || d != 1 {
		t.Fatalf("betty saw %d, dora %d", b, d)
	}
}

// A marked held-stream request follows the handover answer from memory:
// no lock read on annie, and nothing woken.
func TestReplayMarkedStreamFromMemory(t *testing.T) {
	x := newRpScene(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+fwHost+"/events?carlos_hold=1", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := x.a.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	resp.Body.Close()
	if b, d := x.counts(t); b != 1 || d != 1 {
		t.Fatalf("betty saw %d, dora %d; want the stream followed to dora", b, d)
	}
	if n := x.first.asked.Load(); n != 0 {
		t.Fatalf("annie asked ForwardTarget %d times, want 0 (memory only)", n)
	}
	if n := x.first.mem.Load(); n != 1 {
		t.Fatalf("annie asked memory %d times, want 1", n)
	}
	if m := x.drain.marks(); !equalMarks(m, true) {
		t.Fatalf("betty's marks %v", m)
	}
}

// Cross-region: a backhaul first box (dennis, region us) sends a request
// to annie (eu), which is moving the host and answers a marked hop with
// the handover naming betty (eu). A bodyless request is marked and sent
// to betty once; a request with a body is never marked, streams, and gets
// today's answer (ruling 2026-11-09, inside §25.8's narrowed guarantee).
// No test hook: the real backhaul, with no HA metadata on dennis.
func newRpBackhaul(t *testing.T) (*BackhaulHolderScene, *rpMover) {
	t.Helper()
	mv := &rpMover{fwAct: &fwAct{}, mode: "handover", ref: "betty"}
	app := fwApp(t, "annie")
	rt := registry.Route{Host: HAForwardHost, Kind: "instance", Hibernate: true, Addr: app.srv.Listener.Addr().String(), Status: "ready", Account: "abc", App: "shop"}
	s := NewBackhaulHolderScene(t, t.TempDir(), mv, rt)
	if err := s.first.reg.SetHA(HAForwardHost); err != nil {
		t.Fatal(err)
	}
	if err := s.first.edge.Reload(); err != nil {
		t.Fatal(err)
	}
	return s, mv
}

// send is a POST of body (chunked: unknown length) from dennis, or a GET
// when body is nil.
func (s *BackhaulHolderScene) send(t *testing.T, body []byte, chunked bool) (int, http.Header, string) {
	t.Helper()
	method := http.MethodPost
	var rd io.Reader = bytes.NewReader(body)
	if chunked {
		rd = io.MultiReader(bytes.NewReader(body))
	}
	if body == nil {
		method, rd = http.MethodGet, nil
	}
	req, err := http.NewRequest(method, "https://"+HAForwardHost+"/echo-body", rd)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.sender.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func TestReplayCrossRegionThroughBackhaul(t *testing.T) {
	t.Run("bodyless GET, followed once", func(t *testing.T) {
		s, mv := newRpBackhaul(t)
		var body []byte
		status, h, got := s.send(t, nil, false)
		if status != 200 || got != rpEcho("holder", body) || h.Get(HandoverHeader) != "" {
			t.Fatalf("%d %v %q, want betty's echo", status, h, got)
		}
		if a, b := s.Counts(); a != 1 || b != 1 {
			t.Fatalf("calls=%d/%d, want one attempt each", a, b)
		}
		if m := mv.marks(); !equalMarks(m, true) {
			t.Fatalf("annie's marks %v, want [true]", m)
		}
		// The holder is cached: the next request goes straight to betty.
		if status, _, got := s.send(t, nil, false); status != 200 || got != rpEcho("holder", body) {
			t.Fatalf("next: %d %q", status, got)
		}
		if a, b := s.Counts(); a != 1 || b != 2 {
			t.Fatalf("calls=%d/%d, want the cached holder", a, b)
		}
	})
	for _, tc := range []struct {
		name    string
		n       int
		chunked bool
		ref     string
	}{
		{"POST 10 bytes, not replayed", 10, false, "betty"},
		{"POST 64 KiB, not replayed", 64 << 10, false, "betty"},
		{"64 KiB + 1", 64<<10 + 1, false, "betty"},
		{"1 MiB", 1 << 20, false, "betty"},
		{"10 bytes chunked", 10, true, "betty"},
		{"GET, ref not in view", -1, false, "zed"},
		{"GET, ref naming the first box", -1, false, "dennis"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, mv := newRpBackhaul(t)
			mv.set("handover", tc.ref)
			var body []byte
			if tc.n >= 0 {
				body = rpBody(t, tc.n)
			}
			status, h, got := s.send(t, body, tc.chunked)
			if status != 503 || h.Get("Retry-After") != "10" || h.Get(HandoverHeader) != "" {
				t.Fatalf("%d %v %q, want today's answer", status, h, got)
			}
			if a, b := s.Counts(); a != 1 || b != 0 {
				t.Fatalf("calls=%d/%d, want one attempt", a, b)
			}
			if m, want := mv.marks(), body == nil; !equalMarks(m, want) {
				t.Fatalf("annie's marks %v, want [%v]: only a bodyless request is marked", m, want)
			}
		})
	}
	t.Run("a second-attempt handover gets today's answer", func(t *testing.T) {
		s, _ := newRpBackhaul(t)
		second := &rpMover{fwAct: &fwAct{}, mode: "all", ref: "annie"}
		rt := registry.Route{Host: HAForwardHost, Kind: "instance", Hibernate: true, Addr: s.app.srv.Listener.Addr().String(), Status: "ready", Account: "abc", App: "shop"}
		s.HolderActivator(t, second, rt)
		if err := s.holder.reg.SetHA(HAForwardHost); err != nil {
			t.Fatal(err)
		}
		if err := s.holder.edge.Reload(); err != nil {
			t.Fatal(err)
		}
		status, h, got := s.send(t, nil, false)
		if status != 503 || h.Get("Retry-After") != "10" || h.Get(HandoverHeader) != "" {
			t.Fatalf("%d %v %q, want today's answer", status, h, got)
		}
		if a, b := s.Counts(); a != 1 || b != 1 {
			t.Fatalf("calls=%d/%d, want exactly two attempts", a, b)
		}
		if m := second.marks(); !equalMarks(m, false) {
			t.Fatalf("betty's marks %v, want [false]", m)
		}
	})
}

// A ref that is in view but fails name authority: a peer publishes the
// name for another owner, and dora claims nothing for it.
func TestReplayRefFailsNameAuthority(t *testing.T) {
	x := newRpScene(t)
	m := x.a.edge.homes.Load()
	rt := registry.Route{Host: fwHost, Account: "abc", App: "shop"}
	if !m.handoverAuthority(rt, "dora") {
		t.Fatal("an unpublished name in view: refused, want allowed")
	}
	putJSON(t, x.seed, "control/edges/dora.json", fmt.Sprintf(
		`{"v":1,"box":"dora","eip":%q,"region":"ie","placement":"p","generation":%q,"data_bucket":"bkt","secrets_key_fp":"fp","hosts":{%q:{"role":"home","account":"abc","app":"other"}}}`,
		rpDoraEIP, time.Now().UTC().Format(time.RFC3339), fwHost))
	refreshHomeMap(t, x.a.homes)
	if m.handoverAuthority(rt, "dora") {
		t.Fatal("dora claims the name for another app: allowed, want refused")
	}
	putJSON(t, x.seed, "control/edges/dora.json", fmt.Sprintf(
		`{"v":1,"box":"dora","eip":%q,"region":"ie","placement":"p","generation":%q,"data_bucket":"bkt","secrets_key_fp":"fp","hosts":{%q:{"role":"home","account":"abc","app":"shop"}}}`,
		rpDoraEIP, time.Now().UTC().Format(time.RFC3339), fwHost))
	refreshHomeMap(t, x.a.homes)
	if !m.handoverAuthority(rt, "dora") {
		t.Fatal("dora claims the name for this owner: refused, want allowed")
	}
	if m.handoverAuthority(rt, "zed") {
		t.Fatal("a box with no claim for a published name: allowed, want refused")
	}
}

// H3: one counter per request, two attempts, never a third; a request
// with no counter is on its last attempt.
func TestForwardAttemptsBudget(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "https://"+fwHost+"/", nil)
	if n, ok := nextForwardAttempt(r); n != maxForwardAttempts || !ok {
		t.Fatalf("no counter: %d %v, want the last attempt", n, ok)
	}
	r = withForwardAttempts(r)
	if again := withForwardAttempts(r); again != r {
		t.Fatal("a second install replaced the counter")
	}
	for want := 1; want <= 3; want++ {
		n, ok := nextForwardAttempt(r)
		if n != want || ok != (want <= 2) {
			t.Fatalf("attempt %d: %d %v", want, n, ok)
		}
	}
}

// H2: only no body, or a known length of at most 64 KiB, is copied
// (bufferBody with replay); an unreadable body is refused; nothing else is
// read at all.
func TestCopyWholeBody(t *testing.T) {
	e := &Edge{}
	for _, tc := range []struct {
		name    string
		n       int64
		te      []string
		short   bool
		want    bool
		wantErr bool
	}{
		{"none", 0, nil, false, true, false},
		{"64 KiB", 64 << 10, nil, false, true, false},
		{"64 KiB + 1", 64<<10 + 1, nil, false, false, false},
		{"unknown length", -1, nil, false, false, false},
		{"chunked", 10, []string{"chunked"}, false, false, false},
		{"short", 10, nil, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &countingReader{r: bytes.NewReader(make([]byte, max(tc.n, 0)))}
			if tc.short {
				src.r = bytes.NewReader(make([]byte, 3))
			}
			r := httptest.NewRequest(http.MethodPost, "https://"+fwHost+"/", nil)
			r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(src), tc.n, tc.te
			c, ok := e.bufferBody(httptest.NewRecorder(), r, true)
			if ok == tc.wantErr || (c != nil) != tc.want {
				t.Fatalf("copy %v refused %v", c != nil, !ok)
			}
			if !tc.want && !tc.wantErr && src.n != 0 {
				t.Fatalf("read %d bytes of a body that is not replayable", src.n)
			}
			if c != nil {
				out := c.request(r, true)
				b, _ := io.ReadAll(out.Body)
				if int64(len(b)) != tc.n || out.Header.Get(ReplayableHeader) != "1" || r.Header.Get(ReplayableHeader) != "" {
					t.Fatalf("copy %d bytes, marks %q/%q", len(b), out.Header.Get(ReplayableHeader), r.Header.Get(ReplayableHeader))
				}
				if second := c.request(r, false); second.Header.Get(ReplayableHeader) != "" {
					t.Fatal("the second attempt is marked")
				}
			}
		})
	}
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// Cross-region name authority: a holder in the destination's region view
// that claims the name for another owner is not followed.
func TestReplayCrossRegionNameAuthority(t *testing.T) {
	s, _ := newRpBackhaul(t)
	m := s.sender.edge.homes.Load()
	owner, ok := m.Owner(HAForwardHost)
	if !ok {
		t.Fatal("no owner")
	}
	o := backhaulOwnerOf(owner)
	if _, ok := m.handoverAlternative(HAForwardHost, "betty", "annie", o, time.Now()); !ok {
		t.Fatal("betty serves the owner's name in annie's region: refused, want allowed")
	}
	other := o
	other.app = "other"
	if _, ok := m.handoverAlternative(HAForwardHost, "betty", "annie", other, time.Now()); ok {
		t.Fatal("another owner: allowed, want refused")
	}
	for _, ref := range []string{"dennis", "zed", ""} {
		if _, ok := m.handoverAlternative(HAForwardHost, ref, "annie", o, time.Now()); ok {
			t.Fatalf("ref %q: allowed, want refused", ref)
		}
	}
	s.HolderFile(t, "hosts", map[string]any{"elsewhere.test": map[string]any{"role": "home", "account": "abc", "app": "shop"}})
	if _, ok := m.handoverAlternative(HAForwardHost, "betty", "annie", o, time.Now()); ok {
		t.Fatal("betty no longer claims the name: allowed, want refused")
	}
	status, h, got := s.send(t, nil, false) // a GET: marked, so only authority stops the follow
	if status != 503 || h.Get("Retry-After") != "10" || h.Get(HandoverHeader) != "" {
		t.Fatalf("%d %v %q, want today's answer", status, h, got)
	}
	if a, b := s.Counts(); a != 1 || b != 0 {
		t.Fatalf("calls=%d/%d, want no follow", a, b)
	}
}

// A handover answer to a first attempt that was not marked (the body was
// not copied whole) is never followed, however the draining box answers:
// there is nothing to send again.
func TestReplayUnmarkedFirstAttemptNeverFollowed(t *testing.T) {
	t.Run("in region", func(t *testing.T) {
		x := newRpScene(t)
		x.drain.set("all", "dora")
		resp, body := x.post(t, http.MethodPost, fwHost, "/echo-body", rpBody(t, 10), true)
		wantToday(t, resp, body)
		if b, d := x.counts(t); b != 1 || d != 0 {
			t.Fatalf("betty saw %d, dora %d", b, d)
		}
	})
	t.Run("cross region", func(t *testing.T) {
		s, mv := newRpBackhaul(t)
		mv.set("all", "betty")
		status, h, got := s.send(t, rpBody(t, 10), true)
		if status != 503 || h.Get("Retry-After") != "10" || h.Get(HandoverHeader) != "" {
			t.Fatalf("%d %v %q, want today's answer", status, h, got)
		}
		if a, b := s.Counts(); a != 1 || b != 0 {
			t.Fatalf("calls=%d/%d, want one attempt", a, b)
		}
	})
}

// In region, end to end: a ref in view that fails name authority gets
// today's answer.
func TestReplayRefFailsNameAuthorityEndToEnd(t *testing.T) {
	x := newRpScene(t)
	putJSON(t, x.seed, "control/edges/dora.json", fmt.Sprintf(
		`{"v":1,"box":"dora","eip":%q,"region":"ie","placement":"p","generation":%q,"data_bucket":"bkt","secrets_key_fp":"fp","hosts":{%q:{"role":"home","account":"abc","app":"other"}}}`,
		rpDoraEIP, time.Now().UTC().Format(time.RFC3339), fwHost))
	refreshHomeMap(t, x.a.homes)
	resp, body := x.post(t, http.MethodPost, fwHost, "/echo-body", rpBody(t, 10), false)
	wantToday(t, resp, body)
	if b, d := x.counts(t); b != 1 || d != 0 {
		t.Fatalf("betty saw %d, dora %d", b, d)
	}
}

// The largest replayable body, again and again: the draining box reads it
// before its handover answer (drainReplayable), so the answer is never
// lost to the reset of a connection closed with the body unread.
func TestReplayLargestBodyIsReliable(t *testing.T) {
	x := newRpScene(t)
	for i := range 20 {
		body := rpBody(t, 64<<10)
		resp, got := x.post(t, http.MethodPost, fwHost, "/echo-body", body, false)
		if resp.StatusCode != 200 || got != rpEcho("dora", body) {
			t.Fatalf("round %d: %d %q, want dora's echo", i, resp.StatusCode, got)
		}
	}
}

// P3: Expect: 100-continue on local service. A handover naming this box
// serves the copy here, and the client sees exactly one 100 Continue
// before the final answer.
func TestReplayExpectContinueServedLocally(t *testing.T) {
	x := newRpScene(t)
	x.drain.set("handover", "annie")
	body := rpBody(t, 2048)
	c, br := x.rawConn(t, fwHost)
	fmt.Fprintf(c, "POST /echo-body HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\nExpect: 100-continue\r\n\r\n", fwHost, len(body))
	line, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 100") {
		t.Fatalf("interim: %q %v, want 100 Continue", line, err)
	}
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if l == "\r\n" {
			break
		}
	}
	c.Write(body)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(got) != rpEcho("annie", body) {
		t.Fatalf("%d %q, want annie's own echo after one 100 Continue", resp.StatusCode, got)
	}
	if b, d := x.counts(t); b != 1 || d != 0 {
		t.Fatalf("betty saw %d, dora %d", b, d)
	}
}

// A backhauled request for a host that is not HA keeps streaming its body
// to the app: the app reads the first bytes before the client has sent the
// rest, known length and small as the body is.
func TestBackhaulNonHAStillStreams(t *testing.T) {
	const host = "stream.backhaul.test"
	first := make(chan string, 1)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 5)
		if _, err := io.ReadFull(r.Body, buf); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		first <- string(buf)
		rest, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s%s", buf, rest)
	}))
	t.Cleanup(app.Close)
	s := newBackhaulSceneWith(t, backhaulSceneExtra{
		homeRoutes:  []registry.Route{{Host: host, Kind: "service", Addr: app.Listener.Addr().String(), Status: "ready"}},
		certs:       []string{host},
		homeEntries: map[string]string{host: `{"role":"home"}`},
	})
	s.converge(t)
	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, "https://"+host+"/up", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = 10
	type result struct {
		status int
		body   string
		err    error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := s.b.client.Do(req)
		if err != nil {
			done <- result{err: err}
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		done <- result{resp.StatusCode, string(b), nil}
	}()
	pw.Write([]byte("hello"))
	select {
	case got := <-first:
		if got != "hello" {
			t.Fatalf("first bytes %q", got)
		}
	case <-time.After(5 * time.Second):
		pw.Close()
		t.Fatal("the app saw nothing before the client finished: the backhaul buffered a non-HA body")
	}
	pw.Write([]byte("world"))
	pw.Close()
	r := <-done
	if r.err != nil || r.status != 200 || r.body != "helloworld" {
		t.Fatalf("%d %q %v", r.status, r.body, r.err)
	}
}

// Fix round 3: after relaying an early closing answer, the forwarding box
// closes the client connection within about a second, even while the
// client withholds the rest of its body. In region and across regions.
func TestEarlyAnswerClosesAStalledClient(t *testing.T) {
	stalled := func(t *testing.T, addr, host string, pool *x509.CertPool) {
		t.Helper()
		raw, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		c := tls.Client(raw, &tls.Config{ServerName: host, RootCAs: pool, MinVersion: tls.VersionTLS12})
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		fmt.Fprintf(c, "POST /echo-body HTTP/1.1\r\nHost: %s\r\nContent-Length: 100000\r\n\r\n0123456789", host)
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("no answer: %v", err)
		}
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 503 || resp.Header.Get("Retry-After") != "10" || !resp.Close {
			t.Fatalf("%d %v %q %v, want today's 503, connection closing", resp.StatusCode, resp.Header, b, err)
		}
		answered := time.Now()
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := br.ReadByte(); err != io.EOF {
			t.Fatalf("the connection stayed open while the client withheld its body: %v", err)
		}
		if waited := time.Since(answered); waited > exitLingerBound+500*time.Millisecond {
			t.Fatalf("closed %v after the answer, want about %v", waited, exitLingerBound)
		}
	}
	t.Run("in region", func(t *testing.T) {
		x := newRpScene(t)
		stalled(t, x.a.tlsAddr, fwHost, x.ca.pool)
	})
	t.Run("cross region", func(t *testing.T) {
		s, _ := newRpBackhaul(t)
		stalled(t, s.sender.tlsAddr, HAForwardHost, backhaulRootCAs)
	})
}

// Fix round 4: the cleanup bound applies only once the answer is relayed.
// An ordinary closing answer that streams for about 3 s, while the client
// withholds its body, reaches the client whole; EOF follows within about
// a second. In region and across regions.
func TestEarlyAnswerRelaysASlowAnswerWhole(t *testing.T) {
	slow := func(t *testing.T, addr, host string, pool *x509.CertPool) {
		t.Helper()
		raw, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		c := tls.Client(raw, &tls.Config{ServerName: host, RootCAs: pool, MinVersion: tls.VersionTLS12})
		defer c.Close()
		c.SetDeadline(time.Now().Add(15 * time.Second))
		start := time.Now()
		fmt.Fprintf(c, "POST /slow-close HTTP/1.1\r\nHost: %s\r\nContent-Length: 100000\r\n\r\n0123456789", host)
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("no answer: %v", err)
		}
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 || string(b) != rpSlowBody() || !resp.Close {
			t.Fatalf("%d %v closing=%v, %d of %d bytes after %v: %v; want the whole slow answer, connection closing",
				resp.StatusCode, resp.Header, resp.Close, len(b), len(rpSlowBody()), time.Since(start), err)
		}
		if took := time.Since(start); took < (rpSlowChunks-1)*rpSlowEvery {
			t.Fatalf("the answer took %v; the witness needs one longer than %v", took, (rpSlowChunks-1)*rpSlowEvery)
		}
		answered := time.Now()
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := br.ReadByte(); err != io.EOF {
			t.Fatalf("the connection stayed open while the client withheld its body: %v", err)
		}
		if waited := time.Since(answered); waited > exitLingerBound+500*time.Millisecond {
			t.Fatalf("closed %v after the answer, want about %v", waited, exitLingerBound)
		}
	}
	t.Run("in region", func(t *testing.T) {
		x := newRpScene(t)
		x.drain.set("", "dora")
		slow(t, x.a.tlsAddr, fwHost, x.ca.pool)
	})
	t.Run("cross region", func(t *testing.T) {
		s, mv := newRpBackhaul(t)
		mv.set("", "betty")
		slow(t, s.sender.tlsAddr, HAForwardHost, backhaulRootCAs)
	})
}

// firstReadSize is a body that records the buffer its first Read is given
// and then ends, having sent one byte of what its Content-Length promised.
type firstReadSize struct{ first int }

func (f *firstReadSize) Read(p []byte) (int, error) {
	if f.first == 0 {
		f.first = len(p)
		p[0] = 'x'
		return 1, nil
	}
	return 0, io.EOF
}

// The copy's memory follows the bytes that arrive, not the length the
// client claims (O4 round 1, H5-M5's family): a client that promises
// replayBodyLimit and sends nothing more did not make the edge hold
// replayBodyLimit bytes for it while it waited.
func TestCopyWholeBodyGrowsWithTheBody(t *testing.T) {
	src := &firstReadSize{}
	r := httptest.NewRequest(http.MethodPost, "https://"+fwHost+"/", nil)
	r.Body, r.ContentLength = io.NopCloser(src), replayBodyLimit
	if _, ok := (&Edge{}).bufferBody(httptest.NewRecorder(), r, true); ok {
		t.Fatal("a short body copied")
	}
	if src.first > 4<<10 {
		t.Fatalf("the first read had a %d-byte buffer ready for a body that had sent nothing; want it to grow as bytes arrive", src.first)
	}
}
