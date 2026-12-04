package edge

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/usage"
)

// fakeMeterClock is a settable clock for the meter, safe to move while
// another goroutine records.
type fakeMeterClock struct{ ns atomic.Int64 }

func newFakeMeterClock(at time.Time) *fakeMeterClock {
	c := &fakeMeterClock{}
	c.set(at)
	return c
}

func (c *fakeMeterClock) set(at time.Time) { c.ns.Store(at.UnixNano()) }
func (c *fakeMeterClock) now() time.Time   { return time.Unix(0, c.ns.Load()) }

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse %s: %v", s, err)
	}
	return at
}

func instanceRoute(host, account, app string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Account: account, App: app}
}

// An exchange counts whole in the UTC hour Record runs in, which is when it
// completed: two exchanges either side of midnight land in two buckets an
// hour apart, the first on the earlier date.
func TestRecordPlacesHourAtCompletion(t *testing.T) {
	m := NewUsageMeter()
	clk := newFakeMeterClock(mustTime(t, "2026-11-30T23:58:30Z"))
	m.SetClock(clk.now)
	rt := instanceRoute("shop.bab.oncarlos.com", "bab", "shop")
	m.Record(rt, rt.Host, 1, 100, false)
	clk.set(mustTime(t, "2026-12-01T00:00:10Z"))
	m.Record(rt, rt.Host, 1, 40, false)

	got := m.Drain().Instances
	if len(got) != 2 {
		t.Fatalf("instances = %+v, want two buckets", got)
	}
	before := mustTime(t, "2026-11-30T23:00:00Z").Unix() / 3600
	first := usage.InstanceBucket{Hour: before, Account: "bab", App: "shop", Instance: rt.Host}
	second := usage.InstanceBucket{Hour: before + 1, Account: "bab", App: "shop", Instance: rt.Host}
	if c := got[first]; c != (usage.InstanceCount{Requests: 1, BytesOut: 100}) {
		t.Fatalf("first bucket = %+v, want 1 request 100 bytes; all %+v", c, got)
	}
	if c := got[second]; c != (usage.InstanceCount{Requests: 1, BytesOut: 40}) {
		t.Fatalf("second bucket = %+v, want 1 request 40 bytes; all %+v", c, got)
	}
	if d := usage.HourDate(first.Hour); d != "2026-11-30" {
		t.Fatalf("first bucket's date = %s, want 2026-11-30", d)
	}
	if d := usage.HourDate(second.Hour); d != "2026-12-01" {
		t.Fatalf("second bucket's date = %s, want 2026-12-01", d)
	}
}

// A static row is counted in the old family as today and never in the
// per-instance one.
func TestRecordStaticNotInInstances(t *testing.T) {
	m := NewUsageMeter()
	rt := registry.Route{Host: "docs.bab.oncarlos.com", Kind: "static", Account: "bab", App: "docs"}
	m.Record(rt, rt.Host, 1, 70, false)

	f := m.Drain()
	if row := f.Rows[rt.Host]; row.Requests != 1 || row.BytesOut != 70 {
		t.Fatalf("old row = %+v, want 1 request 70 bytes", row)
	}
	if f.Instances != nil {
		t.Fatalf("instances = %+v, want nil for a static route", f.Instances)
	}
}

// A host that changes hands keeps each owner's bytes in a bucket of its own.
func TestRecordOwnerChangeKeepsTwoBuckets(t *testing.T) {
	m := NewUsageMeter()
	m.SetClock(newFakeMeterClock(mustTime(t, "2026-11-30T10:15:00Z")).now)
	const host = "shop.example.oncarlos.com"
	m.Record(instanceRoute(host, "bab", "shop"), host, 1, 10, false)
	m.Record(instanceRoute(host, "bdk", "shop"), host, 2, 30, false)

	got := m.Drain().Instances
	hour := mustTime(t, "2026-11-30T10:00:00Z").Unix() / 3600
	want := map[usage.InstanceBucket]usage.InstanceCount{
		{Hour: hour, Account: "bab", App: "shop", Instance: host}: {Requests: 1, BytesOut: 10},
		{Hour: hour, Account: "bdk", App: "shop", Instance: host}: {Requests: 2, BytesOut: 30},
	}
	if !maps.Equal(got, want) {
		t.Fatalf("instances = %+v, want %+v", got, want)
	}
}

// A hopped exchange is counted once in the totals and also annotated in the
// hop subset, as in the old family.
func TestRecordHopSubset(t *testing.T) {
	m := NewUsageMeter()
	m.SetClock(newFakeMeterClock(mustTime(t, "2026-11-30T10:15:00Z")).now)
	rt := instanceRoute("shop.bab.oncarlos.com", "bab", "shop")
	m.Record(rt, rt.Host, 1, 100, true)
	m.Record(rt, rt.Host, 1, 50, false)

	got := m.Drain().Instances
	if len(got) != 1 {
		t.Fatalf("instances = %+v, want one bucket", got)
	}
	for _, c := range got {
		want := usage.InstanceCount{Requests: 2, BytesOut: 150, HopRequests: 1, HopBytesOut: 100}
		if c != want {
			t.Fatalf("bucket = %+v, want %+v (hop inside the totals)", c, want)
		}
	}
}

// CARLOS_INSTANCE_USAGE=off: no per-instance buckets, the old rows as ever.
func TestDisableInstances(t *testing.T) {
	m := NewUsageMeter()
	m.DisableInstances()
	rt := instanceRoute("shop.bab.oncarlos.com", "bab", "shop")
	m.Record(rt, rt.Host, 1, 100, true)

	f := m.Drain()
	if f.Instances != nil {
		t.Fatalf("instances = %+v, want nil while disabled", f.Instances)
	}
	want := usage.EdgeRow{Account: "bab", App: "shop", Requests: 1, BytesOut: 100, HopRequests: 1, HopBytesOut: 100}
	if got := f.Rows[rt.Host]; got != want {
		t.Fatalf("old row = %+v, want %+v", got, want)
	}
}

// The instance argument never changes the old family: one script recorded
// with "" and with the route's own host drains to equal rows.
func TestOldRowsUnchangedByInstanceArg(t *testing.T) {
	script := func(instance func(registry.Route) string) map[string]usage.EdgeRow {
		m := NewUsageMeter()
		a := instanceRoute("a.bab.oncarlos.com", "bab", "shop")
		b := registry.Route{Host: "b.bab.oncarlos.com", Kind: "static", Account: "bab", App: "docs"}
		moved := instanceRoute("a.bab.oncarlos.com", "bdk", "shop")
		m.Record(a, instance(a), 1, 100, false)
		m.Record(a, instance(a), 1, 20, true)
		m.Record(b, instance(b), 1, 5, false)
		m.Record(moved, instance(moved), 3, 7, true)
		return m.Drain().Rows
	}
	blank := script(func(registry.Route) string { return "" })
	own := script(func(rt registry.Route) string { return rt.Host })
	if !maps.Equal(blank, own) {
		t.Fatalf("rows with instance \"\" = %+v, with the route host = %+v; want equal", blank, own)
	}
	if len(own) != 2 {
		t.Fatalf("rows = %+v, want two hosts", own)
	}
}

// T13: Record from many goroutines while another drains in a loop. Every
// recorded exchange is in exactly one drain, in both families.
func TestRecordConcurrentDrain(t *testing.T) {
	m := NewUsageMeter()
	clk := newFakeMeterClock(mustTime(t, "2026-11-30T10:59:59Z"))
	m.SetClock(clk.now)
	rt := instanceRoute("shop.bab.oncarlos.com", "bab", "shop")
	const workers, each = 8, 2000

	var rows, inst atomic.Int64
	sum := func(f usage.EdgeFlush) {
		for _, r := range f.Rows {
			rows.Add(r.Requests)
		}
		for _, c := range f.Instances {
			inst.Add(c.Requests)
		}
	}
	stop := make(chan struct{})
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for {
			select {
			case <-stop:
				return
			default:
				sum(m.Drain())
			}
		}
	}()
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < each; j++ {
				if w == 0 && j == each/2 {
					clk.set(mustTime(t, "2026-11-30T11:00:01Z"))
				}
				m.Record(rt, rt.Host, 1, 10, j%2 == 0)
			}
		}(w)
	}
	wg.Wait()
	close(stop)
	<-drained
	sum(m.Drain())

	if got := rows.Load(); got != workers*each {
		t.Fatalf("old rows counted %d requests, want %d", got, workers*each)
	}
	if got := inst.Load(); got != workers*each {
		t.Fatalf("instance buckets counted %d requests, want %d", got, workers*each)
	}
}

// A custom domain attached to instance A is requested at 10:10, attached to
// instance B, then requested at 10:40. Each request counts to the instance
// that served it, in the same hour; the old rows key by each served route's
// host as today. Tested at the edge: real registry rows, a real alias row
// re-pointed and reloaded, requests through ServeHTTP.
func TestDomainMovedMidHourSplitsAtCountTime(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "hello")
	}))
	t.Cleanup(backend.Close)
	const hostA, hostB, domain = "a.bab.oncarlos.com", "b.bab.oncarlos.com", "www.customer.example"
	reg := openReg(t)
	for _, h := range []string{hostA, hostB} {
		if err := reg.Upsert(registry.Route{Host: h, Kind: "instance", Account: "bab", App: "shop",
			Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
			t.Fatalf("upsert %s: %v", h, err)
		}
	}
	upsertAlias(t, reg, domain, hostA)
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	meter := NewUsageMeter()
	clk := newFakeMeterClock(mustTime(t, "2026-11-30T10:10:00Z"))
	meter.SetClock(clk.now)
	e.EnableUsage(meter)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)

	if code, body := getHost(t, srv.URL, domain); code != http.StatusOK || body != "hello" {
		t.Fatalf("10:10 via A: %d %q", code, body)
	}
	upsertAlias(t, reg, domain, hostB)
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	clk.set(mustTime(t, "2026-11-30T10:40:00Z"))
	if code, body := getHost(t, srv.URL, domain); code != http.StatusOK || body != "hello" {
		t.Fatalf("10:40 via B: %d %q", code, body)
	}

	f := meter.Drain()
	hour := mustTime(t, "2026-11-30T10:00:00Z").Unix() / 3600
	one := usage.InstanceCount{Requests: 1, BytesOut: 5}
	want := map[usage.InstanceBucket]usage.InstanceCount{
		{Hour: hour, Account: "bab", App: "shop", Instance: hostA}: one,
		{Hour: hour, Account: "bab", App: "shop", Instance: hostB}: one,
	}
	if !maps.Equal(f.Instances, want) {
		t.Fatalf("instances = %+v, want %+v", f.Instances, want)
	}
	for _, h := range []string{hostA, hostB} {
		if row := f.Rows[h]; row.Requests != 1 || row.BytesOut != 5 {
			t.Fatalf("old row %s = %+v, want 1 request 5 bytes", h, row)
		}
	}
	if _, ok := f.Rows[domain]; ok {
		t.Fatalf("old rows = %+v, want none keyed by the attached domain", f.Rows)
	}
}

// firstWriteRecorder is a ResponseRecorder that says when the edge first
// wrote body bytes to the client.
type firstWriteRecorder struct {
	*httptest.ResponseRecorder
	once  sync.Once
	wrote chan struct{}
}

func (w *firstWriteRecorder) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	w.once.Do(func() { close(w.wrote) })
	return n, err
}

// T6 through the serving path: a response that starts before midnight UTC,
// has part of its body delivered, and finishes after midnight counts whole,
// once, in the new hour, because ServeHTTP records it after the last byte.
func TestServedResponseSpanningMidnightCountsAtCompletion(t *testing.T) {
	captureLog(t)
	const head, tail = "first part,", " second part"
	release := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, head)
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, tail)
	}))
	t.Cleanup(backend.Close)
	const host = "dl.bab.oncarlos.com"
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", Account: "bab", App: "shop",
		Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	meter := NewUsageMeter()
	clk := newFakeMeterClock(mustTime(t, "2026-11-30T23:59:50Z"))
	meter.SetClock(clk.now)
	e.EnableUsage(meter)

	w := &firstWriteRecorder{ResponseRecorder: httptest.NewRecorder(), wrote: make(chan struct{})}
	served := make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	// Runs before backend.Close: the held handler goes, then ServeHTTP has
	// returned before the test ends, whether or not it failed.
	t.Cleanup(func() { finish(); <-served })
	go func() {
		defer close(served)
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+host+"/big", nil))
	}()

	select {
	case <-w.wrote:
	case <-served:
		t.Fatalf("ServeHTTP returned before writing any body: %d %q", w.Code, w.Body.String())
	}
	if f := meter.Drain(); len(f.Rows) != 0 || f.Instances != nil {
		t.Fatalf("counted mid-response: %+v", f)
	}
	clk.set(mustTime(t, "2026-12-01T00:00:05Z"))
	finish()
	<-served

	if w.Code != http.StatusOK || w.Body.String() != head+tail {
		t.Fatalf("response = %d %q, want 200 %q", w.Code, w.Body.String(), head+tail)
	}
	f := meter.Drain()
	newHour := mustTime(t, "2026-12-01T00:00:00Z").Unix() / 3600
	want := map[usage.InstanceBucket]usage.InstanceCount{
		{Hour: newHour, Account: "bab", App: "shop", Instance: host}: {Requests: 1, BytesOut: int64(len(head + tail))},
	}
	if !maps.Equal(f.Instances, want) {
		t.Fatalf("instances = %+v, want only the new hour %+v (nothing in hour %d)", f.Instances, want, newHour-1)
	}
	if row := f.Rows[host]; row.Requests != 1 || row.BytesOut != int64(len(head+tail)) {
		t.Fatalf("old row = %+v, want 1 request of %d bytes", row, len(head+tail))
	}
}
