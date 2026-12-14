package edge

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

func TestUsageMeterRecordAndDrain(t *testing.T) {
	m := NewUsageMeter()
	rt := registry.Route{Host: "a.example.com", App: "hello", Account: "bab"}
	m.Record(rt, rt.Host, 1, 100, false)
	m.Record(rt, rt.Host, 1, 50, false)
	m.Record(registry.Route{Host: "b.example.com", App: "site"}, "b.example.com", 1, 10, false) // Account "" -> release.OpsAccount

	got := m.Drain().Rows
	a := got["a.example.com"]
	if a.Requests != 2 || a.BytesOut != 150 || a.Account != "bab" || a.App != "hello" {
		t.Fatalf("a row = %+v", a)
	}
	if got["b.example.com"].Account != release.OpsAccount {
		t.Fatalf("b row = %+v", got["b.example.com"])
	}
	if again := m.Drain(); len(again.Rows) != 0 {
		t.Fatalf("drain did not reset: %+v", again)
	}
}

// A hopped exchange is recorded ONCE — into the totals, as any exchange is —
// and additionally annotated into the hop counters, which are therefore a
// subset of the totals and never an addition to them. A consumer that sums
// BytesOut has already counted every backhauled byte; one that added
// HopBytesOut on top would bill the tenant twice for the same wire bytes.
func TestRecordHopAnnotatesSubset(t *testing.T) {
	m := NewUsageMeter()
	rt := registry.Route{Host: "a.example.com", App: "hello", Account: "bab"}
	m.Record(rt, rt.Host, 1, 100, true)
	m.Record(rt, rt.Host, 1, 50, false)

	row := m.Drain().Rows["a.example.com"]
	if row.Requests != 2 || row.BytesOut != 150 {
		t.Fatalf("row = %+v, want both exchanges counted once in the totals", row)
	}
	if row.HopRequests != 1 || row.HopBytesOut != 100 {
		t.Fatalf("row = %+v, want only the hopped exchange annotated", row)
	}
	if row.HopRequests > row.Requests || row.HopBytesOut > row.BytesOut {
		t.Fatalf("row = %+v — the hop counters must stay inside the totals", row)
	}
	if row.Account != "bab" || row.App != "hello" {
		t.Fatalf("row = %+v, want the hop attributed to the route's own account and app", row)
	}
}

func TestUsageMeterConcurrent(t *testing.T) {
	m := NewUsageMeter()
	rt := registry.Route{Host: "a.example.com", App: "hello", Account: "bab"}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				m.Record(rt, rt.Host, 1, 10, false)
			}
		}()
	}
	wg.Wait()
	row := m.Drain().Rows["a.example.com"]
	if row.Requests != 5000 || row.BytesOut != 50000 {
		t.Fatalf("row = %+v", row)
	}
}

func TestCountingWriterCountsBytes(t *testing.T) {
	var n int64
	rec := httptest.NewRecorder()
	w := &countingWriter{ResponseWriter: rec, n: &n}
	w.WriteHeader(http.StatusTeapot)
	w.Write([]byte("hello "))
	w.Write([]byte("world"))
	if n != 11 {
		t.Fatalf("counted %d bytes", n)
	}
	if rec.Code != http.StatusTeapot || rec.Body.String() != "hello world" {
		t.Fatalf("forwarding broken: %d %q", rec.Code, rec.Body.String())
	}
}

func TestCountingWriterObservesStatusAndType(t *testing.T) {
	var n int64
	rec := httptest.NewRecorder()
	w := &countingWriter{ResponseWriter: rec, n: &n}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(103) // informational: forwarded, not latched
	w.WriteHeader(http.StatusBadGateway)
	w.WriteHeader(http.StatusOK) // superfluous second final status: ignored
	if w.status != http.StatusBadGateway || w.ctype != "text/html; charset=utf-8" {
		t.Fatalf("latched %d %q", w.status, w.ctype)
	}
	// Implicit 200 at first Write.
	rec2 := httptest.NewRecorder()
	w2 := &countingWriter{ResponseWriter: rec2, n: &n}
	w2.Write([]byte("x"))
	if w2.status != http.StatusOK {
		t.Fatalf("implicit status = %d", w2.status)
	}
	// Nothing written at all: status stays 0 (the caller treats it as a
	// bodiless 200 that is never a pageview and never an error).
	w3 := &countingWriter{ResponseWriter: httptest.NewRecorder(), n: &n}
	if w3.status != 0 {
		t.Fatal("untouched writer must report 0")
	}
}

// A route that changes hands between flushes starts its refusal counts
// afresh under the new owner; requests and bytes fold as before.
func TestUsageMeterOwnerChangeResetsRateCounters(t *testing.T) {
	m := NewUsageMeter()
	before := registry.Route{Host: "shop.example.com", App: "shop", Account: "bac"}
	after := registry.Route{Host: "shop.example.com", App: "shop", Account: "bab"}
	m.RecordRateLimited(before, ratelimit.Shed)
	m.RecordRateLimited(before, ratelimit.OverCeiling)
	m.Record(before, before.Host, 2, 20, false)
	m.RecordRateLimited(after, ratelimit.Shed)
	m.Record(after, after.Host, 1, 10, false)

	got := m.Drain().Rows["shop.example.com"]
	want := usage.EdgeRow{Account: "bab", App: "shop", Requests: 3, BytesOut: 30, RateShed: 1}
	if got != want {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
}

// catalogueRule is the rule with id from the embedded catalogue, so a test
// counts what the edge would really be handed.
func catalogueRule(t *testing.T, id string) *edgeguard.Rule {
	t.Helper()
	for _, r := range edgeguard.Rules() {
		if r.ID == id {
			return &r
		}
	}
	t.Fatalf("no rule %s in the catalogue", id)
	return nil
}

// Every check counts as checked; a watch and a block count as caught, each
// under its tier and group. A burst rule's match is an admin page a visitor
// may well ask for, so it is checked and never caught. None of it touches
// the host's traffic row.
func TestRecordGuardCounts(t *testing.T) {
	m := NewUsageMeter()
	rt := registry.Route{Host: "shop.example.com", App: "shop", Account: "bdk"}
	m.RecordGuard(rt, catalogueRule(t, "probe.wordpress.wp-login"), false)
	m.RecordGuard(rt, catalogueRule(t, "hard.secrets.env"), true)
	m.RecordGuard(rt, nil, false)
	m.RecordGuard(rt, catalogueRule(t, "probe.admin.admin"), false)

	f := m.Drain()
	if len(f.Rows) != 0 {
		t.Fatalf("rows = %+v, want none: a check is not a served request", f.Rows)
	}
	if len(f.Guard) != 1 {
		t.Fatalf("guard = %+v, want one delta", f.Guard)
	}
	d, ok := f.Guard[usage.GuardKey("shop.example.com", "bdk", "shop")]
	if !ok {
		t.Fatalf("guard = %+v, want the delta under the host-owner key", f.Guard)
	}
	if d.Host != "shop.example.com" || d.Account != "bdk" || d.App != "shop" || d.Checked != 4 || d.Watch != 1 || d.Block != 1 {
		t.Fatalf("delta = %+v, want checked 4, watch 1, block 1 for bdk/shop", d)
	}
	if want := map[string]int64{"probe/wordpress": 1, "hard/secrets": 1}; !maps.Equal(d.Groups, want) {
		t.Fatalf("groups = %v, want %v", d.Groups, want)
	}
	if again := m.Drain(); len(again.Guard) != 0 || len(again.Rows) != 0 {
		t.Fatalf("drain did not reset: %+v", again)
	}
}

// Review Focus 3: a host that changes hands between two matches in one
// flush keeps each owner's counts apart, so neither owner is shown the
// other's bad traffic. Host and app stay; only the account changes.
func TestRecordGuardOwnerChangeWithinDrain(t *testing.T) {
	m := NewUsageMeter()
	before := registry.Route{Host: "shop.example.com", App: "shop", Account: "bab"}
	after := registry.Route{Host: "shop.example.com", App: "shop", Account: "bdk"}
	if release.RouteAccount(before) == release.RouteAccount(after) {
		t.Fatal("the two routes resolve to one account; the test needs two owners")
	}
	rule := catalogueRule(t, "probe.wordpress.wp-login")
	m.RecordGuard(before, rule, false)
	m.Record(after, after.Host, 1, 10, false)
	m.RecordGuard(after, rule, false)

	f := m.Drain()
	if len(f.Guard) != 2 {
		t.Fatalf("guard = %+v, want one delta per owner", f.Guard)
	}
	for _, acct := range []string{"bab", "bdk"} {
		d := f.Guard[usage.GuardKey("shop.example.com", acct, "shop")]
		if d.Account != acct || d.Checked != 1 || d.Watch != 1 || d.Block != 0 || !maps.Equal(d.Groups, map[string]int64{"probe/wordpress": 1}) {
			t.Fatalf("%s delta = %+v, want one watch in probe/wordpress", acct, d)
		}
	}
}

func TestCountingWriterSupportsWriteDeadline(t *testing.T) {
	var n int64
	errs := make(chan [2]error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cw := &countingWriter{ResponseWriter: w, n: &n}
		rc := http.NewResponseController(cw)
		errs <- [2]error{rc.SetWriteDeadline(time.Now().Add(time.Second)), rc.Flush()}
	}))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	got := <-errs
	if got[0] != nil || got[1] != nil {
		t.Fatalf("SetWriteDeadline=%v Flush=%v, want nil nil", got[0], got[1])
	}
}

// TestRecordImageTransform: a job is counted with its time rounded up to a
// millisecond, against the route's owner, and is not a request.
func TestRecordImageTransform(t *testing.T) {
	t.Parallel()
	m := NewUsageMeter()
	rt := registry.Route{Host: "a.example.com", Kind: "instance", Account: "bab", App: "hello"}
	for _, d := range []time.Duration{time.Microsecond, time.Millisecond, 2*time.Millisecond + 1} {
		m.RecordImageTransform(rt, d)
	}
	f := m.Drain()
	if got, want := f.Rows[rt.Host], (usage.EdgeRow{Account: "bab", App: "hello", ImageTransforms: 3, ImageTransformMS: 5}); got != want {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
	if len(f.Instances) != 0 {
		t.Fatalf("the per-instance family has %v, want nothing", f.Instances)
	}
}
