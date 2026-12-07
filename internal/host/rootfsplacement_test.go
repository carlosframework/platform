package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func rootfsRow(acct string) registry.Route {
	return registry.Route{Host: "shop.example.com", Kind: "instance", Hibernate: true, Runtime: registry.RuntimeRootfsV1, Account: acct, Region: "fleet/pi"}
}

func ownerYes(string) (bool, error) { return true, nil }
func ownerNo(string) (bool, error)  { return false, nil }

// faultStore is a release.Store whose next Get fails with the error
// failNext set (one pending error, not a queue), and which counts its Gets.
type faultStore struct {
	release.Store
	mu   sync.Mutex
	next error
	gets int
	// hold, when set, is waited on by every Get after it is counted, so a
	// test can have callers pile up behind one read.
	hold chan struct{}
}

// holdGets makes every Get wait until the returned release is called.
func (s *faultStore) holdGets() (release func()) {
	ch := make(chan struct{})
	s.mu.Lock()
	s.hold = ch
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			s.hold = nil
			s.mu.Unlock()
			close(ch)
		})
	}
}

func (s *faultStore) failNext(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next = err
}

func (s *faultStore) getCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gets
}

func (s *faultStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.gets++
	err := s.next
	s.next = nil
	hold := s.hold
	s.mu.Unlock()
	if hold != nil {
		<-hold
	}
	if err != nil {
		return nil, "", err
	}
	return s.Store.Get(ctx, key)
}

// Final review I2: concurrent misses for one account are one read. Twenty
// callers piled up behind a held store read share its answer; once the
// positive answer expires, twenty more are one read again. The budget of
// 12 GET per hour per account holds under a burst of cold wakes.
func TestFleetOwnerCheckCoalescesConcurrentMisses(t *testing.T) {
	t.Parallel()
	s := &faultStore{Store: release.NewDirStore(t.TempDir())}
	body, _ := json.Marshal(release.FleetOwner{Fleet: "pi", Account: "acct1"})
	if _, err := s.Put(context.Background(), release.FleetOwnerKey("acct1", "pi"), body, ""); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	now := time.Now()
	owner := fleetOwnerCheck(s, "pi", func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
	check := func(acct string) (bool, error) { return owner(context.Background(), acct) }
	burst := func(t *testing.T, wantGets int) {
		t.Helper()
		release := s.holdGets()
		var wg sync.WaitGroup
		answers := make(chan error, 20)
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				owns, err := check("acct1")
				if err == nil && !owns {
					err = errors.New("not the owner")
				}
				answers <- err
			}()
		}
		// Every caller is either waiting behind the one read or has not
		// yet reached the cache; give them time to pile up, then let the
		// read through.
		deadline := time.Now().Add(2 * time.Second)
		for s.getCount() < wantGets && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		release()
		wg.Wait()
		close(answers)
		for err := range answers {
			if err != nil {
				t.Errorf("a caller of the burst: %v", err)
			}
		}
		if got := s.getCount(); got != wantGets {
			t.Errorf("%d store reads after the burst, want %d", got, wantGets)
		}
	}
	burst(t, 1)
	mu.Lock()
	now = now.Add(fleetOwnerPositiveTTL + time.Second)
	mu.Unlock()
	burst(t, 2)
}

// Spec §8: shared box, flat box, unready box, each refused from the box
// side; and the ownership rules of §5.7 in both their forms.
func TestRootfsPlacementAllowed(t *testing.T) {
	t.Parallel()
	ready := RootfsBoxFacts{NestedReady: true, RootfsReady: true, OverlapSwaps: true}
	cases := []struct {
		name  string
		facts RootfsBoxFacts
		rt    registry.Route
		want  string // "" = allowed
	}{
		{"not a rootfs row", RootfsBoxFacts{}, registry.Route{Host: "blog.example.com", Kind: "instance"}, ""},
		{"claim control armed", RootfsBoxFacts{NestedReady: true, RootfsReady: true, SingleTenant: true, OverlapSwaps: true, ClaimControl: true}, rootfsRow("acct1"), "claim control"},
		{"flat box", RootfsBoxFacts{NestedReady: false, RootfsReady: false, SingleTenant: true}, rootfsRow("acct1"), "nested isolation"},
		{"rootfs probe not passed", RootfsBoxFacts{NestedReady: true, RootfsReady: false, RootfsBlocked: "root-image", SingleTenant: true, OverlapSwaps: true}, rootfsRow("acct1"), "root-image"},
		{"overlap swaps off", RootfsBoxFacts{NestedReady: true, RootfsReady: true, SingleTenant: true}, rootfsRow("acct1"), "overlap"},
		{"single tenant, any box", RootfsBoxFacts{NestedReady: true, RootfsReady: true, SingleTenant: true, OverlapSwaps: true}, rootfsRow("acct1"), ""},
		{"shared platform box", ready, rootfsRow("acct1"), "shared"},
		{"dedicated pool is not ownership", func() RootfsBoxFacts { f := ready; f.Pools = "gold"; return f }(), rootfsRow("acct1"), "pool"},
		{"fleet box, owner unknown", func() RootfsBoxFacts { f := ready; f.Fleet = "pi"; return f }(), rootfsRow("acct1"), "cannot confirm"},
		{"fleet box, owner read fails", func() RootfsBoxFacts {
			f := ready
			f.Fleet = "pi"
			f.FleetOwner = func(string) (bool, error) { return false, errors.New("store down") }
			return f
		}(), rootfsRow("acct1"), "cannot confirm"},
		{"fleet box, another account", func() RootfsBoxFacts { f := ready; f.Fleet = "pi"; f.FleetOwner = ownerNo; return f }(), rootfsRow("acct2"), "does not own"},
		{"fleet box, the owner", func() RootfsBoxFacts { f := ready; f.Fleet = "pi"; f.FleetOwner = ownerYes; return f }(), rootfsRow("acct1"), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := RootfsPlacementAllowed(c.facts, c.rt)
			if c.want == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil || !errors.Is(err, ErrRootfsPlacement) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want ErrRootfsPlacement mentioning %q", err, c.want)
			}
		})
	}
}

// The refusals carry the deck's texts whole, and the owner read is asked
// for the row's own account (release.RouteAccount), never another.
func TestRootfsPlacementRefusalTexts(t *testing.T) {
	t.Parallel()
	ready := RootfsBoxFacts{NestedReady: true, RootfsReady: true, OverlapSwaps: true}
	pool := ready
	pool.Pools = "gold"
	if err := RootfsPlacementAllowed(pool, rootfsRow("acct1")); err == nil || !strings.Contains(err.Error(), "a dedicated pool (gold) does not make this box one customer's") {
		t.Errorf("pool refusal = %v", err)
	}
	probe := ready
	probe.RootfsReady = false
	if err := RootfsPlacementAllowed(probe, rootfsRow("acct1")); err == nil || !strings.Contains(err.Error(), "on this boot (rootfs-probe)") {
		t.Errorf("a probe refusal with no failing line must name rootfs-probe: %v", err)
	}
	fails := ready
	fails.Fleet = "pi"
	fails.FleetOwner = func(string) (bool, error) { return false, errors.New("store down") }
	if err := RootfsPlacementAllowed(fails, rootfsRow("acct1")); err == nil || !strings.Contains(err.Error(), "store down") {
		t.Errorf("an owner read that fails must carry the error: %v", err)
	}
	var asked []string
	owner := ready
	owner.Fleet = "pi"
	owner.FleetOwner = func(acct string) (bool, error) { asked = append(asked, acct); return true, nil }
	rt := rootfsRow("cdf") // a real sqid: release.RouteAccount keeps it, where "acct1" reads as ops
	if err := RootfsPlacementAllowed(owner, rt); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "cdf" {
		t.Errorf("owner asked for %q, want [\"cdf\"]", asked)
	}
	// A box-local refusal never reads the owner record: no store request
	// for a box that would refuse anyway.
	asked = nil
	notReady := owner
	notReady.NestedReady = false
	if err := RootfsPlacementAllowed(notReady, rt); err == nil || len(asked) != 0 {
		t.Errorf("err = %v, owner asked %q, want a refusal with no owner read", err, asked)
	}
}

// The two halves are what RootfsPlacementAllowed is made of, and the
// ownership half holds for a binary row exactly as for a rootfs one (Plan 4
// and the R8 follow-up read it for any row).
func TestPlacementHalves(t *testing.T) {
	t.Parallel()
	own := RootfsBoxFacts{Fleet: "pi", FleetOwner: ownerYes} // not nested, no probe: the box-local half fails
	if err := OwnBoxAllowed(own, registry.Route{Host: "blog.example.com", Kind: "instance", Account: "acct1"}); err != nil {
		t.Errorf("ownership refused a binary row on its owner's fleet: %v", err)
	}
	if err := RootfsBoxReady(own); err == nil {
		t.Error("a box that is not nested-ready reported rootfs-ready")
	}
	if w := rootfsBlockedWord(RootfsBoxFacts{NestedReady: true, RootfsReady: true}); w != "overlap-swaps" {
		t.Errorf("rootfsBlockedWord = %q", w)
	}
}

// rootfs_blocked is a closed check word naming the first failing box-local
// rule, in RootfsBoxReady's order, and "" exactly when it passes.
func TestRootfsBlockedWord(t *testing.T) {
	t.Parallel()
	all := RootfsBoxFacts{NestedReady: true, RootfsReady: true, OverlapSwaps: true}
	cases := []struct {
		name string
		f    func(*RootfsBoxFacts)
		want string
	}{
		{"ready", func(*RootfsBoxFacts) {}, ""},
		{"claim control first", func(f *RootfsBoxFacts) { f.ClaimControl = true; f.NestedReady = false }, "claim-control"},
		{"nested before the probe", func(f *RootfsBoxFacts) { f.NestedReady = false; f.RootfsReady = false; f.RootfsBlocked = "mdwe" }, "nested"},
		{"the probe's failing check", func(f *RootfsBoxFacts) { f.RootfsReady = false; f.RootfsBlocked = "cgroup-strict" }, "cgroup-strict"},
		{"the probe with no line", func(f *RootfsBoxFacts) { f.RootfsReady = false }, "rootfs-probe"},
		{"overlap last", func(f *RootfsBoxFacts) { f.OverlapSwaps = false }, "overlap-swaps"},
	}
	for _, c := range cases {
		f := all
		c.f(&f)
		if got := rootfsBlockedWord(f); got != c.want {
			t.Errorf("%s: rootfsBlockedWord = %q, want %q", c.name, got, c.want)
		}
		if (RootfsBoxReady(f) == nil) != (c.want == "") {
			t.Errorf("%s: RootfsBoxReady = %v, blocked word %q", c.name, RootfsBoxReady(f), c.want)
		}
	}
}

// The owner check asks the store for the account's own record, keyed by
// the ROW's account and the BOX's fleet, so another account's record can
// never vouch for this row (bucket records are not a tenancy boundary:
// the record read is for the account being judged). Cache order fixed per
// preflight 2.25: a negative answer is re-read after its 30 s expire, and
// only a FRESH negative can be served from the cache under a store fault.
func TestFleetOwnerCheckReadsTheRowsAccountRecord(t *testing.T) {
	t.Parallel()
	s := &faultStore{Store: release.NewDirStore(t.TempDir())}
	body, _ := json.Marshal(release.FleetOwner{Fleet: "pi", Account: "acct1"})
	if _, err := s.Put(context.Background(), release.FleetOwnerKey("acct1", "pi"), body, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	owner := fleetOwnerCheck(s, "pi", func() time.Time { return now })
	check := func(acct string) (bool, error) { return owner(context.Background(), acct) }
	if ok, err := check("acct1"); !ok || err != nil {
		t.Fatalf("owner: %v %v", ok, err)
	}
	if ok, err := check("acct2"); ok || err != nil {
		t.Fatalf("non-owner (absent record): %v %v", ok, err)
	}
	// A record at the right key naming another fleet or account is no proof.
	forged, _ := json.Marshal(release.FleetOwner{Fleet: "other", Account: "acct3"})
	s.Put(context.Background(), release.FleetOwnerKey("acct3", "pi"), forged, "")
	if ok, _ := check("acct3"); ok {
		t.Error("a mismatched record vouched")
	}
	// Positive answers are cached for five minutes.
	s.Delete(context.Background(), release.FleetOwnerKey("acct1", "pi"))
	if ok, _ := check("acct1"); !ok {
		t.Error("a positive answer was not cached")
	}
	now = now.Add(6 * time.Minute)
	if ok, _ := check("acct1"); ok {
		t.Error("a positive answer outlived its cache")
	}
	// acct2's first negative expired long ago: this is a fresh read, and a
	// fresh negative is cached for thirty seconds.
	if ok, err := check("acct2"); ok || err != nil {
		t.Fatalf("fresh negative: %v %v", ok, err)
	}
	s.failNext(errors.New("store down"))
	if ok, err := check("acct2"); ok || err != nil {
		t.Errorf("a negative answer within 30 s should be served from the cache: %v %v", ok, err)
	}
	now = now.Add(time.Minute)
	s.failNext(errors.New("store down"))
	if _, err := check("acct2"); err == nil {
		t.Error("a store failure after the cache expired must be an error, never a verdict")
	}
	// An error is never cached: the next read goes to the store again.
	if ok, err := check("acct2"); ok || err != nil {
		t.Errorf("after a failed read: %v %v, want a fresh negative", ok, err)
	}
}

// The two shapes a store answers with, per the resolved open check: an
// os.ErrNotExist-wrapped error (a missing key, or the fleet door's 404 for
// another account's prefix) is "not the owner" and cached; any other error
// (an S3 AccessDenied on a box whose IAM user lacks s3:ListBucket) is
// returned, and the next call reads again. A record that does not parse is
// no verdict either.
func TestFleetOwnerCheckCachesOnlyNotFound(t *testing.T) {
	t.Parallel()
	s := &faultStore{Store: release.NewDirStore(t.TempDir())}
	now := time.Now()
	owner := fleetOwnerCheck(s, "pi", func() time.Time { return now })
	check := func(acct string) (bool, error) { return owner(context.Background(), acct) }

	s.failNext(fmt.Errorf("fleet door: GET accounts/acct1/fleets/pi.json: %w", os.ErrNotExist))
	if ok, err := check("acct1"); ok || err != nil {
		t.Fatalf("a door 404: %v %v, want (false, nil)", ok, err)
	}
	before := s.getCount()
	if ok, err := check("acct1"); ok || err != nil || s.getCount() != before {
		t.Errorf("a not-found answer was not cached: %v %v, gets %d -> %d", ok, err, before, s.getCount())
	}

	denied := errors.New("operation error S3: GetObject, https response error StatusCode: 403, api error AccessDenied: Access Denied")
	s.failNext(denied)
	if ok, err := check("acct2"); ok || !errors.Is(err, denied) {
		t.Fatalf("an AccessDenied: %v %v, want the error", ok, err)
	}
	before = s.getCount()
	body, _ := json.Marshal(release.FleetOwner{Fleet: "pi", Account: "acct2"})
	s.Put(context.Background(), release.FleetOwnerKey("acct2", "pi"), body, "")
	if ok, err := check("acct2"); !ok || err != nil || s.getCount() != before+1 {
		t.Errorf("after an AccessDenied the next call must read again: %v %v, gets %d -> %d", ok, err, before, s.getCount())
	}

	// A copy of another account's record, placed at this account's key,
	// names the right fleet but not the account being judged.
	copied, _ := json.Marshal(release.FleetOwner{Fleet: "pi", Account: "acct2"})
	s.Put(context.Background(), release.FleetOwnerKey("acct5", "pi"), copied, "")
	if ok, err := check("acct5"); ok || err != nil {
		t.Errorf("another account's record at this key: %v %v, want (false, nil)", ok, err)
	}

	s.Put(context.Background(), release.FleetOwnerKey("acct4", "pi"), []byte("{not json"), "")
	if ok, err := check("acct4"); ok || err == nil {
		t.Errorf("an unparseable record: %v %v, want an error", ok, err)
	}

	// An account that is no single key segment is never read.
	before = s.getCount()
	for _, acct := range []string{"", "acct1/fleets/x", ".."} {
		if ok, _ := check(acct); ok {
			t.Errorf("check(%q) vouched", acct)
		}
	}
	if s.getCount() != before {
		t.Errorf("a malformed account reached the store")
	}
}

// fakeRootfsReady is the control client's /ready/rootfs.
type fakeRootfsReady struct{ err error }

func (f fakeRootfsReady) ReadyRootfs(context.Context) error { return f.err }

// The agent's facts read the readiness answers live, take the first
// failing rootfs probe line's check, and hand the owner check only to a
// fleet box.
func TestAgentRootfsFacts(t *testing.T) {
	t.Parallel()
	notReady := &instancectl.NotReadyError{Report: instancectl.ProbeReport{Lines: []instancectl.VerdictLine{
		{Check: "root-image", Verdict: "ok"},
		{Check: "cgroup-strict", Verdict: "fail", Detail: "writable"},
		{Check: "mdwe", Verdict: "fail"},
	}}}
	nestedErr := errors.New("not nested")
	cases := []struct {
		name        string
		a           *agentRootfs
		ready       bool
		blocked     string
		nestedReady bool
	}{
		{"ready", &agentRootfs{nested: func() error { return nil }, control: fakeRootfsReady{}, overlap: true}, true, "", true},
		{"probe line", &agentRootfs{nested: func() error { return nil }, control: fakeRootfsReady{notReady}, overlap: true}, false, "cgroup-strict", true},
		{"no verdict yet", &agentRootfs{nested: func() error { return nil }, control: fakeRootfsReady{&instancectl.NotReadyError{}}, overlap: true}, false, "rootfs-probe", true},
		{"socket down", &agentRootfs{nested: func() error { return nil }, control: fakeRootfsReady{errors.New("dial unix: no such file")}, overlap: true}, false, "rootfs-probe", true},
		{"no control client", &agentRootfs{nested: func() error { return nil }, overlap: true}, false, "rootfs-probe", true},
		{"not nested", &agentRootfs{nested: func() error { return nestedErr }, control: fakeRootfsReady{}, overlap: true}, true, "", false},
		{"no nested gate", &agentRootfs{control: fakeRootfsReady{}, overlap: true}, true, "", false},
	}
	for _, c := range cases {
		f := c.a.facts(context.Background())
		if f.RootfsReady != c.ready || f.RootfsBlocked != c.blocked || f.NestedReady != c.nestedReady {
			t.Errorf("%s: facts = ready %v blocked %q nested %v, want %v %q %v", c.name, f.RootfsReady, f.RootfsBlocked, f.NestedReady, c.ready, c.blocked, c.nestedReady)
		}
	}

	owner := func(context.Context, string) (bool, error) { return true, nil }
	fleet := (&agentRootfs{fleet: "pi", pools: "gold", single: true, claim: true, overlap: true, owner: owner}).facts(context.Background())
	if fleet.Fleet != "pi" || fleet.Pools != "gold" || !fleet.SingleTenant || !fleet.ClaimControl || !fleet.OverlapSwaps || fleet.FleetOwner == nil {
		t.Errorf("fleet facts = %+v", fleet)
	}
	if plat := (&agentRootfs{owner: owner}).facts(context.Background()); plat.FleetOwner != nil {
		t.Error("a platform box was handed an owner check")
	}
}

// The status tick publishes RootfsBoxReady and its blocked word from one
// reading of the facts, then the activator's admission; a box with no
// rootfs wiring publishes neither.
func TestAgentRootfsStatusProbe(t *testing.T) {
	t.Parallel()
	var p status.Probes
	(*agentRootfs)(nil).probe(&p)
	if p.RootfsReady || p.RootfsBlocked != "" {
		t.Errorf("no wiring: %v %q", p.RootfsReady, p.RootfsBlocked)
	}
	calls := 0
	admitted := func() (bool, bool) { return true, true }
	a := &agentRootfs{nested: func() error { calls++; return nil }, control: fakeRootfsReady{}, overlap: true, admission: admitted}
	a.probe(&p)
	if !p.RootfsReady || p.RootfsBlocked != "" || calls != 1 {
		t.Errorf("ready box: %v %q, nested asked %d times", p.RootfsReady, p.RootfsBlocked, calls)
	}
	// #1761: every box-local rule holds, but the activator would refuse a
	// rootfs row, so the box is not rootfs ready and says why.
	for _, c := range []struct {
		name      string
		admission func() (bool, bool)
		refusal   string
		want      string
	}{
		{"no admission wired", nil, "", "overlap-unarmed"},
		{"not armed yet", func() (bool, bool) { return false, true }, "", "overlap-unarmed"},
		{"arming refused", func() (bool, bool) { return false, true }, rolloutBookUnreadable, "failure-book-unreadable"},
		{"no deploy store", func() (bool, bool) { return false, false }, rolloutNoStore, "no-deploy-store"},
		{"not swept", func() (bool, bool) { return true, false }, "", "startup-sweep"},
	} {
		refusal := c.refusal
		b := &agentRootfs{nested: func() error { return nil }, control: fakeRootfsReady{}, overlap: true, admission: c.admission,
			refusal: func() string { return refusal }}
		var q status.Probes
		b.probe(&q)
		if q.RootfsReady || q.RootfsBlocked != c.want {
			t.Errorf("%s: %v %q, want blocked %q", c.name, q.RootfsReady, q.RootfsBlocked, c.want)
		}
	}
	// A box-local rule that fails is named before the admission.
	b := &agentRootfs{nested: func() error { return nil }, control: fakeRootfsReady{}}
	var q status.Probes
	b.probe(&q)
	if q.RootfsReady || q.RootfsBlocked != "overlap-swaps" {
		t.Errorf("overlap off, unarmed: %v %q", q.RootfsReady, q.RootfsBlocked)
	}
	a.overlap = false
	a.probe(&p)
	if p.RootfsReady || p.RootfsBlocked != "overlap-swaps" {
		t.Errorf("overlap off: %v %q", p.RootfsReady, p.RootfsBlocked)
	}
	// Ownership is the console's to check: a fleet box with no owner
	// record still publishes rootfs_ready, and the tick reads no record.
	read := 0
	a = &agentRootfs{nested: func() error { return nil }, control: fakeRootfsReady{}, overlap: true, fleet: "pi", admission: admitted,
		owner: func(context.Context, string) (bool, error) { read++; return false, nil }}
	a.probe(&p)
	if !p.RootfsReady || read != 0 {
		t.Errorf("fleet box: ready %v, owner reads %d", p.RootfsReady, read)
	}
}

func TestSingleTenantSetting(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{"1": true, "": false, "0": false, "yes": false, "true": false, " 1": false, "1 ": false} {
		if got := singleTenant(func(string) string { return v }); got != want {
			t.Errorf("singleTenant(%q) = %v", v, got)
		}
	}
}
