package host

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/egressname"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fakeNamesReg is the names loop's registry: rows by host, a fingerprint
// that moves on every write, and a hook that can move a column between
// the loop's list and its write.
type fakeNamesReg struct {
	mu     sync.Mutex
	rows   map[string]registry.Route
	gen    int
	writes []string
	// beforeWrite runs inside SetEgressAllowIf before the compare.
	beforeWrite func(host string)
}

func (f *fakeNamesReg) SnapshotFingerprint() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprint(f.gen), nil
}

func (f *fakeNamesReg) List() ([]registry.Route, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []registry.Route
	for _, rt := range f.rows {
		out = append(out, rt)
	}
	slices.SortFunc(out, func(a, b registry.Route) int { return strings.Compare(a.Host, b.Host) })
	return out, nil
}

func (f *fakeNamesReg) SetEgressAllowIf(_ context.Context, host, expect, next string) (bool, error) {
	if f.beforeWrite != nil {
		f.beforeWrite(host)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	rt, ok := f.rows[host]
	if !ok || rt.EgressAllow != expect {
		return false, nil
	}
	rt.EgressAllow = next
	f.rows[host] = rt
	f.gen++
	f.writes = append(f.writes, host+" "+next)
	return true, nil
}

func (f *fakeNamesReg) set(host, col string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rt := f.rows[host]
	rt.EgressAllow = col
	f.rows[host] = rt
	f.gen++
}

func (f *fakeNamesReg) col(host string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rows[host].EgressAllow
}

func instanceRow(host, col string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Account: "acct", App: "app", EgressAllow: col}
}

// fakeDNS answers each name from a table the test changes, counting asks.
type fakeDNS struct {
	mu    sync.Mutex
	ans   map[string][]string
	errs  map[string]error
	calls map[string]int
}

func newFakeDNS() *fakeDNS {
	return &fakeDNS{ans: map[string][]string{}, errs: map[string]error{}, calls: map[string]int{}}
}

func (d *fakeDNS) lookup(_ context.Context, name string) (egressname.Answer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls[name]++
	if err := d.errs[name]; err != nil {
		return egressname.Answer{}, err
	}
	var a egressname.Answer
	for _, s := range d.ans[name] {
		a.Addrs = append(a.Addrs, netip.MustParseAddr(s))
	}
	slices.SortFunc(a.Addrs, netip.Addr.Compare)
	a.TTL = 30 * time.Second
	return a, nil
}

func (d *fakeDNS) answer(name string, addrs ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ans[name] = addrs
	delete(d.errs, name)
}

func (d *fakeDNS) fail(name string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.errs[name] = err
}

// namesHarness is a loop over a fake registry, DNS and clock.
type namesHarness struct {
	n   *egressNames
	reg *fakeNamesReg
	dns *fakeDNS
	now time.Time
}

func newNamesHarness(t *testing.T, rows ...registry.Route) *namesHarness {
	t.Helper()
	h := &namesHarness{reg: &fakeNamesReg{rows: map[string]registry.Route{}}, dns: newFakeDNS(),
		now: time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)}
	for _, rt := range rows {
		h.reg.rows[rt.Host] = rt
	}
	h.n = &egressNames{reg: h.reg, now: func() time.Time { return h.now }, logf: t.Logf}
	h.n.cache = &egressname.Cache{Lookup: h.dns.lookup, Check: h.n.fleetCheck, Now: func() time.Time { return h.now }}
	return h
}

func (h *namesHarness) advance(d time.Duration) { h.now = h.now.Add(d) }

// TestEgressNamesFillsTokens: a name's first answer is written into every
// row whose allow grants it, and address entries are left exactly as they
// were.
func TestEgressNamesFillsTokens(t *testing.T) {
	const redis = "red.abc.euw1.cache.amazonaws.com"
	h := newNamesHarness(t,
		instanceRow("a.example.com", "10.0.40.96 "+redis+"="),
		instanceRow("b.example.com", redis+"="),
		instanceRow("c.example.com", "10.0.5.0/24"))
	h.dns.answer(redis, "10.0.3.17")
	h.n.tick(context.Background())
	if got, want := h.reg.col("a.example.com"), "10.0.40.96 "+redis+"=10.0.3.17"; got != want {
		t.Errorf("a: %q, want %q", got, want)
	}
	if got, want := h.reg.col("b.example.com"), redis+"=10.0.3.17"; got != want {
		t.Errorf("b: %q, want %q", got, want)
	}
	if got := h.reg.col("c.example.com"); got != "10.0.5.0/24" {
		t.Errorf("c (no names) was rewritten: %q", got)
	}
	if h.dns.calls[redis] != 1 {
		t.Errorf("one name used by two rows was looked up %d times, want 1", h.dns.calls[redis])
	}
}

// TestEgressNamesFollowsAChange: a failover's new address is written as
// soon as the name is due again, and the old one stays for the linger.
func TestEgressNamesFollowsAChange(t *testing.T) {
	const redis = "red.abc.euw1.cache.amazonaws.com"
	h := newNamesHarness(t, instanceRow("a.example.com", redis+"="))
	h.dns.answer(redis, "10.0.3.17")
	h.n.tick(context.Background())

	h.dns.answer(redis, "10.0.4.9")
	h.advance(10 * time.Second) // not yet due (TTL 30 s)
	h.n.tick(context.Background())
	if got := h.reg.col("a.example.com"); got != redis+"=10.0.3.17" {
		t.Fatalf("rewritten before the name was due: %q", got)
	}
	h.advance(25 * time.Second)
	h.n.tick(context.Background())
	if got, want := h.reg.col("a.example.com"), redis+"=10.0.3.17,10.0.4.9"; got != want {
		t.Fatalf("after the change: %q, want %q (new address at once, old one lingering)", got, want)
	}
	h.advance(egressname.DefaultLinger)
	h.n.tick(context.Background())
	if got, want := h.reg.col("a.example.com"), redis+"=10.0.4.9"; got != want {
		t.Fatalf("after the linger: %q, want %q", got, want)
	}
}

// TestEgressNamesKeepsLastGoodOnFailure: lookups that fail leave the
// token as it is, and the status reports the failure and since when.
func TestEgressNamesKeepsLastGoodOnFailure(t *testing.T) {
	const redis = "red.abc.euw1.cache.amazonaws.com"
	h := newNamesHarness(t, instanceRow("a.example.com", redis+"="))
	h.dns.answer(redis, "10.0.3.17")
	h.n.tick(context.Background())
	failedAt := h.now.Add(31 * time.Second)
	for _, err := range []error{egressname.ErrNotFound, errors.New("servfail"), context.DeadlineExceeded} {
		h.dns.fail(redis, err)
		h.advance(5 * time.Minute)
		h.n.tick(context.Background())
		if got := h.reg.col("a.example.com"); got != redis+"=10.0.3.17" {
			t.Fatalf("after %v: %q, want the last good address kept", err, got)
		}
	}
	st, ok := h.n.cache.State(redis)
	if !ok || st.Error == "" || st.FailingSince.Before(failedAt) || !st.Resolved {
		t.Fatalf("state = %+v, want a failure since the first failed lookup, still resolved", st)
	}
	names := rowEgressNames(h.reg.rows["a.example.com"], map[string]egressname.State{redis: st})
	if len(names) != 1 || names[0].Error == "" || names[0].FailingSince == "" || !slices.Equal(names[0].Addrs, []string{"10.0.3.17"}) {
		t.Fatalf("status names = %+v", names)
	}
}

// TestEgressNamesPendingKeepsRowAfterRestart: a fresh agent whose first
// lookup fails does not empty a token an earlier agent filled.
func TestEgressNamesPendingKeepsRowAfterRestart(t *testing.T) {
	const redis = "red.abc.euw1.cache.amazonaws.com"
	h := newNamesHarness(t, instanceRow("a.example.com", redis+"=10.0.3.17"))
	h.dns.fail(redis, errors.New("no route to nameserver"))
	h.n.tick(context.Background())
	if got := h.reg.col("a.example.com"); got != redis+"=10.0.3.17" {
		t.Fatalf("%q, want the token kept", got)
	}
	st, _ := h.n.cache.State(redis)
	names := rowEgressNames(h.reg.rows["a.example.com"], map[string]egressname.State{redis: st})
	if len(names) != 1 || !names[0].Pending {
		t.Fatalf("status names = %+v, want pending", names)
	}
}

// TestEgressNamesLosesRaceThenRetries: a policy converge that rewrites the
// column between the loop's list and its write wins; the loop reads again
// on the next beat and fills the new column's token.
func TestEgressNamesLosesRaceThenRetries(t *testing.T) {
	const redis = "red.abc.euw1.cache.amazonaws.com"
	h := newNamesHarness(t, instanceRow("a.example.com", redis+"="))
	h.dns.answer(redis, "10.0.3.17")
	raced := false
	h.reg.beforeWrite = func(host string) {
		if !raced {
			raced = true
			h.reg.set(host, "10.0.40.96 "+redis+"=")
		}
	}
	h.n.tick(context.Background())
	if got := h.reg.col("a.example.com"); got != "10.0.40.96 "+redis+"=" {
		t.Fatalf("the loop overwrote the converge: %q", got)
	}
	if !h.n.retry {
		t.Fatal("a lost compare-and-swap did not ask for another pass")
	}
	h.n.tick(context.Background())
	if got, want := h.reg.col("a.example.com"), "10.0.40.96 "+redis+"=10.0.3.17"; got != want {
		t.Fatalf("after the retry: %q, want %q", got, want)
	}
}

// TestEgressNamesManyNames: every name of many rows resolves in one pass
// and each row gets its own names' addresses.
func TestEgressNamesManyNames(t *testing.T) {
	var rows []registry.Route
	for i := range 40 {
		name := fmt.Sprintf("svc%d.example.com", i)
		rows = append(rows, instanceRow(fmt.Sprintf("h%d.example.com", i), fmt.Sprintf("10.0.40.%d %s=", i+1, name)))
	}
	h := newNamesHarness(t, rows...)
	for i := range 40 {
		h.dns.answer(fmt.Sprintf("svc%d.example.com", i), fmt.Sprintf("10.1.%d.1", i), fmt.Sprintf("10.1.%d.2", i))
	}
	h.n.tick(context.Background())
	for i := range 40 {
		want := fmt.Sprintf("10.0.40.%d svc%d.example.com=10.1.%d.1,10.1.%d.2", i+1, i, i, i)
		if got := h.reg.col(fmt.Sprintf("h%d.example.com", i)); got != want {
			t.Errorf("h%d: %q, want %q", i, got, want)
		}
	}
}

// TestEgressNamesRefusesFleetBoxAddress: an address a box of the fleet
// publishes is never written for a name.
func TestEgressNamesRefusesFleetBoxAddress(t *testing.T) {
	const name = "svc.example.com"
	h := newNamesHarness(t, instanceRow("a.example.com", name+"="))
	h.n.fleet = func(context.Context) (edgesfile.AddrInventory, error) {
		return edgesfile.AddrInventory{Boxes: map[string][]netip.Prefix{"box-b": {netip.MustParsePrefix("10.0.9.9/32")}}}, nil
	}
	h.dns.answer(name, "10.0.3.17", "10.0.9.9")
	h.n.tick(context.Background())
	if got, want := h.reg.col("a.example.com"), name+"=10.0.3.17"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	st, _ := h.n.cache.State(name)
	if len(st.Notes) != 1 || !strings.Contains(st.Notes[0], "box-b") {
		t.Fatalf("notes = %q, want the fleet box named", st.Notes)
	}
}

// TestEgressNamesUnreadableFleetResolvesNothing: when the fleet's box
// addresses cannot be read whole, nothing new is resolved or written; a
// store that refuses the read is no check at all, as at the console.
func TestEgressNamesUnreadableFleetResolvesNothing(t *testing.T) {
	const name = "svc.example.com"
	h := newNamesHarness(t, instanceRow("a.example.com", name+"="))
	h.dns.answer(name, "10.0.3.17")
	h.n.fleet = func(context.Context) (edgesfile.AddrInventory, error) {
		return edgesfile.AddrInventory{}, errors.New("throttled")
	}
	h.n.tick(context.Background())
	if h.dns.calls[name] != 0 || h.reg.col("a.example.com") != name+"=" {
		t.Fatalf("resolved with no fleet check: calls %d, col %q", h.dns.calls[name], h.reg.col("a.example.com"))
	}
	h.n.fleet = func(context.Context) (edgesfile.AddrInventory, error) {
		return edgesfile.AddrInventory{}, fmt.Errorf("door: %w", release.ErrRefused)
	}
	h.advance(egressNamesRelist)
	h.n.tick(context.Background())
	if got := h.reg.col("a.example.com"); got != name+"=10.0.3.17" {
		t.Fatalf("a refused store: %q, want the name resolved", got)
	}
}

// TestEgressNamesSkipsOtherRows: demo, sidecar and non-instance rows are
// never rewritten, and an invalid name is never looked up.
func TestEgressNamesSkipsOtherRows(t *testing.T) {
	demoRow := instanceRow("d.example.com", "svc.example.com=")
	demoRow.DemoID = "demo1"
	static := instanceRow("s.example.com", "svc.example.com=")
	static.Kind = "static"
	bad := instanceRow("b.example.com", "Bad_Name=")
	h := newNamesHarness(t, demoRow, static, bad)
	h.dns.answer("svc.example.com", "10.0.3.17")
	h.n.tick(context.Background())
	if len(h.reg.writes) != 0 {
		t.Fatalf("writes = %q, want none", h.reg.writes)
	}
	if len(h.dns.calls) != 0 {
		t.Fatalf("lookups = %v, want none", h.dns.calls)
	}
}

// A box publishing no addresses leaves the fleet unvouched for: with no
// earlier whole read, nothing is resolved; with one, it stands in.
func TestEgressNamesMissingAddrsDefers(t *testing.T) {
	const name = "svc.example.com"
	h := newNamesHarness(t, instanceRow("a.example.com", name+"="))
	h.dns.answer(name, "10.0.3.17")
	whole := true
	h.n.fleet = func(context.Context) (edgesfile.AddrInventory, error) {
		if whole {
			return edgesfile.AddrInventory{Boxes: map[string][]netip.Prefix{"box-b": {netip.MustParsePrefix("10.0.9.9/32")}}}, nil
		}
		return edgesfile.AddrInventory{Missing: []string{"box-old"}}, nil
	}
	whole = false
	h.n.tick(context.Background())
	if h.dns.calls[name] != 0 {
		t.Fatalf("resolved with a box publishing no addresses and no earlier read")
	}
	whole = true
	h.advance(egressNamesRelist)
	h.n.tick(context.Background())
	whole = false
	h.dns.answer(name, "10.0.4.9")
	h.advance(egressNamesFleetEvery + time.Second)
	h.n.tick(context.Background())
	if got, want := h.reg.col("a.example.com"), name+"=10.0.3.17,10.0.4.9"; got != want {
		t.Fatalf("%q, want %q (the earlier whole read stands in)", got, want)
	}
}

// A restarted agent seeds the cache from the row: a changed first answer
// adds the new address and keeps the old one for the linger.
func TestEgressNamesRestartKeepsRowAddressesLingering(t *testing.T) {
	const name = "svc.example.com"
	h := newNamesHarness(t, instanceRow("a.example.com", name+"=10.0.3.17"))
	h.dns.answer(name, "10.0.4.9")
	h.n.tick(context.Background())
	if got, want := h.reg.col("a.example.com"), name+"=10.0.3.17,10.0.4.9"; got != want {
		t.Fatalf("%q, want %q", got, want)
	}
}

// Astra R2 P2-5 guard: a restarted agent seeds a name from every row's
// addresses for it, whatever order the rows list in. An empty token
// listed first, or rows holding different addresses, lose none of them:
// a changed first answer keeps them all for the linger.
func TestEgressNamesRestartSeedsFromEveryRow(t *testing.T) {
	const name = "svc.example.com"
	for _, tc := range []struct {
		label string
		a, b  string
		want  string
	}{
		{"empty token first", name + "=", name + "=10.0.3.17", name + "=10.0.3.17,10.0.4.9"},
		{"empty token last", name + "=10.0.3.17", name + "=", name + "=10.0.3.17,10.0.4.9"},
		{"different addresses", name + "=10.0.3.17", name + "=10.0.3.18", name + "=10.0.3.17,10.0.3.18,10.0.4.9"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			h := newNamesHarness(t, instanceRow("a.example.com", tc.a), instanceRow("b.example.com", tc.b))
			h.dns.answer(name, "10.0.4.9")
			h.n.tick(context.Background())
			for _, host := range []string{"a.example.com", "b.example.com"} {
				if got := h.reg.col(host); got != tc.want {
					t.Errorf("%s: %q, want %q", host, got, tc.want)
				}
			}
		})
	}
}
