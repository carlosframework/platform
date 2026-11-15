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
	"strings"
	"testing"
)

// The dispatch gate (Astra branch review round 2, R2-1 and R2-2; Paul chose
// to enforce the invariant in one place). Invariant: a pending pre-open
// interrupt prevents forward mutation, and the first pre-open interrupt on
// a bound move follows abort through completion. These are its guard tests,
// one per boundary a Ctrl-C can land on, and the structural check that
// nothing else in the package posts.

// pressWatch is a Watcher that presses Ctrl-C from inside the output: on
// the nth Acting (1-based), or on the nth Saw, as the terminal blocking
// mid-write would let one land.
type pressWatch struct {
	nopWatch
	ints            *Interrupts
	onActing, onSaw int
	actings, saws   int
	withdrawn       []string
}

func (w *pressWatch) Saw(View) {
	w.saws++
	if w.saws == w.onSaw {
		w.ints.Add()
	}
}

func (w *pressWatch) Acting(a Action, _ Memory) {
	w.actings++
	if w.actings == w.onActing {
		w.ints.Add()
	}
}

func (w *pressWatch) Withdrawn(a Action) {
	if p, ok := a.(Post); ok {
		w.withdrawn = append(w.withdrawn, p.Verb)
	} else {
		w.withdrawn = append(w.withdrawn, fmt.Sprintf("%T", a))
	}
}

// gateRun is a Runner on fake time over d, with Ctrl-Cs and a pressWatch.
func gateRun(d Doors) (*Runner, *pressWatch) {
	r, _ := testRunner(d, func() int { return 200 })
	r.Interrupts = NewInterrupts()
	w := &pressWatch{ints: r.Interrupts}
	r.Watch = w
	return r, w
}

// landedToAbort: landed with next open, then the abort's views.
func landedToAbort() []View {
	return []View{
		withNext(tv(StateLanded), VerbOpen),
		withNext(tv(StateReverting), VerbFinish),
		none(&Outcome{ID: tID, Outcome: OutcomeAborted}),
	}
}

// TestGateBeforeOutput: a Ctrl-C that lands while the view is said (Saw's
// output, before the action's own) is taken before anything is decided:
// abort, never open, and it follows through to finish.
func TestGateBeforeOutput(t *testing.T) {
	d := &fakeDoors{views: landedToAbort()}
	r, w := gateRun(d)
	w.onSaw = 1
	done, _, err := r.Run(context.Background(), offline(StateLanded, 0))
	if err != nil || done.Exit != ExitAborted {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if got := strings.Join(d.log, ","); got != "status,abort "+tID+",status,finish "+tID+",status" {
		t.Fatalf("calls %s", got)
	}
}

// TestGateAfterOutput: a Ctrl-C that lands while the open's own line is
// written (Acting), after every earlier check: the gate's last check, just
// before dispatch, withdraws the open and the abort goes out instead.
func TestGateAfterOutput(t *testing.T) {
	d := &fakeDoors{views: landedToAbort()}
	r, w := gateRun(d)
	w.onActing = 1
	done, _, err := r.Run(context.Background(), offline(StateLanded, 0))
	if err != nil || done.Exit != ExitAborted {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if got := strings.Join(d.log, ","); got != "status,abort "+tID+",status,finish "+tID+",status" {
		t.Fatalf("calls %s", got)
	}
	if !reflect.DeepEqual(w.withdrawn, []string{VerbOpen}) {
		t.Fatalf("withdrawn %v, want the open", w.withdrawn)
	}
	// Every forward verb is withdrawn the same way.
	for _, c := range []struct {
		state, verb string
	}{{StateStopping, VerbSeal}, {StateSealed, VerbFlip}, {StateLanded, VerbOpen}} {
		d := &fakeDoors{views: []View{withNext(tv(c.state), c.verb), withNext(tv(StateReverting), VerbFinish), none(&Outcome{ID: tID, Outcome: OutcomeAborted})}}
		r, w := gateRun(d)
		w.onActing = 1
		done, _, _ := r.Run(context.Background(), offline(c.state, 0))
		if done.Exit != ExitAborted || strings.Contains(strings.Join(d.log, ","), c.verb+" ") {
			t.Fatalf("%s: done %#v, calls %q", c.verb, done, d.log)
		}
	}
	// A stage the run would send on its own bound move, too.
	d = &fakeDoors{views: []View{staging(5, true, 2*mib), withNext(tv(StateReverting), VerbFinish), none(&Outcome{ID: tID, Outcome: OutcomeAborted})}}
	r, w = gateRun(d)
	w.onActing = 1
	if done, _, _ := r.Run(context.Background(), bound(StateStaging, 0)); done.Exit != ExitAborted || d.log[1] != "abort "+tID {
		t.Fatalf("stage: done %#v, calls %q", done, d.log)
	}
}

// TestGateDuringBackoff: a Ctrl-C after the rate limit answered a POST
// (Limited: the Doors sent it once and no door took it) is taken before
// anything else is posted: abort, never the open again.
func TestGateDuringBackoff(t *testing.T) {
	d := &fakeDoors{views: landedToAbort()}
	r, _ := gateRun(d)
	first := true
	d.answer = func(verb string) Answer {
		if verb == VerbOpen && first {
			first = false
			r.Interrupts.Add()
			return Answer{Limited: true}
		}
		return Answer{Accepted: true}
	}
	d.views = []View{withNext(tv(StateLanded), VerbOpen), withNext(tv(StateLanded), VerbOpen), withNext(tv(StateReverting), VerbFinish), none(&Outcome{ID: tID, Outcome: OutcomeAborted})}
	done, _, err := r.Run(context.Background(), offline(StateLanded, 0))
	if err != nil || done.Exit != ExitAborted {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if got := strings.Join(d.log, ","); got != "status,open "+tID+",status,abort "+tID+",status,finish "+tID+",status" {
		t.Fatalf("calls %s", got)
	}
}

// TestGateResumedFirstRead (R2-2): a Ctrl-C that cancels the first read of
// a --resume run aborts the bound move: the read is tried again, not
// given up, and the abort follows through to finish.
func TestGateResumedFirstRead(t *testing.T) {
	d := &fakeDoors{views: []View{{}, withNext(tv(StateLanded), VerbOpen), withNext(tv(StateReverting), VerbFinish), none(&Outcome{ID: tID, Outcome: OutcomeAborted})}}
	r, w := gateRun(d)
	interrupted := &interruptedDoors{fakeDoors: d, ints: r.Interrupts}
	r.Doors = interrupted
	done, _, err := r.Run(context.Background(), NewMemory(tID))
	if err != nil || done.Exit != ExitAborted {
		t.Fatalf("done %#v, err %v", done, err)
	}
	if got := strings.Join(d.log, ","); got != "status,status,abort "+tID+",status,finish "+tID+",status" {
		t.Fatalf("calls %s", got)
	}
	if !reflect.DeepEqual(w.interrupts, []Interrupt{InterruptAbort}) {
		t.Fatalf("interrupts %v", w.interrupts)
	}
	// A first read that fails for any other reason still ends the run.
	d = &fakeDoors{views: []View{none(nil)}, errs: map[int]bool{0: true, 1: true, 2: true, 3: true, 4: true}}
	r, _ = gateRun(d)
	if _, _, err := r.Run(context.Background(), NewMemory(tID)); err == nil || errors.Is(err, ErrInterrupted) {
		t.Fatalf("err %v", err)
	}
}

// interruptedDoors: the first status read is cancelled by a Ctrl-C, as the
// CLI's read on a context Interrupts.Bind ended.
type interruptedDoors struct {
	*fakeDoors
	ints *Interrupts
	done bool
}

func (d *interruptedDoors) Status(ctx context.Context) (View, error) {
	v, err := d.fakeDoors.Status(ctx)
	if !d.done {
		d.done = true
		d.ints.Add()
		return View{}, fmt.Errorf("status: %w", ErrInterrupted)
	}
	return v, err
}

// TestGateIsTheOnlyWayToPost: in this package only dispatch calls the
// Doors' Post and Nudge, so every POST passes the gate's last check. A new
// call anywhere else fails here.
func TestGateIsTheOnlyWayToPost(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "Post" && sel.Sel.Name != "Nudge") {
					return true
				}
				if fn.Name.Name != "dispatch" || fn.Recv == nil {
					t.Errorf("%s: %s calls .%s outside the dispatch gate", name, fn.Name.Name, sel.Sel.Name)
				}
				found++
				return true
			})
		}
	}
	if found != 2 {
		t.Fatalf("found %d calls of Post or Nudge, want the gate's two", found)
	}
}
