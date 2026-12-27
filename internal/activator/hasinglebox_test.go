package activator

import (
	"bytes"
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Single-box generations (#2161): a fixed box that serves its region's HA
// instances alone, on CARLOS_HA_GENERATIONS=single, runs a group member's
// take for the instances that start there.

// A new instance starts in generations, keeps its local copy over a clean
// sleep, and after its agent's death is woken by the next agent at once,
// its lease still running, with every row that reached the store. Each
// wake has a generation of its own.
func TestSingleBoxGenerations(t *testing.T) {
	ctx := context.Background()
	fixedBox(t, "single")
	logs := captureLog(t)
	s := haService(t, "shop.example.com")
	u := trackServing(t, s)
	serves := func(s *haSvc, gen int64, rows int) *actEntry { // the rows 0 to rows-1, in order
		t.Helper()
		e, err := s.wakeForTest(ctx)
		if err != nil {
			t.Fatalf("wake into %s: %v\n%s", replicagen.Name(gen), err, logs)
		}
		if v := s.lockView(t); v.Lock.Generation != gen || v.Lock.GenName != replicagen.Name(gen) {
			t.Fatalf("lock %+v, want %s", v.Lock, replicagen.Name(gen))
		}
		if h, _ := s.head(t); h.Generation != replicagen.Name(gen) {
			t.Fatalf("head %+v, want %s", h, replicagen.Name(gen))
		}
		requireRows(t, s, rows)
		return e
	}

	e := serves(s, 1, 0)
	s.insertRows(t, 0, 5)
	s.stopForTest(e)
	if v := s.lockView(t); v.Lock.Release == nil || !v.Lock.Release.Clean || !v.Lock.Release.Gen {
		t.Fatalf("the sleep's release %+v, want a clean generations marker", v.Lock.Release)
	}

	e = serves(s, 2, 5)
	if want := "kept local, replicating to " + replicagen.Name(2); !strings.Contains(logs.String(), want) {
		t.Fatalf("no %q in:\n%s", want, logs)
	}
	s.insertRows(t, 5, 3)
	if err := e.rep.(interface{ SyncAndWait(context.Context) error }).SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}

	// The crash: the agent goes, its app and its lock outlive it, and the
	// next agent's startup sweep proves the app gone.
	s.abandon()
	if v := s.lockView(t); v.Lock.Release != nil || !v.Lock.ExpiresAt.After(time.Now().Add(time.Second)) {
		t.Fatalf("the dead agent's lock %+v, want one still held", v.Lock)
	}
	next := restartWithSweep(t, s, u, true)
	e = serves(next, 3, 8)
	h, _ := next.head(t)
	var history []string
	for _, g := range h.History {
		history = append(history, g.Generation)
	}
	if h.Predecessor != replicagen.Name(2) || !slices.Contains(history, replicagen.Name(1)) || !slices.Contains(history, replicagen.Name(2)) {
		t.Fatalf("head %+v, want %s after the two before it", h, replicagen.Name(3))
	}
	next.stopForTest(e)
}

// An instance that is plain when the switch goes on stays plain: its next
// wake and sleep ask the store for what they ask with the switch off, and
// it gets no head.json.
func TestSingleBoxLeavesPlainInstancesAlone(t *testing.T) {
	wakeAndSleep := func(t *testing.T, value string) (wake, sleep []string) {
		t.Helper()
		fixedBox(t, "")
		s, e := haServiceEntry(t, "shop.example.com")
		s.insertRows(t, 0, 4)
		s.stopForTest(e)

		fixedBox(t, value)
		from := len(s.fx.Requests())
		e, err := s.wakeForTest(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		woken := len(s.fx.Requests())
		s.stopForTest(e)
		all := s.fx.Requests()
		if v := s.lockView(t); v.Generations() || v.Lock.Release == nil || !v.Lock.Release.Clean {
			t.Fatalf("the sleep left %+v, want a clean ordinary marker", v.Lock)
		}
		if _, ok := s.fx.Object(s.headKey()); ok {
			t.Fatal("a plain instance got a head.json")
		}
		requireRows(t, s, 4)
		return s.wakePathRequests(all[from:woken]), s.wakePathRequests(all[woken:])
	}
	var wake, sleep [2][]string
	for i, value := range []string{"", "single"} {
		t.Run("switch "+value, func(t *testing.T) { wake[i], sleep[i] = wakeAndSleep(t, value) })
	}
	if len(wake[0]) == 0 || !slices.Equal(wake[0], wake[1]) {
		t.Errorf("a wake asked for\n%v\nwith the switch off, and\n%v\non single", wake[0], wake[1])
	}
	if len(sleep[0]) == 0 || !slices.Equal(sleep[0], sleep[1]) {
		t.Errorf("a sleep asked for\n%v\nwith the switch off, and\n%v\non single", sleep[0], sleep[1])
	}
}

// The switch on before the permission (single_box_generations): a wake
// with something to copy fails at the copy, leaves head.json as it was and
// releases the lock settled, so the next wake, permitted, serves every row.
func TestSingleBoxWithoutThePermission(t *testing.T) {
	fixedBox(t, "single")
	s, e := haServiceEntry(t, "shop.example.com")
	s.insertRows(t, 0, 5)
	s.stopForTest(e)
	_, head := s.head(t)
	clean := s.lockView(t).Lock.Release
	if clean == nil || !clean.Clean || clean.TXID == 0 {
		t.Fatalf("the sleep's release %+v, want a clean marker with its TXID", clean)
	}

	s.fx.FailNext("COPY", 403)
	from := len(s.fx.Requests())
	if _, err := s.wakeForTest(context.Background()); err == nil {
		t.Fatal("a wake whose copy was refused was served")
	}
	if n := countReqs(s.fx.Requests()[from:], "COPY "); n == 0 {
		t.Fatalf("the wake copied nothing: %v", s.fx.Requests()[from:])
	}
	if _, now := s.head(t); !bytes.Equal(now, head) {
		t.Fatalf("head.json changed from %s to %s", head, now)
	}
	if r := s.lockView(t).Lock.Release; r == nil || !r.Gen || !r.Settled || r.MinTXID != clean.TXID {
		t.Fatalf("the failed wake's release %+v, want a settled generations marker bound at %d", r, clean.TXID)
	}

	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	requireRows(t, s, 5)
	s.stopForTest(e)
}

// A first wake a timer won (WithDuty) starts in generations too: its take
// goes through a call of its own, and an ordinary lock there would leave
// the instance plain for good.
func TestSingleBoxDutyFirstWake(t *testing.T) {
	fixedBox(t, "single")
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	self := s.b.self().Ref
	s.a.SetDutyView(func(registry.Route) boxchoice.WakeSnapshot {
		return boxchoice.WakeSnapshot{Usable: true, Self: self, Serving: []boxchoice.Candidate{{BoxID: self}}}
	})
	if err := s.a.WithDuty(context.Background(), s.rt, func(ctx context.Context) error {
		done, err := s.a.begin(ctx, s.rt, false, nil)
		if done != nil {
			done()
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if v := s.lockView(t); v.Lock.Generation != 1 || v.Lock.GenName != replicagen.Name(1) {
		t.Fatalf("lock %+v, want %s", v.Lock, replicagen.Name(1))
	}
	if h, _ := s.head(t); h.Generation != replicagen.Name(1) {
		t.Fatalf("head %+v, want %s", h, replicagen.Name(1))
	}
	s.a.mu.Lock()
	e := s.a.entries[s.rt.Host]
	s.a.mu.Unlock()
	s.stopForTest(e)
	if r := s.lockView(t).Lock.Release; r == nil || !r.Clean || !r.Gen {
		t.Fatalf("release %+v, want a clean generations marker", r)
	}
}

// requireRows checks the host's database holds 0 to n-1, in the order they
// were written.
func requireRows(t *testing.T, s *haSvc, n int) {
	t.Helper()
	db, err := sql.Open("sqlite", s.b.pathsFor(s.rt).dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("select x from t order by rowid")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got, want []int
	for i := range n {
		want = append(want, i)
	}
	for rows.Next() {
		var x int
		if err := rows.Scan(&x); err != nil {
			t.Fatal(err)
		}
		got = append(got, x)
	}
	if err := rows.Err(); err != nil || !slices.Equal(got, want) {
		t.Fatalf("rows %v (%v), want %v", got, err, want)
	}
}
