package provision

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// policyFixture is updatesFixture's shape for the app policy: an account,
// the "shop" app's instances manifest, a DirStore, a temp registry, the
// release key that signs policies, and a clock the test moves.
type policyFixture struct {
	t       *testing.T
	s       *release.DirStore
	sqid    string
	reg     *registry.Registry
	cfg     ReconcileConfig
	priv    ed25519.PrivateKey
	pub     ed25519.PublicKey
	now     time.Time
	t0      time.Time
	mu      sync.Mutex
	changed []string
}

const policyHost = "shop-a.example.com"

func newPolicyFixture(t *testing.T) *policyFixture {
	t.Helper()
	s := dirStore(t)
	sqid := writeAccountManifest(t, s, acctID, "Shop")
	if err := PutManifest(ctx, s, sqid, "shop", Manifest{Schema: 1, App: "shop", Domain: "example.com"}); err != nil {
		t.Fatal(err)
	}
	priv, pub := releaseKeys(t)
	fx := &policyFixture{t: t, s: s, sqid: sqid, reg: regWith(t), priv: priv, pub: pub,
		now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	fx.t0 = fx.now.Add(-24 * time.Hour)
	fx.cfg = ReconcileConfig{Region: "ie", DataDir: "/data", ReleasePub: pub,
		Now: func() time.Time { return fx.now },
		PolicyChanged: func(host string) {
			fx.mu.Lock()
			fx.changed = append(fx.changed, host)
			fx.mu.Unlock()
		}}
	return fx
}

func (fx *policyFixture) record(host string) Record {
	slug, _, _ := strings.Cut(host, ".")
	return Record{Schema: 1, Host: host, Slug: slug, App: "shop", Account: fx.sqid,
		Region: "ie", Channel: "stable", CreatedAt: fx.t0}
}

func (fx *policyFixture) putRecord(rec Record) {
	fx.t.Helper()
	if err := CreateRecord(ctx, fx.s, rec); err != nil {
		fx.t.Fatal(err)
	}
}

// policy is the shop app's policy with the signing fields filled in.
func (fx *policyFixture) policy(rev uint64, p apppolicy.Policy) apppolicy.Policy {
	p.V, p.Account, p.App, p.Revision = 1, fx.sqid, "shop", rev
	if p.SignedAt.IsZero() {
		p.SignedAt = fx.now
	}
	return p
}

// putPolicy signs p with the release key and writes it over whatever is at
// the shop app's key.
func (fx *policyFixture) putPolicy(p apppolicy.Policy) {
	fx.t.Helper()
	if err := apppolicy.PutIfMatch(ctx, fx.s, fx.priv, p, fx.etag()); err != nil {
		fx.t.Fatal(err)
	}
}

// putRaw writes bytes at the shop app's policy key.
func (fx *policyFixture) putRaw(b []byte) {
	fx.t.Helper()
	if _, err := fx.s.Put(ctx, apppolicy.Key(fx.sqid, "shop"), b, fx.etag()); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *policyFixture) etag() string {
	_, etag, err := fx.s.Get(ctx, apppolicy.Key(fx.sqid, "shop"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		fx.t.Fatal(err)
	}
	return etag
}

func (fx *policyFixture) run() { fx.runOn(fx.s) }

func (fx *policyFixture) runOn(s release.Store) {
	fx.t.Helper()
	if err := Reconcile(ctx, s, fx.reg, fx.cfg); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *policyFixture) row(host string) registry.Route { return *mustGet(fx.t, fx.reg, host) }

func (fx *policyFixture) changedHosts() []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return append([]string(nil), fx.changed...)
}

// wantCols checks a row's three policy columns; exp 0 is "" (ruling PF-1).
func wantCols(t *testing.T, rt registry.Route, egress, size string, exp int64) {
	t.Helper()
	wantExp := ""
	if exp != 0 {
		wantExp = strconv.FormatInt(exp, 10)
	}
	if rt.EgressAllow != egress || rt.Size != size || rt.PolicyExpiresAt != wantExp {
		t.Fatalf("%s policy columns = egress %q size %q expires %q, want %q %q %q",
			rt.Host, rt.EgressAllow, rt.Size, rt.PolicyExpiresAt, egress, size, wantExp)
	}
}

func (fx *policyFixture) wantState(want string) {
	fx.t.Helper()
	got, ok := PolicyReadStates()[fx.sqid+"/shop"]
	if want == "" && ok {
		fx.t.Fatalf("PolicyReadStates has %q for the app, want no entry", got)
	}
	if want != "" && got != want {
		fx.t.Fatalf("PolicyReadStates for the app = %q, want %q", got, want)
	}
}

func TestReconcileCarriesThePolicyToTheRow(t *testing.T) {
	fx := newPolicyFixture(t)
	fx.putPolicy(fx.policy(1, apppolicy.Policy{EgressAllow: []string{"10.0.5.20", "fd00:5::20"}, DefaultSize: "large"}))
	fx.putRecord(fx.record(policyHost))
	fx.run()
	wantCols(t, fx.row(policyHost), "10.0.5.20 fd00:5::20", "large", fx.now.Add(apppolicy.Lifetime).Unix())
	if got := fx.changedHosts(); len(got) != 0 {
		t.Fatalf("PolicyChanged on a mint: %v", got)
	}
	fx.wantState("")

	// An override for this instance.
	over := fx.policy(2, apppolicy.Policy{EgressAllow: []string{"10.0.5.20", "fd00:5::20"}, DefaultSize: "large",
		Sizes: map[string]apppolicy.SizeOverride{policyHost: {Size: "xlarge", CreatedAt: fx.t0}}})
	fx.putPolicy(over)
	fx.run()
	wantCols(t, fx.row(policyHost), "10.0.5.20 fd00:5::20", "xlarge", fx.now.Add(apppolicy.Lifetime).Unix())
	if got := fx.changedHosts(); len(got) != 1 || got[0] != policyHost {
		t.Fatalf("PolicyChanged = %v, want [%s] once", got, policyHost)
	}

	// The console's re-sign 12 hours later: same content, later expiry.
	fx.now = fx.now.Add(12 * time.Hour)
	over.SignedAt = fx.now
	fx.putPolicy(over)
	fx.run()
	wantCols(t, fx.row(policyHost), "10.0.5.20 fd00:5::20", "xlarge", fx.now.Add(apppolicy.Lifetime).Unix())
	if got := fx.changedHosts(); len(got) != 1 {
		t.Fatalf("PolicyChanged on an expiry-only change: %v", got)
	}

	// The policy is deleted: back to nothing, byte-identical to no policy.
	if err := apppolicy.Delete(ctx, fx.s, fx.sqid, "shop"); err != nil {
		t.Fatal(err)
	}
	fx.run()
	wantCols(t, fx.row(policyHost), "", "", 0)
	fx.wantState("")
}

func TestReconcileVerifiesBeforeConverging(t *testing.T) {
	fx := newPolicyFixture(t)
	fx.putRecord(fx.record(policyHost))
	good := func() apppolicy.Policy {
		return fx.policy(1, apppolicy.Policy{EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"})
	}
	converge := func() {
		t.Helper()
		fx.putPolicy(good())
		fx.run()
		wantCols(t, fx.row(policyHost), "10.0.5.20", "large", fx.now.Add(apppolicy.Lifetime).Unix())
		fx.wantState("")
	}
	sign := func(priv ed25519.PrivateKey, p apppolicy.Policy) []byte {
		t.Helper()
		b, err := apppolicy.Sign(priv, p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	otherPriv, _ := releaseKeys(t)
	grant := good()
	grant.EgressAllow = []string{"10.0.5.21"}
	other := grant
	other.App = "other"
	stale := good()
	stale.SignedAt = fx.now.Add(-apppolicy.Lifetime - time.Minute)
	// A record the release key did sign, holding an entry this box's
	// Validate refuses: the old-box path (#1357), where a box whose
	// Validate predates prefixes reads "10.0.64.0/20" the way this one
	// reads a host-bits or too-wide prefix. The whole allow closes, the
	// good single beside it included, and nothing wider is ever written.
	badEntry := func(entry string) []byte {
		p := good()
		p.EgressAllow = []string{"10.0.5.20", entry}
		return signUnchecked(t, fx.priv, p)
	}

	for _, c := range []struct {
		name  string
		body  []byte
		state string
	}{
		{"unsigned", mustJSON(t, grant), "policy unverifiable"},
		{"another key", sign(otherPriv, grant), "policy unverifiable"},
		{"another app's record", sign(fx.priv, other), "policy unverifiable"},
		{"expired", sign(fx.priv, stale), "policy expired"},
		{"a host-bits prefix", badEntry("10.0.64.5/20"), "policy unverifiable"},
		{"a too-wide prefix", badEntry("10.0.0.0/8"), "policy unverifiable"},
		{"a single stored as /32", badEntry("10.0.5.21/32"), "policy unverifiable"},
	} {
		converge()
		fx.putRaw(c.body)
		fx.run()
		rt := fx.row(policyHost)
		if rt.EgressAllow != "" || rt.Size != "" || rt.PolicyExpiresAt != "" {
			t.Fatalf("%s: row = egress %q size %q expires %q, want all cleared", c.name, rt.EgressAllow, rt.Size, rt.PolicyExpiresAt)
		}
		fx.wantState(c.state)
	}

	// signUnchecked's control: the same signing over a policy this box
	// accepts converges, so the refusals above are the entry's.
	fx.putRaw(badEntry("10.0.64.0/20"))
	fx.run()
	wantCols(t, fx.row(policyHost), "10.0.5.20 10.0.64.0/20", "large", fx.now.Add(apppolicy.Lifetime).Unix())
	fx.wantState("")

	// No release key on the box: a valid record cannot be verified.
	converge()
	fx.cfg.ReleasePub = nil
	fx.run()
	wantCols(t, fx.row(policyHost), "", "", 0)
	fx.wantState("policy unverifiable")

	// The same through the agent's long-lived cache, where nothing is due
	// to be read again: a cached verification never outlives its key.
	fx.cfg.ReleasePub = fx.pub
	fx.cfg.Policies = NewPolicyCache(nil)
	converge() // the cache's first pass: its backstop
	exp := fx.now.Add(apppolicy.Lifetime).Unix()
	_, otherPub := releaseKeys(t)
	for _, c := range []struct {
		name string
		pub  ed25519.PublicKey
	}{{"no key", nil}, {"a replacement key", otherPub}} {
		fx.cfg.ReleasePub = c.pub
		fx.run()
		wantCols(t, fx.row(policyHost), "", "", 0)
		fx.wantState("policy unverifiable")
		// A later backstop with the object unchanged keeps it refused.
		fx.now = fx.now.Add(34 * time.Minute)
		fx.run()
		wantCols(t, fx.row(policyHost), "", "", 0)
		fx.wantState("policy unverifiable")
		// The right key again: verified again, not from the stale entry.
		fx.cfg.ReleasePub = fx.pub
		fx.run()
		wantCols(t, fx.row(policyHost), "10.0.5.20", "large", exp)
		fx.wantState("")
	}
}

func TestReconcileGivesSidecarMembersNoPolicy(t *testing.T) {
	fx := newPolicyFixture(t)
	fx.putPolicy(fx.policy(1, apppolicy.Policy{EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"}))
	fx.putRecord(fx.record(policyHost))
	if err := PutSidecarManifest(ctx, fx.s, fx.sqid, "shop", SidecarManifest{
		Schema: 1, App: "shop", Args: []string{"sidecar", "run"}, Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	member := SidecarHost("bot", "shop", fx.sqid)
	if err := CreateSidecarRecord(ctx, fx.s, SidecarRecord{Schema: 1, Name: "bot", Host: member, App: "shop",
		Account: fx.sqid, Region: "ie", Channel: "stable", CreatedAt: fx.t0}); err != nil {
		t.Fatal(err)
	}
	fx.run()
	if err := ReconcileSidecars(ctx, fx.s, fx.reg, fx.cfg); err != nil {
		t.Fatal(err)
	}
	fx.run() // and again, with the member's row present
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", fx.now.Add(apppolicy.Lifetime).Unix())
	sc := fx.row(member)
	if sc.Kind != SidecarKind {
		t.Fatalf("member row kind %q", sc.Kind)
	}
	wantCols(t, sc, "", "", 0)
}

func TestReconcileIgnoresAnOverrideForAnotherIncarnation(t *testing.T) {
	fx := newPolicyFixture(t)
	fx.putPolicy(fx.policy(1, apppolicy.Policy{DefaultSize: "small",
		Sizes: map[string]apppolicy.SizeOverride{policyHost: {Size: "xlarge", CreatedAt: fx.t0.Add(-time.Hour)}}}))
	fx.putRecord(fx.record(policyHost))
	fx.run()
	wantCols(t, fx.row(policyHost), "", "small", fx.now.Add(apppolicy.Lifetime).Unix())
}

// policyFaultStore is a DirStore whose policy listing and policy reads can
// be made to fail, counting the policy GETs.
type policyFaultStore struct {
	*release.DirStore
	mu      sync.Mutex
	listErr error // ListETags under the policy prefix fails with this; nil forwards
	getErr  error // Get of a policy key fails with this; nil forwards
	gets    int
}

func (s *policyFaultStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	s.mu.Lock()
	err := s.listErr
	s.mu.Unlock()
	if err != nil && strings.HasPrefix(prefix, apppolicy.Prefix) {
		return nil, err
	}
	return s.DirStore.ListETags(ctx, prefix)
}

func (s *policyFaultStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasPrefix(key, apppolicy.Prefix) {
		s.mu.Lock()
		s.gets++
		err := s.getErr
		s.mu.Unlock()
		if err != nil {
			return nil, "", err
		}
	}
	return s.DirStore.Get(ctx, key)
}

func (s *policyFaultStore) set(listErr, getErr error) {
	s.mu.Lock()
	s.listErr, s.getErr, s.gets = listErr, getErr, 0
	s.mu.Unlock()
}

func (s *policyFaultStore) policyGets() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gets
}

func TestReconcilePolicyReadFailures(t *testing.T) {
	fx := newPolicyFixture(t)
	fx.cfg.Policies = NewPolicyCache(nil)
	fs := &policyFaultStore{DirStore: fx.s}
	// past any backstop's jitter (30 to 33 minutes)
	backstop := func() { fx.now = fx.now.Add(34 * time.Minute) }
	noList := fmt.Errorf("x: %w", errors.ErrUnsupported)
	blip := errors.New("connection reset by peer")

	fx.putPolicy(fx.policy(1, apppolicy.Policy{EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"}))
	fx.putRecord(fx.record(policyHost))
	fx.runOn(fs)
	converged := fx.now.Add(apppolicy.Lifetime).Unix()
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", converged)

	// Transient, on a backstop pass: no listing, and the fallback GET fails.
	backstop()
	fs.set(noList, blip)
	fx.runOn(fs)
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", converged)
	fx.wantState("")
	if n := fs.policyGets(); n != 1 {
		t.Fatalf("transient backstop pass: %d policy GETs, want 1", n)
	}
	// The next pass retries that key, once.
	fs.set(noList, blip)
	fx.runOn(fs)
	if n := fs.policyGets(); n != 1 {
		t.Fatalf("retry pass: %d policy GETs, want exactly 1", n)
	}
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", converged)

	// Still unreadable once the row's own expiry has passed: closed.
	fx.now = time.Unix(converged, 0).Add(time.Minute)
	fx.runOn(fs)
	wantCols(t, fx.row(policyHost), "", "", 0)
	fx.wantState("policy expired")

	// A good pass, then a listing failure that is not a refusal: a failed
	// backstop, which reads nothing new and changes nothing.
	fs.set(noList, nil)
	fx.putPolicy(fx.policy(2, apppolicy.Policy{EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"}))
	fx.runOn(fs)
	converged = fx.now.Add(apppolicy.Lifetime).Unix()
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", converged)
	fx.wantState("")
	backstop()
	fs.set(blip, nil)
	fx.runOn(fs)
	if n := fs.policyGets(); n != 0 {
		t.Fatalf("failed listing: %d policy GETs, want 0", n)
	}
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", converged)

	// A record minted while the policy cannot be read: no columns, then
	// converged on the next good pass.
	backstop()
	fs.set(noList, blip)
	fx.putRecord(fx.record("shop-b.example.com"))
	fx.runOn(fs)
	wantCols(t, fx.row("shop-b.example.com"), "", "", 0)
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", converged)
	fs.set(noList, nil)
	fx.runOn(fs)
	wantCols(t, fx.row("shop-b.example.com"), "10.0.5.20", "large", converged)

	// Refused: unreadable, never "no policy" and never kept.
	backstop()
	fs.set(noList, fmt.Errorf("x: %w", release.ErrRefused))
	fx.runOn(fs)
	wantCols(t, fx.row(policyHost), "", "", 0)
	fx.wantState("policy unreadable")

	// Unverifiable bytes.
	fs.set(noList, nil)
	backstop()
	fx.putPolicy(fx.policy(3, apppolicy.Policy{EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"}))
	fx.runOn(fs)
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", fx.now.Add(apppolicy.Lifetime).Unix())
	backstop()
	fx.putRaw([]byte("{"))
	fx.runOn(fs)
	wantCols(t, fx.row(policyHost), "", "", 0)
	fx.wantState("policy unverifiable")
}

func TestReconcileDryRunWritesNoPolicy(t *testing.T) {
	fx := newPolicyFixture(t)
	fx.putPolicy(fx.policy(1, apppolicy.Policy{EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"}))
	fx.putRecord(fx.record(policyHost))
	fx.run()
	exp := fx.now.Add(apppolicy.Lifetime).Unix()
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", exp)

	fx.now = fx.now.Add(time.Hour)
	fx.putPolicy(fx.policy(2, apppolicy.Policy{EgressAllow: []string{"10.0.5.21"}, DefaultSize: "xlarge"}))
	fx.putRecord(fx.record("shop-b.example.com"))
	fx.cfg.DryRun = true
	fx.run()
	wantCols(t, fx.row(policyHost), "10.0.5.20", "large", exp)
	if rt, err := fx.reg.Get("shop-b.example.com"); err != nil || rt != nil {
		t.Fatalf("dry run minted %+v, %v", rt, err)
	}
	if got := fx.changedHosts(); len(got) != 0 {
		t.Fatalf("PolicyChanged in a dry run: %v", got)
	}
}

// A move participant's row is minted held (mintHeld) with the policy's
// columns, as a ready mint is.
func TestReconcileHeldMintCarriesThePolicy(t *testing.T) {
	fx := newPolicyFixture(t)
	fx.putPolicy(fx.policy(1, apppolicy.Policy{EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large"}))
	fx.putRecord(fx.record(policyHost))
	fx.cfg.Hold = func(Record) (string, string, bool) { return "landing", "op-1", true }
	fx.run()
	rt := fx.row(policyHost)
	if rt.Status != "landing" || rt.HoldOp != "op-1" {
		t.Fatalf("row status %q hold %q, want a held mint", rt.Status, rt.HoldOp)
	}
	wantCols(t, rt, "10.0.5.20", "large", fx.now.Add(apppolicy.Lifetime).Unix())
}

// Nothing set is byte-identical (spec §7, plan 1's part, ruling PF-1): with
// no policy object anywhere, reconcile mints the rows main's mint does, both
// registry digests equal main's, a later pass writes nothing, and the policy
// reads stay inside spec §3a's backstop allowance (one listing per backstop,
// no GET).
func TestNoPolicyLeavesRowsAndFingerprintsAsMain(t *testing.T) {
	fx := newPolicyFixture(t)
	if err := PutManifest(ctx, fx.s, fx.sqid, "blog", Manifest{Schema: 1, App: "blog", Domain: "example.com", Seed: []string{"seed"}}); err != nil {
		t.Fatal(err)
	}
	blog := fx.record("blog-a.example.com")
	blog.App = "blog"
	recs := []Record{blog, fx.record(policyHost), fx.record("shop-b.example.com")}
	for _, rec := range recs {
		fx.putRecord(rec)
	}
	// The production shape: one cache for every pass, over a store that
	// counts the policy listings and reads.
	fx.cfg.Policies = NewPolicyCache(nil)
	cs := &countingStore{DirStore: fx.s, gets: map[string]int{}}

	fx.runOn(cs) // pass 1 mints, and is the cache's first backstop
	if c := cs.take(); c.lists != 0 || c.listETags != 1 || c.totalGets() != 0 {
		t.Fatalf("minting pass: %d LISTs, %d ETag listings, %d GETs of policy keys, want 0, 1, 0", c.lists, c.listETags, c.totalGets())
	}
	minted, err := fx.reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(minted) != len(recs) {
		t.Fatalf("minted %d rows, want %d", len(minted), len(recs))
	}
	for _, rt := range minted {
		wantCols(t, rt, "", "", 0)
	}

	// Main's mint, which carries neither column, upserted in the order this
	// pass minted (Fingerprint hashes the rowid, and the pass walks its
	// records in map order, on main as here).
	byHost := map[string]Record{}
	for _, rec := range recs {
		byHost[rec.Host] = rec
	}
	mainReg := regWith(t)
	for _, host := range mintOrder(t, fx.reg) {
		rec := byHost[host]
		m, err := GetManifest(ctx, fx.s, rec.Account, rec.App)
		if err != nil {
			t.Fatal(err)
		}
		rt := RouteFor(rec, "/data", seedJSON(m), false, nil)
		// Upsert stamps CreatedAt from the wall clock when it is zero; not
		// part of the contract under test (TestReconcileMints).
		rt.CreatedAt = fx.row(rec.Host).CreatedAt
		if err := mainReg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	mainRows, err := mainReg.List()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(minted, mainRows) {
		t.Fatalf("minted rows differ from main's mint:\n got %+v\nwant %+v", minted, mainRows)
	}
	digests := func(reg *registry.Registry) (string, string) {
		t.Helper()
		f, err := reg.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		s, err := reg.SnapshotFingerprint()
		if err != nil {
			t.Fatal(err)
		}
		return f, s
	}
	f, s := digests(fx.reg)
	mainF, mainS := digests(mainReg)
	if f != mainF {
		t.Fatalf("Fingerprint = %s, main's mint %s", f, mainF)
	}
	if s != mainS {
		t.Fatalf("SnapshotFingerprint = %s, main's mint %s", s, mainS)
	}

	// Pass 2, between backstops: no policy request, nothing written.
	fx.runOn(cs)
	if c := cs.take(); c.lists != 0 || c.listETags != 0 || c.totalGets() != 0 {
		t.Fatalf("second pass: %d LISTs, %d ETag listings, %d GETs of policy keys, want none", c.lists, c.listETags, c.totalGets())
	}
	if f2, s2 := digests(fx.reg); f2 != f || s2 != s {
		t.Fatalf("second pass moved the digests: Fingerprint %s -> %s, SnapshotFingerprint %s -> %s", f, f2, s, s2)
	}

	// The next backstop: its one listing, still nothing written.
	fx.now = fx.now.Add(34 * time.Minute)
	fx.runOn(cs)
	if c := cs.take(); c.lists != 0 || c.listETags != 1 || c.totalGets() != 0 {
		t.Fatalf("backstop pass: %d LISTs, %d ETag listings, %d GETs of policy keys, want 0, 1, 0", c.lists, c.listETags, c.totalGets())
	}
	if f3, s3 := digests(fx.reg); f3 != f || s3 != s {
		t.Fatalf("backstop pass moved the digests: Fingerprint %s -> %s, SnapshotFingerprint %s -> %s", f, f3, s, s3)
	}
	if got := fx.changedHosts(); len(got) != 0 {
		t.Fatalf("PolicyChanged with no policy: %v", got)
	}
	fx.wantState("")
}

// mintOrder is reg's hosts in rowid order: the order they were minted.
func mintOrder(t *testing.T, reg *registry.Registry) []string {
	t.Helper()
	db, err := sql.Open("sqlite", reg.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT host FROM routes ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, h)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return hosts
}

// signUnchecked signs p the way apppolicy.Sign does, without Sign's
// Validate: a record the release key signed whose shape a box refuses.
func signUnchecked(t *testing.T, priv ed25519.PrivateKey, p apppolicy.Policy) []byte {
	t.Helper()
	payload := base64.StdEncoding.EncodeToString(mustJSON(t, p))
	return mustJSON(t, map[string]string{"payload": payload,
		"sig": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte("carlos app-policy v1\n"+payload)))})
}

// A policy with a name (#1732) mints its row with an empty token, keeps
// the addresses the names loop wrote into it on every later converge
// (expiry-only re-signs included), and drops the token when the policy
// drops the name.
func TestReconcileKeepsResolvedNameAddresses(t *testing.T) {
	fx := newPolicyFixture(t)
	p := fx.policy(1, apppolicy.Policy{EgressAllow: []string{"10.0.40.96"}, EgressNames: []string{"red.example.com"}})
	fx.putPolicy(p)
	fx.putRecord(fx.record(policyHost))
	fx.run()
	wantCols(t, fx.row(policyHost), "10.0.40.96 red.example.com=", "", fx.now.Add(apppolicy.Lifetime).Unix())

	// The names loop fills the token.
	if ok, err := fx.reg.SetEgressAllowIf(context.Background(), policyHost, "10.0.40.96 red.example.com=", "10.0.40.96 red.example.com=10.0.3.17"); err != nil || !ok {
		t.Fatalf("SetEgressAllowIf = %v, %v", ok, err)
	}
	fx.now = fx.now.Add(12 * time.Hour)
	p.SignedAt = fx.now
	p.Revision++
	fx.putPolicy(p)
	fx.run()
	wantCols(t, fx.row(policyHost), "10.0.40.96 red.example.com=10.0.3.17", "", fx.now.Add(apppolicy.Lifetime).Unix())

	// A second name joins with an empty token; the first keeps its addresses.
	p.EgressNames = []string{"a.example.com", "red.example.com"}
	p.Revision++
	fx.putPolicy(p)
	fx.run()
	wantCols(t, fx.row(policyHost), "10.0.40.96 a.example.com= red.example.com=10.0.3.17", "", fx.now.Add(apppolicy.Lifetime).Unix())

	// The name goes: so do its addresses.
	p.EgressNames = []string{"a.example.com"}
	p.Revision++
	fx.putPolicy(p)
	fx.run()
	wantCols(t, fx.row(policyHost), "10.0.40.96 a.example.com=", "", fx.now.Add(apppolicy.Lifetime).Unix())
}
