package offlinerun

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// The run's shape after the third Astra round (the right course): the
// invariants hold by how the code is built, and these tests hold the
// build. The Doors make one request a call; the Runner's loop makes every
// wait; the gate makes every POST; one function classifies a status
// answer; one function, which takes a view, promises an abort.

// fakeWire is a Transport: answer says what each request gets; log keeps
// each as "<METHOD> <tail>".
type fakeWire struct {
	answer func(method, tail string, body any) Exchange
	log    []string
	bodies []any
}

func (w *fakeWire) Do(_ context.Context, method, tail string, body any) Exchange {
	w.log = append(w.log, method+" "+tail)
	w.bodies = append(w.bodies, body)
	return w.answer(method, tail, body)
}

func viewJSON(state, next string) string {
	s := `{"state":"` + state + `","id":"` + tID + `","to":"uk"`
	if next != "" {
		s += `,"next":"` + next + `"`
	}
	return s + "}"
}

func ok(body string) Exchange { return Exchange{Status: 200, Body: []byte(body)} }

// wireRun is a Runner over HTTPDoors over w, on fake time, with Ctrl-Cs.
// waits keeps every wait the loop made.
func wireRun(w Transport) (*Runner, *nopWatch, *[]time.Duration) {
	r, watch := testRunner(nil, func() int { return 200 })
	r.Interrupts = NewInterrupts()
	r.Doors = &HTTPDoors{Wire: w, Region: "uk", Interrupts: r.Interrupts, ServedAgo: r.ServedAgo}
	waits := &[]time.Duration{}
	after := r.After
	r.After = func(d time.Duration) <-chan time.Time {
		*waits = append(*waits, d)
		return after(d)
	}
	return r, watch, waits
}

// landedWire answers status from where the move stands: landed with next
// open until an abort is posted, then reverting, then gone as aborted (a
// model that never ends a move as done: a test that opens one stops at
// open, or fails). open answers 429 the first limit times.
type landedWire struct {
	fakeWire
	state string
	limit int
}

func newLandedWire(limit int) *landedWire {
	w := &landedWire{state: StateLanded, limit: limit}
	w.answer = func(method, tail string, _ any) Exchange {
		switch {
		case method == "GET" && w.state == StateNone:
			return ok(`{"state":"none","last":{"id":"` + tID + `","outcome":"aborted"}}`)
		case method == "GET" && w.state == StateLanded:
			return ok(viewJSON(w.state, VerbOpen))
		case method == "GET" && w.state == StateReverting:
			return ok(viewJSON(w.state, VerbFinish))
		case method == "GET":
			return ok(viewJSON(w.state, VerbFinish)) // open, finishing
		case tail == "/open" && w.limit > 0:
			w.limit--
			return Exchange{Status: 429, Body: []byte(`{"error":"too many requests"}`)}
		case tail == "/open":
			w.state = StateOpen
		case tail == "/abort":
			w.state = StateReverting
		case tail == "/finish" && w.state == StateOpen:
			w.state = StateFinishing
		case tail == "/finish":
			w.state = StateNone
		}
		return Exchange{Status: 202, Body: []byte(viewJSON(w.state, ""))}
	}
	return w
}

// TestLimitedPostReturnsThroughTheGate is the witness the third round asked
// for (P1): open is answered 429, and at the back-off's end the timer and a
// Ctrl-C are ready together. Whichever the loop takes first, no second
// open leaves: the next thing sent is the abort. The Doors sent the open
// once; the loop, not the Doors, made the wait.
func TestLimitedPostReturnsThroughTheGate(t *testing.T) {
	// Run it enough times that select has picked each ready case.
	for i := 0; i < 200; i++ {
		w := newLandedWire(1)
		r, watch, waits := wireRun(w)
		after := r.After
		r.After = func(d time.Duration) <-chan time.Time {
			if d == r.backoff() {
				r.Interrupts.Add() // the Ctrl-C and the timer coincide
			}
			return after(d)
		}
		done, _, err := r.Run(context.Background(), offline(StateLanded, 0))
		if err != nil || done.Exit != ExitAborted {
			t.Fatalf("done %#v, err %v", done, err)
		}
		var posts []string
		for _, l := range w.log {
			if strings.HasPrefix(l, "POST ") {
				posts = append(posts, strings.TrimPrefix(l, "POST "))
			}
		}
		if got := strings.Join(posts, ","); got != "/open,/abort,/finish" {
			t.Fatalf("POSTs %s (requests %q)", got, w.log)
		}
		if !reflect.DeepEqual(watch.interrupts, []Interrupt{InterruptAbort}) {
			t.Fatalf("interrupts %v", watch.interrupts)
		}
		if (*waits)[0] != DefaultBackoff {
			t.Fatalf("waits %v: the first is not the back-off", *waits)
		}
	}
}

// TestLimitedPostIsDecidedAgain: with no Ctrl-C, a POST the rate limit
// answered is sent again only after the back-off and a fresh status read,
// decided anew through the gate; and it leaves nothing in the memory (a
// limited restage is not one of the run's tries).
func TestLimitedPostIsDecidedAgain(t *testing.T) {
	w := newLandedWire(2)
	r, _, waits := wireRun(w)
	r.Policy.NoFinish = true
	done, _, err := r.Run(context.Background(), offline(StateLanded, 0))
	if err != nil || done.Exit != ExitDone {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if got := strings.Join(w.log[:6], ","); got != "GET ,POST /open,GET ,POST /open,GET ,POST /open" {
		t.Fatalf("requests %q", w.log)
	}
	if !reflect.DeepEqual((*waits)[:3], []time.Duration{DefaultBackoff, DefaultBackoff, DefaultPoll}) {
		t.Fatalf("waits %v", *waits)
	}

	// The memory after a limited POST is the memory before it was decided.
	d := &fakeDoors{views: []View{staging(5, true, 2*mib)}, answer: func(string) Answer { return Answer{Limited: true} }}
	rr, _ := testRunner(d, func() int { return 200 })
	before := bound(StateStaging, 0)
	after, stop, err := rr.Step(context.Background(), before)
	if stop != nil || err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("stop %v, err %v, memory changed: %+v, was %+v", stop, err, after, before)
	}
}

// TestLimitedStatusBacksOff: a status read the rate limit answered is
// asked again after the back-off, and the Watcher is told.
func TestLimitedStatusBacksOff(t *testing.T) {
	n := 0
	w := &fakeWire{}
	w.answer = func(string, string, any) Exchange {
		n++
		switch n {
		case 2:
			return Exchange{Status: 429}
		case 3:
			return Exchange{Status: 502}
		case 4:
			return ok(`{"state":"none","last":{"id":"` + tID + `","outcome":"done"}}`)
		}
		return ok(viewJSON(StateSealing, ""))
	}
	r, watch, waits := wireRun(w)
	done, _, err := r.Run(context.Background(), offline(StateSealing, 0))
	if err != nil || done.Exit != ExitDone {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if !reflect.DeepEqual(*waits, []time.Duration{DefaultPoll, DefaultBackoff, DefaultPoll}) {
		t.Fatalf("waits %v", *waits)
	}
	if !reflect.DeepEqual(watch.unread, []string{"true 0s", "false 10s"}) {
		t.Fatalf("unread %v", watch.unread)
	}
}

// TestFirstReads: before any view, DefaultFirstReads failures in a row end
// the run with the last error and nothing sent; the rate limit's answers
// do not count; a refusal for good ends it at once.
func TestFirstReads(t *testing.T) {
	n := 0
	w := &fakeWire{}
	w.answer = func(string, string, any) Exchange {
		n++
		if n <= 8 {
			return Exchange{Status: 429}
		}
		return Exchange{Status: 503}
	}
	r, _, waits := wireRun(w)
	_, _, err := r.Run(context.Background(), NewMemory(""))
	if !errors.Is(err, ErrNoStatus) || len(w.log) != 8+DefaultFirstReads {
		t.Fatalf("err %v after %d requests", err, len(w.log))
	}
	if (*waits)[0] != DefaultBackoff || (*waits)[len(*waits)-1] != DefaultPoll {
		t.Fatalf("waits %v", *waits)
	}
	w = &fakeWire{answer: func(string, string, any) Exchange { return Exchange{Status: 401} }}
	r, _, _ = wireRun(w)
	if _, _, err := r.Run(context.Background(), NewMemory(tID)); !errors.Is(err, ErrStatusRefused) || len(w.log) != 1 {
		t.Fatalf("err %v after %q", err, w.log)
	}
}

// TestLoopNeverSpins: the loop goes round again without a wait only when
// it took a Ctrl-C. Doors that say a read was interrupted when no Ctrl-C
// is pending get the ordinary wait, and the first reads' cap.
func TestLoopNeverSpins(t *testing.T) {
	d := &alwaysInterrupted{}
	r, _ := testRunner(d, func() int { return 200 })
	r.Interrupts = NewInterrupts()
	waits := 0
	after := r.After
	r.After = func(dd time.Duration) <-chan time.Time {
		waits++
		return after(dd)
	}
	_, _, err := r.Run(context.Background(), NewMemory(tID))
	if !errors.Is(err, ErrInterrupted) || d.reads != DefaultFirstReads || waits != DefaultFirstReads-1 {
		t.Fatalf("err %v after %d reads and %d waits", err, d.reads, waits)
	}
}

type alwaysInterrupted struct {
	fakeDoors
	reads int
}

func (d *alwaysInterrupted) Status(context.Context) (View, error) {
	if d.reads++; d.reads > 1000 {
		panic("the loop read status 1000 times without a wait")
	}
	return View{}, fmt.Errorf("status: %w", ErrInterrupted)
}

// TestClassifyStatus is the one status classifier's table (invariant B: a
// status failure that won't pass stops run). The third round's case is
// here: a 200 that is JSON but not a view ("next" a number).
func TestClassifyStatus(t *testing.T) {
	view := viewJSON(StateLanded, VerbOpen)
	type also struct {
		Boxes []string `json:"boxes"`
	}
	for _, c := range []struct {
		name string
		x    Exchange
		also bool
		want StatusClass
	}{
		{"200 view", ok(view), false, StatusAnswered},
		{"200 view, read both ways", ok(view), true, StatusAnswered},
		{"no answer", Exchange{}, false, StatusPasses},
		{"500", Exchange{Status: 500}, false, StatusPasses},
		{"502 with a body", Exchange{Status: 502, Body: []byte(`{"error":"x"}`)}, false, StatusPasses},
		{"599", Exchange{Status: 599}, false, StatusPasses},
		{"429", Exchange{Status: 429}, false, StatusLimited},
		{"429 cut", Exchange{Status: 429, Cut: true}, false, StatusLimited},
		{"200 cut short", Exchange{Status: 200, Cut: true}, false, StatusPasses},
		{"200 not JSON", ok("<html>"), false, StatusRefused},
		{"200 empty", Exchange{Status: 200}, false, StatusRefused},
		{"200 next is a number", ok(`{"state":"offline-landed","id":"` + tID + `","next":123}`), false, StatusRefused},
		{"200 stage is a string", ok(`{"state":"offline-staging","id":"` + tID + `","stage":"x"}`), false, StatusRefused},
		{"200 a view, but not the caller's", ok(`{"state":"offline-landed","id":"` + tID + `","boxes":7}`), true, StatusRefused},
		{"204", Exchange{Status: 204}, false, StatusRefused},
		{"202 view", Exchange{Status: 202, Body: []byte(view)}, false, StatusRefused},
		{"301", Exchange{Status: 301}, false, StatusRefused},
		{"302", Exchange{Status: 302}, false, StatusRefused},
		{"307", Exchange{Status: 307}, false, StatusRefused},
		{"400", Exchange{Status: 400}, false, StatusRefused},
		{"401", Exchange{Status: 401}, false, StatusRefused},
		{"401 cut short", Exchange{Status: 401, Cut: true}, false, StatusRefused},
		{"403", Exchange{Status: 403}, false, StatusRefused},
		{"404", Exchange{Status: 404}, false, StatusRefused},
		{"409", Exchange{Status: 409}, false, StatusRefused},
		{"418", Exchange{Status: 418}, false, StatusRefused},
		{"600", Exchange{Status: 600}, false, StatusRefused},
	} {
		var target any
		if c.also {
			target = &also{}
		}
		got, v := ClassifyStatus(c.x, target)
		if got != c.want {
			t.Errorf("%s: class %d, want %d", c.name, got, c.want)
		}
		if (got == StatusAnswered) != (v.ID == tID) {
			t.Errorf("%s: view %+v for class %d", c.name, v, got)
		}
	}
}

// TestStatusNotAViewStopsTheRun: the third round's case through the loop.
// A 200 whose JSON is not a view ends the run: on the first read with the
// error and nothing sent, on a later one with exit 1 and nothing more
// sent. Before, a second classification outside the classifier held this.
func TestStatusNotAViewStopsTheRun(t *testing.T) {
	bad := ok(`{"state":"offline-landed","id":"` + tID + `","next":123}`)
	w := &fakeWire{answer: func(string, string, any) Exchange { return bad }}
	r, _, _ := wireRun(w)
	if _, _, err := r.Run(context.Background(), NewMemory(tID)); !errors.Is(err, ErrStatusRefused) || len(w.log) != 1 {
		t.Fatalf("first read: err %v after %q", err, w.log)
	}
	n := 0
	w = &fakeWire{}
	w.answer = func(string, string, any) Exchange {
		if n++; n == 1 {
			return ok(viewJSON(StateSealing, ""))
		}
		return bad
	}
	r, _, _ = wireRun(w)
	done, _, err := r.Run(context.Background(), offline(StateSealing, 0))
	if err != nil || done != (Done{Exit: ExitError, Reason: ReasonStatusRefused}) || len(w.log) != 2 {
		t.Fatalf("later read: done %#v, err %v after %q", done, err, w.log)
	}
}

// TestCtrlCWithNoViewPromisesNothing is invariant C's witness (round 3, P2
// 3): a Ctrl-C that cuts the first read of a resumed run short is judged
// by the next view, not before it. If someone opened the move meanwhile
// the run says it is served and stops; if the host now has another move it
// promises nothing and stops on that; only for its own move, before open,
// does it say it is moving it back, and then it does.
func TestCtrlCWithNoViewPromisesNothing(t *testing.T) {
	other := `{"state":"offline-landed","id":"mv-someone-elses","to":"us","next":"open"}`
	for _, c := range []struct {
		name       string
		view       string
		interrupts []Interrupt
		done       Done
		posts      string
	}{
		{"opened by someone else", viewJSON(StateOpen, ""), []Interrupt{InterruptAfterOpen}, Done{Exit: ExitStopped, Reason: ReasonStoppedWatching}, ""},
		{"finishing", viewJSON(StateFinishing, ""), []Interrupt{InterruptAfterOpen}, Done{Exit: ExitStopped, Reason: ReasonStoppedWatching}, ""},
		{"replaced by another move", other, nil, Done{Exit: ExitStopped, Reason: ReasonOtherMove}, ""},
		{"gone", `{"state":"none"}`, nil, Done{Exit: ExitStopped, Reason: ReasonMoveGone}, ""},
		{"ended done", `{"state":"none","last":{"id":"` + tID + `","outcome":"done"}}`, nil, Done{Exit: ExitDone, Reason: ReasonDone}, ""},
		{"its own, landed", "", []Interrupt{InterruptAbort}, Done{Exit: ExitAborted, Reason: ReasonAborted}, "/abort,/finish"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newLandedWire(0)
			r, watch, _ := wireRun(w)
			model, first := w.answer, true
			w.answer = func(method, tail string, body any) Exchange {
				if method == "GET" && first {
					first = false
					r.Interrupts.Add() // cuts the read short
					return Exchange{}
				}
				if method == "GET" && c.view != "" {
					return ok(c.view)
				}
				return model(method, tail, body)
			}
			// The read is on a context the Ctrl-C ends, as the CLI's is.
			wire := r.Doors.(*HTTPDoors).Wire
			r.Doors.(*HTTPDoors).Wire = cutWire{wire}
			done, _, err := r.Run(context.Background(), NewMemory(tID))
			if err != nil || done != c.done {
				t.Fatalf("done %#v, err %v", done, err)
			}
			if !reflect.DeepEqual(watch.interrupts, c.interrupts) {
				t.Fatalf("interrupts %v, want %v", watch.interrupts, c.interrupts)
			}
			var posts []string
			for _, l := range w.log {
				if strings.HasPrefix(l, "POST ") {
					posts = append(posts, strings.TrimPrefix(l, "POST "))
				}
			}
			if got := strings.Join(posts, ","); got != c.posts {
				t.Fatalf("POSTs %s", got)
			}
		})
	}

	// A second Ctrl-C before any view stops watching: nothing was
	// promised, nothing is sent.
	w := &fakeWire{}
	r, watch, _ := wireRun(w)
	w.answer = func(string, string, any) Exchange {
		r.Interrupts.Add()
		return Exchange{}
	}
	r.Doors.(*HTTPDoors).Wire = cutWire{w}
	done, _, err := r.Run(context.Background(), NewMemory(tID))
	if err != nil || done != (Done{Exit: ExitStopped, Reason: ReasonStoppedWatching}) {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if !reflect.DeepEqual(watch.interrupts, []Interrupt{InterruptStop}) || len(w.log) != 2 {
		t.Fatalf("interrupts %v, requests %q", watch.interrupts, w.log)
	}
}

// cutWire fails a request whose context has ended, as an HTTP client does.
type cutWire struct{ Transport }

func (c cutWire) Do(ctx context.Context, method, tail string, body any) Exchange {
	x := c.Transport.Do(ctx, method, tail, body)
	if ctx.Err() != nil {
		return Exchange{}
	}
	return x
}

// TestHTTPDoorsBodies: what the doors send, and how they read an answer.
func TestHTTPDoorsBodies(t *testing.T) {
	w := &fakeWire{answer: func(method, tail string, _ any) Exchange {
		if method == "GET" {
			return ok(`{"state":"offline-staging","id":"` + tID + `","to":"us"}`)
		}
		return Exchange{Status: 202, Body: []byte(`{"state":"offline-staging","id":"` + tID + `","new":true}`)}
	}}
	d := &HTTPDoors{Wire: w, Region: "uk"}
	ctx := context.Background()
	if a := d.Post(ctx, VerbStage, ""); a != (Answer{Accepted: true, ID: tID}) {
		t.Fatalf("first stage: %+v", a)
	}
	if _, err := d.Status(ctx); err != nil {
		t.Fatal(err)
	}
	d.Post(ctx, VerbStart, tID)
	d.Post(ctx, VerbSeal, tID)
	d.Nudge(ctx, tID)
	if got := strings.Join(w.log, ","); got != "POST /stage,GET ,POST ,POST /seal,POST /nudge" {
		t.Fatalf("requests %s", got)
	}
	want := []any{
		map[string]any{"new": true, "region": "uk"},
		nil,
		map[string]any{"id": tID, "region": "us"}, // the bound move's own region, once a view named it
		map[string]any{"id": tID},
		map[string]any{"id": tID},
	}
	if !reflect.DeepEqual(w.bodies, want) {
		t.Fatalf("bodies %#v", w.bodies)
	}
	for _, c := range []struct {
		name       string
		x          Exchange
		createOnly bool
		want       Answer
	}{
		{"202", Exchange{Status: 202, Body: []byte(viewJSON(StateSealing, ""))}, false, Answer{Accepted: true, ID: tID}},
		{"create-only, not new", Exchange{Status: 202, Body: []byte(viewJSON(StateStaging, ""))}, true, Answer{Accepted: true}},
		{"202 unread", Exchange{Status: 202, Body: []byte("<html>")}, false, Answer{}},
		{"202 cut", Exchange{Status: 202, Cut: true}, false, Answer{}},
		{"409", Exchange{Status: 409}, false, Answer{Refused: true}},
		{"409 cut", Exchange{Status: 409, Cut: true}, false, Answer{}},
		{"429", Exchange{Status: 429}, false, Answer{Limited: true}},
		{"302", Exchange{Status: 302}, false, Answer{}},
		{"502", Exchange{Status: 502}, false, Answer{}},
		{"no answer", Exchange{}, false, Answer{}},
	} {
		if got := answerOf(c.x, c.createOnly); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// ---- structural guards ----

// pkgFuncs parses the package's own files (not tests) and calls each for
// every function, named "<Recv>.<name>" or "<name>".
func pkgFuncs(t *testing.T, each func(file, name string, fn *ast.FuncDecl)) map[string]*ast.File {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = f
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			full := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				typ := fn.Recv.List[0].Type
				if st, ok := typ.(*ast.StarExpr); ok {
					typ = st.X
				}
				if id, ok := typ.(*ast.Ident); ok {
					full = id.Name + "." + full
				}
			}
			each(name, full, fn)
		}
	}
	return files
}

// TestDoorsAreSingleShot (invariant A, by construction): doors.go cannot
// send a request twice or wait. It has no loop, no goto, no goroutine, no
// select and no channel operation; it does not import time; and the
// Transport is called in exactly three places, once in each of Status,
// Post and Nudge. A retry added to the doors fails here.
func TestDoorsAreSingleShot(t *testing.T) {
	calls := map[string]int{}
	files := pkgFuncs(t, func(file, name string, fn *ast.FuncDecl) {
		if file != "doors.go" {
			return
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ForStmt, *ast.RangeStmt, *ast.GoStmt, *ast.SelectStmt, *ast.SendStmt, *ast.DeferStmt:
				t.Errorf("doors.go: %s has a %T: the doors make one request a call and never wait", name, n)
			case *ast.BranchStmt:
				if n.Tok == token.GOTO {
					t.Errorf("doors.go: %s has a goto", name)
				}
			case *ast.UnaryExpr:
				if n.Op == token.ARROW {
					t.Errorf("doors.go: %s receives from a channel", name)
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Do" {
					calls[name]++
				}
				// No door calls another door, or itself.
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
					switch sel.Sel.Name {
					case "Post", "Nudge", "Status":
						t.Errorf("doors.go: %s calls .%s", name, sel.Sel.Name)
					}
				}
			}
			return true
		})
	})
	want := map[string]int{"HTTPDoors.Status": 1, "HTTPDoors.Post": 1, "HTTPDoors.Nudge": 1}
	if !reflect.DeepEqual(calls, want) {
		t.Errorf("Transport.Do is called in %v, want once each in %v", calls, want)
	}
	for _, imp := range files["doors.go"].Imports {
		if imp.Path.Value == `"time"` {
			t.Error("doors.go imports time: the doors never wait")
		}
	}
}

// TestLoopOwnsEveryWait (invariants A and B, by construction): the package
// has one loop that waits, Runner.Run. The loop's timer (After) is called
// there and nowhere else; nothing calls time's own waits; a select or a
// channel receive is in Run only; and the only other loops are the gate's
// (it goes round on a withdrawn action, through its own check) and the
// taking of pending Ctrl-Cs.
func TestLoopOwnsEveryWait(t *testing.T) {
	loops := map[string]bool{}
	pkgFuncs(t, func(file, name string, fn *ast.FuncDecl) {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ForStmt:
				loops[name] = true
			case *ast.RangeStmt:
				if name != "Interrupts.Add" {
					t.Errorf("%s: %s ranges", file, name)
				}
			case *ast.SelectStmt:
				if name != "Runner.Run" && name != "Interrupts.Add" {
					t.Errorf("%s: %s selects: only Run waits", file, name)
				}
			case *ast.UnaryExpr:
				if n.Op == token.ARROW && name != "Runner.Run" {
					t.Errorf("%s: %s receives from a channel: only Run waits", file, name)
				}
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if sel.Sel.Name == "After" && name != "Runner.Run" {
					t.Errorf("%s: %s calls After: only Run waits", file, name)
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "time" {
					switch sel.Sel.Name {
					case "Sleep", "After", "NewTimer", "NewTicker", "Tick", "AfterFunc":
						t.Errorf("%s: %s calls time.%s", file, name, sel.Sel.Name)
					}
				}
			}
			return true
		})
	})
	var got []string
	for name := range loops {
		got = append(got, name)
	}
	sort.Strings(got)
	if want := []string{"Runner.Run", "Runner.dispatch", "Runner.takeInterrupts"}; !reflect.DeepEqual(got, want) {
		t.Errorf("loops in %v, want only %v", got, want)
	}
}

// TestOneStatusClassifier (invariant B, by construction): HTTPDoors.Status
// is the only caller of ClassifyStatus, the status errors are made there
// and nowhere else, and nothing else in the package decodes JSON but the
// classifier and the reading of a POST's answer. A second place that
// judged a status body fails here.
func TestOneStatusClassifier(t *testing.T) {
	classify, decodes := map[string]int{}, map[string]int{}
	pkgFuncs(t, func(file, name string, fn *ast.FuncDecl) {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "ClassifyStatus" {
					classify[name]++
				}
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "json" {
						decodes[name]++
					}
				}
			case *ast.Ident:
				switch n.Name {
				case "ErrStatusRefused", "ErrStatusLimited", "ErrNoStatus":
					if name != "HTTPDoors.Status" && name != "Runner.Run" {
						t.Errorf("%s: %s names %s", file, name, n.Name)
					}
				case "StatusAnswered", "StatusPasses", "StatusLimited", "StatusRefused":
					if name != "HTTPDoors.Status" && name != "ClassifyStatus" {
						t.Errorf("%s: %s names %s", file, name, n.Name)
					}
				}
			}
			return true
		})
	})
	if want := map[string]int{"HTTPDoors.Status": 1}; !reflect.DeepEqual(classify, want) {
		t.Errorf("ClassifyStatus is called in %v, want %v", classify, want)
	}
	if want := map[string]int{"ClassifyStatus": 2, "answerOf": 1}; !reflect.DeepEqual(decodes, want) {
		t.Errorf("JSON is decoded in %v, want %v", decodes, want)
	}
}

// TestAbortIsPromisedOnlyWithAView (invariant C, by construction):
// InterruptAbort is said in judge and nowhere else, judge takes the view
// by value (so it cannot be called without one), and only takeInterrupts
// calls it.
func TestAbortIsPromisedOnlyWithAView(t *testing.T) {
	said, callers := map[string]int{}, map[string]int{}
	pkgFuncs(t, func(file, name string, fn *ast.FuncDecl) {
		if name == "Runner.judge" {
			params := fn.Type.Params.List
			last := params[len(params)-1].Type
			if id, ok := last.(*ast.Ident); !ok || id.Name != "View" {
				t.Errorf("judge's last parameter is %s, want a View by value", fmt.Sprint(last))
			}
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				if n.Name == "InterruptAbort" {
					said[name]++
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "judge" {
					callers[name]++
				}
			}
			return true
		})
	})
	if want := map[string]int{"Runner.judge": 1}; !reflect.DeepEqual(said, want) {
		t.Errorf("InterruptAbort is said in %v, want %v", said, want)
	}
	if want := map[string]int{"Runner.takeInterrupts": 1}; !reflect.DeepEqual(callers, want) {
		t.Errorf("judge is called in %v, want %v", callers, want)
	}
}
