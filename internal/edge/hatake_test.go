package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// The take request (hatake.go; region HA §25.7) between real edges over
// real TLS, as the drain scene runs them. The receiver's activator is a
// fake that records what it was asked and answers as told.

const takeHostName = "moving.example.com"

// takeRoute is the moving host's row on a successor: an HA instance the
// activator manages.
var takeRoute = registry.Route{Host: takeHostName, Kind: "instance", HA: true, Hibernate: true, Provisioned: true,
	Socket: "/nonexistent/take.sock", Status: "ready", Account: "bdk", App: "shop", Pool: "ha"}

// takeWorkerRoute is an always-on worker's row on the successor: a
// sidecar, which the HTTP route table never holds.
var takeWorkerRoute = registry.Route{Host: "bot.shop.bdk.sidecar.internal", Kind: "sidecar", HA: true, Provisioned: true,
	Status: "ready", Account: "bdk", App: "shop", Pool: "ha"}

type takeCall struct {
	host, lifetime string
	markerGen      int64
	sidecar        bool
}

// takerAct is an Activator with a take half.
type takerAct struct {
	fakeActivator
	mu     sync.Mutex
	calls  []takeCall
	answer TakeAnswer
}

func (f *takerAct) TakeHost(_ context.Context, rt registry.Route, lifetime string, markerGen int64) TakeAnswer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, takeCall{rt.Host, lifetime, markerGen, rt.IsSidecar()})
	return f.answer
}

func (f *takerAct) taken() []takeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]takeCall(nil), f.calls...)
}

func (f *takerAct) served() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fakeActivator.served
}

func (f *takerAct) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	f.mu.Lock()
	f.fakeActivator.served++
	f.mu.Unlock()
	w.WriteHeader(http.StatusTeapot)
	return true
}

// takeScene is annie (draining, the asker), betty (the successor, with
// a taker) and carol (a second edge, with a taker of her own).
type takeScene struct {
	*drainScene
	annie, betty, carol *drainBox
	bettyAct, carolAct  *takerAct
}

func newTakeScene(t *testing.T) *takeScene {
	t.Helper()
	s := &takeScene{drainScene: newDrainScene(t), bettyAct: &takerAct{}, carolAct: &takerAct{}}
	s.extra = map[string]map[string]any{"betty": {"ha_take": 1}, "carol": {"ha_take": 1}}
	s.annie = s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	failed := takeWorkerRoute
	failed.Host, failed.Status = "failed.shop.bdk.sidecar.internal", "failed"
	s.betty = s.addWith(t, "betty", "127.0.0.12", "blog.example.com", "eu-west-1", s.bettyAct, takeRoute, takeWorkerRoute, failed)
	s.carol = s.addWith(t, "carol", "127.0.0.13", "news.example.com", "eu-west-1", s.carolAct, takeRoute)
	for _, x := range []*drainBox{s.annie, s.betty, s.carol} {
		s.file(t, x, drainGen0, notDrain)
	}
	s.sync(t)
	return s
}

func (s *takeScene) take(peer string) (string, int64, error) {
	return s.annie.edge().Take(context.Background(), peer, takeHostName, "L-1", 6, "txn-1")
}

// A take reaches the successor's activator once, with the host's own row,
// the lifetime and the marker generation, and the answer names the holder
// at the lock's generation: the successor, or a third box that won.
func TestTakeAnswersTheHolder(t *testing.T) {
	s := newTakeScene(t)
	for name, tc := range map[string]struct {
		answer TakeAnswer
		holder string
		gen    int64
	}{
		"the successor":         {TakeAnswer{Holder: "betty", Gen: 7}, "betty", 7},
		"a third box won first": {TakeAnswer{Holder: "carol", Gen: 7}, "carol", 7},
	} {
		t.Run(name, func(t *testing.T) {
			s.bettyAct.mu.Lock()
			s.bettyAct.answer, s.bettyAct.calls = tc.answer, nil
			s.bettyAct.mu.Unlock()
			holder, gen, err := s.take("betty")
			if err != nil || holder != tc.holder || gen != tc.gen {
				t.Fatalf("take: %q %d %v, want %s at %d", holder, gen, err, tc.holder, tc.gen)
			}
			if got := s.bettyAct.taken(); len(got) != 1 || got[0] != (takeCall{takeHostName, "L-1", 6, false}) {
				t.Fatalf("betty's activator was asked %+v", got)
			}
		})
	}
	// No visitor: nothing reached an app or the activator's request path,
	// and carol (not asked) took nothing.
	if s.bettyAct.served() != 0 || len(s.betty.appSaw()) != 0 || len(s.carolAct.taken()) != 0 {
		t.Fatalf("served %d, app %v, carol %v", s.bettyAct.served(), s.betty.appSaw(), s.carolAct.taken())
	}
}

// An always-on worker is a sidecar row, never in the HTTP route table: a
// signed take still reaches the activator with the worker's own row, while
// an ordinary request for the worker's name is served by nothing.
func TestTakeAlwaysOnWorker(t *testing.T) {
	s := newTakeScene(t)
	s.bettyAct.answer = TakeAnswer{Holder: "betty", Gen: 3}
	holder, gen, err := s.annie.edge().Take(context.Background(), "betty", takeWorkerRoute.Host, "L-w", 2, "txn-1")
	if err != nil || holder != "betty" || gen != 3 {
		t.Fatalf("worker take: %q %d %v", holder, gen, err)
	}
	if got := s.bettyAct.taken(); len(got) != 1 || got[0] != (takeCall{takeWorkerRoute.Host, "L-w", 2, true}) {
		t.Fatalf("betty's activator was asked %+v", got)
	}
	_, _, err = s.annie.edge().Take(context.Background(), "betty", "failed.shop.bdk.sidecar.internal", "L-w", 2, "txn-1")
	var re *TakeRefusedError
	if !errors.As(err, &re) || re.Reason != TakeRefusedNoRoute {
		t.Fatalf("a worker row not ready: %v, want refused %s", err, TakeRefusedNoRoute)
	}
	if _, ok := s.betty.edge().current()[takeWorkerRoute.Host]; ok {
		t.Fatal("the worker entered the HTTP route table")
	}
	r := httptest.NewRequest(http.MethodGet, "http://"+takeWorkerRoute.Host+"/", nil)
	w := httptest.NewRecorder()
	s.betty.edge().ServeHTTP(w, r)
	if s.bettyAct.served() != 0 || len(s.betty.appSaw()) != 0 || w.Code == http.StatusOK {
		t.Fatalf("an ordinary request for the worker was served: %d", w.Code)
	}
	if n := len(s.bettyAct.taken()); n != 1 {
		t.Fatalf("takes reached the activator %d times, want 1", n)
	}
}

// What the asker makes of each answer that names no confirmed holder.
func TestTakeAnswersWithoutAHolder(t *testing.T) {
	s := newTakeScene(t)
	for name, tc := range map[string]struct {
		answer TakeAnswer
		check  func(error) bool
	}{
		"refused": {TakeAnswer{Refused: TakeRefusedDraining}, func(err error) bool {
			var re *TakeRefusedError
			return errors.As(err, &re) && re.Peer == "betty" && re.Reason == TakeRefusedDraining
		}},
		"none": {TakeAnswer{Reason: "the wake failed"}, func(err error) bool {
			return errors.Is(err, ErrTakeNoHolder) && !errors.Is(err, ErrTakeWakeTimeout) && strings.Contains(err.Error(), "the wake failed")
		}},
		// The receiver's wake wait reached its bound: carried on the wire,
		// so the drain re-reads the lock (Astra B1.1).
		"wake timeout": {TakeAnswer{Reason: "the wake failed: timed out", WakeTimeout: true}, func(err error) bool {
			return errors.Is(err, ErrTakeNoHolder) && errors.Is(err, ErrTakeWakeTimeout) && strings.Contains(err.Error(), "timed out")
		}},
		// A refusal is never a timeout, whatever else the answer says.
		"refused, timed out": {TakeAnswer{Refused: TakeRefusedPool, WakeTimeout: true}, func(err error) bool {
			var re *TakeRefusedError
			return errors.As(err, &re) && !errors.Is(err, ErrTakeWakeTimeout)
		}},
		"the asker itself": {TakeAnswer{Holder: "annie", Gen: 6}, func(err error) bool {
			return err != nil && strings.Contains(err.Error(), "this box still holds")
		}},
		"a holder with no generation": {TakeAnswer{Holder: "carol"}, func(err error) bool {
			return err != nil && strings.Contains(err.Error(), "generation 0")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s.bettyAct.mu.Lock()
			s.bettyAct.answer = tc.answer
			s.bettyAct.mu.Unlock()
			holder, gen, err := s.take("betty")
			if holder != "" || gen != 0 || !tc.check(err) {
				t.Fatalf("take: %q %d %v", holder, gen, err)
			}
		})
	}
}

// A peer whose file does not say ha_take: 1 is never sent a take: on an
// older box the path would reach a tenant's app. ha_handover: 1 alone (a
// box that understands held requests but is not HA, §25.9) is not a take
// capability either.
func TestTakeOnlyToAPeerThatSaysSo(t *testing.T) {
	for name, fields := range map[string]map[string]any{"absent": nil, "0": {"ha_take": 0}, "2": {"ha_take": 2},
		"a string": {"ha_take": "1"}, "true": {"ha_take": true}, "ha_handover alone": {"ha_handover": 1}} {
		t.Run(name, func(t *testing.T) {
			s := newTakeScene(t)
			if fields == nil {
				delete(s.extra, "betty")
			} else {
				s.extra["betty"] = fields
			}
			s.file(t, s.betty, drainGen0.Add(time.Second), notDrain)
			s.sync(t)
			before := s.betty.door.Load()
			if _, _, err := s.take("betty"); !errors.Is(err, ErrTakeUnsupported) {
				t.Fatalf("take: %v, want ErrTakeUnsupported", err)
			}
			if s.betty.door.Load() != before || s.annie.edge().PeerTakes("betty") {
				t.Fatal("a take was sent to a box that does not answer them")
			}
		})
	}
	s := newTakeScene(t)
	if !s.annie.edge().PeerTakes("betty") || s.annie.edge().PeerTakes("annie") || s.annie.edge().PeerTakes("nobody") {
		t.Fatal("PeerTakes does not read ha_take: 1")
	}
}

// The receiver's own refusals at the edge: no taker, and a host that is
// not this box's own hibernate-managed row.
func TestTakeReceiverRoute(t *testing.T) {
	s := newTakeScene(t)
	s.bettyAct.answer = TakeAnswer{Holder: "betty", Gen: 7}
	for name, host := range map[string]string{
		"a host not served here":        "elsewhere.example.com",
		"a row that is not an instance": "blog.example.com",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := s.annie.edge().Take(context.Background(), "betty", host, "L-1", 6, "txn-1")
			var re *TakeRefusedError
			if !errors.As(err, &re) || re.Reason != TakeRefusedNoRoute {
				t.Fatalf("take of %s: %v, want refused %s", host, err, TakeRefusedNoRoute)
			}
		})
	}
	if got := s.bettyAct.taken(); len(got) != 0 {
		t.Fatalf("the activator was asked %+v", got)
	}
	// annie has no taker at all.
	s.extra["annie"] = map[string]any{"ha_take": 1}
	s.file(t, s.annie, drainGen0.Add(time.Second), notDrain)
	s.sync(t)
	_, _, err := s.betty.edge().Take(context.Background(), "annie", takeHostName, "L-1", 6, "txn-1")
	var re *TakeRefusedError
	if !errors.As(err, &re) || re.Reason != TakeRefusedNoTaker {
		t.Fatalf("a take of a box with no taker: %v", err)
	}
}

// A take is accepted only as a signed request for this box. Sent as an
// ordinary client request, through a second edge, as a hop, misaddressed
// to another box, or forged, it is a bare 404, is never forwarded, and
// neither wakes nor acquires anything anywhere.
func TestTakeRefusesEverythingButASignedAsk(t *testing.T) {
	s := newTakeScene(t)
	s.bettyAct.answer = TakeAnswer{Holder: "betty", Gen: 7}
	s.carolAct.answer = TakeAnswer{Holder: "carol", Gen: 7}
	now := time.Now()
	body := []byte(`{"from":"annie","txn":"txn-1","host":"moving.example.com","lifetime":"L-1","marker_gen":6}`)
	signFor := func(receiver string, b []byte) string {
		return signHAControl(s.key, receiver, http.MethodPost, HATakePath, "txn-1", now, b)
	}
	post := func(x *drainBox, host, auth, txn string, hop bool, b []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://"+host+HATakePath, bytes.NewReader(b))
		if auth != "" {
			r.Header.Set(haControlAuthHeader, auth)
		}
		if txn != "" {
			r.Header.Set(haControlTxnHeader, txn)
		}
		if hop {
			r.Header.Set(hopHeader, "1")
			r.Header.Set(hopAuthHeader, signHop(s.key, host, now))
		}
		w := httptest.NewRecorder()
		x.edge().ServeHTTP(w, r)
		return w
	}
	if w := post(s.betty, takeHostName, signFor("betty", body), "txn-1", false, body); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"holder":"betty"`) {
		t.Fatalf("a good take: %d %q", w.Code, w.Body.String())
	}
	if n := len(s.bettyAct.taken()); n != 1 {
		t.Fatalf("a good take reached the activator %d times", n)
	}
	s.bettyAct.mu.Lock()
	s.bettyAct.calls = nil
	s.bettyAct.mu.Unlock()
	doorB, doorC := s.betty.door.Load(), s.carol.door.Load()
	edit := func(from, to string) []byte { return bytes.Replace(body, []byte(from), []byte(to), 1) }
	for name, tc := range map[string]struct {
		x          *drainBox
		host, auth string
		txn        string
		hop        bool
		body       []byte
	}{
		"a client request through a second edge": {s.carol, takeHostName, "", "", false, body},
		"a client request with headers":          {s.carol, takeHostName, "1:00", "txn-1", false, body},
		"betty's take sent to carol":             {s.carol, takeHostName, signFor("betty", body), "txn-1", false, body},
		"a client request to the successor":      {s.betty, takeHostName, "", "", false, body},
		"a verified hop":                         {s.betty, takeHostName, "", "", true, body},
		"hop-signed":                             {s.betty, takeHostName, signHop(s.key, takeHostName, now), "txn-1", false, body},
		"tampered host":                          {s.betty, takeHostName, signFor("betty", body), "txn-1", false, edit("moving", "other")},
		"tampered marker generation":             {s.betty, takeHostName, signFor("betty", body), "txn-1", false, edit(`"marker_gen":6`, `"marker_gen":7`)},
		"other txn header":                       {s.betty, takeHostName, signFor("betty", body), "txn-2", false, body},
		"txn mismatch in the body":               {s.betty, takeHostName, signFor("betty", edit("txn-1", "txn-9")), "txn-1", false, edit("txn-1", "txn-9")},
		"from itself":                            {s.betty, takeHostName, signFor("betty", edit("annie", "betty")), "txn-1", false, edit("annie", "betty")},
		"no marker generation":                   {s.betty, takeHostName, signFor("betty", edit(`"marker_gen":6`, `"marker_gen":0`)), "txn-1", false, edit(`"marker_gen":6`, `"marker_gen":0`)},
		"a bad host":                             {s.betty, takeHostName, signFor("betty", edit("moving.example.com", "Moving/x")), "txn-1", false, edit("moving.example.com", "Moving/x")},
		"the drain path's signature":             {s.betty, takeHostName, signHAControl(s.key, "betty", http.MethodPost, HADrainPath, "txn-1", now, body), "txn-1", false, body},
		"stale":                                  {s.betty, takeHostName, signHAControl(s.key, "betty", http.MethodPost, HATakePath, "txn-1", now.Add(-2*hopSkew), body), "txn-1", false, body},
	} {
		if w := post(tc.x, tc.host, tc.auth, tc.txn, tc.hop, tc.body); w.Code != http.StatusNotFound || w.Body.Len() != 0 {
			t.Errorf("%s: answered %d %q, want a bare 404", name, w.Code, w.Body.String())
		}
	}
	if b, c := s.bettyAct.taken(), s.carolAct.taken(); len(b) != 0 || len(c) != 0 {
		t.Fatalf("a refused take reached an activator: betty %+v carol %+v", b, c)
	}
	if s.bettyAct.served() != 0 || s.carolAct.served() != 0 {
		t.Fatal("a refused take reached an activator's request path")
	}
	if s.betty.door.Load() != doorB || s.carol.door.Load() != doorC || s.annie.door.Load() != 0 {
		t.Fatal("a refused take was forwarded")
	}
	for _, x := range []*drainBox{s.annie, s.betty, s.carol} {
		if got := x.appSaw(); len(got) != 0 {
			t.Fatalf("%s's app saw %v", x.box, got)
		}
	}
}

// The take's own transport outlasts a wake: a successor that answers
// after the backhaul's 30 s header timeout would otherwise look failed.
func TestTakeTransportOutlastsAWake(t *testing.T) {
	s := newTakeScene(t)
	e := s.annie.edge()
	tr := e.takeTransport("127.0.0.12")
	if tr.ResponseHeaderTimeout != haTakeAskTimeout || haTakeAskTimeout <= haTakeServeBound || haTakeServeBound < 30*time.Second {
		t.Fatalf("take header timeout %s, ask %s, serve bound %s", tr.ResponseHeaderTimeout, haTakeAskTimeout, haTakeServeBound)
	}
	if e.takeTransport("127.0.0.12") != tr || e.backhaulTransport("127.0.0.12").ResponseHeaderTimeout != backhaulHeaderTimeout {
		t.Fatal("the take transport is not its own, cached per dial")
	}
}

// The answer is JSON with the documented field names (Task 5's driver and
// any later reader rely on them).
func TestTakeAnswerShape(t *testing.T) {
	b, err := json.Marshal(haTakeAnswer{Holder: "betty", Gen: 7})
	if err != nil || string(b) != `{"holder":"betty","gen":7}` {
		t.Fatalf("answer %s %v", b, err)
	}
	// The wake timeout is additive: an older sender ignores outcome.
	b, err = json.Marshal(haTakeAnswer{Holder: takeNone, Reason: "x", Outcome: takeOutcomeWakeTimeout})
	if err != nil || string(b) != `{"holder":"none","gen":0,"reason":"x","outcome":"wake_timeout"}` {
		t.Fatalf("timeout answer %s %v", b, err)
	}
}
