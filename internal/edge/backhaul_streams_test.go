package edge

// Two pools per destination box (#1535): an upgraded hop (a WebSocket) holds
// its slot for the life of the socket, so a hop the home answers with 101
// moves from the request pool to a stream pool of its own, and open sockets
// can never fill the request pool that ordinary hops share.

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// backhaulStreamCap sets the stream pool's cap for one test and restores it
// after, the seam backhaulCap gives the request pool.
func backhaulStreamCap(t *testing.T, n int64) {
	t.Helper()
	old := backhaulMaxStreams.Load()
	backhaulMaxStreams.Store(n)
	t.Cleanup(func() { backhaulMaxStreams.Store(old) })
}

func poolCount(m *sync.Map, box string) int64 {
	v, ok := m.Load(box)
	if !ok {
		return 0
	}
	return v.(*atomic.Int64).Load()
}

// The defaults, and the share scaled to a quarter of a small cap.
func TestBackhaulPoolDefaults(t *testing.T) {
	if defaultBackhaulMaxInflight != 64 {
		t.Fatalf("defaultBackhaulMaxInflight = %d, want 64 (main's)", defaultBackhaulMaxInflight)
	}
	if defaultBackhaulMaxStreams != 128 {
		t.Fatalf("defaultBackhaulMaxStreams = %d, want 128", defaultBackhaulMaxStreams)
	}
	if backhaulClientShare != 8 || backhaulStreamClientShare != 64 {
		t.Fatalf("shares = %d, %d, want 8, 64", backhaulClientShare, backhaulStreamClientShare)
	}
	for _, tc := range []struct {
		share int
		limit int64
		want  int
	}{
		{8, defaultBackhaulMaxInflight, 8},
		{64, defaultBackhaulMaxStreams, 32},
		{64, 256, 64},
		{8, 64, 8},
		{64, 100, 25},
		{64, 8, 2},
		{8, 8, 2},
		{64, 3, 1},
		{8, 1, 1},
		{8, 0, 1},
	} {
		if got := backhaulShare(tc.share, tc.limit); got != tc.want {
			t.Errorf("backhaulShare(%d, %d) = %d, want %d", tc.share, tc.limit, got, tc.want)
		}
	}
	e := &Edge{}
	if p := e.requestPool(); p.limit != backhaulMaxInflight.Load() || p.share != backhaulShare(backhaulClientShare, p.limit) {
		t.Fatalf("request pool %d/%d", p.limit, p.share)
	}
	if p := e.streamPool(); p.limit != backhaulMaxStreams.Load() || p.share != backhaulShare(backhaulStreamClientShare, p.limit) {
		t.Fatalf("stream pool %d/%d", p.limit, p.share)
	}
}

// The stream knob follows the request knob's rules: unset, unparseable and
// non-positive all mean the default, never uncapped and never zero.
func TestBackhaulMaxStreamsFromEnv(t *testing.T) {
	const name = "CARLOS_BACKHAUL_MAX_STREAMS"
	ambient, had := os.LookupEnv(name)
	t.Cleanup(func() {
		if had {
			os.Setenv(name, ambient)
			return
		}
		os.Unsetenv(name)
	})
	for _, tc := range []struct {
		set  bool
		raw  string
		want int
	}{
		{set: false, want: defaultBackhaulMaxStreams},
		{set: true, raw: "", want: defaultBackhaulMaxStreams},
		{set: true, raw: "  ", want: defaultBackhaulMaxStreams},
		{set: true, raw: "lots", want: defaultBackhaulMaxStreams},
		{set: true, raw: "0", want: defaultBackhaulMaxStreams},
		{set: true, raw: "-1", want: defaultBackhaulMaxStreams},
		{set: true, raw: "4096", want: 4096},
		{set: true, raw: " 16 ", want: 16},
	} {
		if tc.set {
			t.Setenv(name, tc.raw)
		} else {
			os.Unsetenv(name)
		}
		if got := backhaulStreamsFromEnv(); got != tc.want {
			t.Fatalf("%s=%q (set=%v) → %d, want %d", name, tc.raw, tc.set, got, tc.want)
		}
	}
}

// Streams filling their pool take nothing from the request pool, and the
// request pool full takes nothing from the stream pool.
func TestBackhaulPoolsAreSeparate(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "local.test")
	backhaulCap(t, 2)
	backhaulStreamCap(t, 3)
	for i := 0; i < 3; i++ {
		rel, ok, shed := e.backhaulAcquireStream("betty", keyed(""))
		if !ok || shed {
			t.Fatalf("stream %d: ok=%v shed=%v", i+1, ok, shed)
		}
		t.Cleanup(rel)
	}
	if _, ok, _ := e.backhaulAcquireStream("betty", keyed("")); ok {
		t.Fatal("a fourth stream was admitted over a cap of 3")
	}
	for i := 0; i < 2; i++ {
		rel, ok, _ := e.backhaulAcquire("betty", keyed(""))
		if !ok {
			t.Fatalf("request %d refused while only streams were held", i+1)
		}
		t.Cleanup(rel)
	}
	if _, ok, _ := e.backhaulAcquire("betty", keyed("")); ok {
		t.Fatal("a third request was admitted over a cap of 2")
	}
	if got := poolCount(&e.backhaulInflight, "betty"); got != 2 {
		t.Fatalf("request pool = %d, want 2", got)
	}
	if got := poolCount(&e.backhaulStreamInflight, "betty"); got != 3 {
		t.Fatalf("stream pool = %d, want 3", got)
	}
}

// One client opening many sockets is refused its share of a busy stream
// pool while another client still gets streams. Requests are not affected.
func TestBackhaulStreamShare(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "local.test")
	e.rateMode = RateEnforce
	backhaulStreamCap(t, 256)
	const a, b = "203.0.113.1/32", "203.0.113.2/32"
	for i := 0; i < 64; i++ { // unkeyed: a quarter of the pool
		rel, ok, _ := e.backhaulAcquireStream("betty", keyed(""))
		if !ok {
			t.Fatalf("unkeyed stream %d refused", i+1)
		}
		t.Cleanup(rel)
	}
	for i := 0; i < backhaulStreamClientShare; i++ {
		rel, ok, shed := e.backhaulAcquireStream("betty", keyed(a))
		if !ok || shed {
			t.Fatalf("A's stream %d: ok=%v shed=%v", i+1, ok, shed)
		}
		t.Cleanup(rel)
	}
	if _, ok, shed := e.backhaulAcquireStream("betty", keyed(a)); ok || !shed {
		t.Fatalf("A over its share of a half-full stream pool: ok=%v shed=%v, want a fair-share refusal", ok, shed)
	}
	if got := poolCount(&e.backhaulStreamInflight, "betty"); got != 64+int64(backhaulStreamClientShare) {
		t.Fatalf("stream pool = %d after the refusal, want %d: the refusal must roll back", got, 64+backhaulStreamClientShare)
	}
	rel, ok, shed := e.backhaulAcquireStream("betty", keyed(b))
	if !ok || shed {
		t.Fatalf("B: ok=%v shed=%v, want a stream", ok, shed)
	}
	rel()
	rel, ok, shed = e.backhaulAcquire("betty", keyed(a))
	if !ok || shed {
		t.Fatalf("A's ordinary request: ok=%v shed=%v, want the request pool's slot", ok, shed)
	}
	rel()
}

// In a busy stream pool a client may hold exactly backhaulStreamClientShare
// sockets, not the request pool's 8: a browser with several tabs open is
// one visitor, not a flood.
func TestBackhaulStreamShareInABusyPool(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "local.test")
	e.rateMode = RateEnforce
	backhaulStreamCap(t, 256)
	for i := 0; i < 128; i++ { // half full before A arrives
		rel, ok, _ := e.backhaulAcquireStream("betty", keyed(""))
		if !ok {
			t.Fatalf("unkeyed stream %d refused", i+1)
		}
		t.Cleanup(rel)
	}
	const a = "203.0.113.1/32"
	for i := 0; i < backhaulStreamClientShare; i++ {
		rel, ok, shed := e.backhaulAcquireStream("betty", keyed(a))
		if !ok || shed {
			t.Fatalf("A's socket %d in a busy pool: ok=%v shed=%v, want admitted up to %d", i+1, ok, shed, backhaulStreamClientShare)
		}
		t.Cleanup(rel)
	}
	if _, ok, shed := e.backhaulAcquireStream("betty", keyed(a)); ok || !shed {
		t.Fatalf("A's socket %d: ok=%v shed=%v, want the fair-share refusal", backhaulStreamClientShare+1, ok, shed)
	}
}

// A lowered cap scales the share down with it: at a cap of 8 one client may
// hold 2 once the pool is half used, in either pool, not 8 or 64.
func TestBackhaulShareScalesWithASmallCap(t *testing.T) {
	for name, acquire := range map[string]func(*Edge) func(string, hopVisitor) (func(), bool, bool){
		"request": func(e *Edge) func(string, hopVisitor) (func(), bool, bool) { return e.backhaulAcquire },
		"stream":  func(e *Edge) func(string, hopVisitor) (func(), bool, bool) { return e.backhaulAcquireStream },
	} {
		e, _, _ := hopEdge(t, "annie", "local.test")
		e.rateMode = RateEnforce
		backhaulCap(t, 8)
		backhaulStreamCap(t, 8)
		take := acquire(e)
		for i := 0; i < 4; i++ {
			rel, ok, _ := take("betty", keyed(""))
			if !ok {
				t.Fatalf("%s: unkeyed slot %d refused", name, i+1)
			}
			t.Cleanup(rel)
		}
		for i := 0; i < 2; i++ {
			rel, ok, shed := take("betty", keyed("203.0.113.1/32"))
			if !ok || shed {
				t.Fatalf("%s: A's slot %d: ok=%v shed=%v", name, i+1, ok, shed)
			}
			t.Cleanup(rel)
		}
		if _, ok, shed := take("betty", keyed("203.0.113.1/32")); ok || !shed {
			t.Fatalf("%s: A's third slot at a cap of 8: ok=%v shed=%v, want the share (2) refused", name, ok, shed)
		}
		if rel, ok, shed := take("betty", keyed("203.0.113.2/32")); !ok || shed {
			t.Fatalf("%s: B: ok=%v shed=%v, want a slot", name, ok, shed)
		} else {
			rel()
		}
	}
}

// Under half full, the stream share takes no part.
func TestBackhaulStreamShareQuiet(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "local.test")
	e.rateMode = RateEnforce
	backhaulStreamCap(t, 1024)
	for i := 0; i < backhaulStreamClientShare+10; i++ {
		rel, ok, shed := e.backhaulAcquireStream("betty", keyed("203.0.113.1/32"))
		if !ok || shed {
			t.Fatalf("stream %d under half full: ok=%v shed=%v", i+1, ok, shed)
		}
		t.Cleanup(rel)
	}
}

// Observe mode logs the refusal and admits; off takes no part.
func TestBackhaulStreamShareModes(t *testing.T) {
	for _, mode := range []RateMode{RateObserve, RateOff} {
		e, _, _ := hopEdge(t, "annie", "local.test")
		e.rateMode = mode
		backhaulStreamCap(t, 128)
		buf := captureLog(t)
		for i := 0; i < backhaulStreamClientShare+1; i++ {
			rel, err := e.backhaulStreamAt101("betty", "192.0.2.5", keyed("203.0.113.1/32"))
			if err != nil {
				t.Fatalf("mode %v stream %d: %v, want admitted", mode, i+1, err)
			}
			t.Cleanup(rel)
		}
		logged := strings.Contains(buf.String(), "would refuse")
		if logged != (mode == RateObserve) {
			t.Fatalf("mode %v: \"would refuse\" logged = %v: %s", mode, logged, buf.String())
		}
		if got := e.BackhaulSheds(); got.Requests+got.Streams+got.FairShare != 0 || (got.ByBox["betty"].Streams.WouldRefuse == 1) != (mode == RateObserve) {
			t.Fatalf("mode %v counted sheds %+v, want none: nothing was refused", mode, got)
		}
	}
}

// Every slot and share of both pools comes back, once, however often
// release is called.
func TestBackhaulPoolsReleaseOnce(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "local.test")
	e.rateMode = RateEnforce
	const key = "198.51.100.7/32"
	var rels []func()
	for i := 0; i < 8; i++ {
		for _, acquire := range []func(string, hopVisitor) (func(), bool, bool){e.backhaulAcquire, e.backhaulAcquireStream} {
			rel, ok, shed := acquire("betty", keyed(key))
			if !ok || shed {
				t.Fatalf("slot %d: ok=%v shed=%v", i+1, ok, shed)
			}
			rels = append(rels, rel)
		}
	}
	for _, rel := range rels {
		rel()
		rel()
	}
	for name, m := range map[string]*sync.Map{"request": &e.backhaulInflight, "stream": &e.backhaulStreamInflight} {
		if got := poolCount(m, "betty"); got != 0 {
			t.Fatalf("%s pool = %d after every release, want 0", name, got)
		}
	}
	for name, m := range map[string]*sync.Map{"request": &e.backhaulShares, "stream": &e.backhaulStreamShares} {
		sv, _ := m.Load("betty")
		if got := sv.(interface{ Held(string) int }).Held(key); got != 0 {
			t.Fatalf("client still holds %d %s share(s) after every release", got, name)
		}
	}
}

// Contention on both pools, round by round: more contenders than slots start
// together, and at the barrier after every attempt the admitted holders are
// within the cap, every attempt was either admitted or refused and counted,
// each client's share count is its holders, and after the releases both
// pools and every share are back at zero. Run under -race.
func TestBackhaulPoolsUnderContention(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "local.test")
	e.rateMode = RateEnforce
	const slots, clients, perClient, rounds = 8, 4, 6, 25
	backhaulCap(t, slots)
	backhaulStreamCap(t, slots)
	peers := []string{"203.0.113.1", "203.0.113.2", "203.0.113.3", "203.0.113.4"}

	type attempt struct {
		release func()
		ok      bool
	}
	pools := []struct {
		name   string
		counts *sync.Map
		shares *sync.Map
		try    func(peer string) (func(), bool)
	}{
		{"request", &e.backhaulInflight, &e.backhaulShares, func(peer string) (func(), bool) {
			r := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
			r.RemoteAddr = net.JoinHostPort(peer, "40000")
			return e.backhaulAdmit(httptest.NewRecorder(), r, "192.0.2.5", "betty")
		}},
		{"stream", &e.backhaulStreamInflight, &e.backhaulStreamShares, func(peer string) (func(), bool) {
			rel, err := e.backhaulStreamAt101("betty", "192.0.2.5", keyed(peer+"/32"))
			return rel, err == nil
		}},
	}
	for _, p := range pools {
		before := e.BackhaulSheds()
		var refused int
		for round := 0; round < rounds; round++ {
			start := make(chan struct{})
			results := make([]attempt, clients*perClient)
			var wg sync.WaitGroup
			for i := range results {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					rel, ok := p.try(peers[i%clients])
					results[i] = attempt{rel, ok}
				}()
			}
			close(start)
			wg.Wait() // the barrier: every attempt has been admitted or refused
			admitted := 0
			perPeer := map[string]int{}
			for i, a := range results {
				if a.ok {
					admitted++
					perPeer[peers[i%clients]]++
				} else {
					refused++
				}
			}
			if admitted > slots {
				t.Fatalf("%s round %d: %d holders admitted over a cap of %d", p.name, round, admitted, slots)
			}
			if got := poolCount(p.counts, "betty"); got != int64(admitted) {
				t.Fatalf("%s round %d: pool count %d, %d holders", p.name, round, got, admitted)
			}
			sv, _ := p.shares.Load("betty")
			for _, peer := range peers {
				if got := sv.(interface{ Held(string) int }).Held(peer + "/32"); got != perPeer[peer] {
					t.Fatalf("%s round %d: %s's share count %d, %d holders", p.name, round, peer, got, perPeer[peer])
				}
			}
			for _, a := range results {
				if a.ok {
					a.release()
					a.release()
				}
			}
			if got := poolCount(p.counts, "betty"); got != 0 {
				t.Fatalf("%s round %d: pool count %d after every release", p.name, round, got)
			}
			for _, peer := range peers {
				if got := sv.(interface{ Held(string) int }).Held(peer + "/32"); got != 0 {
					t.Fatalf("%s round %d: %s still holds %d share(s)", p.name, round, peer, got)
				}
			}
		}
		after := e.BackhaulSheds()
		counted := after.Requests + after.Streams + after.FairShare - before.Requests - before.Streams - before.FairShare
		if counted != uint64(refused) {
			t.Fatalf("%s: %d refusals, %d counted", p.name, refused, counted)
		}
		if refused < rounds*(clients*perClient-slots) {
			t.Fatalf("%s: %d refusals over %d rounds of %d attempts at %d slots", p.name, refused, rounds, clients*perClient, slots)
		}
	}
}

// Each refusal is counted once by kind: the request pool's cap and share at
// admission, the stream pool's cap and share at the 101.
func TestBackhaulShedCounts(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "local.test")
	e.rateMode = RateEnforce
	backhaulCap(t, 4)
	backhaulStreamCap(t, 4)
	buf := captureLog(t)
	req := func(peer string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
		r.RemoteAddr = net.JoinHostPort(peer, "40000")
		return r
	}
	// At a cap of 4 the share is 1, from 2 held: A gets 2 while the pool is
	// quiet, then its third is refused.
	for i := 0; i < 2; i++ {
		rel, ok := e.backhaulAdmit(httptest.NewRecorder(), req(shareClientA), "192.0.2.5", "betty")
		if !ok {
			t.Fatalf("A's request %d refused", i+1)
		}
		t.Cleanup(rel)
	}
	rec := httptest.NewRecorder()
	if _, ok := e.backhaulAdmit(rec, req(shareClientA), "192.0.2.5", "betty"); ok || rec.Code != http.StatusTooManyRequests {
		t.Fatalf("A over its request share: ok=%v %d, want 429", ok, rec.Code)
	}
	for i := 0; i < 2; i++ {
		rel, ok, _ := e.backhaulAcquire("betty", keyed(""))
		if !ok {
			t.Fatalf("unkeyed request %d refused below the cap", i+1)
		}
		t.Cleanup(rel)
	}
	rec = httptest.NewRecorder()
	if _, ok := e.backhaulAdmit(rec, req(shareClientB), "192.0.2.5", "betty"); ok || rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "2" {
		t.Fatalf("over the request cap: ok=%v %d Retry-After %q, want 503 + 2", ok, rec.Code, rec.Header().Get("Retry-After"))
	}
	for i := 0; i < 2; i++ {
		rel, err := e.backhaulStreamAt101("betty", "192.0.2.5", keyed(shareClientA+"/32"))
		if err != nil {
			t.Fatalf("A's stream %d: %v", i+1, err)
		}
		t.Cleanup(rel)
	}
	if _, err := e.backhaulStreamAt101("betty", "192.0.2.5", keyed(shareClientA+"/32")); !errors.Is(err, errBackhaulStreamShare) {
		t.Fatalf("A over its stream share: %v", err)
	}
	for i := 0; i < 2; i++ {
		rel, err := e.backhaulStreamAt101("betty", "192.0.2.5", keyed(""))
		if err != nil {
			t.Fatalf("unkeyed stream %d: %v", i+1, err)
		}
		t.Cleanup(rel)
	}
	if _, err := e.backhaulStreamAt101("betty", "192.0.2.5", keyed("")); !errors.Is(err, errBackhaulStreamsBusy) {
		t.Fatalf("over the stream cap: %v", err)
	}
	got := e.BackhaulSheds()
	d := got.ByBox["betty"]
	if got.Requests != 1 || got.Streams != 1 || got.FairShare != 2 || len(got.ByBox) != 1 ||
		d.Requests.Cap != 1 || d.Requests.FairShare != 1 || d.Requests.WouldRefuse != 0 || d.Requests != d.Streams {
		t.Fatalf("BackhaulSheds = %+v, want one cap and one share refusal per pool", got)
	}
	out := buf.String()
	if !strings.Contains(out, "in-flight cap (4); answering 503 with Retry-After: 2") ||
		!strings.Contains(out, "stream cap (4 open WebSockets); answering 503 with Retry-After: 2") {
		t.Fatalf("log lacks a line for each saturated pool: %s", out)
	}
	if strings.ContainsAny(out, "—–") {
		t.Fatalf("a backhaul log line has a dash: %s", out)
	}
	// Four throttle keys: each pool's cap and each pool's share.
	if n := strings.Count(out, "occurrence #1"); n != 4 {
		t.Fatalf("%d first-occurrence lines, want 4: %s", n, out)
	}
}

// wsHome is a home edge that answers an upgrade with 101 and holds the
// socket open, echoing each line, until the test ends; any other request
// gets the ordinary body. With slow set it answers an upgrade request 200
// instead, with a body it finishes only when slow is closed.
func wsHome(t *testing.T, slow chan struct{}) http.Handler {
	t.Helper()
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "" {
			fmt.Fprint(w, homeEdgeBody)
			return
		}
		if slow != nil {
			fmt.Fprint(w, "first ")
			w.(http.Flusher).Flush()
			<-slow
			fmt.Fprint(w, "last")
			return
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		if buf.Flush() != nil {
			return
		}
		go func() { <-stop; conn.Close() }()
		for {
			line, err := buf.ReadString('\n')
			if err != nil {
				return
			}
			buf.WriteString("home:" + line)
			if buf.Flush() != nil {
				return
			}
		}
	})
}

// openBackhaulSocket opens one WebSocket-shaped upgrade through the sending
// edge at srv, from peer when it is not empty (rlPeerHeader), and returns
// the connection, or the refusal's response.
func openBackhaulSocket(t *testing.T, srv *httptest.Server, peer string) (net.Conn, *http.Response) {
	t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatalf("dial edge: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	if err := c.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	hdr := ""
	if peer != "" {
		hdr = rlPeerHeader + ": " + peer + "\r\n"
	}
	if _, err := fmt.Fprintf(c, "GET /cable HTTP/1.1\r\nHost: example.com\r\nConnection: keep-alive, Upgrade\r\nUpgrade: websocket\r\n%s\r\n", hdr); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("read handshake response: %v", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return nil, resp
	}
	if _, err := fmt.Fprint(c, "ping\n"); err != nil {
		t.Fatalf("write frame: %v", err)
	}
	if line, err := br.ReadString('\n'); err != nil || line != "home:ping\n" {
		t.Fatalf("echo = %q (%v), want home:ping", line, err)
	}
	return c, resp
}

// peerFront serves e behind a front that takes each request's peer address
// from rlPeerHeader, as shareScene does.
func peerFront(t *testing.T, e *Edge) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.Header.Get(rlPeerHeader); p != "" {
			r.Header.Del(rlPeerHeader)
			r.RemoteAddr = net.JoinHostPort(p, "40000")
		}
		e.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The incident, end to end through the real backhaul handler: more open
// WebSockets than the request pool has slots, each moved to the stream pool
// at its 101, and ordinary GETs to the same home box still succeed. Then the
// stream pool saturates: the next socket is refused before it dials with
// 503 + Retry-After 2, no slot leaks in either pool, and a socket that ends
// gives its slot back.
func TestBackhaulWebSocketsDoNotStarveRequests(t *testing.T) {
	e, m, _ := hopEdge(t, "annie", "local.test")
	const n = 3
	backhaulCap(t, n)
	backhaulStreamCap(t, n+2)
	rec, eip := fakeHomeEdge(t, wsHome(t, nil))
	homedOn(t, m, "betty", eip, "example.com")
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	get := backhaulGetter(t, e)

	var socks []net.Conn
	for i := 0; i < n+1; i++ {
		c, resp := openBackhaulSocket(t, srv, "")
		if c == nil {
			t.Fatalf("socket %d refused: %d", i+1, resp.StatusCode)
		}
		socks = append(socks, c)
	}
	if got := poolCount(&e.backhaulStreamInflight, "betty"); got != n+1 {
		t.Fatalf("stream pool = %d with %d sockets open, want %d", got, n+1, n+1)
	}
	if got := poolCount(&e.backhaulInflight, "betty"); got != 0 {
		t.Fatalf("request pool = %d with only sockets open, want 0: each gave its request slot back at its 101", got)
	}
	for i := 0; i < 2*n; i++ {
		resp, err := get("example.com")
		if err != nil {
			t.Fatalf("GET %d: %v", i+1, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != homeEdgeBody {
			t.Fatalf("GET %d with %d sockets open: %d %q, want the home's 200", i+1, n+1, resp.StatusCode, body)
		}
	}

	c, _ := openBackhaulSocket(t, srv, "") // the pool's last slot
	if c == nil {
		t.Fatal("socket n+2 refused below the stream cap")
	}
	socks = append(socks, c)
	homeSaw := rec.get().n
	_, refused := openBackhaulSocket(t, srv, "")
	if refused == nil || refused.StatusCode != http.StatusServiceUnavailable || refused.Header.Get("Retry-After") != "2" ||
		refused.Header.Get("X-Carlos-Answer") != "backhaul-streams-busy" {
		t.Fatalf("socket over the stream cap: %+v, want 503 + Retry-After 2 from backhaul-streams-busy", refused)
	}
	io.Copy(io.Discard, refused.Body)
	if rec.get().n != homeSaw {
		t.Fatal("the socket over a full stream pool reached the home: it must be refused before the dial")
	}
	if got := e.BackhaulSheds(); got.Streams != 1 || got.Requests != 0 {
		t.Fatalf("BackhaulSheds = %+v, want one stream shed", got)
	}
	waitFor(t, 10*time.Second, "the refused hop's request slot back", func() bool {
		return poolCount(&e.backhaulInflight, "betty") == 0
	})
	if got := poolCount(&e.backhaulStreamInflight, "betty"); got != n+2 {
		t.Fatalf("stream pool = %d after the refusal, want %d", got, n+2)
	}

	socks[0].Close()
	waitFor(t, 10*time.Second, "a closed socket's slot back", func() bool {
		return poolCount(&e.backhaulStreamInflight, "betty") == n+1
	})
	if c, resp := openBackhaulSocket(t, srv, ""); c == nil {
		t.Fatalf("socket after one closed: %d, want 101", resp.StatusCode)
	}
}

// The Upgrade header buys nothing: an upgrade request the home answers 200
// with a long body holds a request slot for its whole life and never a
// stream slot, and with the request pool full an upgrade request is refused
// like any other.
func TestBackhaulUpgradeRequestAnswered200StaysInRequestPool(t *testing.T) {
	e, m, _ := hopEdge(t, "annie", "local.test")
	slow := make(chan struct{})
	_, eip := fakeHomeEdge(t, wsHome(t, slow))
	homedOn(t, m, "betty", eip, "example.com")
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	c, resp := openBackhaulSocket(t, srv, "")
	if c != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("upgrade request answered 200: %+v", resp)
	}
	first := make([]byte, len("first "))
	if _, err := io.ReadFull(resp.Body, first); err != nil || string(first) != "first " {
		t.Fatalf("first chunk %q (%v)", first, err)
	}
	if got := poolCount(&e.backhaulInflight, "betty"); got != 1 {
		t.Fatalf("request pool = %d mid-body, want 1", got)
	}
	if got := poolCount(&e.backhaulStreamInflight, "betty"); got != 0 {
		t.Fatalf("stream pool = %d, want 0: no 101, no stream slot", got)
	}
	close(slow)
	if rest, err := io.ReadAll(resp.Body); err != nil || string(rest) != "last" {
		t.Fatalf("rest %q (%v)", rest, err)
	}
	waitFor(t, 10*time.Second, "the request slot back", func() bool {
		return poolCount(&e.backhaulInflight, "betty") == 0
	})

	backhaulCap(t, 1)
	rel, ok, _ := e.backhaulAcquire("betty", keyed(""))
	if !ok {
		t.Fatal("request slot refused")
	}
	t.Cleanup(rel)
	if c, resp := openBackhaulSocket(t, srv, ""); c != nil || resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "2" {
		t.Fatalf("upgrade request with the request pool full: %+v, want 503 + Retry-After 2", resp)
	}
}

// The stream share through the real handler with real client addresses: a
// client over its share of a busy stream pool gets the 429 at its 101,
// another client still gets sockets, and the refused hop leaks no slot.
func TestBackhaulStreamShareAt101(t *testing.T) {
	t.Setenv("CARLOS_RATE_LIMIT", "off")
	t.Setenv("CARLOS_BACKHAUL_FAIR_SHARE", "enforce")
	e, m, _ := hopEdge(t, "annie", "local.test")
	backhaulStreamCap(t, 8) // share 2, busy from 4 held
	_, eip := fakeHomeEdge(t, wsHome(t, nil))
	homedOn(t, m, "betty", eip, "example.com")
	srv := peerFront(t, e)

	for i := 0; i < 4; i++ {
		if c, resp := openBackhaulSocket(t, srv, shareClientB); c == nil {
			t.Fatalf("B's socket %d: %d", i+1, resp.StatusCode)
		}
	}
	for i := 0; i < 2; i++ {
		if c, resp := openBackhaulSocket(t, srv, shareClientA); c == nil {
			t.Fatalf("A's socket %d: %d", i+1, resp.StatusCode)
		}
	}
	_, resp := openBackhaulSocket(t, srv, shareClientA)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("A's third socket in a busy pool of 8: %d, want 429", resp.StatusCode)
	}
	if got := e.BackhaulSheds(); got.FairShare != 1 || got.Requests+got.Streams != 0 || got.ByBox["betty"].Streams.FairShare != 1 {
		t.Fatalf("BackhaulSheds = %+v, want one share refusal", got)
	}
	waitFor(t, 10*time.Second, "the refused hop's request slot back", func() bool {
		return poolCount(&e.backhaulInflight, "betty") == 0
	})
	if got := poolCount(&e.backhaulStreamInflight, "betty"); got != 6 {
		t.Fatalf("stream pool = %d, want the 6 open sockets", got)
	}
	if c, resp := openBackhaulSocket(t, srv, "203.0.113.9"); c == nil {
		t.Fatalf("another client's socket: %d, want 101", resp.StatusCode)
	}
}

// A door caller is the box's own traffic: no share at the 101 either.
func TestBackhaulStreamDoorExempt(t *testing.T) {
	e, _, _ := hopEdge(t, "annie", "local.test")
	e.rateMode = RateEnforce
	backhaulStreamCap(t, 8)
	r := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	r.RemoteAddr = net.JoinHostPort(shareClientA, "40000")
	r = r.WithContext(context.WithValue(r.Context(), doorCallerKey{}, doorCaller{Account: "shop", App: "web"}))
	key := e.backhaulVisitor(r).key
	for i := 0; i < 8; i++ {
		rel, err := e.backhaulStreamAt101("betty", "192.0.2.5", keyed(key))
		if err != nil {
			t.Fatalf("door caller's socket %d: %v", i+1, err)
		}
		t.Cleanup(rel)
	}
}

// armHopObserve runs fn once, on the first hop event named event: the
// moment after admission and before the dial (hopTo).
func armHopObserve(t *testing.T, event string, fn func()) {
	t.Helper()
	var once sync.Once
	hook := func(ev, _ string) {
		if ev == event {
			once.Do(fn)
		}
	}
	regionalObserve.Store(&hook)
	t.Cleanup(func() { regionalObserve.Store(nil) })
}

// The advisory check: with the stream pool already full, an upgrade request
// is refused before it dials or takes a request slot, while an ordinary GET
// to the same box is untouched.
func TestBackhaulUpgradeRefusedBeforeDialWhenStreamsFull(t *testing.T) {
	e, m, _ := hopEdge(t, "annie", "local.test")
	backhaulStreamCap(t, 1)
	rec, eip := fakeHomeEdge(t, wsHome(t, nil))
	homedOn(t, m, "betty", eip, "example.com")
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	rel, ok, _ := e.backhaulAcquireStream("betty", keyed(""))
	if !ok {
		t.Fatal("stream slot refused")
	}
	t.Cleanup(rel)

	c, resp := openBackhaulSocket(t, srv, "")
	if c != nil || resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "2" ||
		resp.Header.Get("X-Carlos-Answer") != "backhaul-streams-busy" {
		t.Fatalf("socket toward a full stream pool: %+v, want 503 + Retry-After 2 from backhaul-streams-busy", resp)
	}
	if n := rec.get().n; n != 0 {
		t.Fatalf("the home saw %d request(s), want none: no dial", n)
	}
	if got := e.BackhaulSheds(); got.Streams != 1 || got.Requests+got.FairShare != 0 || got.ByBox["betty"].Streams.Cap != 1 {
		t.Fatalf("BackhaulSheds = %+v, want one stream shed", got)
	}
	if got := poolCount(&e.backhaulInflight, "betty"); got != 0 {
		t.Fatalf("request pool = %d, want 0: the refusal took no request slot", got)
	}
	resp2, err := backhaulGetter(t, e)("example.com")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("GET with the stream pool full: %d, want 200", resp2.StatusCode)
	}
}

// The race the advisory check cannot see: the stream pool has room at
// admission and fills before the home's 101. The 101 is refused, the home
// was reached, and neither pool leaks.
func TestBackhaulStreamRaceRefusedAt101(t *testing.T) {
	for name, ua := range map[string]string{"browser": chromeUA, "crawler": googlebotUA} {
		t.Run(name, func(t *testing.T) { testStreamRaceRefusedAt101(t, ua) })
	}
}

// A crawler's refused 101 gives its place in the crawler lane back too.
func testStreamRaceRefusedAt101(t *testing.T, ua string) {
	t.Setenv(crawlerLaneEnv, "enforce")
	e, m, _ := hopEdge(t, "annie", "local.test")
	var lane int64
	if ua == googlebotUA {
		lane = 1
	}
	backhaulStreamCap(t, 1)
	rec, eip := fakeHomeEdge(t, wsHome(t, nil))
	homedOn(t, m, "betty", eip, "example.com")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("User-Agent", ua)
		e.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	armHopObserve(t, "backhaul", func() {
		if poolCount(&e.backhaulInflight, "betty") != 1 || laneHeld(e, "betty") != lane {
			t.Errorf("before the 101: requests %d, lane %d, want 1 and %d", poolCount(&e.backhaulInflight, "betty"), laneHeld(e, "betty"), lane)
		}
		rel, ok, _ := e.backhaulAcquireStream("betty", keyed(""))
		if !ok {
			t.Error("the racing stream slot was refused")
			return
		}
		t.Cleanup(rel)
	})

	c, resp := openBackhaulSocket(t, srv, "")
	if c != nil || resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("X-Carlos-Answer") != "backhaul-streams-busy" {
		t.Fatalf("socket that lost the race: %+v, want the 503 at its 101", resp)
	}
	if n := rec.get().n; n != 1 {
		t.Fatalf("the home saw %d request(s), want 1: refused at the 101", n)
	}
	if got := e.BackhaulSheds(); got.Streams != 1 || got.Requests+got.FairShare != 0 || got.ByBox["betty"].Streams.Cap != 1 {
		t.Fatalf("BackhaulSheds = %+v, want one stream shed", got)
	}
	waitFor(t, 10*time.Second, "the request slot back", func() bool {
		return poolCount(&e.backhaulInflight, "betty") == 0
	})
	if got := poolCount(&e.backhaulStreamInflight, "betty"); got != 1 {
		t.Fatalf("stream pool = %d, want only the racing slot", got)
	}
	if got := laneHeld(e, "betty"); got != 0 {
		t.Fatalf("lane = %d after the refused 101, want 0", got)
	}
}

// A forward whose destination answers 101 but whose stream slot is refused
// here is still noted as the destination's 101: a local refusal must not
// mark a healthy destination suspect.
func TestForwardHAStreamRefusalAt101NotesTheDestination101(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	backhaulStreamCap(t, 1)
	armHopObserve(t, "forward", func() {
		rel, ok, _ := x.a.edge.backhaulAcquireStream("betty", keyed(""))
		if !ok {
			t.Error("the racing stream slot was refused")
			return
		}
		t.Cleanup(rel)
	})
	raw, err := net.DialTimeout("tcp", x.a.tlsAddr, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := tls.Client(raw, &tls.Config{ServerName: fwHost, RootCAs: x.ca.pool, MinVersion: tls.VersionTLS12})
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "GET /socket HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", fwHost)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("X-Carlos-Answer") != "backhaul-streams-busy" {
		t.Fatalf("handshake = %d (%s), want the stream pool's 503", resp.StatusCode, resp.Header.Get("X-Carlos-Answer"))
	}
	laWaitFor(t, "the forward's note", func() bool { return len(x.aAct.noted()) == 1 })
	x.wantNote(t, fwNote{fwHost, ForwardResult{Outcome: ForwardDone, Ref: "betty", Status: http.StatusSwitchingProtocols}})
}
