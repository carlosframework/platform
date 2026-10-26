package console

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/release"
)

// The re-sign pass (Task 10): resignAppPolicies on the door keys' loop.

// recordPolicyAt signs p, writes it at its key with PutIfMatch and records it
// as this console's published revision. It answers the bytes and the ETag.
func recordPolicyAt(t *testing.T, fx *policyFx, p apppolicy.Policy) ([]byte, string) {
	t.Helper()
	ctx := context.Background()
	_, cur, err := fx.rel.Get(ctx, apppolicy.Key(fx.sqid, p.App))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	etag, err := apppolicy.PutIfMatchETag(ctx, fx.rel, fx.priv, p, cur)
	if err != nil {
		t.Fatal(err)
	}
	wire := signPolicy(t, fx.consoleFixture, p)
	if err := fx.st.RecordAppPolicyContext(ctx, OpsAccountID, p.App, p.Revision, wire); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SyncedAppPolicyContext(ctx, OpsAccountID, p.App, p.Revision, etag); err != nil {
		t.Fatal(err)
	}
	return wire, etag
}

// bytesAt is the raw object at the app's key.
func (fx *policyFx) bytesAt(t *testing.T, app string) []byte {
	t.Helper()
	b, _, err := fx.rel.Get(context.Background(), apppolicy.Key(fx.sqid, app))
	if err != nil {
		t.Fatalf("object of %s: %v", app, err)
	}
	return b
}

func (fx *policyFx) addApps(t *testing.T, apps ...string) {
	t.Helper()
	for _, app := range apps {
		if _, err := fx.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

// policyCountingStore counts the store requests under the policy prefix:
// listings, ETag listings, and Gets and Puts per key. afterPut, when set,
// runs after each policy Put returns.
type policyCountingStore struct {
	release.Store
	mu        sync.Mutex
	lists     int
	listETags int
	gets      map[string]int
	puts      map[string]int
	afterPut  func(key string)
	// failGet, when set, answers a policy Get with its error instead of
	// the store when it returns one.
	failGet func(key string) error
}

func newPolicyCountingStore(s release.Store) *policyCountingStore {
	return &policyCountingStore{Store: s, gets: map[string]int{}, puts: map[string]int{}}
}

func (c *policyCountingStore) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, apppolicy.Prefix) {
		c.mu.Lock()
		c.lists++
		c.mu.Unlock()
	}
	return c.Store.List(ctx, prefix)
}

func (c *policyCountingStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	if strings.HasPrefix(prefix, apppolicy.Prefix) {
		c.mu.Lock()
		c.listETags++
		c.mu.Unlock()
	}
	l, ok := c.Store.(release.ETagLister)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	return l.ListETags(ctx, prefix)
}

func (c *policyCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasPrefix(key, apppolicy.Prefix) {
		c.mu.Lock()
		c.gets[key]++
		fail := c.failGet
		c.mu.Unlock()
		if fail != nil {
			if err := fail(key); err != nil {
				return nil, "", err
			}
		}
	}
	return c.Store.Get(ctx, key)
}

func (c *policyCountingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := c.Store.Put(ctx, key, body, ifMatch)
	if strings.HasPrefix(key, apppolicy.Prefix) {
		c.mu.Lock()
		c.puts[key]++
		hook := c.afterPut
		c.mu.Unlock()
		if hook != nil {
			hook(key)
		}
	}
	return etag, err
}

// counts answers the listings and the Gets and Puts summed over every key.
func (c *policyCountingStore) counts() (lists, listETags, gets, puts int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.gets {
		gets += n
	}
	for _, n := range c.puts {
		puts += n
	}
	return c.lists, c.listETags, gets, puts
}

func (c *policyCountingStore) keyCounts(key string) (gets, puts int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gets[key], c.puts[key]
}

func (c *policyCountingStore) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lists, c.listETags = 0, 0
	c.gets, c.puts = map[string]int{}, map[string]int{}
}

// waitForPolicy polls cond until it holds or ten seconds pass.
func waitForPolicy(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// runDoorKeyResignOnce runs StartDoorKeyResign until done reports its first
// pass finished, then cancels it and waits for it to return.
func runDoorKeyResignOnce(t *testing.T, srv *Server, done func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan struct{})
	// Registered before the wait, so a failed wait still stops the worker.
	t.Cleanup(func() {
		cancel()
		select {
		case <-returned:
		case <-time.After(10 * time.Second):
			t.Error("StartDoorKeyResign did not return after its context was cancelled")
		}
	})
	go func() {
		defer close(returned)
		srv.StartDoorKeyResign(ctx)
	}()
	waitForPolicy(t, "the first re-sign pass", done)
	cancel()
	select {
	case <-returned:
	case <-time.After(10 * time.Second):
		t.Fatal("StartDoorKeyResign did not return after its context was cancelled")
	}
}

func TestResignRefreshesSignedAtAndKeepsTheRevision(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-resign-refresh")
	p := apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 3,
		SignedAt: time.Now().UTC().Add(-50 * time.Hour).Truncate(time.Second), EgressAllow: []string{"10.0.5.20"}, DefaultSize: "small"}
	recordPolicyAt(t, fx, p)

	before := time.Now()
	fx.srv.resignAppPolicies(context.Background())
	after := time.Now()

	wire := fx.bytesAt(t, "shop")
	got, err := apppolicy.VerifyKey(fx.pub, wire, time.Now().Add(71*time.Hour), fx.sqid, "shop")
	if err != nil {
		t.Fatalf("the re-signed object at now+71h: %v", err)
	}
	if got.SignedAt.Before(before) || got.SignedAt.After(after) {
		t.Fatalf("signed_at %s, want within [%s, %s]", got.SignedAt, before, after)
	}
	want := p
	want.SignedAt = got.SignedAt
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("re-signed %+v, want %+v", got, want)
	}
	_, _, etag := fx.stored(t, "shop")
	if row := fx.row(t, "shop"); row.Revision != 3 || !bytes.Equal(row.Wire, wire) || row.SyncedETag != etag || row.Pending {
		t.Fatalf("row %+v, want revision 3 with the stored bytes, synced", row)
	}
}

func TestResignRevivesAnExpiredRecord(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-resign-expired")
	p := apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 2,
		SignedAt: time.Now().UTC().Add(-80 * time.Hour), EgressAllow: []string{"10.0.5.20"}}
	wire, _ := recordPolicyAt(t, fx, p)
	if _, err := apppolicy.Verify(fx.pub, wire, time.Now()); !errors.Is(err, apppolicy.ErrExpired) {
		t.Fatalf("the record is not expired: %v", err)
	}
	fx.srv.resignAppPolicies(context.Background())
	got, err := apppolicy.VerifyKey(fx.pub, fx.bytesAt(t, "shop"), time.Now(), fx.sqid, "shop")
	if err != nil || got.Revision != 2 || !slices.Equal(got.EgressAllow, []string{"10.0.5.20"}) {
		t.Fatalf("after the pass %+v %v", got, err)
	}
}

func TestResignPublishesOnlyTheRecordedContent(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-resign-recorded")
	fx.addApps(t, "shop-c", "shop-d", "shop-e")
	now := time.Now().UTC()
	pol := func(app string, rev uint64, allow []string, size string) apppolicy.Policy {
		return apppolicy.Policy{V: 1, Account: fx.sqid, App: app, Revision: rev, SignedAt: now, EgressAllow: allow, DefaultSize: size}
	}
	granting := []string{"10.0.5.20"}

	// a: unverifiable bytes, nothing recorded.
	putAtKey(t, fx.rel, fx.sqid, "shop", []byte(`{`))
	// b: revision 4 recorded with no allow, a replayed revision 1 granting at the key.
	recordPolicyAt(t, fx, pol("shop-b", 4, nil, "small"))
	putAtKey(t, fx.rel, fx.sqid, "shop-b", signPolicy(t, fx.consoleFixture, pol("shop-b", 1, granting, "")))
	// c: revision 2 recorded, unverifiable bytes at the key.
	recordPolicyAt(t, fx, pol("shop-c", 2, nil, "large"))
	putAtKey(t, fx.rel, fx.sqid, "shop-c", []byte(`{`))
	// d: revision 2 recorded, a revision 6 record at the key.
	recordPolicyAt(t, fx, pol("shop-d", 2, granting, ""))
	putAtKey(t, fx.rel, fx.sqid, "shop-d", signPolicy(t, fx.consoleFixture, pol("shop-d", 6, nil, "xlarge")))
	// e: revision 5 recorded with an empty allow, another revision 5 granting at the key.
	recordPolicyAt(t, fx, pol("shop-e", 5, []string{}, "small"))
	putAtKey(t, fx.rel, fx.sqid, "shop-e", signPolicy(t, fx.consoleFixture, pol("shop-e", 5, granting, "small")))

	fx.srv.resignAppPolicies(context.Background())

	if got := fx.bytesAt(t, "shop"); string(got) != `{` {
		t.Fatalf("a: the unverifiable object was rewritten: %q", got)
	}
	fx.logs.has(t, "console: app policy bab/shop: not re-signing an object that does not verify; an operator write repairs it")
	check := func(app string, rev uint64, allow []string, size string) {
		t.Helper()
		wire := fx.bytesAt(t, app)
		got, err := apppolicy.VerifyKey(fx.pub, wire, time.Now(), fx.sqid, app)
		if err != nil {
			t.Fatalf("%s: %v", app, err)
		}
		if got.Revision != rev || len(got.EgressAllow) != len(allow) || !slices.Equal(got.EgressAllow, allow) || got.DefaultSize != size {
			t.Fatalf("%s: stored %+v, want revision %d allow %v size %q", app, got, rev, allow, size)
		}
		row := fx.row(t, app)
		if row.Revision != rev || !bytes.Equal(row.Wire, wire) || row.Pending {
			t.Fatalf("%s: row %+v, want revision %d with the stored bytes", app, row, rev)
		}
	}
	check("shop-b", 4, nil, "small")
	fx.logs.has(t, "console: app policy bab/shop-b: the bucket held revision 1, not the recorded 4; publishing the recorded one")
	check("shop-c", 2, nil, "large")
	fx.logs.has(t, "console: app policy bab/shop-c: the bucket held revision 0, not the recorded 2; publishing the recorded one")
	check("shop-d", 6, nil, "xlarge")
	check("shop-e", 5, nil, "small")
	fx.logs.has(t, "console: app policy bab/shop-e: the bucket held revision 5, not the recorded 5; publishing the recorded one")
}

func TestResignFinishesAnInterruptedPublication(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-resign-interrupted")
	allow := apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 1, SignedAt: time.Now().UTC(), EgressAllow: []string{"10.0.5.20"}}
	recordPolicyAt(t, fx, allow)
	// A crash between RecordAppPolicyContext and the write.
	revoke := allow
	revoke.Revision, revoke.EgressAllow = 2, nil
	if err := fx.st.RecordAppPolicyContext(context.Background(), OpsAccountID, "shop", 2, signPolicy(t, fx.consoleFixture, revoke)); err != nil {
		t.Fatal(err)
	}

	runDoorKeyResignOnce(t, fx.srv, func() bool { return !fx.row(t, "shop").Pending })

	stored, wire, _ := fx.stored(t, "shop")
	if stored.Revision != 2 || len(stored.EgressAllow) != 0 {
		t.Fatalf("stored %+v, want the recorded revocation at revision 2", stored)
	}
	if row := fx.row(t, "shop"); !bytes.Equal(row.Wire, wire) {
		t.Fatalf("row %+v does not hold the stored bytes", row)
	}
	fx.logs.has(t, "console: app policy bab/shop: the bucket held revision 1, not the recorded 2; publishing the recorded one")
}

func TestResignNeverRecreatesAPurgedPolicy(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-resign-purged")
	recordPolicyAt(t, fx, apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 1,
		SignedAt: time.Now().UTC(), EgressAllow: []string{"10.0.5.20"}})
	key := apppolicy.Key(fx.sqid, "shop")
	hs := &appPolicyHookStore{Store: fx.rel, key: key}
	hs.hook = func(ctx context.Context, n int, body []byte, ifMatch string) (bool, string, error) {
		// The purge, between the pass's read and its write.
		if err := fx.rel.Delete(ctx, key); err != nil {
			t.Error(err)
		}
		return false, "", nil
	}
	fx.srv.cfg.Releases = hs

	fx.srv.resignAppPolicies(context.Background())

	if hs.putCount() != 1 {
		t.Fatalf("%d Puts of the key, want 1", hs.putCount())
	}
	fx.noObject(t, "shop")
	fx.logs.has(t, "console: app policy bab/shop: the object changed since it was read; not re-signing it in this pass")
}

func TestStartDoorKeyResignAlsoResignsPolicies(t *testing.T) {
	t.Parallel()
	t.Run("with a signing key", func(t *testing.T) {
		t.Parallel()
		fx := newPolicyFx(t, "code-resign-loop")
		signed := time.Now().UTC().Add(-50 * time.Hour).Truncate(time.Second)
		recordPolicyAt(t, fx, apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 1, SignedAt: signed, DefaultSize: "small"})
		runDoorKeyResignOnce(t, fx.srv, func() bool {
			p, _, _, err := apppolicy.GetForUpdate(context.Background(), fx.rel, fx.pub, fx.sqid, "shop")
			return err == nil && p.SignedAt.After(signed)
		})
	})
	t.Run("without a signing key", func(t *testing.T) {
		t.Parallel()
		fx := newPolicyFxFrom(t, newConsoleFixtureKeyed(t, false), "code-resign-loop-nokey")
		wire := signPolicy(t, fx.consoleFixture, apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 1,
			SignedAt: time.Now().UTC().Add(-50 * time.Hour), DefaultSize: "small"})
		putAtKey(t, fx.rel, fx.sqid, "shop", wire)
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			fx.srv.StartDoorKeyResign(context.Background())
		}()
		select {
		case <-returned:
		case <-time.After(10 * time.Second):
			t.Fatal("StartDoorKeyResign without a signing key did not return")
		}
		if got := fx.bytesAt(t, "shop"); !bytes.Equal(got, wire) {
			t.Fatal("the object changed on a console with no signing key")
		}
	})
}

// Astra plan R3-1.
func TestResignStopsWhenTheHoldingIsLost(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-resign-lost")
	f := fx.leased()
	fx.addApps(t, "shop-c")
	apps := []string{"shop", "shop-b", "shop-c"}
	before := map[string][]byte{}
	for _, app := range apps {
		recordPolicyAt(t, fx, apppolicy.Policy{V: 1, Account: fx.sqid, App: app, Revision: 1,
			SignedAt: time.Now().UTC().Add(-50 * time.Hour), DefaultSize: "small"})
		before[app] = fx.bytesAt(t, app)
	}
	cs := newPolicyCountingStore(fx.rel)
	var lostAt struct{ gets, puts int }
	first := true
	cs.afterPut = func(string) {
		if !first {
			return
		}
		first = false
		lastPolicyLease(t, f).set(errors.New("renewal lost"), time.Now().Add(10*time.Minute), nil)
		_, _, lostAt.gets, lostAt.puts = cs.counts()
	}
	fx.srv.cfg.Releases = cs

	fx.srv.resignAppPolicies(context.Background())

	resigned := 0
	for _, app := range apps {
		if !bytes.Equal(fx.bytesAt(t, app), before[app]) {
			resigned++
		}
	}
	if resigned != 1 {
		t.Fatalf("%d policies re-signed, want 1", resigned)
	}
	for _, app := range apps[1:] {
		if !bytes.Equal(fx.bytesAt(t, app), before[app]) {
			t.Fatalf("%s was re-signed after the holding was lost", app)
		}
	}
	if _, _, gets, puts := cs.counts(); gets != lostAt.gets || puts != lostAt.puts {
		t.Fatalf("after the holding was lost: %d Gets and %d Puts of the prefix, want %d and %d", gets, puts, lostAt.gets, lostAt.puts)
	}
	fx.logs.has(t, "console: app policies: stopped re-signing at bab/shop-b; the writer lease was lost")
}

// Astra plan R4-2. Fails if pending rows are left out of the candidates.
func TestResignPicksUpAFirstPublicationWhoseSyncMarkFailed(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-resign-pending")
	ctx := context.Background()
	fx.mustPut(t, "shop", `{"default_size":"small"}`, policyCreate)
	fx.srv.resignAppPolicies(ctx) // this holding's listing has run
	cs := newPolicyCountingStore(fx.rel)
	fx.srv.cfg.Releases = cs

	if _, err := fx.st.db.Exec(`CREATE TRIGGER test_sync_mark_fails BEFORE UPDATE OF synced_etag ON app_policy_revisions
WHEN NEW.synced_etag != '' BEGIN SELECT RAISE(ABORT, 'test: the sync mark fails'); END`); err != nil {
		t.Fatal(err)
	}
	fx.mustPut(t, "shop-b", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	first, _, _ := fx.stored(t, "shop-b")
	if first.Revision != 1 {
		t.Fatalf("stored %+v, want revision 1", first)
	}
	row := fx.row(t, "shop-b")
	if row.SyncedETag != "" || !row.Pending {
		t.Fatalf("row %+v, want pending with no sync mark", row)
	}
	rows, err := fx.st.AppPolicyRowsContext(ctx)
	if err != nil || !slices.ContainsFunc(rows, func(r AppPolicyRow) bool { return r.App == "shop-b" }) {
		t.Fatalf("AppPolicyRowsContext %+v %v, want shop-b listed", rows, err)
	}

	fx.srv.resignAppPolicies(ctx)
	second, _, _ := fx.stored(t, "shop-b")
	if !second.SignedAt.After(first.SignedAt) {
		t.Fatalf("signed_at %s did not move past %s", second.SignedAt, first.SignedAt)
	}
	if row := fx.row(t, "shop-b"); !row.Pending {
		t.Fatalf("row %+v, want still pending (its mark failed again)", row)
	}

	if _, err := fx.st.db.Exec(`DROP TRIGGER test_sync_mark_fails`); err != nil {
		t.Fatal(err)
	}
	fx.srv.resignAppPolicies(ctx)
	third, _, etag := fx.stored(t, "shop-b")
	if !third.SignedAt.After(second.SignedAt) || third.Revision != 1 {
		t.Fatalf("stored %+v, want revision 1 signed after %s", third, second.SignedAt)
	}
	if row := fx.row(t, "shop-b"); row.Pending || row.SyncedETag != etag {
		t.Fatalf("row %+v, want synced at %q", row, etag)
	}
	if lists, listETags, _, _ := cs.counts(); lists != 0 || listETags != 0 {
		t.Fatalf("%d listings and %d ETag listings of the prefix, want none", lists, listETags)
	}

	key := apppolicy.Key(fx.sqid, "shop-b")
	if err := fx.rel.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	cs.reset()
	fx.srv.resignAppPolicies(ctx)
	if _, puts := cs.keyCounts(key); puts != 0 {
		t.Fatalf("%d Puts of the deleted key", puts)
	}
	fx.noObject(t, "shop-b")
	if row := fx.row(t, "shop-b"); row.Pending || row.SyncedETag != "" {
		t.Fatalf("row %+v, want a confirmed absence", row)
	}
	cs.reset()
	fx.srv.resignAppPolicies(ctx)
	if gets, _ := cs.keyCounts(key); gets != 0 {
		t.Fatalf("%d Gets of the absent policy's key, want 0", gets)
	}
}

// Review fix round 1, finding 1: a listed policy with no row whose first
// read fails is still a candidate on the next pass, with no second listing.
func TestResignRetriesADiscoveredPolicyWithoutListingAgain(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-resign-discovered")
	fx.leased()
	cs := newPolicyCountingStore(fx.rel)
	fx.srv.cfg.Releases = cs
	fx.mustPut(t, "shop", `{"default_size":"small"}`, policyCreate) // the holding
	// A policy this console has no row for, as another console's.
	signed := time.Now().UTC().Add(-50 * time.Hour).Truncate(time.Second)
	putAtKey(t, fx.rel, fx.sqid, "shop-b", signPolicy(t, fx.consoleFixture, apppolicy.Policy{V: 1, Account: fx.sqid,
		App: "shop-b", Revision: 3, SignedAt: signed, EgressAllow: []string{"10.0.5.20"}}))
	key := apppolicy.Key(fx.sqid, "shop-b")
	var failed bool
	cs.mu.Lock()
	cs.failGet = func(k string) error {
		if k == key && !failed {
			failed = true
			return errors.New("test: the read failed")
		}
		return nil
	}
	cs.mu.Unlock()
	cs.reset()
	ctx := context.Background()

	fx.srv.resignAppPolicies(ctx)
	if !failed {
		t.Fatal("the pass did not read the listed policy")
	}
	if row := fx.row(t, "shop-b"); row.Revision != 0 {
		t.Fatalf("row %+v after a failed read", row)
	}
	fx.logs.has(t, "console: app policy bab/shop-b: re-sign: ")

	fx.srv.resignAppPolicies(ctx)
	got, err := apppolicy.VerifyKey(fx.pub, fx.bytesAt(t, "shop-b"), time.Now(), fx.sqid, "shop-b")
	if err != nil || got.Revision != 3 || !got.SignedAt.After(signed) || !slices.Equal(got.EgressAllow, []string{"10.0.5.20"}) {
		t.Fatalf("after the next pass %+v %v, want revision 3 re-signed", got, err)
	}
	_, _, etag := fx.stored(t, "shop-b")
	if row := fx.row(t, "shop-b"); row.Revision != 3 || row.SyncedETag != etag || row.Pending {
		t.Fatalf("row %+v, want revision 3 synced", row)
	}
	if lists, _, _, _ := cs.counts(); lists != 1 {
		t.Fatalf("%d listings over the two passes, want 1", lists)
	}

	// Processed: the row carries it, and nothing is listed again.
	fx.srv.resignAppPolicies(ctx)
	if lists, _, _, _ := cs.counts(); lists != 1 {
		t.Fatalf("%d listings over three passes, want 1", lists)
	}
	fx.srv.policyStateMu.Lock()
	left := len(fx.srv.policyDiscovered)
	fx.srv.policyStateMu.Unlock()
	if left != 0 {
		t.Fatalf("%d discovered policies still held after they were processed", left)
	}
}

func TestResignWithNoPoliciesTakesNoLease(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-resign-none")
	f := fx.leased()
	cs := newPolicyCountingStore(fx.rel)
	fx.srv.cfg.Releases = cs
	fx.srv.resignAppPolicies(context.Background())
	if lists, _, _, _ := cs.counts(); lists != 1 {
		t.Fatalf("%d listings, want 1", lists)
	}
	if n := f.callCount(); n != 0 {
		t.Fatalf("%d leaser calls, want 0", n)
	}
}

// The §3a console budget for the re-sign, pinned (ruling 11). Fails on any
// increase.
func TestPolicyResignKeepsTheRequestBudget(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-resign-budget")
	f := fx.leased()
	fx.addApps(t, "shop-c")
	cs := newPolicyCountingStore(fx.rel)
	fx.srv.cfg.Releases = cs
	for _, app := range []string{"shop", "shop-b", "shop-c"} {
		fx.mustPut(t, app, `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	}
	ctx := context.Background()
	fx.srv.resignAppPolicies(ctx) // the start pass
	cs.reset()

	// One day: two passes.
	fx.srv.resignAppPolicies(ctx)
	fx.srv.resignAppPolicies(ctx)
	if lists, listETags, gets, _ := cs.counts(); lists != 0 || listETags != 0 || gets != 6 {
		t.Fatalf("a day of re-signing: %d List, %d ListETags, %d Get under the prefix; want 0, 0, 6", lists, listETags, gets)
	}

	// A new holding lists once.
	lastPolicyLease(t, f).set(errors.New("renewal lost"), time.Now().Add(10*time.Minute), nil)
	cs.reset()
	fx.srv.resignAppPolicies(ctx)
	if lists, listETags, _, _ := cs.counts(); lists != 1 || listETags != 0 {
		t.Fatalf("the first pass of a new holding: %d List, %d ListETags; want 1, 0", lists, listETags)
	}
	if n := f.callCount(); n != 2 {
		t.Fatalf("%d leaser calls, want 2", n)
	}
}

// PF-8 (final review finding 4): the console's listings for app policies fit
// §3a's allowance of 48 LISTs a day per console, on the writer and on every
// other console, counted through the real re-sign pass. The console's other
// lister is plan 2's egress report: it runs only on the writer (plan 2 Task
// 10, egressReportDue) and at most once per change-index backstop, so on the
// writer it may take every one of the 48. The re-sign must then take none
// there on a steady day; it lists on every pass only where it holds no
// lease, where the report does not run. Stated limit: a holding's first day
// (a console start or a takeover) lists up to once per pass, as plan 2's
// report also runs a first pass in a new holding; §3a budgets steady state.
// Fails if the re-sign lists on a steady writer's day, or more than once a
// pass anywhere.
func TestPolicyConsoleListingsFitTheDailyAllowance(t *testing.T) {
	t.Parallel()
	const allowance = 48 // §3a: LISTs per console per day
	reportMax := int(24 * time.Hour / release.ChangeIndexBackstop)
	passesPerDay := int(24 * time.Hour / doorKeyResignEvery)
	if reportMax > allowance || passesPerDay > allowance {
		t.Fatalf("report %d a day, re-sign passes %d a day: either alone exceeds the %d allowance", reportMax, passesPerDay, allowance)
	}
	ctx := context.Background()
	day := func(fx *policyFx, cs *policyCountingStore) (lists, gets int) {
		cs.reset()
		for range passesPerDay {
			fx.srv.resignAppPolicies(ctx)
		}
		l, le, g, _ := cs.counts()
		return l + le, g
	}
	setup := func(t *testing.T, code string) (*policyFx, *fakePolicyLeaser, *policyCountingStore) {
		fx := newPolicyFx(t, code)
		f := fx.leased()
		fx.addApps(t, "shop-c")
		cs := newPolicyCountingStore(fx.rel)
		fx.srv.cfg.Releases = cs
		for _, app := range []string{"shop", "shop-b", "shop-c"} {
			fx.mustPut(t, app, `{"egress_allow":["10.0.5.20"]}`, policyCreate)
		}
		// The holding the writes took ends: the next pass starts a new one,
		// as after a console start or a takeover.
		lastPolicyLease(t, f).set(errors.New("renewal lost"), time.Now().Add(10*time.Minute), nil)
		return fx, f, cs
	}

	t.Run("the writer", func(t *testing.T) {
		t.Parallel()
		fx, f, cs := setup(t, "code-policy-lists-writer")
		if lists, _ := day(fx, cs); lists > passesPerDay {
			t.Fatalf("the holding's first day: %d listings, want at most one a pass (%d)", lists, passesPerDay)
		}
		for d := 2; d <= 3; d++ {
			lists, gets := day(fx, cs)
			if lists+reportMax > allowance {
				t.Fatalf("day %d: %d re-sign listings plus the report's %d exceed %d", d, lists, reportMax, allowance)
			}
			if gets != 3*passesPerDay {
				t.Fatalf("day %d: %d Gets, want %d (one per live policy per pass)", d, gets, 3*passesPerDay)
			}
		}
		if n := f.callCount(); n != 2 {
			t.Fatalf("%d leaser calls, want 2 (the writes' holding and one more)", n)
		}
	})

	t.Run("a console that is not the writer", func(t *testing.T) {
		t.Parallel()
		fx, f, cs := setup(t, "code-policy-lists-other")
		f.mu.Lock()
		f.err = errors.New("acquire lease: held by console-b:4242")
		f.mu.Unlock()
		for d := 1; d <= 3; d++ {
			lists, gets := day(fx, cs)
			// The report does not run here: the re-sign's listings are the
			// console's only ones.
			if lists > passesPerDay || lists > allowance {
				t.Fatalf("day %d: %d listings, want at most one a pass (%d)", d, lists, passesPerDay)
			}
			if gets != 0 {
				t.Fatalf("day %d: %d Gets, want none without the lease", d, gets)
			}
		}
		fx.logs.has(t, "console: app policies: not re-signing; ")
	})
}
