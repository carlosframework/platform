package host

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
)

// quietClock is the drain's clock for #1062's witnesses: each poll of the
// activator moves it on by step, so the waits are counted in polls, with
// no real time and no goroutine to keep in step.
type quietClock struct {
	mu   sync.Mutex
	t    time.Time
	step time.Duration
}

func (c *quietClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *quietClock) poll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(c.step)
}

// drainLogLines collects the driver's log lines.
type drainLogLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *drainLogLines) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *drainLogLines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// quietDriver is a drain driver on the fakes whose poll never waits (a
// closed tick), whose clock moves 20 s per poll, and whose log is kept.
func quietDriver(act *fakeDrainAct, ed *fakeDrainEdge, marks *fakeMarks) (*drainDriver, *quietClock, *drainLogLines) {
	clk := &quietClock{t: time.Now(), step: 20 * time.Second}
	logs := &drainLogLines{}
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	d.now = clk.now
	d.logf = logs.logf
	tick := make(chan time.Time)
	close(tick)
	d.quietTick = func() (<-chan time.Time, func()) { return tick, func() {} }
	return d, clk, logs
}

// A recovery that never clears (#1062's field case): quiesce says once a
// minute what it waits on and for which host, gives up at
// drainQuietBound naming the count and the host, and the move fails as
// any failed move does: no move began, nothing published drained, the
// status op names the host, and drain --cancel ends it at once.
func TestDrainQuiesceGivesUpNamingTheHosts(t *testing.T) {
	if drainQuietBound != 5*time.Minute || drainQuietLogEvery != time.Minute {
		t.Fatalf("bounds %v %v, want 5m and 1m", drainQuietBound, drainQuietLogEvery)
	}
	act, ed, marks := healthyDrain()
	d, clk, logs := quietDriver(act, ed, marks)
	act.quiet = func() activator.DrainQuiet {
		clk.poll()
		return activator.DrainQuiet{Recovering: 1}
	}
	act.named = func() activator.DrainQuietHosts {
		return activator.DrainQuietHosts{Recovering: []string{"lost.example.com"}}
	}
	rep := runDrain(t, d, "t1")
	want := "the box did not settle: gave up waiting after 5m0s: recovering 1 (lost.example.com)"
	if rep.Result != "failed" || !slices.Equal(rep.Reasons, []string{want}) {
		t.Fatalf("report %+v", rep)
	}
	act.mu.Lock()
	begun := len(act.begun)
	act.mu.Unlock()
	if _, drained, _ := marks.counts(); begun != 0 || drained != 0 || indexOf(act.rec.events(), "stop ") >= 0 {
		t.Fatal("a move began, or drained was published, on a box that never settled")
	}
	lines := logs.all()
	var waiting, gaveUp int
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "agent: drain quiesce: waiting ") && strings.HasSuffix(l, "for the box to settle: recovering 1 (lost.example.com)"):
			waiting++
		case l == "agent: drain quiesce: "+strings.TrimPrefix(want, "the box did not settle: "):
			gaveUp++
		default:
			t.Errorf("unexpected log line %q", l)
		}
	}
	// One line a minute until the bound: at 1, 2, 3 and 4 minutes.
	if waiting != 4 || gaveUp != 1 {
		t.Fatalf("log lines %q", lines)
	}
	st := d.status()
	if w := st.Waiting; w == nil || w.Step != "quiesce" || !w.GaveUp || w.Quiet.Recovering != 1 || !slices.Equal(w.Hosts.Recovering, []string{"lost.example.com"}) {
		t.Fatalf("status %+v waiting %+v", st, st.Waiting)
	}
	if st.Result != "failed" || st.Step != "move" || st.Reasons != 1 {
		t.Fatalf("status %+v", st)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.cancel(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	if st := d.status(); st.Waiting != nil || st.Result != "none" {
		t.Fatalf("status after cancel %+v", st)
	}
}

// While it waits, the status op names what quiesce waits on; a box that
// settles inside the bound moves as before, logging nothing, and the
// status op then names nothing.
func TestDrainQuiesceStatusWhileWaiting(t *testing.T) {
	act, ed, marks := healthyDrain()
	d, clk, logs := quietDriver(act, ed, marks)
	release := make(chan struct{})
	seen := make(chan drainStatus, 1)
	polls := 0
	act.quiet = func() activator.DrainQuiet {
		select {
		case <-release:
			return activator.DrainQuiet{}
		default:
		}
		clk.poll()
		polls++
		if polls == 2 {
			// The first poll's answer is the status now (a poll later, so
			// the driver has recorded it).
			seen <- d.status()
			close(release)
		}
		return activator.DrainQuiet{Waking: 1, Owed: 2}
	}
	act.named = func() activator.DrainQuietHosts {
		return activator.DrainQuietHosts{Waking: []string{"wake.example.com"}, Owed: []string{"a.example.com", "b.example.com"}}
	}
	rep := runDrain(t, d, "t1")
	if rep.Result != "ok" || len(rep.Moved) != 2 {
		t.Fatalf("report %+v", rep)
	}
	st := <-seen
	w := st.Waiting
	if w == nil || w.Step != "quiesce" || w.GaveUp || w.Quiet.Waking != 1 || w.Quiet.Owed != 2 ||
		!slices.Equal(w.Hosts.Waking, []string{"wake.example.com"}) || !slices.Equal(w.Hosts.Owed, []string{"a.example.com", "b.example.com"}) {
		t.Fatalf("status while waiting %+v", w)
	}
	if got := w.describe(); got != "waking 1 (wake.example.com); owed 2 (a.example.com, b.example.com)" {
		t.Fatalf("describe %q", got)
	}
	if lines := logs.all(); len(lines) != 0 {
		t.Fatalf("a short wait logged %q", lines)
	}
	if st := d.status(); st.Waiting != nil {
		t.Fatalf("status after the box settled %+v", st.Waiting)
	}
}

// settle, after the moves, has the same bound: an entry that stays held
// fails the move at drainQuietBound, naming it, long before the drain
// deadline; at most drainNamesMax hosts are named per count.
func TestDrainSettleGivesUpNamingTheHosts(t *testing.T) {
	act, ed, marks := healthyDrain()
	d, clk, logs := quietDriver(act, ed, marks)
	var moved bool
	act.stop = func(ctx context.Context, host string) (activator.DrainRelease, error) {
		act.mu.Lock()
		act.awake[host] = false
		if host == "busy.example.com" {
			for _, h := range []string{"late1.example.com", "late2.example.com", "late3.example.com", "late4.example.com"} {
				act.awake[h] = true
			}
		}
		moved = true
		act.mu.Unlock()
		return activator.DrainRelease{HA: true, Marker: true, Clean: true}, nil
	}
	act.quiet = func() activator.DrainQuiet {
		act.mu.Lock()
		after := moved
		act.mu.Unlock()
		if !after {
			return activator.DrainQuiet{}
		}
		clk.poll()
		return activator.DrainQuiet{Stopping: 1}
	}
	act.named = func() activator.DrainQuietHosts {
		return activator.DrainQuietHosts{Stopping: []string{"late1.example.com"}}
	}
	rep := runDrain(t, d, "t1")
	want := "the box did not settle after the moves: gave up waiting after 5m0s: held 4 (late1.example.com, late2.example.com, late3.example.com and 1 more); stopping 1 (late1.example.com)"
	if _, drained, _ := marks.counts(); rep.Result != "failed" || drained != 0 || !slices.Equal(rep.Reasons, []string{want}) {
		t.Fatalf("report %+v", rep)
	}
	if w := d.status().Waiting; w == nil || w.Step != "settle" || !w.GaveUp || w.HeldCount != 4 || len(w.Held) != drainNamesMax {
		t.Fatalf("status %+v", w)
	}
	if len(logs.all()) != 5 {
		t.Fatalf("log lines %q", logs.all())
	}
}
