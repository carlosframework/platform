package edge

import (
	"context"
	"crypto/sha256"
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
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
)

// #1815, the edge's half (forwardlearned.go), through the two-edge forward
// scene: annie's activator is learnAct, which answers as the real one does
// when a request's wake meets betty's lease (internal/activator's
// haleaseheld_forward_test.go drives that half with the real HA acquire).

// learnAct is annie's activator for #1815: the holder cache misses, so
// ForwardTarget serves here by waking, until the wake meets the holder's
// lease and learns it (#1763); ServeHTTP is that wake. It then hands the
// request to ForwardToLearnedHolder and gives today's 503 when that does
// not take it. A verified hop gets the hop's holder diagnostic instead, as
// answerForwarded writes it.
type learnAct struct {
	*fwAct
	holder  string
	learned atomic.Bool
	// waking, when set, holds every wake until it is closed; inWake counts
	// the requests waiting on it (waiters coalesced on one wake).
	waking chan struct{}
	inWake atomic.Int64
	mu     sync.Mutex
	handed []bool
}

func newLearnAct(holder string) *learnAct {
	return &learnAct{fwAct: &fwAct{}, holder: holder}
}

func (a *learnAct) ForwardTarget(context.Context, registry.Route, func() boxchoice.WakeSnapshot) ForwardDecision {
	a.asked.Add(1)
	if a.learned.Load() {
		return ForwardDecision{Ref: a.holder, Gen: 1}
	}
	return ForwardDecision{Wakes: true}
}

func (a *learnAct) ServeHTTP(w http.ResponseWriter, r *http.Request, _ registry.Route, _ http.Handler) bool {
	if a.waking != nil {
		a.inWake.Add(1)
		<-a.waking
	}
	a.learned.Store(true)
	handed := ForwardToLearnedHolder(w, r)
	a.mu.Lock()
	a.handed = append(a.handed, handed)
	a.mu.Unlock()
	if handed {
		return true
	}
	MarkAnswered(r)
	if HopVerified(r) {
		w.Header().Set(holderHeader, "carol")
		Unavailable(w, "forwarded-waking-elsewhere", "instance is waking elsewhere; retry shortly", 1)
		return true
	}
	Unavailable(w, "waking-elsewhere", "instance is waking elsewhere; retry shortly", 10)
	return true
}

func (a *learnAct) handedOff() []bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]bool(nil), a.handed...)
}

// learnScene is the forward scene with annie's activator act, and every
// forward dial counted.
func learnScene(t *testing.T, act *learnAct) (*fwScene, *atomic.Int64) {
	t.Helper()
	x := newFwScene(t, fwOpts{aAct: act})
	var dials atomic.Int64
	countDials(t, &dials, x.b.tlsAddr)
	return x, &dials
}

// countDials points every forward dial at addr, counting them.
func countDials(t *testing.T, n *atomic.Int64, addr string) {
	t.Helper()
	old := forwardDial
	forwardDial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		n.Add(1)
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	t.Cleanup(func() { forwardDial = old })
}

// visit is one visitor request through annie: method, host and path, a
// body ("" for none) and headers as name, value pairs.
func visit(t *testing.T, x *fwScene, method, host, path, body string, hdr ...string) (*http.Response, string) {
	t.Helper()
	resp, b, err := tryVisit(x, method, host, path, body, hdr...)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

// tryVisit is visit with the error returned, for a goroutine.
func tryVisit(x *fwScene, method, host, path, body string, hdr ...string) (*http.Response, string, error) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, "https://"+host+path, rd)
	if err != nil {
		return nil, "", err
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := x.a.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

func TestLearnedHolderGetsTheFirstRequest(t *testing.T) {
	act := newLearnAct("betty")
	x, dials := learnScene(t, act)
	resp, body := visit(t, x, "GET", fwHost, "/", "")
	if resp.StatusCode != 200 || body != "betty|"+fwHost+"|/" {
		t.Fatalf("the first request: %d %q (answer %q), want betty's 200", resp.StatusCode, body, resp.Header.Get(answerHeader))
	}
	if got := act.handedOff(); len(got) != 1 || !got[0] {
		t.Fatalf("handed to the learned holder: %v, want once", got)
	}
	if a, b := x.aApp.n.Load(), x.bApp.n.Load(); a != 0 || b != 1 || dials.Load() != 1 || act.asked.Load() != 2 {
		t.Fatalf("apps annie %d betty %d, %d dials, %d decisions; want 0, 1, 1 and 2 (the front door's, then the learned one)", a, b, dials.Load(), act.asked.Load())
	}
	// The forward's outcome reached the activator as a warm-cache
	// forward's does.
	notes := act.noted()
	if len(notes) != 1 || notes[0].res.Kind != Holder || notes[0].res.Outcome != ForwardDone || notes[0].res.Ref != "betty" || notes[0].res.Status != 200 {
		t.Fatalf("notes %+v, want betty's 200 as a holder forward", notes)
	}
	// The holder bills the request it served; annie does not.
	annie, betty := x.take(t, fwHost)
	if annie.use.Requests != 0 || betty.use.Requests != 1 {
		t.Fatalf("billed: annie %d, betty %d; want 0 and 1", annie.use.Requests, betty.use.Requests)
	}
	// The next request is forwarded at the front door, as before.
	if resp, body := visit(t, x, "GET", fwHost, "/next", ""); resp.StatusCode != 200 || body != "betty|"+fwHost+"|/next" {
		t.Fatalf("the next request: %d %q", resp.StatusCode, body)
	}
	if got := act.handedOff(); len(got) != 1 {
		t.Fatalf("the next request reached annie's activator: %v", got)
	}
}

// The body reaches the holder whole and once: a small one, copied whole
// for a replay, and one past the copy's 64 KiB, which streams.
func TestLearnedHolderGetsTheBodyOnce(t *testing.T) {
	for _, size := range []int{5000, 100 << 10} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			act := newLearnAct("betty")
			x, _ := learnScene(t, act)
			sent := strings.Repeat("0123456789abcdef", size/16)
			sum := sha256.Sum256([]byte(sent))
			want := fmt.Sprintf("betty|%d|%x", len(sent), sum[:8])
			resp, body := visit(t, x, "POST", fwHost, "/echo-body", sent)
			if resp.StatusCode != 200 || body != want {
				t.Fatalf("POST: %d %q (answer %q), want %q", resp.StatusCode, body, resp.Header.Get(answerHeader), want)
			}
			if a, b := x.aApp.n.Load(), x.bApp.n.Load(); a != 0 || b != 1 {
				t.Fatalf("apps annie %d betty %d, want the body at betty once", a, b)
			}
		})
	}
}

// annie's gate takes its cookie off the request on the way through. What
// the holder gets is the request as it arrived, so the holder's own gate
// admits it.
func TestLearnedHolderGetsTheRequestAsItArrived(t *testing.T) {
	act := newLearnAct("betty")
	x, _ := learnScene(t, act)
	cookie := gate.CookieName + "=" + gate.Mint(fwGatedHost, x.hash, time.Now().Add(time.Hour))
	resp, body := visit(t, x, "GET", fwGatedHost, "/in", "", "Cookie", cookie)
	if resp.StatusCode != 200 || body != "betty|"+fwGatedHost+"|/in" {
		t.Fatalf("gated: %d %q (answer %q), want betty's 200", resp.StatusCode, body, resp.Header.Get(answerHeader))
	}
}

// Requests coalesced on one wake each carry the refusal, and each goes to
// the holder itself, once.
func TestLearnedHolderGetsEveryCoalescedWaiter(t *testing.T) {
	act := newLearnAct("betty")
	act.waking = make(chan struct{})
	x, _ := learnScene(t, act)
	const n = 4
	type answer struct {
		status int
		body   string
		err    error
	}
	answers := make(chan answer, n)
	for i := range n {
		go func() {
			resp, body, err := tryVisit(x, "GET", fwHost, fmt.Sprintf("/w%d", i), "")
			if err != nil {
				answers <- answer{err: err}
				return
			}
			answers <- answer{resp.StatusCode, body, nil}
		}()
	}
	laWaitFor(t, "every request to join the wake", func() bool { return act.inWake.Load() == n })
	close(act.waking)
	for range n {
		if a := <-answers; a.err != nil || a.status != 200 || !strings.HasPrefix(a.body, "betty|"+fwHost+"|/w") {
			t.Fatalf("a waiter: %d %q %v, want betty's 200", a.status, a.body, a.err)
		}
	}
	if got := x.bApp.n.Load(); got != n {
		t.Fatalf("betty's app was sent %d requests, want %d", got, n)
	}
	for _, h := range act.handedOff() {
		if !h {
			t.Fatalf("handed: %v, want every waiter forwarded", act.handedOff())
		}
	}
}

// A learned holder that cannot be reached keeps the fail-closed answer
// (503, Retry-After 10, the holder-unreachable answer) within the forward's
// connect bound, and the activator is told it was unreachable, which makes
// the real one mark the holder suspect.
func TestLearnedHolderUnreachableFailsClosed(t *testing.T) {
	for _, blackholed := range []bool{false, true} {
		t.Run(fmt.Sprintf("blackholed=%v", blackholed), func(t *testing.T) {
			act := newLearnAct("betty")
			x, _ := learnScene(t, act)
			if blackholed {
				old := forwardDial
				forwardDial = func(ctx context.Context, _, _ string) (net.Conn, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				t.Cleanup(func() { forwardDial = old })
			} else {
				x.b.door.Listener.Close()
				x.b.door.CloseClientConnections()
			}
			start := time.Now()
			resp, body := visit(t, x, "GET", fwHost, "/", "")
			took := time.Since(start)
			if resp.StatusCode != 503 || resp.Header.Get("Retry-After") != "10" || resp.Header.Get(answerHeader) != "holder-unreachable" || body != "instance is waking elsewhere; retry shortly\n" {
				t.Fatalf("%d Retry-After %q answer %q %q, want the holder-unreachable 503", resp.StatusCode, resp.Header.Get("Retry-After"), resp.Header.Get(answerHeader), body)
			}
			if took > forwardDialTimeout+3*time.Second {
				t.Fatalf("the answer took %v, past the forward's connect bound", took)
			}
			notes := act.noted()
			if len(notes) != 1 || notes[0].res.Outcome != ForwardUnreachable || notes[0].res.Ref != "betty" || notes[0].res.Kind != Holder {
				t.Fatalf("notes %+v, want betty unreachable", notes)
			}
			if a := x.aApp.n.Load(); a != 0 {
				t.Fatalf("annie's app was sent %d requests", a)
			}
		})
	}
}

// A verified hop is never forwarded again (I4): nothing is kept for it,
// so annie's activator gives the hop's holder diagnostic, and annie dials
// nobody.
func TestLearnedHolderNeverTakesAHop(t *testing.T) {
	act := newLearnAct("betty")
	x, dials := learnScene(t, act)
	countDials(t, dials, x.a.tlsAddr) // betty's forward to annie
	req, err := http.NewRequest("GET", "https://"+fwHost+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := x.b.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Fatalf("the hop's answer through betty: %d, want 503", resp.StatusCode)
	}
	if got := act.handedOff(); len(got) != 1 || got[0] {
		t.Fatalf("handed: %v, want the hop refused once", got)
	}
	notes := x.bAct.noted()
	if len(notes) != 1 || notes[0].res.Status != 503 || notes[0].res.Holder != "carol" {
		t.Fatalf("betty was told %+v, want annie's 503 naming carol", notes)
	}
	if dials.Load() != 1 || act.asked.Load() != 0 {
		t.Fatalf("%d dials and %d decisions on annie, want betty's one dial and none", dials.Load(), act.asked.Load())
	}
}

// ForwardToLearnedHolder writes nothing and asks nothing when it cannot
// forward: nothing kept, a second call, a body read here, or a decision
// that is not a holder to forward to.
func TestForwardToLearnedHolderRefusals(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	up, ok := x.a.edge.lookupUpstream(fwHost)
	if !ok {
		t.Fatal("no route")
	}
	kept := func(fw HAForwarder, body string) *http.Request {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		return keepForLearnedHolder(x.a.edge, httptest.NewRequest("POST", "https://"+fwHost+"/echo-body", rd), fwHost, up.route, fw, nil)
	}
	untouched := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != 200 || rec.Body.Len() != 0 || len(rec.Header()) != 0 {
			t.Fatalf("wrote %d %q %v", rec.Code, rec.Body.String(), rec.Header())
		}
	}

	t.Run("nothing kept", func(t *testing.T) {
		rec := httptest.NewRecorder()
		if ForwardToLearnedHolder(rec, httptest.NewRequest("GET", "https://"+fwHost+"/", nil)) {
			t.Fatal("forwarded")
		}
		untouched(t, rec)
	})
	t.Run("once", func(t *testing.T) {
		fw := &fwAct{target: "betty"}
		r := kept(fw, "abc")
		rec := httptest.NewRecorder()
		if !ForwardToLearnedHolder(rec, r) || rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "betty|3|") {
			t.Fatalf("the first call: %d %q", rec.Code, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		if ForwardToLearnedHolder(rec, r) || fw.asked.Load() != 1 {
			t.Fatalf("the second call forwarded, or asked (%d decisions)", fw.asked.Load())
		}
		untouched(t, rec)
	})
	t.Run("body read here", func(t *testing.T) {
		fw := &fwAct{target: "betty"}
		r := kept(fw, "abc")
		r.Body = io.NopCloser(strings.NewReader("abc"))
		rec := httptest.NewRecorder()
		if ForwardToLearnedHolder(rec, r) || fw.asked.Load() != 0 {
			t.Fatalf("forwarded a replaced body (%d decisions)", fw.asked.Load())
		}
		untouched(t, rec)
	})
	for name, fw := range map[string]*fwAct{
		"serve here":  {},
		"refuse":      {target: "betty", refuse: true},
		"unavailable": {unavailable: true},
		"placement":   {target: "betty", kind: Placement},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			if ForwardToLearnedHolder(rec, kept(fw, "")) || fw.asked.Load() != 1 {
				t.Fatalf("forwarded (%d decisions)", fw.asked.Load())
			}
			untouched(t, rec)
			if n := x.bApp.n.Load(); n != 1 {
				t.Fatalf("betty's app has %d requests, want only the once case's", n)
			}
		})
	}
}

// The holder's answer is not this box's to store: a cacheable response
// relayed from the holder leaves annie's response cache empty.
func TestLearnedHolderAnswerIsNotStoredHere(t *testing.T) {
	act := newLearnAct("betty")
	x, _ := learnScene(t, act)
	resp, body := visit(t, x, "GET", fwHost, "/assets/a.js", "")
	if resp.StatusCode != 200 || body != fwAssetBody || resp.Header.Get("Cache-Control") == "" {
		t.Fatalf("the first request: %d %q, want betty's cacheable asset", resp.StatusCode, body)
	}
	if got := act.handedOff(); len(got) != 1 || !got[0] {
		t.Fatalf("handed to the learned holder: %v, want once", got)
	}
	x.take(t, fwHost)
	if hosts := x.a.edge.cache.cachedHosts(); len(hosts) != 0 {
		t.Fatalf("annie stored the holder's answer for %v", hosts)
	}
}
