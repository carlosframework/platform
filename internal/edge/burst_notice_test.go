package edge

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
)

// Probe-burst notices between edges (probe-burst plan Task 4, spec §4).
// Every box here is a real Edge behind a real TLS listener, each on its own
// loopback address and all on one port (backhaulPort), over one bucket that
// carries the mesh key, the certificates and every box's edges file, as
// boxes do. Every edge's limiter, and so every notice's clock, is one
// hand-driven clock, so ages, budgets and expiries are exact.

// noticeFile is one box's edges file in a scene.
type noticeFile struct {
	box, ip, host string
	// advertise is the burst_notices flag the file carries.
	advertise bool
}

// noticeEdge is one box of a noticeScene.
type noticeEdge struct {
	be   *backhaulEdge
	file *noticeFile
	rec  *lockedRecorder
	// at is the scene clock at each request for burstNoticePath that
	// reached this box's 443.
	mu sync.Mutex
	at []time.Time
	// wire is the body of each of those requests as it arrived.
	wire [][]byte
	// appNotice counts the requests for burstNoticePath this box's app
	// saw, and appBodies holds their bodies.
	appNotice atomic.Int64
	appBodies [][]byte
	// older makes the box's 443 behave as a build without the interceptor:
	// every request goes straight to the app, as that build's route lookup
	// would send it.
	older atomic.Bool
}

func (x *noticeEdge) edge() *Edge { return x.be.live.Load().edge }

func (x *noticeEdge) wireBodies() [][]byte {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.wire)
}

func (x *noticeEdge) appSaw() [][]byte {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.appBodies)
}

func (x *noticeEdge) arrivals() []time.Time {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.at)
}

type noticeScene struct {
	bucket string
	seed   release.Store
	ca     *e2eCA
	clock  *burstClock
	port   string
	files  []*noticeFile
	boxes  []*noticeEdge
	key    []byte
}

// newNoticeScene is an empty deployment in block mode, holding a mesh key
// when key is set.
func newNoticeScene(t *testing.T, key bool) *noticeScene {
	t.Helper()
	e2eQuietLogs(t)
	t.Setenv("CARLOS_EDGE_PROTECT", "block")
	s := &noticeScene{bucket: t.TempDir(), ca: newE2ECA(t), clock: newBurstClock()}
	s.seed = release.NewDirStore(s.bucket)
	if key {
		if err := MintMeshKey(context.Background(), s.seed); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// listen opens ip on the scene's one port, choosing it on the first call
// and pointing the backhaul dial and its trust there.
func (s *noticeScene) listen(t *testing.T, ip string) net.Listener {
	t.Helper()
	port := s.port
	if port == "" {
		port = "0"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, port))
	if err != nil && s.port == "" {
		// A platform that holds only 127.0.0.1 (macOS by default).
		t.Skipf("no loopback address %s to listen on: %v", ip, err)
	}
	if err != nil {
		t.Fatalf("listen on %s:%s: %v", ip, port, err)
	}
	if s.port == "" {
		_, s.port, _ = net.SplitHostPort(ln.Addr().String())
		oldPort, oldCAs := backhaulPort, backhaulRootCAs
		backhaulPort, backhaulRootCAs = s.port, s.ca.pool
		t.Cleanup(func() { backhaulPort, backhaulRootCAs = oldPort, oldCAs })
	}
	return ln
}

// add boots a box serving host (acct/app) from an app that answers 404 to
// everything, behind its own TLS listener on ip.
func (s *noticeScene) add(t *testing.T, box, ip, host, acct, app string, advertise bool) *noticeEdge {
	t.Helper()
	x := &noticeEdge{file: &noticeFile{box: box, ip: ip, host: host, advertise: advertise}, rec: &lockedRecorder{}}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == burstNoticePath {
			b, _ := io.ReadAll(r.Body)
			x.mu.Lock()
			x.appBodies = append(x.appBodies, b)
			x.mu.Unlock()
			x.appNotice.Add(1)
		}
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "the app's own 404")
	}))
	t.Cleanup(backend.Close)
	toApp := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: backend.Listener.Addr().String()})
	be := &backhaulEdge{store: release.NewDirStore(s.bucket), reg: openReg(t), box: box}
	if err := be.reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: backend.Listener.Addr().String(),
		Status: "ready", Account: acct, App: app}); err != nil {
		t.Fatal(err)
	}
	be.local = autocert.DirCache(t.TempDir())
	tlsCfg := be.boot(t)
	be.edge.burst = newBurstLimiter(s.clock.now)
	be.edge.EnableRequestRecords(x.rec)
	t.Cleanup(be.edge.notices.stopAll)
	x.be = be

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == burstNoticePath {
			x.mu.Lock()
			x.at = append(x.at, s.clock.now())
			x.mu.Unlock()
			// The body as it is read, never read ahead: a stalled body must
			// stall the edge, not this tap.
			var wire bytes.Buffer
			r.Body = struct {
				io.Reader
				io.Closer
			}{io.TeeReader(r.Body, &wire), r.Body}
			defer func() {
				x.mu.Lock()
				x.wire = append(x.wire, wire.Bytes())
				x.mu.Unlock()
			}()
		}
		if x.older.Load() {
			toApp.ServeHTTP(w, r)
			return
		}
		be.live.Load().edge.ServeHTTP(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = s.listen(t, ip)
	srv.TLS = tlsCfg
	srv.StartTLS()
	t.Cleanup(srv.Close)
	s.ca.publish(t, s.seed, host)
	s.files = append(s.files, x.file)
	s.boxes = append(s.boxes, x)
	return x
}

// addStalled is a box that accepts connections on ip and never answers.
func (s *noticeScene) addStalled(t *testing.T, box, ip, host string) {
	t.Helper()
	ln := s.listen(t, ip)
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			c.Close()
		}
	})
	s.files = append(s.files, &noticeFile{box: box, ip: ip, host: host, advertise: true})
}

// publish writes every box's edges file and brings every edge's mirror
// and home map up to date.
func (s *noticeScene) publish(t *testing.T) {
	t.Helper()
	for _, f := range s.files {
		flag := ""
		if f.advertise {
			flag = `"burst_notices":true,`
		}
		putJSON(t, s.seed, "control/edges/"+f.box+".json", fmt.Sprintf(
			`{"v":1,"box":%q,"eip":%q,%s"hosts":{%q:{"role":"home"}}}`, f.box, f.ip, flag, f.host))
	}
	for _, x := range s.boxes {
		if err := x.be.mirror.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		refreshHomeMap(t, x.be.homes)
	}
	s.key, _ = s.boxes[0].be.homes.meshKeys()
}

// noticeClient is the i'th scanner address.
func noticeClient(i int) string {
	return fmt.Sprintf("198.18.%d.%d", i/250, i%250+1)
}

func noticePrefix(t *testing.T, ip string) netip.Prefix {
	t.Helper()
	return netip.MustParsePrefix(ip + "/32")
}

// trip has client ask x's app for burstThreshold missing catalogue paths,
// which trips it on x.
func (s *noticeScene) trip(t *testing.T, x *noticeEdge, client string) {
	t.Helper()
	for i := range burstThreshold {
		r := httptest.NewRequest(http.MethodGet, "http://"+x.file.host+scanPath(i), nil)
		r.RemoteAddr = net.JoinHostPort(client, "40000")
		x.edge().ServeHTTP(httptest.NewRecorder(), r)
	}
	if _, _, ok := x.edge().burst.cooling(noticePrefix(t, client)); !ok {
		t.Fatalf("%s did not trip on %s", client, x.file.box)
	}
}

// post sends a notice body to x's ServeHTTP with auth (none when "").
func (x *noticeEdge) post(auth, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "http://"+x.file.host+burstNoticePath, strings.NewReader(body))
	if auth != "" {
		r.Header.Set(burstNoticeAuthHeader, auth)
	}
	w := httptest.NewRecorder()
	x.edge().ServeHTTP(w, r)
	return w
}

// seal is a notice as a sender puts it on the wire for to: plain sealed
// under key at ts, and the signature over the sealed body.
func seal(t *testing.T, key []byte, to string, ts time.Time, plain string) (auth, body string) {
	t.Helper()
	b, err := sealBurstNotice(key, to, ts, []byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	return signBurstNotice(key, to, ts, b), string(b)
}

func noticeBody(client string, until time.Time, from, ref string) string {
	return fmt.Sprintf(`{"client":%q,"until":%d,"from":%q,"ref":%q}`, client, until.Unix(), from, ref)
}

// transmitted is how many notices x has put on the wire, answered or not.
func transmitted(x *noticeEdge) int64 {
	st := x.edge().notices.stats()
	return st.Sent + st.Failed
}

// A client that trips on annie is refused on betty, on betty's own app,
// with the record saying the cool-down started on another app: in block
// mode, and in the default mode since the promotion (#491).
func TestBurstNoticeAppliesOnThePeer(t *testing.T) {
	for _, protect := range []string{"block", ""} {
		t.Run("mode "+cmp.Or(protect, "default"), func(t *testing.T) {
			s := newNoticeScene(t, true)
			t.Setenv("CARLOS_EDGE_PROTECT", protect)
			burstNoticeAppliesOnThePeer(t, s)
		})
	}
}

func burstNoticeAppliesOnThePeer(t *testing.T, s *noticeScene) {
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	s.publish(t)

	const client = "203.0.113.7"
	s.trip(t, a, client)
	until, _, _ := a.edge().burst.cooling(noticePrefix(t, client))
	waitFor(t, 5*time.Second, "betty applies the notice", func() bool {
		_, _, ok := b.edge().burst.cooling(noticePrefix(t, client))
		return ok
	})
	if got, from, _ := b.edge().burst.cooling(noticePrefix(t, client)); !got.Equal(until) || from != "" {
		t.Fatalf("betty cools %s until %v (from %q), want %v from a notice", client, got, from, until)
	}
	if st := b.edge().notices.stats(); st.Accepted != 1 {
		t.Fatalf("betty accepted %d notices, want 1", st.Accepted)
	}

	r := httptest.NewRequest(http.MethodGet, "http://"+b.file.host+scanPath(0), nil)
	r.RemoteAddr = net.JoinHostPort(client, "40000")
	w := httptest.NewRecorder()
	b.edge().ServeHTTP(w, r)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("betty answered %d to a cooling client's catalogue request, want 429", w.Code)
	}
	ms := b.rec.matches()
	if len(ms) == 0 {
		t.Fatal("betty filed no match for the refusal")
	}
	m := ms[len(ms)-1]
	if m.Tier != reqrec.TierBurst || m.Kind != reqrec.KindBlock || m.CooldownFrom != reqrec.CooldownFromOtherApp || !m.CooldownUntil.Equal(until) {
		t.Fatalf("betty's match %+v, want a burst block from %q until %v", m, reqrec.CooldownFromOtherApp, until)
	}
	// Betty applied it and did not tell anyone back.
	if n := transmitted(b); n != 0 {
		t.Fatalf("betty transmitted %d notices for a notice it received", n)
	}
}

// Review Focus 2: a forged, replayed or misdirected notice is refused and
// counted, and applies nothing.
func TestBurstNoticeRefusesForgery(t *testing.T) {
	s := newNoticeScene(t, true)
	s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	s.publish(t)
	now := s.clock.now()
	other := make([]byte, len(s.key))
	rand.Read(other)

	cases := []struct {
		name   string
		key    []byte
		to     string
		ts     time.Time
		client string
		until  time.Time
	}{
		{"wrong key", other, "betty", now, "203.0.113.1", now.Add(burstCooldown)},
		{"stale timestamp", s.key, "betty", now.Add(-31 * time.Second), "203.0.113.2", now.Add(burstCooldown)},
		{"timestamp ahead", s.key, "betty", now.Add(31 * time.Second), "203.0.113.3", now.Add(burstCooldown)},
		{"another receiver", s.key, "carol", now, "203.0.113.4", now.Add(burstCooldown)},
		{"until 11 minutes ahead", s.key, "betty", now, "203.0.113.5", now.Add(11 * time.Minute)},
		{"until passed", s.key, "betty", now, "203.0.113.6", now.Add(-time.Second)},
		{"a /24", s.key, "betty", now, "203.0.113.0/24", now.Add(burstCooldown)},
		{"a v4-mapped /128", s.key, "betty", now, "::ffff:203.0.113.8/128", now.Add(burstCooldown)},
		{"an IPv6 /64 not masked", s.key, "betty", now, "2001:db8:1:2::1/64", now.Add(burstCooldown)},
	}
	for _, c := range cases {
		client := c.client
		if !strings.Contains(client, "/") {
			client += "/32"
		}
		if w := b.post(seal(t, c.key, c.to, c.ts, noticeBody(client, c.until, "annie", "x"))); w.Code != http.StatusNotFound {
			t.Errorf("%s: answered %d, want 404", c.name, w.Code)
		}
	}
	// A valid signature over a different body.
	_, body := seal(t, s.key, "betty", now, noticeBody("203.0.113.9/32", now.Add(burstCooldown), "annie", "x"))
	sig, _ := seal(t, s.key, "betty", now, noticeBody("203.0.113.10/32", now.Add(burstCooldown), "annie", "x"))
	if w := b.post(sig, body); w.Code != http.StatusNotFound {
		t.Errorf("a signature over another body: answered %d, want 404", w.Code)
	}
	for i := 1; i <= 10; i++ {
		if _, _, ok := b.edge().burst.cooling(noticePrefix(t, fmt.Sprintf("203.0.113.%d", i))); ok {
			t.Errorf("203.0.113.%d is cooling on betty after a refused notice", i)
		}
	}
	st := b.edge().notices.stats()
	if st.Accepted != 0 || st.RefusedAuth != 5 || st.RefusedUntil != 2 || st.RefusedNotice != 3 {
		t.Fatalf("betty's counts %+v, want 5 auth, 2 until and 3 notice refusals", st)
	}

	// The same shape, properly signed, applies: the refusals above were the
	// faults and nothing else.
	if w := b.post(seal(t, s.key, "betty", now, noticeBody("203.0.113.11/32", now.Add(burstCooldown), "annie", "x"))); w.Code != http.StatusNoContent {
		t.Fatalf("a valid notice: answered %d, want 204", w.Code)
	}
	if _, _, ok := b.edge().burst.cooling(noticePrefix(t, "203.0.113.11")); !ok {
		t.Fatal("a valid notice did not apply")
	}
}

// A box without the mesh key (a fleet box) neither sends nor accepts.
func TestBurstNoticeNoKeyNoSendNoAccept(t *testing.T) {
	s := newNoticeScene(t, false)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	s.publish(t)
	if len(s.key) != 0 {
		t.Fatal("test bug: the scene has a mesh key")
	}
	s.trip(t, a, "203.0.113.7")
	if st := a.edge().notices.stats(); st != (burstNoticeStats{}) {
		t.Fatalf("annie with no key counted %+v, want nothing at all", st)
	}
	if n := a.edge().notices.peerCount(); n != 0 {
		t.Fatalf("annie with no key started %d peer senders", n)
	}

	key := make([]byte, 32)
	rand.Read(key)
	now := s.clock.now()
	if w := b.post(seal(t, key, "betty", now, noticeBody("203.0.113.8/32", now.Add(burstCooldown), "annie", "x"))); w.Code != http.StatusNotFound {
		t.Fatalf("betty with no key answered %d, want 404", w.Code)
	}
	if _, _, ok := b.edge().burst.cooling(noticePrefix(t, "203.0.113.8")); ok {
		t.Fatal("betty with no key applied a notice")
	}
	if st := b.edge().notices.stats(); st.RefusedNoKey != 1 || st.Accepted != 0 {
		t.Fatalf("betty's counts %+v, want one no-key refusal", st)
	}
	if got := len(b.arrivals()); got != 0 {
		t.Fatalf("betty saw %d notices from a box with no key", got)
	}
}

// Review Focus 3: the sender transmits at most 120 notices in a minute
// whatever the trips, and the rest are dropped and counted; a receiver
// applies at most 600 in a minute and counts the rest.
func TestBurstNoticeCaps(t *testing.T) {
	s := newNoticeScene(t, true)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	c := s.add(t, "carol", "127.0.0.13", "docs.example.com", "bab", "docs", true)
	d := s.add(t, "dora", "127.0.0.14", "news.example.com", "bdk", "news", true)
	s.publish(t)
	peers := []*noticeEdge{b, c, d}

	for i := range 50 {
		s.trip(t, a, noticeClient(i))
	}
	waitFor(t, 10*time.Second, "every notice sent or dropped", func() bool {
		st := a.edge().notices.stats()
		return st.Sent+st.Failed+st.OverBudget == 150
	})
	got := 0
	for _, p := range peers {
		got += len(p.arrivals())
	}
	st := a.edge().notices.stats()
	if got != 120 || st.Sent != 120 || st.Failed != 0 {
		t.Fatalf("peers saw %d notices (stats %+v), want exactly 120 transmitted", got, st)
	}
	// 50 trips to three peers is 150 messages: 120 sent, 30 kept local (ten
	// trips' worth), every one counted.
	if st.OverBudget != 30 || st.Overflow != 0 || st.Stale != 0 {
		t.Fatalf("annie's counts %+v, want 30 dropped over the budget", st)
	}

	// The receiver's cap, in a fresh minute.
	s.clock.advance(61 * time.Second)
	now := s.clock.now()
	before := b.edge().notices.stats().Accepted
	applied, refused := 0, 0
	for i := range 610 {
		client := fmt.Sprintf("198.19.%d.%d", i/250, i%250+1)
		switch w := b.post(seal(t, s.key, "betty", now, noticeBody(client+"/32", now.Add(burstCooldown), "annie", "x"))); w.Code {
		case http.StatusNoContent:
			applied++
		case http.StatusNotFound:
			refused++
		default:
			t.Fatalf("notice %d answered %d", i, w.Code)
		}
	}
	bst := b.edge().notices.stats()
	if applied != 600 || refused != 10 || bst.Accepted-before != 600 || bst.RefusedCap != 10 {
		t.Fatalf("applied %d refused %d (stats %+v), want 600 applied and 10 refused over the cap", applied, refused, bst)
	}
	if _, _, ok := b.edge().burst.cooling(noticePrefix(t, "198.19.2.110")); ok {
		t.Fatal("the 610th notice applied")
	}
}

// R3-1: a peer whose edges file does not say burst_notices (an older
// release) is sent nothing, and its app never sees the notice path.
func TestBurstNoticeOnlyToAdvertisingPeers(t *testing.T) {
	s := newNoticeScene(t, true)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	c := s.add(t, "carol", "127.0.0.13", "docs.example.com", "bab", "docs", false)
	s.publish(t)

	s.trip(t, a, "203.0.113.7")
	waitFor(t, 5*time.Second, "the notice to betty", func() bool { return transmitted(a) == 1 })
	if st := a.edge().notices.stats(); st.Sent != 1 {
		t.Fatalf("annie's counts %+v, want one notice sent", st)
	}
	if n := len(b.arrivals()); n != 1 {
		t.Fatalf("betty saw %d notices, want 1", n)
	}
	if n := len(c.arrivals()); n != 0 || c.appNotice.Load() != 0 {
		t.Fatalf("carol, which does not advertise, saw %d notices and its app %d", n, c.appNotice.Load())
	}
	if _, _, ok := c.edge().burst.cooling(noticePrefix(t, "203.0.113.7")); ok {
		t.Fatal("carol is cooling the client")
	}

	// The flag is the only thing that kept carol out: once its file says
	// so, it is sent the next one.
	c.file.advertise = true
	s.publish(t)
	s.trip(t, a, "203.0.113.8")
	waitFor(t, 5*time.Second, "the notices to betty and carol", func() bool { return transmitted(a) == 3 })
	if n := len(c.arrivals()); n != 1 || c.appNotice.Load() != 0 {
		t.Fatalf("carol saw %d notices once it advertised (its app %d), want 1 (0)", n, c.appNotice.Load())
	}
}

// #491 follow-up: a peer that leaves while a notice for it waits for a slot
// in the budget is dropped at dispatch, not sent once the slot frees, and
// its worker stops then rather than on the next trip. A peer that stayed
// still gets its notice.
func TestBurstNoticeDepartedPeerStopsAtDispatch(t *testing.T) {
	s := newNoticeScene(t, true)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	c := s.add(t, "carol", "127.0.0.13", "docs.example.com", "bab", "docs", true)
	s.publish(t)
	stats := func() burstNoticeStats { return a.edge().notices.stats() }
	peers := func() int {
		n := a.edge().notices
		n.mu.Lock()
		defer n.mu.Unlock()
		return len(n.peers)
	}

	// 60 trips 50 s in use the whole budget; one more 105 s in waits for the
	// slots that free at 110 s, one notice per peer.
	s.clock.advance(50 * time.Second)
	for i := range 60 {
		s.trip(t, a, noticeClient(i))
	}
	waitFor(t, 10*time.Second, "120 notices sent", func() bool { return stats().Sent == 120 })
	s.clock.advance(55 * time.Second)
	s.trip(t, a, noticeClient(60))
	time.Sleep(300 * time.Millisecond)
	if st := stats(); st.Sent != 120 || st.Gone != 0 || peers() != 2 {
		t.Fatalf("counts %+v, %d peers while two notices wait for a slot", st, peers())
	}

	// Betty stops advertising notices while hers waits.
	b.file.advertise = false
	s.publish(t)
	s.clock.advance(5*time.Second + 100*time.Millisecond)
	waitFor(t, 5*time.Second, "carol's notice sent and betty's dropped", func() bool {
		st := stats()
		return st.Sent == 121 && st.Gone == 1
	})
	if n := len(b.arrivals()); n != 60 {
		t.Fatalf("betty saw %d notices, want the 60 sent before she left", n)
	}
	if n := len(c.arrivals()); n != 61 {
		t.Fatalf("carol saw %d notices, want 61", n)
	}
	waitFor(t, 5*time.Second, "betty's worker gone", func() bool { return peers() == 1 })
}

// Astra R1 P2: a worker checking its peer never prunes with a home map
// older than the one a newer peer was created from. The worker waits on
// n.mu while sendBurstNotices, holding it, sees betty arrive in a newer
// snapshot and creates her peer; once the worker has the lock, betty stays.
// With the snapshot read before the lock the worker would prune her.
func TestBurstPeerCurrentNeverPrunesWithAnOlderSnapshot(t *testing.T) {
	file := func(box, eip, host string) edgesFileView {
		return edgesFileView{V: 1, Box: box, EIP: eip, BurstNotices: true, Hosts: map[string]edgesHostView{host: {Role: "home"}}}
	}
	annie, betty, carol := file("annie", "192.0.2.11", "shop.example.com"), file("betty", "192.0.2.12", "blog.example.com"), file("carol", "192.0.2.13", "docs.example.com")
	m := &homeMap{snap: &homeSnapshot{read: true, files: map[string]edgesFileView{
		"control/edges/annie.json": annie, "control/edges/carol.json": carol,
	}}}
	e := &Edge{box: "annie"}
	e.homes.Store(m)
	n := newBurstNotices()
	peer := func(box string) *burstPeer {
		return &burstPeer{box: box, q: make(chan burstNotice, 1), stop: make(chan struct{})}
	}
	carolPeer := peer("carol")
	n.peers["carol"] = carolPeer

	n.mu.Lock()
	done := make(chan bool, 1)
	go func() { done <- e.burstPeerCurrent(n, carolPeer) }()
	// Long enough for the worker to reach the lock (and, read in the old
	// order, the snapshot without betty).
	time.Sleep(200 * time.Millisecond)
	m.mu.Lock()
	m.snap = &homeSnapshot{read: true, files: map[string]edgesFileView{
		"control/edges/annie.json": annie, "control/edges/betty.json": betty, "control/edges/carol.json": carol,
	}}
	m.mu.Unlock()
	targets := n.targetsLocked(m.snapshot(), e.box, false)
	if len(targets) != 2 {
		t.Fatalf("targets %+v, want betty and carol", targets)
	}
	bettyPeer := peer("betty")
	n.peers["betty"] = bettyPeer
	n.mu.Unlock()

	if !<-done {
		t.Fatal("carol, still a peer, was reported gone")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.peers["betty"] != bettyPeer {
		t.Fatal("betty's new peer was pruned with the older snapshot")
	}
	select {
	case <-bettyPeer.stop:
		t.Fatal("betty's worker was stopped")
	default:
	}
}

// R3-2: the budget is taken at dispatch, over any 60 s and not per
// calendar minute, and a notice that cannot be sent within 10 s of its
// trip is dropped and counted.
func TestBurstNoticeBudgetAtDispatch(t *testing.T) {
	s := newNoticeScene(t, true)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	c := s.add(t, "carol", "127.0.0.13", "docs.example.com", "bab", "docs", true)
	d := s.add(t, "dora", "127.0.0.14", "news.example.com", "bdk", "news", true)
	s.publish(t)
	peers := []*noticeEdge{b, c, d}
	next := 0
	trips := func(n int) {
		t.Helper()
		for range n {
			s.trip(t, a, noticeClient(next))
			next++
		}
	}
	stats := func() burstNoticeStats { return a.edge().notices.stats() }

	// The clock starts on a minute. 40 trips 50 s in use the whole budget.
	s.clock.advance(50 * time.Second)
	trips(40)
	waitFor(t, 10*time.Second, "120 notices sent", func() bool { return stats().Sent == 120 })

	// 61 s in, a new calendar minute: a per-minute counter would send these.
	// The window still holds 120, the next slot is 49 s away, so all 30
	// are dropped at once.
	s.clock.advance(11 * time.Second)
	trips(10)
	waitFor(t, 5*time.Second, "30 notices over the budget", func() bool { return stats().OverBudget == 30 })

	// 105 s in, the next slot (110 s) is within 10 s of the trip, so its
	// three notices wait for it. The clock then moves past their 10 s and
	// they are dropped as stale, unsent.
	s.clock.advance(44 * time.Second)
	trips(1)
	time.Sleep(300 * time.Millisecond)
	if st := stats(); st.Sent != 120 || st.Stale != 0 || st.OverBudget != 30 {
		t.Fatalf("counts %+v while three notices wait for a slot", st)
	}
	s.clock.advance(11 * time.Second)
	waitFor(t, 5*time.Second, "three stale notices", func() bool { return stats().Stale == 3 })

	// 116 s in, the window has emptied: the next 30 go.
	trips(10)
	waitFor(t, 10*time.Second, "150 notices sent", func() bool { return stats().Sent == 150 })

	var at []time.Time
	for _, p := range peers {
		at = append(at, p.arrivals()...)
	}
	slices.SortFunc(at, func(x, y time.Time) int { return x.Compare(y) })
	if len(at) != 150 {
		t.Fatalf("peers saw %d notices, want 150", len(at))
	}
	for i := range at {
		in := 0
		for j := i; j < len(at) && at[j].Sub(at[i]) < burstWindow; j++ {
			in++
		}
		if in > burstNoticeSendPerMinute {
			t.Fatalf("%d notices transmitted in the 60 s from %v", in, at[i])
		}
	}
	if st := stats(); st.Sent != 150 || st.OverBudget != 30 || st.Stale != 3 || st.Failed != 0 || st.Overflow != 0 {
		t.Fatalf("final counts %+v", st)
	}
}

// R2-3: a notice whose body never arrives is answered 404 and its
// connection closed within the 2 s body deadline.
func TestBurstNoticeStalledBodyBounded(t *testing.T) {
	s := newNoticeScene(t, true)
	s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	s.publish(t)
	now := s.clock.now()
	auth, body := seal(t, s.key, "betty", now, noticeBody("203.0.113.7/32", now.Add(burstCooldown), "annie", "x"))
	s.stall(t, b, auth, body)
	if _, _, ok := b.edge().burst.cooling(noticePrefix(t, "203.0.113.7")); ok {
		t.Fatal("a stalled notice applied")
	}
	if st := b.edge().notices.stats(); st.RefusedBody != 1 || st.Accepted != 0 {
		t.Fatalf("betty's counts %+v, want one body refusal", st)
	}

	// An oversized body is refused the same way.
	if w := b.post(seal(t, s.key, "betty", now, noticeBody("203.0.113.7/32", now.Add(burstCooldown), "annie", strings.Repeat("x", burstNoticeMaxBody)))); w.Code != http.StatusNotFound {
		t.Fatalf("an oversized notice answered %d, want 404", w.Code)
	}
	if st := b.edge().notices.stats(); st.RefusedBody != 2 {
		t.Fatalf("betty's counts %+v, want two body refusals", st)
	}
}

// A notice on the wire is sealed: nothing in its body names the client,
// either box or the trip, and it fits the receiver's cap.
func TestBurstNoticeWireBodyIsOpaque(t *testing.T) {
	s := newNoticeScene(t, true)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	s.publish(t)

	// An IPv6 client too: the longest client key a notice carries.
	for _, client := range []string{"203.0.113.7", "2001:db8:1:2::7"} {
		for i := range burstThreshold {
			r := httptest.NewRequest(http.MethodGet, "http://"+a.file.host+scanPath(i), nil)
			r.RemoteAddr = net.JoinHostPort(client, "40000")
			a.edge().ServeHTTP(httptest.NewRecorder(), r)
		}
	}
	waitFor(t, 5*time.Second, "both notices applied", func() bool { return b.edge().notices.stats().Accepted == 2 })
	a.rec.mu.Lock()
	trips := slices.Clone(a.rec.trips)
	a.rec.mu.Unlock()
	if len(trips) != 2 {
		t.Fatalf("annie filed %d trips, want 2", len(trips))
	}
	// The tap records a body once the edge has answered, after the notice applies.
	waitFor(t, 5*time.Second, "both notice bodies recorded", func() bool { return len(b.wireBodies()) >= 2 })
	wire := b.wireBodies()
	if len(wire) != 2 {
		t.Fatalf("betty saw %d notice bodies, want 2", len(wire))
	}
	for _, body := range wire {
		if len(body) > burstNoticeMaxBody {
			t.Fatalf("a notice body of %d bytes, over the %d cap", len(body), burstNoticeMaxBody)
		}
		for _, clear := range []string{"203.0.113", "2001:db8", "annie", "betty", "client", "until", trips[0].Ref, trips[1].Ref} {
			if bytes.Contains(body, []byte(clear)) {
				t.Fatalf("the notice body carries %q in clear: %s", clear, body)
			}
		}
	}
}

// R3-1 whatever the rollout: a box that still advertises notices but runs
// a build without the interceptor (rolled back, its file not yet
// rewritten) hands its app the notice, and the app gets only ciphertext.
func TestBurstNoticeOlderPeerSeesOnlyCiphertext(t *testing.T) {
	s := newNoticeScene(t, true)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	c := s.add(t, "carol", "127.0.0.13", "docs.example.com", "bab", "docs", true)
	c.older.Store(true)
	s.publish(t)

	const client = "203.0.113.7"
	s.trip(t, a, client)
	waitFor(t, 5*time.Second, "the notice to carol", func() bool { return transmitted(a) == 1 })
	got := c.appSaw()
	if len(got) != 1 {
		t.Fatalf("carol's app saw %d notices, want the one the older build passes on", len(got))
	}
	a.rec.mu.Lock()
	ref := a.rec.trips[0].Ref
	a.rec.mu.Unlock()
	for _, clear := range []string{client, "annie", "carol", "client", ref} {
		if bytes.Contains(got[0], []byte(clear)) {
			t.Fatalf("carol's app was handed %q in clear: %s", clear, got[0])
		}
	}
	if _, err := base64.StdEncoding.Strict().DecodeString(string(got[0])); err != nil {
		t.Fatalf("carol's app was handed something other than the sealed body: %q", got[0])
	}
}

// A notice whose signature checks but whose body does not open under the
// mesh key, or opens only for another receiver or time, is refused.
func TestBurstNoticeRefusesWhatDoesNotOpen(t *testing.T) {
	s := newNoticeScene(t, true)
	s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	s.publish(t)
	now := s.clock.now()
	other := make([]byte, len(s.key))
	rand.Read(other)
	plain := func(i int) string {
		return noticeBody(fmt.Sprintf("203.0.113.%d/32", i), now.Add(burstCooldown), "annie", "x")
	}
	sealedWith := func(key []byte, to string, ts time.Time, p string) string {
		b, err := sealBurstNotice(key, to, ts, []byte(p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cases := map[string]string{
		"sealed under another key": sealedWith(other, "betty", now, plain(1)),
		"sealed for another box":   sealedWith(s.key, "carol", now, plain(2)),
		"sealed at another time":   sealedWith(s.key, "betty", now.Add(-time.Second), plain(3)),
		"not sealed at all":        plain(4),
		"cut short":                sealedWith(s.key, "betty", now, plain(5))[:20],
	}
	for name, body := range cases {
		if w := b.post(signBurstNotice(s.key, "betty", now, []byte(body)), body); w.Code != http.StatusNotFound {
			t.Errorf("%s: answered %d, want 404", name, w.Code)
		}
	}
	for i := 1; i <= 5; i++ {
		if _, _, ok := b.edge().burst.cooling(noticePrefix(t, fmt.Sprintf("203.0.113.%d", i))); ok {
			t.Errorf("203.0.113.%d is cooling after a notice that did not open", i)
		}
	}
	if st := b.edge().notices.stats(); st.RefusedSealed != 5 || st.RefusedAuth != 0 || st.Accepted != 0 {
		t.Fatalf("betty's counts %+v, want five refused as not opening", st)
	}
}

// The same on a box without the mesh key (a fleet box, or an edge whose key
// has not loaded): its refusal still waits no longer than the body deadline.
func TestBurstNoticeStalledBodyBoundedWithoutAKey(t *testing.T) {
	s := newNoticeScene(t, false)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	s.publish(t)
	key := make([]byte, 32)
	rand.Read(key)
	now := s.clock.now()
	auth, body := seal(t, key, "betty", now, noticeBody("203.0.113.7/32", now.Add(burstCooldown), "annie", strings.Repeat("x", 200)))
	s.stall(t, b, auth, body)
	if st := b.edge().notices.stats(); st.RefusedBody != 1 || st.Accepted != 0 {
		t.Fatalf("betty's counts %+v, want one body refusal", st)
	}
}

// stall sends x a notice over a real connection, declaring the whole body
// and sending ten bytes of it, and checks the answer is a 404 at the body
// deadline and the connection is closed after it.
func (s *noticeScene) stall(t *testing.T, x *noticeEdge, auth, body string) {
	t.Helper()
	conn, err := tls.Dial("tcp", net.JoinHostPort(x.file.ip, s.port), &tls.Config{ServerName: x.file.host, RootCAs: s.ca.pool, NextProtos: []string{"http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\n%s: %s\r\nContent-Type: application/octet-stream\r\nContent-Length: %d\r\n\r\n%s",
		burstNoticePath, x.file.host, burstNoticeAuthHeader, auth, len(body), body[:10])
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("no answer to a stalled body: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	took := time.Since(start)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a stalled body answered %d, want 404", resp.StatusCode)
	}
	if took < burstNoticeReadTimeout-200*time.Millisecond || took > burstNoticeReadTimeout+time.Second {
		t.Fatalf("answered after %v, want about %v", took, burstNoticeReadTimeout)
	}
	conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("connection still open after the refusal: %v", err)
	}
}

// A delivered notice delivered again, byte for byte, is a replay: refused
// and counted, taking no acceptance slot, leaving the cool-down as it was
// and sending nothing on.
func TestBurstNoticeReplayRefused(t *testing.T) {
	s := newNoticeScene(t, true)
	s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	s.publish(t)
	now := s.clock.now()
	until := now.Add(burstCooldown)
	auth, body := seal(t, s.key, "betty", now, noticeBody("203.0.113.7/32", until, "annie", "x"))
	if w := b.post(auth, body); w.Code != http.StatusNoContent {
		t.Fatalf("first delivery answered %d, want 204", w.Code)
	}
	s.clock.advance(10 * time.Second)
	ts, sig, _ := strings.Cut(auth, ":")
	for name, a := range map[string]string{"the same bytes": auth, "its hex in capitals": ts + ":" + strings.ToUpper(sig)} {
		if w := b.post(a, body); w.Code != http.StatusNotFound {
			t.Errorf("%s again: answered %d, want 404", name, w.Code)
		}
	}
	got, _, ok := b.edge().burst.cooling(noticePrefix(t, "203.0.113.7"))
	if !ok || !got.Equal(until) {
		t.Fatalf("after the replays the client cools until %v (%v), want %v unchanged", got, ok, until)
	}
	if st := b.edge().notices.stats(); st.Accepted != 1 || st.RefusedReplay != 2 || st.RefusedCap != 0 {
		t.Fatalf("betty's counts %+v, want one accepted and two replays", st)
	}
	if n := transmitted(b); n != 0 || b.edge().notices.peerCount() != 0 {
		t.Fatalf("betty sent %d notices on after a replay", n)
	}
	// The window holds one: the replays took no slot.
	if b.edge().notices.accept.count() != 1 {
		t.Fatalf("the acceptance window holds %d, want 1", b.edge().notices.accept.count())
	}
}

// The seen set stays within its bound and forgets after twice hopSkew.
func TestBurstNoticeSeenBounded(t *testing.T) {
	c := burstSeen{n: burstNoticeAcceptPerMinute, keys: make(map[string]int64)}
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for i := range burstNoticeAcceptPerMinute + 1 {
		if !c.add(fmt.Sprint(i), now) {
			t.Fatalf("key %d refused as seen", i)
		}
	}
	if len(c.keys) != burstNoticeAcceptPerMinute || len(c.order) != burstNoticeAcceptPerMinute {
		t.Fatalf("holds %d keys, %d in order, want %d", len(c.keys), len(c.order), burstNoticeAcceptPerMinute)
	}
	if c.add("600", now) {
		t.Fatal("the newest key was not remembered")
	}
	if !c.add("0", now) {
		t.Fatal("the oldest key was not the one evicted at the bound")
	}
	if c.add("5", now.Add(2*hopSkew-time.Nanosecond)) {
		t.Fatal("a key was forgotten inside twice hopSkew")
	}
	if !c.add("5", now.Add(2*hopSkew)) {
		t.Fatal("a key was remembered past twice hopSkew")
	}
	if len(c.keys) > burstNoticeAcceptPerMinute || len(c.order) > burstNoticeAcceptPerMinute {
		t.Fatalf("holds %d keys after expiry", len(c.keys))
	}
}

// A rotation: with .next mirrored, the receiver takes notices sealed and
// signed under either key, and a trip's notice (now under .next, as
// signingKey prefers) still applies.
func TestBurstNoticeRotation(t *testing.T) {
	s := newNoticeScene(t, true)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	next := make([]byte, meshKeyBytes)
	rand.Read(next)
	putJSON(t, s.seed, meshKeyNextKey, hex.EncodeToString(next))
	s.publish(t)
	cur, gotNext := b.be.homes.meshKeys()
	if len(cur) == 0 || !bytes.Equal(gotNext, next) {
		t.Fatal("test bug: betty does not mirror both keys")
	}
	now := s.clock.now()
	other := make([]byte, meshKeyBytes)
	rand.Read(other)
	for i, c := range []struct {
		name string
		key  []byte
		want int
	}{{"current", cur, http.StatusNoContent}, {"next", next, http.StatusNoContent}, {"unknown", other, http.StatusNotFound}} {
		client := fmt.Sprintf("203.0.113.%d", i+1)
		if w := b.post(seal(t, c.key, "betty", now, noticeBody(client+"/32", now.Add(burstCooldown), "annie", "x"))); w.Code != c.want {
			t.Errorf("sealed and signed under the %s key: answered %d, want %d", c.name, w.Code, c.want)
		}
	}
	s.trip(t, a, "203.0.113.9")
	waitFor(t, 5*time.Second, "betty applies a notice sent under .next", func() bool {
		_, _, ok := b.edge().burst.cooling(noticePrefix(t, "203.0.113.9"))
		return ok
	})
	waitFor(t, 5*time.Second, "the notice body recorded", func() bool { return len(b.wireBodies()) >= 1 })
	wire := b.wireBodies()
	if len(wire) != 1 {
		t.Fatalf("betty saw %d notices over the wire, want 1", len(wire))
	}
	if _, ok := openBurstNotice(nil, next, "betty", fmt.Sprint(now.Unix()), wire[0]); !ok {
		t.Fatal("the trip's notice was not sealed under .next")
	}
}

// The path alone is not a notice: without the header it is the app's.
func TestBurstNoticePathWithoutAuthReachesApp(t *testing.T) {
	s := newNoticeScene(t, true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	s.publish(t)
	w := b.post("", `{"anything":1}`)
	if b.appNotice.Load() != 1 || w.Body.String() != "the app's own 404" {
		t.Fatalf("POST %s without the header: app saw %d, answer %d %q", burstNoticePath, b.appNotice.Load(), w.Code, w.Body.String())
	}
	if st := b.edge().notices.stats(); st != (burstNoticeStats{}) {
		t.Fatalf("counted %+v for a request that is not a notice", st)
	}
	// And a GET with the header is not one either.
	r := httptest.NewRequest(http.MethodGet, "http://"+b.file.host+burstNoticePath, nil)
	r.Header.Set(burstNoticeAuthHeader, "1:00")
	b.edge().ServeHTTP(httptest.NewRecorder(), r)
	if b.appNotice.Load() != 2 {
		t.Fatal("a GET of the notice path did not reach the app")
	}
}

// R1-6: a peer that never answers costs only its own sender: the healthy
// peer applies within a second, and the stalled send gives up at 3 s.
func TestBurstNoticeSlowPeerIsolated(t *testing.T) {
	s := newNoticeScene(t, true)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "bdk", "shop", true)
	// carol sorts before dora, so its sender is started first.
	s.addStalled(t, "carol", "127.0.0.13", "docs.example.com")
	d := s.add(t, "dora", "127.0.0.14", "news.example.com", "bdk", "news", true)
	s.publish(t)

	const client = "203.0.113.7"
	s.trip(t, a, client)
	start := time.Now()
	waitFor(t, time.Second, "dora applies the notice", func() bool {
		_, _, ok := d.edge().burst.cooling(noticePrefix(t, client))
		return ok
	})
	waitFor(t, 6*time.Second, "the stalled send fails", func() bool { return a.edge().notices.stats().Failed == 1 })
	took := time.Since(start)
	if took < burstNoticeSendTimeout-200*time.Millisecond || took > burstNoticeSendTimeout+1500*time.Millisecond {
		t.Fatalf("the stalled send gave up after %v, want about %v", took, burstNoticeSendTimeout)
	}
	if st := a.edge().notices.stats(); st.Sent != 1 || st.Failed != 1 {
		t.Fatalf("annie's counts %+v, want one sent and one failed", st)
	}
}

// Domain separation: a hop or door signature is not a notice signature,
// and a notice signature is neither.
func TestBurstNoticeIsNotAHop(t *testing.T) {
	s := newNoticeScene(t, true)
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "bab", "blog", true)
	s.publish(t)
	now := s.clock.now()
	sig, body := seal(t, s.key, "betty", now, noticeBody("203.0.113.7/32", now.Add(burstCooldown), "annie", "x"))
	for name, sig := range map[string]string{
		"hop for the host":  signHop(s.key, b.file.host, now),
		"hop for the box":   signHop(s.key, "betty", now),
		"door for the host": signHopDoor(s.key, b.file.host, now),
		"door for the box":  signHopDoor(s.key, "betty", now),
	} {
		if w := b.post(sig, body); w.Code != http.StatusNotFound {
			t.Errorf("%s: answered %d, want 404", name, w.Code)
		}
	}
	if _, _, ok := b.edge().burst.cooling(noticePrefix(t, "203.0.113.7")); ok {
		t.Fatal("a hop signature applied a notice")
	}
	if st := b.edge().notices.stats(); st.RefusedAuth != 4 {
		t.Fatalf("betty's counts %+v, want four auth refusals", st)
	}

	for _, host := range []string{"betty", b.file.host} {
		if verifyHopEitherKey(s.key, nil, host, sig, now) || verifyHopDoorEitherKey(s.key, nil, host, sig, now) {
			t.Fatalf("a notice signature verifies as a hop or door mark for %s", host)
		}
	}
	// Carried as a hop, it is not one.
	r := httptest.NewRequest(http.MethodGet, "http://"+b.file.host+"/", nil)
	r.Header.Set(hopHeader, "1")
	r.Header.Set(hopAuthHeader, sig)
	if _, ok := b.edge().acceptHop(r, b.file.host); ok {
		t.Fatal("a notice signature was accepted as a hop")
	}
}

// Either mirrored key verifies a notice, as for hops, so a rotation never
// refuses one.
func TestBurstNoticeVerifiesEitherKey(t *testing.T) {
	cur, next, other := make([]byte, 32), make([]byte, 32), make([]byte, 32)
	rand.Read(cur)
	rand.Read(next)
	rand.Read(other)
	now := time.Now()
	body := []byte(`{"client":"203.0.113.7/32","until":1,"from":"annie","ref":"x"}`)
	for _, key := range [][]byte{cur, next} {
		if !verifyBurstNoticeEitherKey(cur, next, "betty", signBurstNotice(key, "betty", now, body), body, now) {
			t.Fatal("a notice under a mirrored key did not verify")
		}
	}
	if verifyBurstNoticeEitherKey(cur, next, "betty", signBurstNotice(other, "betty", now, body), body, now) {
		t.Fatal("a notice under an unknown key verified")
	}
	if verifyBurstNoticeEitherKey(nil, nil, "betty", signBurstNotice(cur, "betty", now, body), body, now) {
		t.Fatal("a notice verified with no key")
	}
}

// stopAll stops every peer sender, for a test's cleanup: in production an
// edge lives as long as its process.
func (n *burstNotices) stopAll() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for box, p := range n.peers {
		close(p.stop)
		delete(n.peers, box)
	}
}

func (n *burstNotices) peerCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.peers)
}

// count is how many admissions the window holds.
func (c *burstWindowCap) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.at)
}
