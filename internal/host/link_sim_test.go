package host

// Linked deployments slice 1, Task 11: the revocation invariant on the home
// side, checked by seeded random sequences.
//
// Each sequence publishes, unpublishes, retargets and reuses public names
// in the home registry between ticks, with event streams (SSE) and
// WebSockets held open through the hub and plain visitor requests in
// between. A name may be retargeted to another app, or to an app of the
// same name in another home account, so the published target is the whole
// (name, account, app).
//
// Checked:
//
//   - every request is answered by the app its name is published to at the
//     moment it is sent, or by no app: a request sent after an unpublish of
//     its name, or after a retarget away from an app, never reaches that
//     app (linkHandler's per-request read; no tick needed);
//   - a request the hub gave up on (a 502 when the connection it went down
//     was replaced, or no answer) may still reach an app after its answer:
//     the home goroutine carrying it outlives the hub's wait. Each request
//     carries its own tag (linkSimReqHeader), so such a late arrival is
//     never counted as a later step's, and it must reach an app its name
//     was published to at some moment since it was sent (the home's read
//     happens inside that window). A late arrival after any other answer
//     fails;
//   - a request reaches the apps at most as many times as the visitor's
//     client sent it. The hub never sends a request down a link twice
//     (ClientConn.RoundTrip does not retry), but when a replaced
//     connection cuts an answer off after its head and before its body,
//     the hub's reverse proxy can only abort, closing the visitor's
//     connection with nothing written; Go's client then sends a GET or
//     HEAD again on a new connection if the old one was reused, as RFC
//     9110 §9.2.2 lets any client do with an idempotent method. So a GET
//     sent twice may reach its app twice (CI seed 155 at 9e514dda). Any
//     other method, and every WebSocket open (one raw connection here),
//     counts as sent once: a second arrival fails (linkSimSends);
//   - every stream opened for a (name, account, app) that is no longer
//     published ends within homeSimBound of the change that took it away
//     (the link loop replaces the connection on conn_gen; Paul's choice 3),
//     whether or not the home edge reloads in between: half the ticks
//     reload it, the other half leave it unreloaded, as a reload that keeps
//     failing would (Astra final review, Critical 1), and the loop's own
//     registry watch must end the streams.
//
// The whole home is real: the home registry (0640), the home Edge and its
// pinned pipeline (ServeLinked), runLinkLoop with the real tunnelclient.Loop,
// the hub Edge and TunnelHub, and Unix-socket apps (newLinkWorld). The
// test drives the home edge's reloads itself, and runs the loop's own
// watch at homeSimWatch rather than 2 s, so a run stays short.
//
// Seeds: LINKSIM_SEEDS=n runs n seeds (default linkSimDefaultSeeds),
// LINKSIM_SEED=s runs seed s alone in a fresh world (the reproduction of a
// failure, which prints its seed and trace). LINKSIM_STEPS caps the steps
// per seed.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

const (
	linkSimDefaultSeeds   = 500
	linkSimBatch          = 50
	linkSimMaxFailedSeeds = 3
)

func linkSimSeeds(t *testing.T, def int) (seeds []int64, one bool) {
	t.Helper()
	if s := os.Getenv("LINKSIM_SEED"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatalf("LINKSIM_SEED=%q: %v", s, err)
		}
		return []int64{n}, true
	}
	n := def
	if s := os.Getenv("LINKSIM_SEEDS"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 {
			t.Fatalf("LINKSIM_SEEDS=%q: want a positive count", s)
		}
		n = v
	}
	for i := 1; i <= n; i++ {
		seeds = append(seeds, int64(i))
	}
	return seeds, false
}

func linkSimSteps(t *testing.T, def int) int {
	t.Helper()
	if s := os.Getenv("LINKSIM_STEPS"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 {
			t.Fatalf("LINKSIM_STEPS=%q: want a positive count", s)
		}
		return v
	}
	return def
}

// homeSimOpenBound bounds a stream's open: the dial, the answer's head
// and the first event or echo.
const homeSimOpenBound = 5 * time.Second

// homeSimWatch is the link loop's own registry watch in the simulation,
// and homeSimBound the time a revoked stream has to end after the change
// that revoked it: one watch, plus the cancel (the e2e tests' linkWatch).
const (
	homeSimWatch = 25 * time.Millisecond
	homeSimBound = homeSimWatch + linkWatch
)

// homeSimTarget is one home app a name can be published to.
type homeSimTarget struct {
	key  string // the app's linkTestApp name
	app  registry.HomeLinkApp
	test *linkTestApp
}

// homeSimStream is one open stream: what it was opened for, which app
// served it, and when it ended.
type homeSimStream struct {
	n      int
	kind   string // "sse" or "ws"
	name   string
	target string // the target key that served it
	ended  chan struct{}
	// endedAt is when the stream was seen to end, written before ended
	// is closed.
	endedAt time.Time
	close   func()
	// revoked is the mutation that unpublished or retargeted the
	// (name, account, app) this stream serves, "" while none has, and
	// revokedAt when (just before it was committed). Set when the
	// mutation happens, and kept even if the same target is published
	// under the name again before the tick.
	revoked   string
	revokedAt time.Time
}

func (st *homeSimStream) isEnded() bool {
	select {
	case <-st.ended:
		return true
	default:
		return false
	}
}

// homeSimStats counts what a run exercised, so a pass is not vacuous.
type homeSimStats struct {
	served, refused, refusedPublished, streams, revokedEnded, ticks, retargets int
	// late: requests answered by no app that reached one afterwards.
	late int
	// resent: GETs the visitor's client sent more than once.
	resent int
	// unreloaded: ticks that left the home edge unreloaded; revokedUnreloaded:
	// revoked streams those ticks checked.
	unreloaded, revokedUnreloaded int
	// transient: revoked streams whose (name, account, app) was published
	// again by the tick that had to end them.
	transient int
}

type homeSim struct {
	t       *testing.T
	stats   *homeSimStats
	w       *linkWorld
	targets []homeSimTarget
	pub     map[string]string // public name -> target key, as the home registry holds it
	streams []*homeSimStream
	trace   []string
	fails   []string
	// seed and nextReq make each request's tag, unique on the shared world.
	seed    int64
	nextReq int
	// pending: requests answered by no app, which may still reach one.
	pending []*homeSimReq
	// sends: how many times a request may reach the apps (linkSimSends),
	// by tag; a tag not here was sent once.
	sends map[string]int
}

// linkSimReqHeader tags every request the home-side simulation sends, so
// the apps' records say which request reached them. The hub and the home
// pass it through like any other request header.
const linkSimReqHeader = "X-Linksim-Req"

// linkSimSends is how many times one request may reach the apps, given
// the method and the visitor client's attempts at it (one GotConn each).
// A GET or HEAD may be sent again by the client: when a replaced link
// connection cuts an answer off between its head and its body, the hub's
// reverse proxy aborts (http.ErrAbortHandler) with the head still
// unwritten, and Go's Transport, which got nothing on a reused
// connection, retries an idempotent request on a new one
// (persistConn.shouldRetryRequest). Every other method counts as sent
// once, whatever the attempts: the client does not retry it, and the hub
// sends each request down once, so a second arrival is a duplicate the
// platform made.
func linkSimSends(method string, attempts int) int {
	if (method == http.MethodGet || method == http.MethodHead) && attempts > 1 {
		return attempts
	}
	return 1
}

// countAttempts traces req so that attempts counts the visitor client's
// attempts at it.
func countAttempts(req *http.Request, attempts *atomic.Int32) *http.Request {
	return req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { attempts.Add(1) },
	}))
}

// sent records that the request tagged id, with method, took attempts.
func (s *homeSim) sent(id, method string, attempts int) {
	n := linkSimSends(method, attempts)
	if n == 1 {
		return
	}
	if s.sends == nil {
		s.sends = map[string]int{}
	}
	s.sends[id] = n
	s.stats.resent++
	s.logf("resent: %s %s took %d attempts (the hub closed a reused connection with no answer)", method, id, attempts)
}

// homeSimReq is a request (or open) whose answer came from no app. allowed
// is every target its name was published to from the moment it was sent:
// the home's per-request read, if the request gets that far, falls in that
// window.
type homeSimReq struct {
	id, what, name string
	status         int
	allowed        map[string]bool
}

func (s *homeSim) logf(format string, args ...any) {
	s.trace = append(s.trace, fmt.Sprintf(format, args...))
}

func (s *homeSim) failf(format string, args ...any) {
	s.fails = append(s.fails, fmt.Sprintf(format, args...))
}

var homeSimNames = []string{"one", "two", "three"}

func (s *homeSim) target(key string) homeSimTarget {
	for _, tg := range s.targets {
		if tg.key == key {
			return tg
		}
	}
	s.t.Fatalf("no target %q", key)
	return homeSimTarget{}
}

// tag is the next request's tag.
func (s *homeSim) tag() string {
	s.nextReq++
	return fmt.Sprintf("%d-%d", s.seed, s.nextReq)
}

// reached is the one target whose app saw the request tagged id, "" for
// none. Seen more times than it was sent (linkSimSends), or by more than
// one app, is a failure.
func (s *homeSim) reached(id, what string) string {
	got, n := "", 0
	for _, tg := range s.targets {
		for _, r := range tg.test.requests() {
			if r.SimReq != id {
				continue
			}
			n++
			if got != "" && got != tg.key {
				s.failf("%s %s reached more than one app (%s and %s)", what, id, got, tg.key)
			}
			got = tg.key
		}
	}
	sends := max(s.sends[id], 1)
	if n > sends {
		s.failf("%s %s reached the apps %d times, sent %d", what, id, n, sends)
	}
	return got
}

// late checks the pending requests that have reached an app since their
// answer. Only a request the hub gave up on (0: no answer; 502 or 504: the
// connection went away under it) may arrive late, and only at a target its
// name was published to at some moment since it was sent.
func (s *homeSim) late() {
	kept := s.pending[:0]
	for _, p := range s.pending {
		got := s.reached(p.id, p.what)
		if got == "" {
			kept = append(kept, p)
			continue
		}
		s.stats.late++
		s.logf("late: %s %s for %s (answered %d by no app) has since reached %s", p.what, p.id, p.name, p.status, got)
		// Rare (a few per run, under load); logged so a run shows them.
		s.t.Logf("late arrival: %s %s for %s, answered %d by no app, has since reached %s (allowed %v)", p.what, p.id, p.name, p.status, got, p.allowed)
		switch {
		case p.status != 0 && p.status != http.StatusBadGateway && p.status != http.StatusGatewayTimeout:
			s.failf("%s %s for %s was answered %d by no app, and reached %s after it", p.what, p.id, p.name, p.status, got)
		case !p.allowed[got]:
			s.failf("%s %s for %s reached %s after its answer (%d), and %s has not been published to %s at any moment since it was sent",
				p.what, p.id, p.name, got, p.status, p.name, got)
		}
	}
	s.pending = kept
}

// admitted checks that a request for name, tagged id and sent while pub
// held what it holds now, reached the published target or none. One that
// reached none is kept pending, in case it reaches an app later.
func (s *homeSim) admitted(id, name, reached, what string, status int) {
	want, published := s.pub[name]
	if reached == "" {
		p := &homeSimReq{id: id, what: what, name: name, status: status, allowed: map[string]bool{}}
		if published {
			p.allowed[want] = true
		}
		s.pending = append(s.pending, p)
		s.stats.refused++
		if published {
			s.stats.refusedPublished++
		}
	} else {
		s.stats.served++
	}
	switch {
	case reached == "":
		if published && status == http.StatusOK {
			s.failf("%s for %s answered 200 from no app", what, name)
		}
	case !published:
		s.failf("%s for %s, which is not published, reached %s (%d)", what, name, reached, status)
	case reached != want:
		s.failf("%s for %s, published to %s, reached %s (%d)", what, name, want, reached, status)
	}
}

// revoke records that what name was published to is no longer: every
// stream open on it now must end by the next tick's bound, whatever is
// published under the name by then.
func (s *homeSim) revoke(name, why string) {
	for _, st := range s.streams {
		if st.name == name && st.revoked == "" && !st.isEnded() {
			st.revoked, st.revokedAt = why, time.Now()
		}
	}
}

func (s *homeSim) publish(name, key string) {
	if was, ok := s.pub[name]; ok && was != key {
		s.revoke(name, "retargeted "+was+" -> "+key)
	}
	s.widen(name, key)
	tg := s.target(key)
	a := tg.app
	a.Name = name
	if err := s.w.homeReg.PutHomeLinkApp(a); err != nil {
		s.t.Fatal(err)
	}
	s.pub[name] = key
}

// widen records that name is published to key from now on, for the
// pending requests for name: a late arrival there is within its window.
func (s *homeSim) widen(name, key string) {
	for _, p := range s.pending {
		if p.name == name {
			p.allowed[key] = true
		}
	}
}

func (s *homeSim) unpublish(name string) {
	if was, ok := s.pub[name]; ok {
		s.revoke(name, "unpublished from "+was)
	}
	if _, err := s.w.homeReg.DeleteHomeLinkApp(name); err != nil {
		s.t.Fatal(err)
	}
	delete(s.pub, name)
}

// request sends one plain visitor request through the hub.
func (s *homeSim) request(name string) {
	id := s.tag()
	req, err := http.NewRequest("GET", s.w.hubURL+"/hello", nil)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Host = linkPublicHost(name)
	req.Header.Set(linkSimReqHeader, id)
	var attempts atomic.Int32
	resp, err := linkNoRedirect.Do(countAttempts(req, &attempts))
	s.sent(id, req.Method, int(attempts.Load()))
	status := 0
	if err == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		status = resp.StatusCode
	}
	got := s.reached(id, "request")
	s.logf("request %s %s -> %d %v reached %q (published %q)", name, id, status, err, got, s.pub[name])
	s.admitted(id, name, got, "a request", status)
}

// openSSE opens /sse for name through the hub. A refusal opens nothing.
func (s *homeSim) openSSE(name string) {
	id := s.tag()
	req, err := http.NewRequest("GET", s.w.hubURL+"/sse", nil)
	if err != nil {
		s.t.Fatal(err)
	}
	req.Host = linkPublicHost(name)
	req.Header.Set(linkSimReqHeader, id)
	// The headers and the first event must come within homeSimOpenBound;
	// past it the request is cancelled and the seed fails, rather than
	// hang to the package timeout. Once open, cancel is the stream's close.
	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(homeSimOpenBound, cancel)
	var attempts atomic.Int32
	resp, err := http.DefaultClient.Do(countAttempts(req.WithContext(ctx), &attempts))
	s.sent(id, req.Method, int(attempts.Load()))
	if err != nil {
		stopped := timer.Stop()
		cancel()
		s.logf("sse %s %s -> %v", name, id, err)
		if !stopped {
			s.failf("an SSE open for %s got no answer within %s", name, homeSimOpenBound)
		}
		s.admitted(id, name, s.reached(id, "an SSE open"), "an SSE open", 0)
		return
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		timer.Stop()
		cancel()
		got := s.reached(id, "an SSE open")
		s.logf("sse %s %s -> %d reached %q (published %q)", name, id, resp.StatusCode, got, s.pub[name])
		s.admitted(id, name, got, "an SSE open", resp.StatusCode)
		return
	}
	br := bufio.NewReader(resp.Body)
	line, err := br.ReadString('\n')
	if !timer.Stop() {
		s.failf("an SSE open for %s sent no first event within %s", name, homeSimOpenBound)
	}
	if err != nil || line != "data: hello\n" {
		resp.Body.Close()
		cancel()
		got := s.reached(id, "an SSE open")
		s.logf("sse %s %s -> 200, first line %q %v, reached %q", name, id, line, err, got)
		s.admitted(id, name, got, "an SSE open", 0)
		return
	}
	got := s.reached(id, "an SSE open")
	st := &homeSimStream{n: len(s.streams), kind: "sse", name: name, target: got, ended: make(chan struct{}), close: func() { cancel(); resp.Body.Close() }}
	go func() {
		io.Copy(io.Discard, br)
		st.endedAt = time.Now()
		close(st.ended)
	}()
	s.streams = append(s.streams, st)
	s.stats.streams++
	s.logf("sse %s %s -> open stream %d served by %q (published %q)", name, id, st.n, got, s.pub[name])
	s.admitted(id, name, got, "an SSE open", http.StatusOK)
}

// openWS opens a raw WebSocket upgrade for name through the hub and checks
// one echo. A refusal opens nothing.
func (s *homeSim) openWS(name string) {
	id := s.tag()
	u, _ := url.Parse(s.w.hubURL)
	conn, err := net.DialTimeout("tcp", u.Host, homeSimOpenBound)
	if err != nil {
		s.t.Fatal(err)
	}
	host := linkPublicHost(name)
	fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nOrigin: https://%s\r\n%s: %s\r\n\r\n", host, host, linkSimReqHeader, id)
	br := bufio.NewReader(conn)
	conn.SetDeadline(time.Now().Add(homeSimOpenBound))
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		status := 0
		if err == nil {
			status = resp.StatusCode
		}
		conn.Close()
		got := s.reached(id, "a WebSocket open")
		s.logf("ws %s %s -> %d %v reached %q (published %q)", name, id, status, err, got, s.pub[name])
		s.admitted(id, name, got, "a WebSocket open", status)
		return
	}
	buf := make([]byte, 4)
	if _, err := conn.Write([]byte("ping")); err == nil {
		io.ReadFull(br, buf) // a short read fails the echo check below
	}
	conn.SetDeadline(time.Time{})
	got := s.reached(id, "a WebSocket open")
	if string(buf) != "ping" {
		conn.Close()
		s.logf("ws %s %s -> 101, no echo, reached %q", name, id, got)
		s.admitted(id, name, got, "a WebSocket open", 0)
		return
	}
	st := &homeSimStream{n: len(s.streams), kind: "ws", name: name, target: got, ended: make(chan struct{}), close: func() { conn.Close() }}
	go func() {
		io.Copy(io.Discard, br)
		st.endedAt = time.Now()
		close(st.ended)
	}()
	s.streams = append(s.streams, st)
	s.stats.streams++
	s.logf("ws %s %s -> open stream %d served by %q (published %q)", name, id, st.n, got, s.pub[name])
	s.admitted(id, name, got, "a WebSocket open", http.StatusSwitchingProtocols)
}

// tick checks the revocation bound. With reload, the home edge reloads
// first (and must succeed); without, it is left unreloaded, as a reload
// that keeps failing would leave it, and only the link loop's own watch
// can act. Either way every open stream whose (name, account, app) is no
// longer published must end within homeSimBound of the change that took
// it away.
func (s *homeSim) tick(reload bool) {
	s.late()
	passes := s.w.passes.Load()
	at := time.Now()
	if reload {
		if err := s.w.home.Reload(); err != nil {
			s.t.Fatal(err)
		}
	}
	// Revoked: every stream whose target an unpublish or retarget since it
	// opened took away, even if the same target is back under the name
	// now (a transient revocation), and, as a backstop, every stream whose
	// target is not what its name is published to now.
	var revoked []*homeSimStream
	for _, st := range s.streams {
		if !st.isEnded() && (st.revoked != "" || s.pub[st.name] != st.target) {
			revoked = append(revoked, st)
		}
	}
	for _, st := range revoked {
		from := st.revokedAt
		if from.IsZero() {
			from = at
		}
		deadline := from.Add(homeSimBound)
		select {
		case <-st.ended:
			if st.endedAt.After(deadline) {
				s.failf("stream %d (%s %s served by %s, revoked: %q) ended %s after its revocation, past %s (reload %v)",
					st.n, st.kind, st.name, st.target, st.revoked, st.endedAt.Sub(from).Round(time.Millisecond), homeSimBound, reload)
			}
		case <-time.After(time.Until(deadline)):
			s.failf("stream %d (%s %s served by %s, revoked: %q) still open %s after its revocation (reload %v); %s is now published to %q",
				st.n, st.kind, st.name, st.target, st.revoked, homeSimBound, reload, st.name, s.pub[st.name])
		}
	}
	for _, st := range revoked {
		if s.pub[st.name] == st.target {
			s.stats.transient++
		}
	}
	took := time.Since(at)
	s.stats.ticks++
	s.stats.revokedEnded += len(revoked)
	if !reload {
		s.stats.unreloaded++
		s.stats.revokedUnreloaded += len(revoked)
	}
	s.settled(passes)
	s.logf("tick (reload %v): %d revoked stream(s) ended within %s", reload, len(revoked), took.Round(time.Millisecond))
}

// settled waits for the link loop's next pass (one more than passes: the
// reload's, or the watch's) and then for its run to report connected: the connection is
// replaced on every unpublish and retarget, and the next opens should go
// down the new one rather than be refused by the old one's teardown.
func (s *homeSim) settled(passes int64) {
	linkWait(s.t, "the link loop's next pass (a reload's or its own watch's)", func() bool { return s.w.passes.Load() > passes })
	linkWait(s.t, "the link connected after the reload", func() bool {
		l, err := s.w.homeReg.HomeLink()
		return err == nil && l != nil && l.State == registry.HomeLinkConnected && s.w.tunnels.State(linkE2EChannel) == "connected"
	})
}

// step runs one random step.
func (s *homeSim) step(rng *rand.Rand) {
	s.late()
	name := homeSimNames[rng.Intn(len(homeSimNames))]
	key := s.targets[rng.Intn(len(s.targets))].key
	switch r := rng.Intn(100); {
	case r < 18:
		was := s.pub[name]
		if was != "" && was != key {
			s.stats.retargets++
		}
		s.publish(name, key)
		s.logf("publish %s -> %s (was %q)", name, key, was)
	case r < 30:
		s.unpublish(name)
		s.logf("unpublish %s", name)
	case r < 36: // the same name reused between ticks
		s.unpublish(name)
		s.publish(name, key)
		s.logf("reuse %s: unpublished, then published -> %s", name, key)
	case r < 50:
		s.openSSE(name)
	case r < 62:
		s.openWS(name)
	case r < 86:
		s.request(name)
	default:
		s.tick(rng.Intn(2) == 0)
	}
}

// reset ends the previous seed's streams and publishes nothing, so a seed
// starts from an empty published set and a fresh connection.
func (s *homeSim) reset() {
	for _, name := range homeSimNames {
		if _, err := s.w.homeReg.DeleteHomeLinkApp(name); err != nil {
			s.t.Fatal(err)
		}
	}
	passes := s.w.passes.Load()
	if err := s.w.home.Reload(); err != nil {
		s.t.Fatal(err)
	}
	s.settled(passes)
}

func (s *homeSim) cleanup() {
	for _, st := range s.streams {
		st.close()
		select {
		case <-st.ended:
		case <-time.After(5 * time.Second):
			s.t.Fatalf("cleanup: stream %d did not end", st.n)
		}
	}
}

// newHomeSimWorld is newLinkWorld, linked and with the loop running, with a
// fourth home app: "shop" again, in another home account (bac), so a name
// can be retargeted to the same app name in another account. The hub holds
// a link forward row for every public name the sequence may publish.
func newHomeSimWorld(t *testing.T) (*linkWorld, []homeSimTarget) {
	t.Helper()
	pub := map[string]string{}
	for _, name := range homeSimNames {
		pub[name] = "shop"
	}
	w := newLinkWorld(t, true, pub)
	w.watch = homeSimWatch
	other := startLinkApp(t, "shopbac")
	if err := w.homeReg.Upsert(registry.Route{Host: other.host, Slug: "shop", Kind: "instance", Socket: other.sock, Status: "ready",
		App: "shop", Account: "bac", Channel: "production"}); err != nil {
		t.Fatal(err)
	}
	w.apps["shopbac"] = other
	// The apps report each stream's end on a channel of 16 that the
	// simulation never reads (it watches the client side); drain them, so
	// no handler blocks reporting a termination however many streams a
	// batch opens.
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	for _, a := range w.apps {
		go func(c <-chan string) {
			for {
				select {
				case <-c:
				case <-stop:
					return
				}
			}
		}(a.streamEnded)
	}
	if err := w.home.Reload(); err != nil {
		t.Fatal(err)
	}
	w.startLoop(t)
	w.waitConnected(t)
	var targets []homeSimTarget
	for _, key := range []string{"shop", "admin", "blog"} {
		targets = append(targets, homeSimTarget{key: key, test: w.apps[key],
			app: registry.HomeLinkApp{HomeAccount: linkHomeAcct, HomeApp: key, HomeHost: linkHomeHost(key)}})
	}
	targets = append(targets, homeSimTarget{key: "shopbac", test: other,
		app: registry.HomeLinkApp{HomeAccount: "bac", HomeApp: "shop", HomeHost: other.host}})
	return w, targets
}

// TestLinkSimHomeSide runs the home-side simulation.
func TestLinkSimHomeSide(t *testing.T) {
	seeds, one := linkSimSeeds(t, linkSimDefaultSeeds)
	maxSteps := linkSimSteps(t, 40)
	var w *linkWorld
	var targets []homeSimTarget
	start := time.Now()
	failed := 0
	var stats homeSimStats
	for i, seed := range seeds {
		if one || i%linkSimBatch == 0 {
			w, targets = newHomeSimWorld(t)
		}
		rng := rand.New(rand.NewSource(seed))
		s := &homeSim{t: t, stats: &stats, w: w, targets: targets, pub: map[string]string{}, seed: seed}
		s.reset()
		s.logf("seed %d", seed)
		n := 1 + rng.Intn(maxSteps)
		for j := 0; j < n && len(s.fails) == 0; j++ {
			s.step(rng)
		}
		if len(s.fails) == 0 {
			s.tick(rng.Intn(2) == 0)
		}
		if len(s.fails) != 0 {
			failed++
			// The violated check goes on the message's first line, which is
			// all the CI gate's failure summary keeps (.amadan/test-gate.sh);
			// the trace follows in the full log.
			t.Errorf("seed %d failed: %s. Reproduce with LINKSIM_SEED=%d (alone, fresh world); if that passes, the failure "+
				"depends on the seeds before it on the shared world: LINKSIM_SEEDS=%d.\nall failed checks:\n  %s\n\ntrace:\n  %s",
				seed, s.fails[0], seed, seed, strings.Join(s.fails, "\n  "), strings.Join(s.trace, "\n  "))
			if failed == linkSimMaxFailedSeeds {
				t.FailNow()
			}
		}
		s.cleanup()
	}
	t.Logf("%d seeds, up to %d steps each, in %s: %d requests and opens served, %d refused (%d of them published; %d reached an app after their answer), %d GETs sent again by the client, %d streams opened, %d revoked streams ended at %d ticks (%d transient; %d at %d ticks with no reload), %d retargets",
		len(seeds), maxSteps, time.Since(start).Round(time.Millisecond),
		stats.served, stats.refused, stats.refusedPublished, stats.late, stats.resent, stats.streams, stats.revokedEnded, stats.ticks, stats.transient,
		stats.revokedUnreloaded, stats.unreloaded, stats.retargets)
	if !one && len(seeds) >= linkSimDefaultSeeds {
		// A full run that reached none of these proves nothing.
		for what, n := range map[string]int{"served": stats.served, "refused": stats.refused, "streams opened": stats.streams,
			"revoked streams ended": stats.revokedEnded, "transient revocations": stats.transient, "retargets": stats.retargets,
			"revoked streams ended with no reload": stats.revokedUnreloaded} {
			if n == 0 {
				t.Errorf("coverage: %d seeds had no %s", len(seeds), what)
			}
		}
	}
}

// TestLinkSimHomeLateArrivals holds the late-arrival oracle to what it allows:
// a request the hub gave up on (502, 504 or no answer) may reach an app
// after its answer, but only one its name was published to at some moment
// since it was sent; after any other answer, or at any other app, the seed
// fails. Before the tags, seeds 233, 376 and 489 failed under four-core
// contention locally (CI's 160 and 246 at 32d071c0 are the likely same
// case; the gate summary kept no trace): an SSE open answered 502, when an
// unpublish replaced the connection under it, reached its app after the
// step had counted, and the next step's count took it for its own.
func TestLinkSimHomeLateArrivals(t *testing.T) {
	shop, blog := &linkTestApp{name: "shop"}, &linkTestApp{name: "blog"}
	arrive := func(a *linkTestApp, id string) {
		a.mu.Lock()
		a.seen = append(a.seen, linkSeen{SimReq: id})
		a.mu.Unlock()
	}
	for _, tc := range []struct {
		name      string
		pub       string // what "one" is published to when the request is sent, "" for nothing
		status    int
		widen     string // a target "one" is published to after the answer, "" for none
		at        *linkTestApp
		wantFails bool
	}{
		{"502 then its own target", "shop", http.StatusBadGateway, "", shop, false},
		{"no answer then its own target", "shop", 0, "", shop, false},
		{"502 then a target published since", "shop", http.StatusBadGateway, "blog", blog, false},
		{"502 then a target never published", "shop", http.StatusBadGateway, "", blog, true},
		{"unpublished at send, then an app", "", 0, "", shop, true},
		{"404 then its own target", "shop", http.StatusNotFound, "", shop, true},
		{"503 then its own target", "shop", http.StatusServiceUnavailable, "", shop, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &homeSim{t: t, stats: &homeSimStats{}, pub: map[string]string{},
				targets: []homeSimTarget{{key: "shop", test: shop}, {key: "blog", test: blog}}, seed: time.Now().UnixNano()}
			if tc.pub != "" {
				s.pub["one"] = tc.pub
			}
			id := s.tag()
			s.admitted(id, "one", s.reached(id, "an SSE open"), "an SSE open", tc.status)
			if len(s.fails) != 0 || len(s.pending) != 1 {
				t.Fatalf("before the arrival: fails %q, %d pending", s.fails, len(s.pending))
			}
			if tc.widen != "" {
				s.widen("one", tc.widen)
			}
			arrive(tc.at, id)
			s.late()
			if got := len(s.fails) != 0; got != tc.wantFails {
				t.Fatalf("fails = %q, want failing %v", s.fails, tc.wantFails)
			}
			if len(s.pending) != 0 || s.stats.late != 1 {
				t.Fatalf("after the arrival: %d pending, %d late", len(s.pending), s.stats.late)
			}
		})
	}
}

// TestLinkSimHomeClientRetries holds the duplicate check to what it allows.
// CI seed 155 at 9e514dda failed "request 155-7 reached the apps 2 times":
// a replaced connection cut the answer off after its head, the hub's
// reverse proxy aborted with nothing written, and the visitor's client
// sent the GET again on a new connection. Under four-core contention
// locally, 13 GETs took two attempts (the first on a reused connection;
// the hub's handler ran twice and aborted the first after WriteHeader with
// no body byte written). A GET or HEAD may reach its app once per attempt;
// any other method, and a WebSocket open, once in all.
func TestLinkSimHomeClientRetries(t *testing.T) {
	for _, tc := range []struct {
		name      string
		method    string
		attempts  int
		arrivals  int
		wantFails bool
	}{
		{"GET sent twice, arrived twice", http.MethodGet, 2, 2, false},
		{"HEAD sent twice, arrived twice", http.MethodHead, 2, 2, false},
		{"GET sent twice, arrived once", http.MethodGet, 2, 1, false},
		{"GET sent once, arrived twice", http.MethodGet, 1, 2, true},
		{"GET sent twice, arrived three times", http.MethodGet, 2, 3, true},
		{"POST in two attempts, arrived twice", http.MethodPost, 2, 2, true},
		{"PUT in two attempts, arrived twice", http.MethodPut, 2, 2, true},
		{"POST sent once, arrived once", http.MethodPost, 1, 1, false},
		{"WebSocket open, arrived twice", "", 1, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shop := &linkTestApp{name: "shop"}
			s := &homeSim{t: t, stats: &homeSimStats{}, pub: map[string]string{"one": "shop"},
				targets: []homeSimTarget{{key: "shop", test: shop}}, seed: time.Now().UnixNano()}
			id := s.tag()
			if tc.method != "" {
				s.sent(id, tc.method, tc.attempts)
			}
			for range tc.arrivals {
				shop.seen = append(shop.seen, linkSeen{SimReq: id})
			}
			s.admitted(id, "one", s.reached(id, "a request"), "a request", http.StatusOK)
			if got := len(s.fails) != 0; got != tc.wantFails {
				t.Fatalf("fails = %q, want failing %v", s.fails, tc.wantFails)
			}
		})
	}
}

// TestLinkRepublishSameTargetBetweenTicks is the transient revocation the
// simulation's oracle records: a stream open on shop under demo, demo
// unpublished and published to shop again before the tick. The same
// (name, account, app) is published at the tick, but the unpublish
// revoked the stream, and the replaced connection ends it.
func TestLinkRepublishSameTargetBetweenTicks(t *testing.T) {
	w := newLinkedWorld(t, map[string]string{"demo": "shop"})
	sse := w.openSSE(t, "demo")
	ws := w.openWS(t, "demo")
	if ok, err := w.homeReg.DeleteHomeLinkApp("demo"); err != nil || !ok {
		t.Fatalf("DeleteHomeLinkApp = %v, %v", ok, err)
	}
	w.publish(t, "demo", "shop")
	resumed := time.Now()
	w.reloadHome(t)
	linkEndsWithin(t, "shop's SSE response under demo", sse, resumed, linkWatch)
	linkEndsWithin(t, "shop's WebSocket under demo", ws, resumed, linkWatch)
	w.waitConnected(t)
	linkWait(t, "demo serves shop again", func() bool {
		resp, body := w.via(t, "GET", "demo", "/", nil, "")
		return resp.StatusCode == http.StatusOK && body == "shop"
	})
}
