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

// learnAct is annie's activator for #1815: before the wake, ForwardTarget
// answers first (by default, serve here by waking); ServeHTTP is the wake,
// which meets the holder's lease and learns it (#1763). It then hands the
// request to ForwardToLearnedHolder as beginAfterLearned does: answered,
// served here (false: the edge's proxy serves it, as begin once more
// would), or today's 503. A verified hop gets the hop's holder diagnostic,
// as answerForwarded writes it.
type learnAct struct {
	*fwAct
	holder  string
	first   ForwardDecision
	learned atomic.Bool
	// waking, when set, holds every wake until it is closed; inWake counts
	// the requests waiting on it (waiters coalesced on one wake).
	waking chan struct{}
	inWake atomic.Int64
	mu     sync.Mutex
	handed []LearnedOutcome
	// onNote, when set, runs after each forward's outcome is noted.
	onNote func(ForwardResult)
}

func (a *learnAct) NoteForward(host string, res ForwardResult) {
	a.fwAct.NoteForward(host, res)
	if a.onNote != nil {
		a.onNote(res)
	}
}

func newLearnAct(holder string) *learnAct {
	return &learnAct{fwAct: &fwAct{}, holder: holder, first: ForwardDecision{Wakes: true}}
}

func (a *learnAct) ForwardTarget(context.Context, registry.Route, func() boxchoice.WakeSnapshot) ForwardDecision {
	a.asked.Add(1)
	if a.learned.Load() {
		return ForwardDecision{Ref: a.holder, Gen: 1}
	}
	return a.first
}

func (a *learnAct) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, _ http.Handler) bool {
	if a.waking != nil {
		a.inWake.Add(1)
		<-a.waking
	}
	if a.learned.Load() && !HopVerified(r) && r.Context().Value(learnedForwardKey{}) == nil {
		return false // awake here: a request handed back earlier woke it
	}
	a.learned.Store(true)
	got := ForwardToLearnedHolder(w, r, rt, ForwardDecision{Ref: a.holder, Gen: 1})
	a.mu.Lock()
	a.handed = append(a.handed, got)
	a.mu.Unlock()
	switch got {
	case LearnedAnswered:
		return true
	case LearnedServeHere:
		return false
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

func (a *learnAct) handedOff() []LearnedOutcome {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]LearnedOutcome(nil), a.handed...)
}

// learnScene is the forward scene with annie's activator act (betty's bAct
// when not nil), and every forward dial counted.
func learnScene(t *testing.T, act *learnAct, bAct Activator) (*fwScene, *atomic.Int64) {
	t.Helper()
	x := newFwScene(t, fwOpts{aAct: act, bAct: bAct})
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

// armRules gives the scene's app edge rules on annie, so annie wraps every
// request body to scrub its trailers (edgeRulesAdmit).
func armRules(t *testing.T, x *fwScene) {
	t.Helper()
	if err := x.a.reg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: "abc", App: "shop",
		Rules: []byte(`{"schema":1,"headers":["X-Learned-Test-*"]}`)}); err != nil {
		t.Fatal(err)
	}
	x.a.edge.EnableEdgeRules(nil)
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

func wantHanded(t *testing.T, act *learnAct, want ...LearnedOutcome) {
	t.Helper()
	got := act.handedOff()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("hand-offs %v, want %v", got, want)
	}
}

// echoOf is fwApp's /echo-body answer from box for body.
func echoOf(box, body string) string {
	sum := sha256.Sum256([]byte(body))
	return fmt.Sprintf("%s|%d|%x", box, len(body), sum[:8])
}

func TestLearnedHolderGetsTheFirstRequest(t *testing.T) {
	act := newLearnAct("betty")
	x, dials := learnScene(t, act, nil)
	want := "betty|" + fwHost + "|/"
	resp, body := visit(t, x, "GET", fwHost, "/", "")
	if resp.StatusCode != 200 || body != want {
		t.Fatalf("the first request: %d %q (answer %q), want betty's 200", resp.StatusCode, body, resp.Header.Get(answerHeader))
	}
	wantHanded(t, act, LearnedAnswered)
	if a, b := x.aApp.n.Load(), x.bApp.n.Load(); a != 0 || b != 1 || dials.Load() != 1 || act.asked.Load() != 1 {
		t.Fatalf("apps annie %d betty %d, %d dials, %d decisions; want 0, 1, 1 and 1 (the front door's)", a, b, dials.Load(), act.asked.Load())
	}
	// The forward's outcome reached the activator as a warm-cache
	// forward's does.
	notes := act.noted()
	if len(notes) != 1 || notes[0].res.Kind != Holder || notes[0].res.Outcome != ForwardDone || notes[0].res.Ref != "betty" || notes[0].res.Status != 200 {
		t.Fatalf("notes %+v, want betty's 200 as a holder forward", notes)
	}
	// One delivery, observed by the box that served it and by nobody else.
	annie, betty := x.take(t, fwHost)
	wantNothing(t, "the relaying box", annie)
	wantOneDelivery(t, "the holder", betty, len(want), 200)
	// The next request is forwarded at the front door, as before.
	if resp, body := visit(t, x, "GET", fwHost, "/next", ""); resp.StatusCode != 200 || body != "betty|"+fwHost+"|/next" {
		t.Fatalf("the next request: %d %q", resp.StatusCode, body)
	}
	wantHanded(t, act, LearnedAnswered)
}

// The body reaches the holder whole and once: a small one, copied whole
// for a replay, and one past the copy's 64 KiB, which streams; with the
// app's edge rules armed on annie, whose trailer scrub wraps the body.
func TestLearnedHolderGetsTheBodyOnce(t *testing.T) {
	for _, rules := range []bool{false, true} {
		for _, size := range []int{5000, 100 << 10} {
			t.Run(fmt.Sprintf("rules=%v/%d", rules, size), func(t *testing.T) {
				act := newLearnAct("betty")
				x, _ := learnScene(t, act, nil)
				if rules {
					armRules(t, x)
				}
				sent := strings.Repeat("0123456789abcdef", size/16)
				resp, body := visit(t, x, "POST", fwHost, "/echo-body", sent)
				if resp.StatusCode != 200 || body != echoOf("betty", sent) {
					t.Fatalf("POST: %d %q (answer %q), want betty's echo", resp.StatusCode, body, resp.Header.Get(answerHeader))
				}
				wantHanded(t, act, LearnedAnswered)
				if a, b := x.aApp.n.Load(), x.bApp.n.Load(); a != 0 || b != 1 {
					t.Fatalf("apps annie %d betty %d, want the body at betty once", a, b)
				}
			})
		}
	}
}

// annie's gate takes its cookie off the request on the way through. What
// the holder gets is the request as it arrived, so the holder's own gate
// admits it.
func TestLearnedHolderGetsTheRequestAsItArrived(t *testing.T) {
	act := newLearnAct("betty")
	x, _ := learnScene(t, act, nil)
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
	x, _ := learnScene(t, act, nil)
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
	wantHanded(t, act, LearnedAnswered, LearnedAnswered, LearnedAnswered, LearnedAnswered)
}

// A learned holder that cannot be reached keeps the fail-closed answer
// (503, Retry-After 10, the holder-unreachable answer) within the forward's
// connect bound, and the activator is told it was unreachable, which makes
// the real one mark the holder suspect.
func TestLearnedHolderUnreachableFailsClosed(t *testing.T) {
	for _, blackholed := range []bool{false, true} {
		t.Run(fmt.Sprintf("blackholed=%v", blackholed), func(t *testing.T) {
			act := newLearnAct("betty")
			x, _ := learnScene(t, act, nil)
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
	x, dials := learnScene(t, act, nil)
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
	wantHanded(t, act, LearnedDeclined)
	notes := x.bAct.noted()
	if len(notes) != 1 || notes[0].res.Status != 503 || notes[0].res.Holder != "carol" {
		t.Fatalf("betty was told %+v, want annie's 503 naming carol", notes)
	}
	if dials.Load() != 1 || act.asked.Load() != 0 {
		t.Fatalf("%d dials and %d decisions on annie, want betty's one dial and none", dials.Load(), act.asked.Load())
	}
}

// The holder's answer is not this box's to store: a cacheable response
// relayed from the holder leaves annie's response cache empty.
func TestLearnedHolderAnswerIsNotStoredHere(t *testing.T) {
	act := newLearnAct("betty")
	x, _ := learnScene(t, act, nil)
	resp, body := visit(t, x, "GET", fwHost, "/assets/a.js", "")
	if resp.StatusCode != 200 || body != fwAssetBody || resp.Header.Get("Cache-Control") == "" {
		t.Fatalf("the first request: %d %q, want betty's cacheable asset", resp.StatusCode, body)
	}
	wantHanded(t, act, LearnedAnswered)
	x.take(t, fwHost)
	if hosts := x.a.edge.cache.cachedHosts(); len(hosts) != 0 {
		t.Fatalf("annie stored the holder's answer for %v", hosts)
	}
}

// An asset fill's own allow-listed request inherits the visitor's context
// but is not the request the front door kept: it is never handed over.
// The fill ends having delivered nothing, and the visitor's own request
// goes to the holder instead (assetForward), so the first request on a
// declared asset path gets the asset, and annie stores nothing from it:
// the holder's own asset catch decides that. The asset cache is armed on
// annie only, so betty's app sees whatever reaches betty: one request, the
// visitor's own, with its credentials as any forward of it carries them;
// the fill never reaches betty.
func TestLearnedHolderNeverTakesAnAssetFill(t *testing.T) {
	act := newLearnAct("betty")
	x, _ := learnScene(t, act, nil)
	x.b.edge.stopAssetSweep()
	x.b.edge.assets.Store(nil)
	resp, body := visit(t, x, "GET", fwAssetHost, "/assets/app.js", "",
		"Cookie", "session=visitor-secret", "Authorization", "Bearer visitor-secret")
	x.take(t, fwAssetHost)
	if resp.StatusCode != 200 || body != fwAssetBody {
		t.Fatalf("the first request: %d %q (answer %q), want the asset from betty", resp.StatusCode, body, resp.Header.Get(answerHeader))
	}
	wantHanded(t, act, LearnedAnswered)
	if n, c := x.bApp.n.Load(), x.bApp.creds.Load(); n != 1 || c != 1 {
		t.Fatalf("betty's app got %d requests, %d with credentials; want the visitor's own only", n, c)
	}
	if n := x.aStore.Stats().Entries; n != 0 {
		t.Fatalf("annie's asset store holds %d entries", n)
	}
	if hosts := x.a.edge.cache.cachedHosts(); len(hosts) != 0 {
		t.Fatalf("annie's response cache holds %v", hosts)
	}
}

// I4 across the late forward: a first attempt that a handover sent on to
// a third box whose view entry went between the handover check and the
// second attempt's own check has spent an attempt, so the request is not
// kept, and its local wake's learned holder never gets a fresh first
// attempt: betty sees one hop, marked replayable, and nothing more is sent.
func TestLearnedHolderNotKeptAfterASpentAttempt(t *testing.T) {
	act := newLearnAct("betty")
	act.first = ForwardDecision{Ref: "betty", Gen: 1}
	x := newRpSceneWith(t, act)
	var dropped atomic.Bool
	var dropErr error
	act.onNote = func(ForwardResult) {
		// The first attempt's outcome is noted after its handover answer
		// passed handoverInRegion and before the follow checks its view.
		if dropped.CompareAndSwap(false, true) {
			dropErr = x.doraOutOfView()
		}
	}
	resp, _ := visit(t, x.fwScene, "GET", fwHost, "/", "")
	if !dropped.Load() || dropErr != nil {
		t.Fatalf("dora never left the view between the checks (ran %v, %v)", dropped.Load(), dropErr)
	}
	if m := x.drain.marks(); len(m) != 1 || !m[0] {
		t.Fatalf("betty was asked about hops marked %v, want one replayable hop", m)
	}
	if b, d := x.counts(t); b != 1 || d != 0 {
		t.Fatalf("betty saw %d requests and dora %d, want 1 and 0", b, d)
	}
	if got := act.handedOff(); len(got) > 0 && got[0] != LearnedDeclined {
		t.Fatalf("hand-offs %v: the request was kept after a spent attempt", got)
	}
	if resp.StatusCode != 503 {
		t.Fatalf("answer %d, want today's 503", resp.StatusCode)
	}
}

// A handover answer naming this box (the draining holder moved the host
// here, §25.5) returns the request here, where it is served once with its
// whole body: the two-member swap.
func TestLearnedHolderHandsTheRequestBackHere(t *testing.T) {
	for _, rules := range []bool{false, true} {
		t.Run(fmt.Sprintf("rules=%v", rules), func(t *testing.T) {
			act := newLearnAct("betty")
			drain := &rpMover{fwAct: &fwAct{}, mode: "handover", ref: "annie"}
			x, dials := learnScene(t, act, drain)
			if rules {
				armRules(t, x)
			}
			sent := strings.Repeat("x", 1000)
			resp, body := visit(t, x, "POST", fwHost, "/echo-body", sent)
			if resp.StatusCode != 200 || body != echoOf("annie", sent) {
				t.Fatalf("%d %q (answer %q), want annie's own echo", resp.StatusCode, body, resp.Header.Get(answerHeader))
			}
			wantHanded(t, act, LearnedServeHere)
			if a, b := x.aApp.n.Load(), x.bApp.n.Load(); a != 1 || b != 0 || dials.Load() != 1 {
				t.Fatalf("apps annie %d betty %d, %d dials; want the body at annie once and one dial", a, b, dials.Load())
			}
			if m := drain.marks(); len(m) != 1 || !m[0] {
				t.Fatalf("betty was asked about %v, want one replayable hop", m)
			}
		})
	}
}

// A cached holder out of view sends nothing and spends no attempt, so the
// request is served here by waking and kept: the holder that wake learns
// still gets it.
func TestLearnedHolderAfterAnOutOfViewEntry(t *testing.T) {
	act := newLearnAct("betty")
	act.first = ForwardDecision{Ref: "carol", Gen: 1}
	x, dials := learnScene(t, act, nil)
	resp, body := visit(t, x, "GET", fwHost, "/", "")
	if resp.StatusCode != 200 || body != "betty|"+fwHost+"|/" {
		t.Fatalf("%d %q (answer %q), want betty's 200", resp.StatusCode, body, resp.Header.Get(answerHeader))
	}
	wantHanded(t, act, LearnedAnswered)
	if dials.Load() != 1 || x.aApp.n.Load() != 0 {
		t.Fatalf("%d dials, annie's app %d; want one dial to betty and none here", dials.Load(), x.aApp.n.Load())
	}
}

// ForwardToLearnedHolder writes nothing when it cannot forward: nothing
// kept, another request that only shares the context, another host, a
// second call, a body something here started to read, or a decision that
// is not a holder to forward to.
func TestForwardToLearnedHolderRefusals(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	up, ok := x.a.edge.lookupUpstream(fwHost)
	if !ok {
		t.Fatal("no route")
	}
	betty := ForwardDecision{Ref: "betty", Gen: 1}
	fw := &fwAct{target: "betty"}
	kept := func(body string) *http.Request {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		return keepForLearnedHolder(x.a.edge, httptest.NewRequest("POST", "https://"+fwHost+"/echo-body", rd), fwHost, up.route, fw)
	}
	untouched := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != 200 || rec.Body.Len() != 0 || len(rec.Header()) != 0 {
			t.Fatalf("wrote %d %q %v", rec.Code, rec.Body.String(), rec.Header())
		}
	}
	declines := func(t *testing.T, r *http.Request, rt registry.Route, d ForwardDecision) {
		t.Helper()
		rec := httptest.NewRecorder()
		if got := ForwardToLearnedHolder(rec, r, rt, d); got != LearnedDeclined {
			t.Fatalf("answered %v, want declined", got)
		}
		untouched(t, rec)
	}

	t.Run("nothing kept", func(t *testing.T) {
		declines(t, httptest.NewRequest("GET", "https://"+fwHost+"/", nil), up.route, betty)
	})
	t.Run("another request on its context", func(t *testing.T) {
		r := kept("")
		declines(t, httptest.NewRequest("GET", "https://"+fwHost+"/", nil).WithContext(r.Context()), up.route, betty)
	})
	t.Run("another host", func(t *testing.T) {
		other := up.route
		other.Host = fwGatedHost
		declines(t, kept(""), other, betty)
	})
	t.Run("once", func(t *testing.T) {
		r := kept("abc")
		rec := httptest.NewRecorder()
		if got := ForwardToLearnedHolder(rec, r.WithContext(r.Context()), up.route, betty); got != LearnedAnswered || rec.Code != 200 || rec.Body.String() != echoOf("betty", "abc") {
			t.Fatalf("the first call: %v %d %q", got, rec.Code, rec.Body.String())
		}
		declines(t, r, up.route, betty)
	})
	t.Run("body read here", func(t *testing.T) {
		r := kept("abc")
		if _, err := r.Body.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		declines(t, r, up.route, betty)
	})
	for name, d := range map[string]ForwardDecision{
		"serve here":  {},
		"refuse":      {Ref: "betty", Refuse: true},
		"unavailable": {Unavailable: true},
		"placement":   {Ref: "betty", Kind: Placement},
		"not in view": {Ref: "carol"},
	} {
		t.Run(name, func(t *testing.T) { declines(t, kept("abc"), up.route, d) })
	}
	if n := x.bApp.n.Load(); n != 1 {
		t.Fatalf("betty's app has %d requests, want only the once case's", n)
	}
}
