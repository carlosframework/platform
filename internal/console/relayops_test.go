package console

// The relay's write side (relay spec §5). What is pinned here, in the order
// it would hurt if lost: an enable delivers a key AND publishes authority, or
// it does neither; the aggregate is rebuilt from records with the etag read
// FIRST, so a disable landing mid-listing fails the write instead of undoing
// itself; the reconcile converges an interrupted enable, a stale config write
// that outlived a disable, and an aggregate naming an app whose record is
// gone; and one console at a time holds the writer lease, with the loser
// stopping rather than writing.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/relay"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/release/requestwitness"
	"github.com/carlosframework/platform/internal/s3meter"
)

// relayFixture is storeFixture (an account, the app titogo, a member's token)
// plus everything the relay needs: one armed region, a sealing key whose
// private half only the test holds, and a staged master in this console's own
// environment. It leaves the server HOLDING the writer lease, because every
// operation refuses without it and no test here is about that refusal.
//
// The private key comes back so a test can open the envelope the console
// delivered and prove it is the value the record implies — the console cannot
// do that, by design, so the assertion belongs on this side.
func relayFixture(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx, _ := storeFixture(t, code)
	return fx, armRelay(t, fx)
}

// armRelay gives any console fixture a relay: one armed region, a sealing key
// whose private half comes back to the caller, a staged master, and the
// writer lease held.
func armRelay(t *testing.T, fx *consoleFixture) string {
	t.Helper()
	pub, priv, _ := sealedFor(t, "irrelevant")
	fx.srv.cfg.SecretsPub = pub
	fx.srv.cfg.RelayRegions = []string{"eu-west-1"}
	fx.srv.cfg.PlatformDomain = "oncarlos.com"
	t.Setenv(relayMastersEnv("eu-west-1"), "k1:"+relayTestMaster(1))
	if err := fx.srv.relayAcquire(context.Background()); err != nil {
		t.Fatalf("acquire the writer lease: %v", err)
	}
	return priv
}

// relayTestMaster is a deterministic 32-byte master, base64 as the console
// variable carries it.
func relayTestMaster(seed byte) string {
	b := make([]byte, relay.MasterKeyLen)
	for i := range b {
		b[i] = seed*31 + byte(i)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// account is the fixture's account as the operations take it.
func (fx *consoleFixture) account(t *testing.T) *Account {
	t.Helper()
	a, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatalf("account %s: %v", fx.sqid, err)
	}
	return a
}

// relayRecord reads the app's record straight out of the bucket.
func relayRecord(t *testing.T, fx *consoleFixture, app string) *relay.Record {
	t.Helper()
	rec, _, err := relay.GetRecord(context.Background(), fx.rel, fx.sqid, app)
	if err != nil {
		t.Fatalf("read relay record: %v", err)
	}
	return rec
}

// relayAuthority reads the published authority record, an empty one when
// nothing has been published.
func relayAuthority(t *testing.T, fx *consoleFixture) *relay.Authority {
	t.Helper()
	a, _, err := relay.ReadAuthority(context.Background(), fx.rel)
	if err != nil {
		t.Fatalf("read authority: %v", err)
	}
	if a == nil {
		return &relay.Authority{}
	}
	return a
}

// TestRelayEnableWritesRecordConfigAndAggregate is the whole happy path: the
// record lands finished, the app's config carries a SEALED CARLOS_RELAY whose
// plaintext is the value the record implies, and the authority every relay
// box reads names the app at that incarnation.
func TestRelayEnableWritesRecordConfigAndAggregate(t *testing.T) {
	fx, priv := relayFixture(t, "code-relay-enable")
	ctx := context.Background()

	rec, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Enabled || rec.Phase != relayPhaseDone || rec.Op != 1 || len(rec.Incarnation) != 16 {
		t.Fatalf("record = %+v", rec)
	}
	if got := relayRecord(t, fx, "titogo"); got == nil || got.Phase != relayPhaseDone || got.Incarnation != rec.Incarnation {
		t.Fatalf("stored record = %+v, want the returned one finished", got)
	}

	v, ok := appVars(t, fx, "titogo")[relayVar]
	if !ok || v.Kind != "secret" || v.Envelope == "" {
		t.Fatalf("%s = %+v, want a sealed secret", relayVar, v)
	}
	entries, err := relay.ParseConfig(openSecret(t, priv, v))
	if err != nil {
		t.Fatalf("delivered value: %v", err)
	}
	if len(entries) != 1 || entries[0].Region != "eu-west-1" {
		t.Fatalf("entries = %+v, want one for the armed region", entries)
	}
	wantURLs := []string{
		"stun:relay.eu-west-1.oncarlos.com:3478",
		"turn:relay.eu-west-1.oncarlos.com:3478?transport=udp",
		"turn:relay.eu-west-1.oncarlos.com:3478?transport=tcp",
	}
	if strings.Join(entries[0].URLs, ",") != strings.Join(wantURLs, ",") {
		t.Fatalf("urls = %v, want %v", entries[0].URLs, wantURLs)
	}
	wantSuffix := relay.Suffix(fx.sqid, "titogo", rec.Incarnation, "k1")
	if entries[0].UsernameSuffix != wantSuffix || rec.IssuedSuffixes["eu-west-1"] != wantSuffix {
		t.Fatalf("suffix = %q / recorded %q, want %q", entries[0].UsernameSuffix, rec.IssuedSuffixes["eu-west-1"], wantSuffix)
	}

	a := relayAuthority(t, fx)
	x, ok := a.Lookup(fx.sqid, "titogo")
	if !ok || x.Incarnation != rec.Incarnation || strings.Join(x.Regions, ",") != "eu-west-1" {
		t.Fatalf("aggregate = %+v", a)
	}
}

// TestRelayRepeatEnableKeepsIncarnationAndWritesNoConfig: enabling an app
// that is already enabled with the same regions and nothing owed writes
// NOTHING — no op bump, no new envelope, no generation touch. A member who
// re-runs the command must not re-key their own app.
func TestRelayRepeatEnableKeepsIncarnationAndWritesNoConfig(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-repeat")
	ctx := context.Background()

	first, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	before := appVars(t, fx, "titogo")[relayVar]
	_, genBefore, err := fx.rel.Get(ctx, appconfig.GenKey(fx.sqid, "titogo"))
	if err != nil {
		t.Fatal(err)
	}

	second, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", []string{"eu-west-1"}, "alice@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if second.Incarnation != first.Incarnation || second.Op != first.Op {
		t.Fatalf("second enable = %+v, want the same incarnation and op as %+v", second, first)
	}
	if after := appVars(t, fx, "titogo")[relayVar]; after.Envelope != before.Envelope {
		t.Fatal("a repeat enable re-sealed the value — the app would re-key for nothing")
	}
	_, genAfter, err := fx.rel.Get(ctx, appconfig.GenKey(fx.sqid, "titogo"))
	if err != nil {
		t.Fatal(err)
	}
	if genAfter != genBefore {
		t.Fatalf("config generation moved (%q -> %q) with no config write", genBefore, genAfter)
	}
}

// TestRelayDisableThenEnableIsANewIncarnation: a disable takes the app out of
// authority and takes the variable out of its config; the enable after it
// draws a NEW incarnation, so a credential minted before the disable can
// never be mistaken for a live one.
func TestRelayDisableThenEnableIsANewIncarnation(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-cycle")
	ctx := context.Background()
	acct := fx.account(t)

	first, err := fx.srv.relayEnable(ctx, acct, "titogo", nil, "alice@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	off, err := fx.srv.relayDisable(ctx, acct, "titogo", "alice@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if off.Enabled || off.Phase != relayPhaseDone || off.Op != first.Op+1 {
		t.Fatalf("disabled record = %+v", off)
	}
	if _, ok := appVars(t, fx, "titogo")[relayVar]; ok {
		t.Fatalf("%s survived the disable", relayVar)
	}
	if _, ok := relayAuthority(t, fx).Lookup(fx.sqid, "titogo"); ok {
		t.Fatal("the aggregate still names a disabled app")
	}

	again, err := fx.srv.relayEnable(ctx, acct, "titogo", nil, "alice@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if again.Incarnation == first.Incarnation {
		t.Fatalf("re-enable kept incarnation %s — a pre-disable key would still verify", again.Incarnation)
	}
	if again.Op != off.Op+1 {
		t.Fatalf("op = %d after a re-enable, want %d (the counter never rewinds)", again.Op, off.Op+1)
	}
	if x, ok := relayAuthority(t, fx).Lookup(fx.sqid, "titogo"); !ok || x.Incarnation != again.Incarnation {
		t.Fatalf("aggregate = %+v, want the new incarnation", x)
	}
}

// relayOpStore records the ORDER of the store calls one publish makes — the
// only way to prove the etag is read before the listing rather than after,
// which is the whole safety of spec §5's publish sequence.
type relayOpStore struct {
	release.Store
	mu  sync.Mutex
	ops []string
}

func (r *relayOpStore) note(op string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ops = append(r.ops, op)
}

func (r *relayOpStore) seq() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ops...)
}

func (r *relayOpStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	r.note("get " + key)
	return r.Store.Get(ctx, key)
}

func (r *relayOpStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	r.note("listdirs " + prefix)
	return r.Store.ListDirs(ctx, prefix)
}

func (r *relayOpStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	r.note("put " + key)
	return r.Store.Put(ctx, key, body, ifMatch)
}

// TestRelayPublishAggregateIsEtagFirst pins the sequence itself: the
// aggregate's etag is read BEFORE any record is listed, and a publish carrying
// an etag that has since moved fails with ErrCASConflict rather than
// overwriting whoever moved it. The retry then publishes the current truth.
func TestRelayPublishAggregateIsEtagFirst(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-etag")
	ctx := context.Background()
	acct := fx.account(t)
	// meet is a live app: the relay seals each app's key to the key its
	// own row chooses (sealKeyFor), and an app with no row has none.
	if _, err := fx.st.CreateAppIn(OpsAccountID, "meet", "alice@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}

	if _, err := fx.srv.relayEnable(ctx, acct, "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.relayEnable(ctx, acct, "meet", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}

	// The order, on a publish with nothing else going on.
	rec := &relayOpStore{Store: fx.rel}
	fx.srv.cfg.Releases = rec
	if err := fx.srv.relayPublishAggregate(ctx); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.Releases = rec.Store
	seq := rec.seq()
	getAt, listAt := -1, -1
	for i, op := range seq {
		if getAt < 0 && op == "get "+relay.AuthorityKey {
			getAt = i
		}
		if listAt < 0 && strings.HasPrefix(op, "listdirs apps/") {
			listAt = i
		}
	}
	if getAt < 0 || listAt < 0 || getAt > listAt {
		t.Fatalf("publish sequence = %v, want the aggregate's etag read before the listing", seq)
	}

	// A stale etag must lose. Take one, then move the aggregate underneath it
	// by disabling titogo's record directly and republishing.
	_, stale, err := fx.rel.Get(ctx, relay.AuthorityKey)
	if err != nil {
		t.Fatal(err)
	}
	off, offEtag, err := relay.GetRecord(ctx, fx.rel, fx.sqid, "titogo")
	if err != nil {
		t.Fatal(err)
	}
	off.Enabled = false
	if _, err := relay.PutRecord(ctx, fx.rel, fx.sqid, "titogo", off, offEtag); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.relayPublishAggregate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.relayPublishOnce(ctx, stale); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("publish with a stale etag = %v, want ErrCASConflict", err)
	}
	if err := fx.srv.relayPublishAggregate(ctx); err != nil {
		t.Fatal(err)
	}
	a := relayAuthority(t, fx)
	if _, ok := a.Lookup(fx.sqid, "titogo"); ok {
		t.Fatalf("aggregate = %+v, want the disabled app gone", a)
	}
	if _, ok := a.Lookup(fx.sqid, "meet"); !ok {
		t.Fatalf("aggregate = %+v, want the still-enabled app kept", a)
	}
}

// TestRelayReconcileFinishesInterruptedEnable: a console that wrote the
// record and died before the config write leaves an enabled record at phase
// `config`, no variable and no authority. The next holder's reconcile
// delivers both and marks it done — without the member running anything.
func TestRelayReconcileFinishesInterruptedEnable(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-resume")
	ctx := context.Background()
	inc := relay.NewIncarnation()
	if _, err := relay.PutRecord(ctx, fx.rel, fx.sqid, "titogo", &relay.Record{
		Enabled: true, Incarnation: inc, Regions: []string{"eu-west-1"},
		Op: 1, Phase: relayPhaseConfig, EnabledAt: time.Now().UTC(),
	}, ""); err != nil {
		t.Fatal(err)
	}

	if err := fx.srv.relayReconcile(ctx); err != nil {
		t.Fatal(err)
	}

	if v, ok := appVars(t, fx, "titogo")[relayVar]; !ok || v.Kind != "secret" {
		t.Fatalf("%s = %+v after the reconcile, want a delivered secret", relayVar, v)
	}
	if x, ok := relayAuthority(t, fx).Lookup(fx.sqid, "titogo"); !ok || x.Incarnation != inc {
		t.Fatal("the reconcile did not publish the interrupted enable")
	}
	if got := relayRecord(t, fx, "titogo"); got.Phase != relayPhaseDone {
		t.Fatalf("phase = %q after the reconcile, want done", got.Phase)
	}
}

// TestRelayReconcileUndoesStaleConfigAfterDisable: a config write that lands
// AFTER a disable — a losing writer's last act — is undone within one
// reconcile. This is the convergence spec §5 promises for the case the phase
// walk alone cannot cover, because the record is already finished.
func TestRelayReconcileUndoesStaleConfigAfterDisable(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-stale")
	ctx := context.Background()
	acct := fx.account(t)

	if _, err := fx.srv.relayEnable(ctx, acct, "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.relayDisable(ctx, acct, "titogo", "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	// The straggler write.
	if _, err := appconfig.Apply(ctx, fx.rel, fx.sqid, "titogo",
		map[string]appconfig.Var{relayVar: {Kind: "secret", Envelope: "stale-envelope"}}, nil); err != nil {
		t.Fatal(err)
	}
	// The removal's own generation touch fails (it is best effort, logged
	// and swallowed), so the serial is the only notice the app's boxes get
	// (final review P1-2): the removal is a completed mutation, published by
	// force with a serial bump though the aggregate is unchanged.
	_, _, serial := relayPublished(t, fx)
	genKey := release.AppPrefix(fx.sqid, "titogo") + "config-gen.json"
	touchFailed := false
	d := fx.rel.(*deletableStore)
	d.setGetHook(func(_ context.Context, key string) error {
		if key == genKey {
			touchFailed = true
			return errRelayInjected
		}
		return nil
	})
	t.Cleanup(func() { d.getHook.Store(nil) })

	if err := fx.srv.relayReconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if v, ok := appVars(t, fx, "titogo")[relayVar]; ok {
		t.Fatalf("%s = %+v, want it removed again", relayVar, v)
	}
	if !touchFailed {
		t.Fatal("the removal never touched the config generation, so nothing failed")
	}
	if _, _, after := relayPublished(t, fx); after == serial {
		t.Fatal("the removal moved no serial: with its generation touch failed, no box hears of it")
	}
	if got := relayRecord(t, fx, "titogo"); got.Enabled || got.Phase != relayPhaseDone {
		t.Fatalf("record = %+v, want disabled and done again", got)
	}
}

// TestRelayReconcileRepairsDeletionWithoutRecord: an app whose record is gone
// — deleted with the rest of its prefix by a walk that died before publishing
// — disappears from authority on the next unconditional rebuild. That is why
// the reconcile lists records rather than hunting for unfinished ones.
func TestRelayReconcileRepairsDeletionWithoutRecord(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-deleted")
	ctx := context.Background()
	body, err := json.Marshal(relay.Authority{
		Apps: []relay.AuthorityApp{{Account: fx.sqid, App: "gone",
			Incarnation: relay.NewIncarnation(), Regions: []string{"eu-west-1"}}},
		WrittenAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, relay.AuthorityKey, body, ""); err != nil {
		t.Fatal(err)
	}

	if err := fx.srv.relayReconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := relayAuthority(t, fx).Lookup(fx.sqid, "gone"); ok {
		t.Fatal("the aggregate still names an app with no record")
	}
}

// TestRelayPurgeRepublishesTheAggregate: permanently deleting an app takes it
// out of every relay's authority AT ONCE, not within five minutes. The
// deletion walk sweeps the record; publishing right after is what makes the
// app's credentials stop verifying while the operator is still watching.
func TestRelayPurgeRepublishesTheAggregate(t *testing.T) {
	// trashPageFixture's steps, with the relay enabled while kass is still
	// live: an app in the Trash has no seal key (sealKeyFor reads live
	// rows), so the enable comes first, as it would in life.
	fx := newConsoleFixture(t)
	c := newBrowser(t)
	signUp(t, fx, c, "code-trash")
	armRelay(t, fx)
	ctx := context.Background()

	if _, err := fx.srv.relayEnable(ctx, fx.account(t), "kass", nil, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if _, ok := relayAuthority(t, fx).Lookup(fx.sqid, "kass"); !ok {
		t.Fatal("the enable did not publish")
	}
	trashKass(t, fx, "paul@keymail.dev", time.Now())
	csrf := sessionToken(t, fx, c)

	status, _, body := postGated(t, fx, c, fx.u("/trash/delete"),
		url.Values{"csrf": {csrf}, "app": {"kass"}, "confirm": {"kass"}})
	if status != http.StatusSeeOther {
		t.Fatalf("purge = %d:\n%s", status, body)
	}
	if keys := appKeys(t, fx, "kass"); len(keys) != 0 {
		t.Fatalf("the bucket still holds %v", keys)
	}
	// No reconcile anywhere in this test: the purge itself republished.
	if _, ok := relayAuthority(t, fx).Lookup(fx.sqid, "kass"); ok {
		t.Fatal("a purged app still holds relay authority")
	}
}

// TestRelayEnableRefusesRouteWithoutDelivery: a TCP-address route this
// platform does not own, whose bundle has not opted into file delivery, could
// never pick up a rotated key — so it would block every future retirement
// forever. Enable refuses it BY NAME, and writes nothing on the way out.
func TestRelayEnableRefusesRouteWithoutDelivery(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-delivery")
	ctx := context.Background()
	fx.addRoute(t, registry.Route{Host: "x.titogo.oncarlos.com", App: "titogo",
		Kind: "service", Addr: "10.0.0.5:8080", Status: "ready"})

	_, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev")
	if !errors.Is(err, errRelayUndelivered) {
		t.Fatalf("enable over an undeliverable route = %v, want a refusal", err)
	}
	if !strings.Contains(err.Error(), "x.titogo.oncarlos.com") {
		t.Fatalf("error = %q, want the route named", err)
	}
	if rec := relayRecord(t, fx, "titogo"); rec != nil {
		t.Fatalf("a refused enable left a record: %+v", rec)
	}
	if _, ok := appVars(t, fx, "titogo")[relayVar]; ok {
		t.Fatal("a refused enable delivered a key")
	}

	// Opting the app in makes the same route deliverable.
	if err := appconfig.SetExecDelivery(ctx, fx.rel, fx.sqid, "titogo", appconfig.ExecDeliveryFile); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatalf("enable after opting into file delivery: %v", err)
	}
}

// TestRelayAdoptedRecordsTheIssuedIdentitiesAndRefusesAStranger: a member's
// ack stamps the identities issued AT THAT MOMENT against their own route, so
// an ack given before a later rotation cannot count for it — and a host that
// is not a route of this app is refused rather than appended, which is what
// keeps the record bounded.
//
// The route is a tcp-exec-file one because that is the only shape a member
// may acknowledge at all: anything the config sync restarts itself has its
// cutover observed (TestAPIRelayAdoptedRefusesARouteThePlatformRestarts).
func TestRelayAdoptedRecordsTheIssuedIdentitiesAndRefusesAStranger(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-adopted")
	ctx := context.Background()
	acct := fx.account(t)
	fx.addRoute(t, registry.Route{Host: "titogo.oncarlos.com", App: "titogo",
		Kind: "service", Status: "ready", Addr: "10.0.0.9:8080"})
	if err := appconfig.SetExecDelivery(ctx, fx.rel, fx.sqid, "titogo", appconfig.ExecDeliveryFile); err != nil {
		t.Fatal(err)
	}

	rec, err := fx.srv.relayEnable(ctx, acct, "titogo", nil, "alice@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.relayAdopted(ctx, acct, "titogo", "somewhere.else.example", "alice@keymail.dev"); !errors.Is(err, errRelayUnknownHost) {
		t.Fatalf("adopted for a host that is not a route = %v, want a refusal", err)
	}
	after, err := fx.srv.relayAdopted(ctx, acct, "titogo", "titogo.oncarlos.com", "alice@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Cutovers) != 1 || after.Cutovers[0].Host != "titogo.oncarlos.com" ||
		after.Cutovers[0].Suffixes["eu-west-1"] != rec.IssuedSuffixes["eu-west-1"] {
		t.Fatalf("cutovers = %+v, want one naming the issued identity", after.Cutovers)
	}
	// A second ack for the same route replaces the first rather than growing
	// the record.
	again, err := fx.srv.relayAdopted(ctx, acct, "titogo", "titogo.oncarlos.com", "alice@keymail.dev")
	if err != nil || len(again.Cutovers) != 1 {
		t.Fatalf("second ack = %+v (%v), want one cutover still", again.Cutovers, err)
	}
}

// TestRelayRotateRefusesUntilHeartbeatsCarryKid: rotation's whole safety is
// that the console will not issue from a master a live relay has not loaded.
// Until the region's heartbeat lists the new kid, rotate refuses and the
// issuer pointer does not move; once it does, every enabled app is re-issued
// under the new kid.
func TestRelayRotateRefusesUntilHeartbeatsCarryKid(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-rotate")
	ctx := context.Background()
	t.Setenv(relayMastersEnv("eu-west-1"), "k1:"+relayTestMaster(1)+",k2:"+relayTestMaster(2))

	before, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(before.IssuedSuffixes["eu-west-1"], ":k1") {
		t.Fatalf("issued %q, want the first staged master", before.IssuedSuffixes["eu-west-1"])
	}
	hb := relay.Heartbeat{Box: "box1", Region: "eu-west-1", ReadAt: time.Now(),
		Listeners: []string{"udp:3478"}, Kids: []string{"k1"}}
	if err := relay.WriteHeartbeat(ctx, fx.rel, hb); err != nil {
		t.Fatal(err)
	}

	if _, err := fx.srv.relayRotate(ctx, "eu-west-1"); err == nil ||
		!strings.Contains(err.Error(), "k2") || !strings.Contains(err.Error(), "box1") {
		t.Fatalf("rotate before the relay loaded the kid = %v, want a refusal naming the box and kid", err)
	}
	if issuers, _, err := fx.srv.relayIssuers(ctx); err != nil || issuers["eu-west-1"] != "" {
		t.Fatalf("issuer pointer = %v (%v) after a refused rotation, want it untouched", issuers, err)
	}

	hb.Kids = []string{"k1", "k2"}
	if err := relay.WriteHeartbeat(ctx, fx.rel, hb); err != nil {
		t.Fatal(err)
	}
	res, err := fx.srv.relayRotate(ctx, "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Kid != "k2" || res.Apps != 1 {
		t.Fatalf("rotate result = %+v, want kid k2 and one app re-issued", res)
	}
	// A SECOND rotate in the same window must refuse. The staged variable
	// still holds "k1,k2" — the old master stays there for the 28 hours before
	// it may be retired — and rotating "to the entry that is not the issuer"
	// would walk the pointer back onto the master about to be retired.
	if _, err := fx.srv.relayRotate(ctx, "eu-west-1"); err == nil ||
		!strings.Contains(err.Error(), "already the issuer") {
		t.Fatalf("re-rotate with nothing new staged = %v, want a refusal naming the last entry", err)
	}
	if issuers, _, err := fx.srv.relayIssuers(ctx); err != nil || issuers["eu-west-1"] != "k2" {
		t.Fatalf("issuer pointer = %v (%v) after a refused re-rotate, want it still on k2", issuers, err)
	}
	if d := time.Until(res.RetireNoEarlierThan); d < 27*time.Hour || d > 29*time.Hour {
		t.Fatalf("retire-no-earlier-than is %s away, want about 28h", d)
	}
	issuers, _, err := fx.srv.relayIssuers(ctx)
	if err != nil || issuers["eu-west-1"] != "k2" {
		t.Fatalf("issuer pointer = %v (%v), want k2", issuers, err)
	}
	after := relayRecord(t, fx, "titogo")
	if !strings.HasSuffix(after.IssuedSuffixes["eu-west-1"], ":k2") {
		t.Fatalf("issued %q after the rotation, want the new kid", after.IssuedSuffixes["eu-west-1"])
	}
	if after.Incarnation != before.Incarnation {
		t.Fatal("a rotation changed the incarnation — every live allocation would end")
	}
	if after.Op != before.Op+1 || after.Phase != relayPhaseDone {
		t.Fatalf("record = %+v, want one finished operation past %d", after, before.Op)
	}

	// Staging a THIRD master, with the pointer on the middle one, rotates
	// forward to it — the last entry, not merely a different one.
	t.Setenv(relayMastersEnv("eu-west-1"),
		"k1:"+relayTestMaster(1)+",k2:"+relayTestMaster(2)+",k3:"+relayTestMaster(3))
	hb.Kids = []string{"k1", "k2", "k3"}
	if err := relay.WriteHeartbeat(ctx, fx.rel, hb); err != nil {
		t.Fatal(err)
	}
	third, err := fx.srv.relayRotate(ctx, "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	if third.Kid != "k3" {
		t.Fatalf("rotate with k1,k2,k3 staged and the pointer on k2 = %q, want k3", third.Kid)
	}
	if !strings.HasSuffix(relayRecord(t, fx, "titogo").IssuedSuffixes["eu-west-1"], ":k3") {
		t.Fatal("the app was not re-issued under the newest kid")
	}
}

// TestRelayReconcileRepairsOverwrittenEnvelope: the bundle holding SOMETHING
// under CARLOS_RELAY is not the same fact as it holding what this console
// wrote. A straggler write from a superseded console, or a member setting the
// variable themselves, leaves suffixes that still agree and a value that does
// not — which is exactly what the record's issued digest catches.
func TestRelayReconcileRepairsOverwrittenEnvelope(t *testing.T) {
	fx, priv := relayFixture(t, "code-relay-envelope")
	ctx := context.Background()

	rec, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if rec.IssuedDigest == "" {
		t.Fatal("enable recorded no issued digest")
	}
	// Someone else's envelope, under the same name, with the record untouched.
	_, _, foreign := sealedFor(t, "not what the console issued")
	if _, err := appconfig.Apply(ctx, fx.rel, fx.sqid, "titogo",
		map[string]appconfig.Var{relayVar: {Kind: "secret", Envelope: foreign}}, nil); err != nil {
		t.Fatal(err)
	}

	if err := fx.srv.relayReconcile(ctx); err != nil {
		t.Fatal(err)
	}

	v := appVars(t, fx, "titogo")[relayVar]
	if v.Envelope == foreign {
		t.Fatal("the reconcile left an envelope this console did not write")
	}
	after := relayRecord(t, fx, "titogo")
	if after.IssuedDigest != relayEnvelopeDigest(v.Envelope) {
		t.Fatalf("record digest %q does not describe the bundle's envelope", after.IssuedDigest)
	}
	entries, err := relay.ParseConfig(openSecret(t, priv, v))
	if err != nil || len(entries) != 1 || entries[0].UsernameSuffix != after.IssuedSuffixes["eu-west-1"] {
		t.Fatalf("re-delivered value = %+v (%v), want the record's own identity", entries, err)
	}
}

// TestRelayWriterLeaseExcludesSecondHolder: two consoles over one bucket, one
// lease. The second is excluded until the first's minute lapses — and the
// first, once it has been taken over, fails its next renewal and drops the
// flag every relay write checks, which is what stops a superseded writer
// finishing a walk the new holder has already started.
func TestRelayWriterLeaseExcludesSecondHolder(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-lease")
	ctx := context.Background()

	other := newConsoleFixture(t)
	other.srv.cfg.Releases = fx.rel
	other.srv.cfg.RelayRegions = []string{"eu-west-1"}

	base := time.Now()
	first, second := base, base.Add(time.Second)
	fx.srv.relayNow = func() time.Time { return first }
	other.srv.relayNow = func() time.Time { return second }

	if err := fx.srv.relayAcquire(ctx); err != nil || !fx.srv.relayHold() {
		t.Fatalf("first acquire = %v, held = %v", err, fx.srv.relayHold())
	}
	err := other.srv.relayAcquire(ctx)
	if !errors.Is(err, errRelayNotHeld) {
		t.Fatalf("second acquire inside the TTL = %v, want a refusal", err)
	}
	if other.srv.relayHold() {
		t.Fatal("the second console thinks it holds the lease")
	}
	if err := other.srv.relayReconcile(ctx); !errors.Is(err, errRelayNotHeld) {
		t.Fatalf("reconcile without the lease = %v, want a refusal", err)
	}

	// Past the expiry, the lease is takeable.
	second = base.Add(relayLeaseTTL + time.Second)
	if err := other.srv.relayAcquire(ctx); err != nil || !other.srv.relayHold() {
		t.Fatalf("acquire after expiry = %v, held = %v", err, other.srv.relayHold())
	}

	// And the first console's next renewal fails, dropping its own flag.
	first = base.Add(relayLeaseTTL + 2*time.Second)
	if err := fx.srv.relayAcquire(ctx); err == nil {
		t.Fatal("the superseded console renewed a lease it does not hold")
	}
	if fx.srv.relayHold() {
		t.Fatal("the superseded console still believes it holds the lease")
	}
	if _, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev"); !errors.Is(err, errRelayNotHeld) {
		t.Fatalf("enable without the lease = %v, want a refusal", err)
	}
}

// ---- #336: the background reconcile writes control/relay.json only on
// change; every inline publication still writes ---------------------------

// relayRequests counts, from here on, the S3 requests the fixture's bucket
// would have been sent (release.DirStore.Requests).
func relayRequests(t *testing.T, fx *consoleFixture) *release.RequestCounter {
	t.Helper()
	ds, ok := fx.rel.(*deletableStore).Store.(*release.DirStore)
	if !ok {
		t.Fatalf("fixture: the bucket is a %T, want a DirStore", fx.rel.(*deletableStore).Store)
	}
	c := &release.RequestCounter{}
	ds.Requests = c
	t.Cleanup(func() { ds.Requests = nil })
	return c
}

// relayPublished is the published authority's apps and etag, and the
// serial's etag ("" while it is absent), read straight out of the bucket.
func relayPublished(t *testing.T, fx *consoleFixture) (apps []relay.AuthorityApp, etag, serial string) {
	t.Helper()
	a, etag, err := relay.ReadAuthority(context.Background(), fx.rel)
	if err != nil || a == nil {
		t.Fatalf("read authority = %v, %v", a, err)
	}
	_, serial, err = release.ReadSerial(context.Background(), fx.rel)
	if err != nil {
		t.Fatalf("read serial: %v", err)
	}
	return a.Apps, etag, serial
}

// relayEditRecord rewrites app's relay record straight in the bucket, as a
// walk this test is not running would have left it.
func relayEditRecord(t *testing.T, fx *consoleFixture, app string, edit func(r *relay.Record)) {
	t.Helper()
	ctx := context.Background()
	rec, etag, err := relay.GetRecord(ctx, fx.rel, fx.sqid, app)
	if err != nil {
		t.Fatal(err)
	}
	if rec == nil {
		rec = &relay.Record{}
	}
	edit(rec)
	if _, err := relay.PutRecord(ctx, fx.rel, fx.sqid, app, rec, etag); err != nil {
		t.Fatal(err)
	}
}

// A background publish whose built apps equal the published ones writes
// nothing: no aggregate, no serial bump, so the boxes polling the serial
// see nothing to do. Only the etag-first read is spent.
func TestRelayPublishIfUnchangedWritesNothing(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-unchanged")
	ctx := context.Background()
	if _, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	apps, etag, serial := relayPublished(t, fx)
	if len(apps) != 1 {
		t.Fatalf("published apps = %+v, want titogo", apps)
	}
	req := relayRequests(t, fx)
	// A later clock: only WrittenAt would differ, and it is not a change.
	fx.srv.relayNow = func() time.Time { return time.Now().Add(time.Hour) }

	wrote, err := fx.srv.relayPublishAggregateIf(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if wrote {
		t.Fatal("an unchanged aggregate was written")
	}
	if n := req.Get("PutObject", s3meter.ClassControl); n != 0 {
		t.Fatalf("PutObject control = %d, want 0 (no aggregate, no serial bump)", n)
	}
	if n := req.Get("GetObject", s3meter.ClassControl); n != 1 {
		t.Fatalf("GetObject control = %d, want 1 (the aggregate's etag, read first)", n)
	}
	nowApps, nowEtag, nowSerial := relayPublished(t, fx)
	if nowEtag != etag || nowSerial != serial || !reflect.DeepEqual(nowApps, apps) {
		t.Fatal("the aggregate or the serial moved with nothing to publish")
	}
}

// Every change to an owned environment's entry is a change: one aggregate
// write and one serial bump each, and a second background publish after it
// writes nothing.
func TestRelayPublishIfEnvironmentChanges(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		edit  func(r *relay.Record)
		check func(t *testing.T, apps []relay.AuthorityApp)
	}{
		{"environment added", func(r *relay.Record) {
			r.Environments["preview"] = &relay.EnvironmentIssue{Incarnation: relay.NewIncarnation()}
		}, func(t *testing.T, apps []relay.AuthorityApp) {
			if len(apps) != 3 || apps[1].Environment != "preview" || apps[2].Environment != "team" {
				t.Fatalf("apps = %+v, want titogo, team and preview", apps)
			}
		}},
		{"changed regions", func(r *relay.Record) {
			r.Regions = []string{"eu-west-1", "us-east-1"}
		}, func(t *testing.T, apps []relay.AuthorityApp) {
			for _, x := range apps {
				if !reflect.DeepEqual(x.Regions, []string{"eu-west-1", "us-east-1"}) {
					t.Fatalf("apps = %+v, want both regions on every entry", apps)
				}
			}
		}},
		{"environment reissued", func(r *relay.Record) {
			r.Environments["team"] = &relay.EnvironmentIssue{Incarnation: relay.NewIncarnation()}
		}, func(t *testing.T, apps []relay.AuthorityApp) {
			if len(apps) != 2 || apps[1].Environment != "team" {
				t.Fatalf("apps = %+v, want titogo and team", apps)
			}
		}},
		{"environment removed", func(r *relay.Record) {
			r.Environments = nil
		}, func(t *testing.T, apps []relay.AuthorityApp) {
			if len(apps) != 1 || apps[0].Environment != "" {
				t.Fatalf("apps = %+v, want titogo's own entry alone", apps)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, _ := relayFixture(t, "code-relay-env-"+strings.ReplaceAll(c.name, " ", "-"))
			if _, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
				t.Fatal(err)
			}
			relayEditRecord(t, fx, "titogo", func(r *relay.Record) {
				r.Environments = map[string]*relay.EnvironmentIssue{"team": {Incarnation: relay.NewIncarnation()}}
			})
			if _, err := fx.srv.relayPublishAggregateIf(ctx, true); err != nil {
				t.Fatal(err)
			}
			before, etag, serial := relayPublished(t, fx)
			if len(before) != 2 {
				t.Fatalf("published apps = %+v, want titogo and team", before)
			}

			relayEditRecord(t, fx, "titogo", c.edit)
			req := relayRequests(t, fx)
			wrote, err := fx.srv.relayPublishAggregateIf(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			if !wrote {
				t.Fatal("a changed aggregate was not written")
			}
			if n := req.Get("PutObject", s3meter.ClassControl); n != 2 {
				t.Fatalf("PutObject control = %d, want 2 (one aggregate, one serial bump)", n)
			}
			apps, nowEtag, nowSerial := relayPublished(t, fx)
			if nowEtag == etag || nowSerial == serial {
				t.Fatalf("aggregate moved %v, serial moved %v; want both", nowEtag != etag, nowSerial != serial)
			}
			c.check(t, apps)

			req.Reset()
			if wrote, err := fx.srv.relayPublishAggregateIf(ctx, false); err != nil || wrote {
				t.Fatalf("the publish after = %v, %v; want nothing written", wrote, err)
			}
			if n := req.Get("PutObject", s3meter.ClassControl); n != 0 {
				t.Fatalf("PutObject control after = %d, want 0", n)
			}
		})
	}
}

// The comparison is of sets: the same apps in another order, under another
// WrittenAt, are unchanged, so a background publish writes nothing.
// Environment is part of an entry's identity: an entry that differs only in
// it is a change.
func TestRelayPublishIfOrderInsensitive(t *testing.T) {
	inc := relay.NewIncarnation
	shop := relay.AuthorityApp{Account: "a1b2", App: "shop", Incarnation: inc(), Regions: []string{"eu-west-1"}}
	team := relay.AuthorityApp{Account: "a1b2", App: "shop", Incarnation: inc(), Regions: []string{"eu-west-1"}, Environment: "team"}
	cafe := relay.AuthorityApp{Account: "c3d4", App: "cafe", Incarnation: inc(), Regions: []string{"eu-west-1", "us-east-1"}}
	body := func(apps ...relay.AuthorityApp) []byte {
		b, err := json.Marshal(relay.Authority{Apps: apps, WrittenAt: time.Now().Add(-time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if !relayAuthorityUnchanged(body(cafe, team, shop), []relay.AuthorityApp{shop, team, cafe}) {
		t.Fatal("the same apps in another order read as changed")
	}
	if !relayAuthorityUnchanged(body(), nil) {
		t.Fatal("two empty aggregates read as changed")
	}
	moved := team
	moved.Environment = "preview"
	for name, cur := range map[string][]byte{
		"an absent aggregate":                 nil,
		"an unparseable aggregate":            []byte("{"),
		"an entry renamed to another env":     body(shop, moved, cafe),
		"an environment entry missing":        body(shop, cafe),
		"an entry with its regions reordered": body(shop, team, relay.AuthorityApp{Account: "c3d4", App: "cafe", Incarnation: cafe.Incarnation, Regions: []string{"us-east-1", "eu-west-1"}}),
	} {
		if relayAuthorityUnchanged(cur, []relay.AuthorityApp{shop, team, cafe}) {
			t.Errorf("%s read as unchanged", name)
		}
	}

	// And through the publish: two apps, one with an environment, then the
	// published body rewritten in reverse order.
	fx, _ := relayFixture(t, "code-relay-order")
	ctx := context.Background()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "meet", "alice@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"titogo", "meet"} {
		if _, err := fx.srv.relayEnable(ctx, fx.account(t), app, nil, "alice@keymail.dev"); err != nil {
			t.Fatal(err)
		}
	}
	relayEditRecord(t, fx, "titogo", func(r *relay.Record) {
		r.Environments = map[string]*relay.EnvironmentIssue{"team": {Incarnation: relay.NewIncarnation()}}
	})
	if _, err := fx.srv.relayPublishAggregateIf(ctx, true); err != nil {
		t.Fatal(err)
	}
	apps, published, _ := relayPublished(t, fx)
	if len(apps) != 3 {
		t.Fatalf("published apps = %+v, want meet, titogo and team", apps)
	}
	slices.Reverse(apps)
	if _, err := fx.rel.Put(ctx, relay.AuthorityKey, body(apps...), published); err != nil {
		t.Fatal(err)
	}
	_, etag, serial := relayPublished(t, fx)
	req := relayRequests(t, fx)
	if wrote, err := fx.srv.relayPublishAggregateIf(ctx, false); err != nil || wrote {
		t.Fatalf("publish over the reordered aggregate = %v, %v; want nothing written", wrote, err)
	}
	if n := req.Get("PutObject", s3meter.ClassControl); n != 0 {
		t.Fatalf("PutObject control = %d, want 0", n)
	}
	if _, nowEtag, nowSerial := relayPublished(t, fx); nowEtag != etag || nowSerial != serial {
		t.Fatal("the reordered aggregate was rewritten")
	}
}

// The environment hook (relayenv.go) publishes inline, so it writes and
// bumps even when the aggregate it builds is the one already published: a
// re-sealed environment identity keeps its incarnation, so the apps do not
// move, but the write is still the barrier (A4).
func TestRelayInlineEnvPublishIsForced(t *testing.T) {
	fx, _ := relayFixture(t, "code-relay-env-forced")
	ctx := context.Background()
	if _, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, fx.rel, fx.sqid, "titogo", "team", "alta",
		map[string]appconfig.Var{"TEAM_ONLY": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.relayEnvironmentHook(ctx, fx.sqid, "titogo"); err != nil {
		t.Fatal(err)
	}
	apps, etag, serial := relayPublished(t, fx)
	if len(apps) != 2 || apps[1].Environment != "team" {
		t.Fatalf("published apps = %+v, want titogo and team", apps)
	}
	// The case this test is about: a background publish has nothing to do.
	if wrote, err := fx.srv.relayPublishAggregateIf(ctx, false); err != nil || wrote {
		t.Fatalf("background publish = %v, %v; want nothing written", wrote, err)
	}

	// A straggler overwrites the environment's envelope: the hook re-seals
	// it at the same incarnation, then publishes.
	if _, err := appconfig.ApplyEnvironment(ctx, fx.rel, fx.sqid, "titogo", "team",
		map[string]appconfig.Var{relayVar: {Kind: "secret", Envelope: "stale-envelope"}}, nil); err != nil {
		t.Fatal(err)
	}
	req := relayRequests(t, fx)
	if err := fx.srv.relayEnvironmentHook(ctx, fx.sqid, "titogo"); err != nil {
		t.Fatal(err)
	}
	nowApps, nowEtag, nowSerial := relayPublished(t, fx)
	if !reflect.DeepEqual(nowApps, apps) {
		t.Fatalf("apps = %+v, want unchanged %+v", nowApps, apps)
	}
	if nowEtag == etag || nowSerial == serial {
		t.Fatalf("aggregate moved %v, serial moved %v; want an inline publish to write and bump", nowEtag != etag, nowSerial != serial)
	}
	if n := req.Get("PutObject", s3meter.ClassControl); n != 2 {
		t.Fatalf("PutObject control = %d, want 2 (the aggregate and the serial)", n)
	}
}

// The etag barrier survives: a publisher that read the aggregate's etag and
// every record, then stalled before its CAS while an inline disable landed,
// fails its write, and its retry publishes the truth (codex R2-1). An
// interrupted enable leaves titogo enabled but unpublished, so the stalled
// publisher's aggregate names it.
func TestRelayPublishStalledPublisherFails(t *testing.T) {
	ctx := context.Background()
	// stall arms fx.rel so that the next authority write first runs a
	// disable of titogo to completion; it returns the disable's error and
	// the authority write attempts and successes seen from then on.
	stall := func(t *testing.T, fx *consoleFixture) (disableErr *error, attempts, landed *int) {
		t.Helper()
		var err error
		var tried, ok int
		fired := false
		d := fx.rel.(*deletableStore)
		d.putHook = func(ctx context.Context, key string) {
			if key != relay.AuthorityKey {
				return
			}
			tried++
			if fired {
				return
			}
			fired = true
			_, err = fx.srv.relayDisable(ctx, fx.account(t), "titogo", "alice@keymail.dev")
		}
		d.afterPut = func(ctx context.Context, key string) {
			if key == relay.AuthorityKey {
				ok++
			}
		}
		t.Cleanup(func() { d.putHook, d.afterPut = nil, nil })
		return &err, &tried, &ok
	}
	setup := func(t *testing.T, code string) *consoleFixture {
		t.Helper()
		fx, _ := relayFixture(t, code)
		if _, err := fx.srv.relayPublishAggregateIf(ctx, true); err != nil {
			t.Fatal(err)
		}
		relayEditRecord(t, fx, "titogo", func(r *relay.Record) {
			*r = relay.Record{
				Enabled: true, Incarnation: relay.NewIncarnation(), Regions: []string{"eu-west-1"},
				Op: r.Op + 1, Phase: relayPhaseConfig, EnabledAt: time.Now().UTC(),
			}
		})
		return fx
	}
	settled := func(t *testing.T, fx *consoleFixture) {
		t.Helper()
		if _, ok := relayAuthority(t, fx).Lookup(fx.sqid, "titogo"); ok {
			t.Fatal("the stalled publisher's aggregate, naming the disabled app, won")
		}
		if got := relayRecord(t, fx, "titogo"); got.Enabled || got.Phase != relayPhaseDone {
			t.Fatalf("record = %+v, want disabled and done", got)
		}
	}

	t.Run("one attempt", func(t *testing.T) {
		fx := setup(t, "code-relay-stall-once")
		cur, etag, err := fx.rel.Get(ctx, relay.AuthorityKey)
		if err != nil {
			t.Fatal(err)
		}
		disableErr, attempts, landed := stall(t, fx)
		wrote, _, err := fx.srv.relayPublishOnceIf(ctx, etag, cur, false)
		if !errors.Is(err, release.ErrCASConflict) || wrote {
			t.Fatalf("the stalled publish = %v, %v; want ErrCASConflict", wrote, err)
		}
		if *disableErr != nil {
			t.Fatalf("the inline disable: %v", *disableErr)
		}
		if *attempts != 2 || *landed != 1 {
			t.Fatalf("authority writes = %d tried, %d landed; want the disable's to land and the stalled one to fail", *attempts, *landed)
		}
		settled(t, fx)
	})
	t.Run("background reconcile", func(t *testing.T) {
		fx := setup(t, "code-relay-stall-reconcile")
		disableErr, attempts, landed := stall(t, fx)
		if err := fx.srv.relayReconcile(ctx); err != nil {
			t.Fatal(err)
		}
		if *disableErr != nil {
			t.Fatalf("the inline disable: %v", *disableErr)
		}
		// The reconcile's first write stalls and fails; the disable's lands;
		// the reconcile's retry (it advanced titogo, so it must write)
		// lands with the truth.
		if *attempts != 3 || *landed != 2 {
			t.Fatalf("authority writes = %d tried, %d landed; want the stalled one to fail and both others to land", *attempts, *landed)
		}
		settled(t, fx)
	})
}

// ---- #336: the background reconcile runs only when an app moved (part 2
// §3.2), retrying an unsettled pass under release.RetryBackoff (§3.8) ------

// relayCountStore counts what the relay's background reconcile spends on an
// indexed deployment: change-index conditional reads (with their keys),
// plain reads, directory listings and authority writes. failGet, failPut and
// failIfChanged, when set, may fail a request on key before it reaches the
// bucket; afterPut runs after every write that landed, which is where a test
// lands an operation in the middle of a pass.
type relayCountStore struct {
	*listCountingStore
	root string // the bucket directory, for a writer the index never sees

	mu            sync.Mutex
	ifChanged     []string
	gets          int
	listDirs      int
	authPuts      int
	failGet       func(key string) error
	failPut       func(key string) error
	failIfChanged func(key string) error
	afterPut      func(key string)
}

// relaySpend is one window of relayCountStore's counters.
type relaySpend struct {
	ifChanged, gets, listDirs, authPuts int
}

// full is whether the window held a full reconcile: its record walk lists
// apps/.
func (sp relaySpend) full() bool { return sp.listDirs > 0 }

func (r *relayCountStore) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	r.mu.Lock()
	r.ifChanged = append(r.ifChanged, key)
	fail := r.failIfChanged
	r.mu.Unlock()
	if fail != nil {
		if err := fail(key); err != nil {
			return nil, "", false, err
		}
	}
	return r.listCountingStore.GetIfChanged(ctx, key, etag)
}

func (r *relayCountStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	r.mu.Lock()
	r.gets++
	fail := r.failGet
	r.mu.Unlock()
	if fail != nil {
		if err := fail(key); err != nil {
			return nil, "", err
		}
	}
	return r.listCountingStore.Get(ctx, key)
}

func (r *relayCountStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	r.mu.Lock()
	r.listDirs++
	r.mu.Unlock()
	return r.listCountingStore.ListDirs(ctx, prefix)
}

func (r *relayCountStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	r.mu.Lock()
	fail, after := r.failPut, r.afterPut
	r.mu.Unlock()
	if fail != nil {
		if err := fail(key); err != nil {
			return "", err
		}
	}
	etag, err := r.listCountingStore.Put(ctx, key, body, ifMatch)
	if err == nil && key == relay.AuthorityKey {
		r.mu.Lock()
		r.authPuts++
		r.mu.Unlock()
	}
	if err == nil && after != nil {
		after(key)
	}
	return etag, err
}

// take returns the counters since the last call and zeroes them.
func (r *relayCountStore) take() relaySpend {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := relaySpend{ifChanged: len(r.ifChanged), gets: r.gets, listDirs: r.listDirs, authPuts: r.authPuts}
	r.ifChanged, r.gets, r.listDirs, r.authPuts = nil, 0, 0, 0
	return out
}

// relayIndexedFixture is relayFixture on a deployment with the change index
// on, the server reading through a relayCountStore, and, when armed, the
// console's change watch over it (as cmd/console's SetChangeWatch). fx.rel
// stays the uncounted indexed store, so a test plants state through it
// without spending the counters; its writes still bump the index, as any
// writer's would.
func relayIndexedFixture(t *testing.T, code string, armed bool) (*consoleFixture, *relayCountStore) {
	t.Helper()
	fx, _ := relayFixture(t, code)
	root := fx.rel.(*deletableStore).root
	rc := &relayCountStore{listCountingStore: indexedDeployment(t, fx), root: root}
	fx.srv.cfg.Releases = rc
	if armed {
		fx.srv.SetChangeWatch(release.NewChangeWatch(rc))
	}
	return fx, rc
}

// relayPlantUnindexed writes app's relay record straight into the bucket's
// directory through a store with no change index: a write whose index bump
// failed, which no watch ever sees.
func relayPlantUnindexed(t *testing.T, fx *consoleFixture, rc *relayCountStore, app string, edit func(r *relay.Record)) {
	t.Helper()
	st := release.NewDirStore(rc.root)
	ctx := context.Background()
	rec, etag, err := relay.GetRecord(ctx, st, fx.sqid, app)
	if err != nil {
		t.Fatal(err)
	}
	if rec == nil {
		rec = &relay.Record{}
	}
	edit(rec)
	if _, err := relay.PutRecord(ctx, st, fx.sqid, app, rec, etag); err != nil {
		t.Fatal(err)
	}
}

// relayInterruptedEnable is an enable whose console died after writing the
// record: enabled at phase config, no variable, not in the aggregate.
func relayInterruptedEnable(r *relay.Record) {
	*r = relay.Record{
		Enabled: true, Incarnation: relay.NewIncarnation(), Regions: []string{"eu-west-1"},
		Op: r.Op + 1, Phase: relayPhaseConfig, EnabledAt: time.Now().UTC(),
	}
}

// relayInterruptedDisable is a disable whose console died after writing the
// record, at phase config.
func relayInterruptedDisable(r *relay.Record) {
	r.Enabled = false
	r.Op++
	r.Phase = relayPhaseConfig
	r.DisabledAt = time.Now().UTC()
	r.IssuedSuffixes = nil
	r.IssuedDigest = ""
}

// relayTicker drives fx's reconcile ticks on a test clock and reports what
// each spent.
type relayTicker struct {
	t     *testing.T
	fx    *consoleFixture
	rc    *relayCountStore
	clock time.Time
}

func newRelayTicker(t *testing.T, fx *consoleFixture, rc *relayCountStore) *relayTicker {
	// From now: the writer lease the fixture took is stamped on the real
	// clock, and a test that hands it over reads its expiry on this one.
	tk := &relayTicker{t: t, fx: fx, rc: rc, clock: time.Now().UTC()}
	fx.srv.relayNow = func() time.Time { return tk.clock }
	return tk
}

// tick advances the clock by d and runs one tick as StartRelay does, through
// the job registry, returning what it spent.
func (tk *relayTicker) tick(d time.Duration) relaySpend {
	tk.t.Helper()
	tk.clock = tk.clock.Add(d)
	tk.rc.take()
	if err := tk.fx.srv.jobs.Run(context.Background(), "StartRelay", tk.fx.srv.relayReconcileTick); err != nil {
		tk.t.Fatalf("relay tick: %v", err)
	}
	return tk.rc.take()
}

// want runs a tick one interval on and fails unless it was full as wanted.
func (tk *relayTicker) want(what string, full bool) relaySpend {
	tk.t.Helper()
	sp := tk.tick(relayReconcileInterval)
	if sp.full() != full {
		tk.t.Fatalf("%s: tick = %+v, want full %v", what, sp, full)
	}
	return sp
}

// relayFinishedDisable fails unless app's record is a finished disable and
// the published authority no longer names it.
func relayFinishedDisable(t *testing.T, fx *consoleFixture, app string) {
	t.Helper()
	if got := relayRecord(t, fx, app); got.Enabled || got.Phase != relayPhaseDone {
		t.Fatalf("record = %+v, want the disable finished", got)
	}
	if _, ok := relayAuthority(t, fx).Lookup(fx.sqid, app); ok {
		t.Fatalf("the disabled %s is still published", app)
	}
}

// Armed, with nothing moved since the last full pass, a tick costs one
// conditional GET of control/changes.json and nothing else: no listing, no
// record read, no write (part 3 §3.3's relay witness, at unit scale).
func TestRelayTickIdleCostsOneConditionalGet(t *testing.T) {
	fx, rc := relayIndexedFixture(t, "code-relay-idle", true)
	ctx := context.Background()
	if _, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	tk := newRelayTicker(t, fx, rc)
	tk.want("the first tick", true)
	counter := &release.RequestCounter{}
	rc.DirStore.Requests = counter
	t.Cleanup(func() { rc.DirStore.Requests = nil })
	wit := requestwitness.New(counter)
	for i := range 3 {
		wit.Reset()
		rc.mu.Lock()
		rc.ifChanged = nil
		rc.mu.Unlock()
		tk.clock = tk.clock.Add(relayReconcileInterval)
		if err := fx.srv.jobs.Run(ctx, "StartRelay", fx.srv.relayReconcileTick); err != nil {
			t.Fatal(err)
		}
		rc.mu.Lock()
		keys := slices.Clone(rc.ifChanged)
		rc.mu.Unlock()
		if !slices.Equal(keys, []string{release.ChangeIndexKey}) {
			t.Fatalf("quiet tick %d read conditionally %q, want only %s", i, keys, release.ChangeIndexKey)
		}
		requestwitness.Require(t, fmt.Sprintf("quiet relay tick %d", i), wit.Counts(), map[string]int{
			"GetObject control": 1, // control/changes.json, conditional
		})
	}
}

// A write under an app's prefix moves its apps/* scope, so the next tick runs
// in full and converges it. The gate acknowledges only what it observed
// before a pass, so that pass's own record writes cost one more full pass,
// which writes nothing; then the tick is quiet.
func TestRelayTickRunsWhenAppScopeMoved(t *testing.T) {
	fx, rc := relayIndexedFixture(t, "code-relay-moved", true)
	if _, err := fx.srv.relayEnable(context.Background(), fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	tk := newRelayTicker(t, fx, rc)
	tk.want("the first tick", true)
	tk.want("a quiet tick", false)

	// An interrupted disable lands through the indexed store, moving the
	// app's scope.
	relayEditRecord(t, fx, "titogo", relayInterruptedDisable)
	if sp := tk.want("after the scope moved", true); sp.authPuts != 1 {
		t.Fatalf("the pass finishing a disable wrote the authority %d times, want once", sp.authPuts)
	}
	relayFinishedDisable(t, fx, "titogo")
	if sp := tk.want("after the pass's own writes", true); sp.authPuts != 0 {
		t.Fatalf("the pass after a pass's own writes wrote the authority %d times, want none", sp.authPuts)
	}
	tk.want("after a pass that wrote nothing", false)
}

// Review Focus 2. A console's first tick runs in full however current the
// watch is (at start, an operation half done on an app the index has never
// seen), and so does the first tick after it regains the writer lease: the
// console that held it meanwhile may have left a write the index never saw.
func TestRelayTickRunsAfterLeaseRegain(t *testing.T) {
	ctx := context.Background()
	t.Run("start", func(t *testing.T) {
		fx, _ := relayFixture(t, "code-relay-start")
		// Planted before the index existed: the index has never seen it.
		relayEditRecord(t, fx, "titogo", relayInterruptedEnable)
		rc := &relayCountStore{listCountingStore: indexedDeployment(t, fx)}
		fx.srv.cfg.Releases = rc
		w := release.NewChangeWatch(rc)
		fx.srv.SetChangeWatch(w)
		// The watch is already current: another reader polled it first.
		if _, err := w.Poll(ctx); err != nil {
			t.Fatal(err)
		}
		tk := newRelayTicker(t, fx, rc)
		if sp := tk.tick(0); !sp.full() || sp.authPuts == 0 {
			t.Fatalf("the first tick after start = %+v, want a full reconcile that publishes", sp)
		}
		if got := relayRecord(t, fx, "titogo"); got.Phase != relayPhaseDone {
			t.Fatalf("phase = %q, want done", got.Phase)
		}
		if _, ok := relayAuthority(t, fx).Lookup(fx.sqid, "titogo"); !ok {
			t.Fatal("the first tick did not publish the interrupted enable")
		}
	})
	t.Run("regain", func(t *testing.T) {
		fx, rc := relayIndexedFixture(t, "code-relay-regain", true)
		if _, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
			t.Fatal(err)
		}
		tk := newRelayTicker(t, fx, rc)
		tk.want("the first tick", true)
		tk.want("a quiet tick", false)

		// Another console takes the lease once ours lapses, and our next
		// renewal fails.
		other := newConsoleFixture(t)
		other.srv.cfg.Releases = fx.rel
		other.srv.cfg.RelayRegions = []string{"eu-west-1"}
		otherClock := tk.clock.Add(relayLeaseTTL + time.Second)
		other.srv.relayNow = func() time.Time { return otherClock }
		if err := other.srv.relayAcquire(ctx); err != nil {
			t.Fatalf("the other console's acquire after our lease lapsed: %v", err)
		}
		tk.clock = tk.clock.Add(relayLeaseTTL + 2*time.Second)
		if err := fx.srv.relayAcquire(ctx); err == nil || fx.srv.relayHold() {
			t.Fatalf("our renewal after the takeover = %v, held %v; want it lost", err, fx.srv.relayHold())
		}
		// While it holds the lease it leaves a disable half done, written
		// where the index never saw it (its bump failed).
		relayPlantUnindexed(t, fx, rc, "titogo", relayInterruptedDisable)
		// It goes away; once its lease lapses ours is back.
		tk.clock = otherClock.Add(relayLeaseTTL + time.Second)
		if err := fx.srv.relayAcquire(ctx); err != nil || !fx.srv.relayHold() {
			t.Fatalf("regaining the lease = %v, held %v", err, fx.srv.relayHold())
		}
		if sp := tk.tick(0); !sp.full() {
			t.Fatalf("the first tick after regaining the lease = %+v, want a full reconcile", sp)
		}
		relayFinishedDisable(t, fx, "titogo")
	})
	// Final review P1-1: this console pauses through another console's
	// whole tenure and never runs a renewal while the other holds the lease,
	// so it never sees that lease and its own flag stays set. The record its
	// next acquire reads names the other console, so the acquire is not a
	// renewal and the next tick runs in full.
	t.Run("regain after an unseen tenure", func(t *testing.T) {
		fx, rc := relayIndexedFixture(t, "code-relay-regain-unseen", true)
		if _, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
			t.Fatal(err)
		}
		tk := newRelayTicker(t, fx, rc)
		tk.want("the first tick", true)
		tk.want("a quiet tick", false)

		other := newConsoleFixture(t)
		other.srv.cfg.Releases = fx.rel
		other.srv.cfg.RelayRegions = []string{"eu-west-1"}
		otherClock := tk.clock.Add(relayLeaseTTL + time.Second)
		other.srv.relayNow = func() time.Time { return otherClock }
		if err := other.srv.relayAcquire(ctx); err != nil {
			t.Fatalf("the other console's acquire after our lease lapsed: %v", err)
		}
		relayPlantUnindexed(t, fx, rc, "titogo", relayInterruptedDisable)
		// We resume after the other console's lease lapsed, never having
		// renewed while it held the lease.
		if !fx.srv.relayHold() {
			t.Fatal("fixture: our flag dropped, so this is the observed-loss case")
		}
		tk.clock = otherClock.Add(relayLeaseTTL + time.Second)
		if err := fx.srv.relayAcquire(ctx); err != nil || !fx.srv.relayHold() {
			t.Fatalf("taking the lapsed lease back = %v, held %v", err, fx.srv.relayHold())
		}
		if sp := tk.tick(0); !sp.full() {
			t.Fatalf("the first tick after an unseen tenure = %+v, want a full reconcile", sp)
		}
		relayFinishedDisable(t, fx, "titogo")
	})
	// An uninterrupted renewal is not a regain: the tick after it stays
	// quiet.
	t.Run("renewal", func(t *testing.T) {
		fx, rc := relayIndexedFixture(t, "code-relay-renewal", true)
		if _, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
			t.Fatal(err)
		}
		tk := newRelayTicker(t, fx, rc)
		// renewFor renews every relayLeaseRenew across d, as the writer
		// loop does, so the lease never lapses on the test clock.
		renewFor := func(d time.Duration) {
			t.Helper()
			for end := tk.clock.Add(d); tk.clock.Before(end); {
				tk.clock = tk.clock.Add(relayLeaseRenew)
				if err := fx.srv.relayAcquire(ctx); err != nil {
					t.Fatalf("renewal: %v", err)
				}
			}
		}
		renewFor(relayLeaseRenew)
		if sp := tk.tick(0); !sp.full() {
			t.Fatalf("the first tick = %+v, want a full reconcile", sp)
		}
		for i := range 3 {
			renewFor(relayReconcileInterval)
			if sp := tk.tick(0); sp.full() {
				t.Fatalf("tick %d after uninterrupted renewals = %+v, want it quiet", i, sp)
			}
		}
	})
}

// Review Focus 3, disarmed: with no change watch every tick is a full
// reconcile, as before the index, and reads no index; with nothing to
// change, none of them writes (§3.1).
func TestRelayTickDisarmedAlwaysReconciles(t *testing.T) {
	fx, rc := relayIndexedFixture(t, "code-relay-disarmed", false)
	if _, err := fx.srv.relayEnable(context.Background(), fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	tk := newRelayTicker(t, fx, rc)
	for i := range 3 {
		sp := tk.want(fmt.Sprintf("disarmed tick %d", i), true)
		if sp.ifChanged != 0 || sp.authPuts != 0 {
			t.Fatalf("disarmed tick %d = %+v, want no index read and no authority write", i, sp)
		}
	}
}

// Review Focus 3, unreadable: armed, a tick whose index read fails runs in
// full ("unknown" is never "unchanged"). A pass with no usable observation
// vouches for nothing, so the tick after the index reads again runs in full
// too; then the gate is quiet.
func TestRelayTickIndexUnreadableReconciles(t *testing.T) {
	fx, rc := relayIndexedFixture(t, "code-relay-unreadable", true)
	if _, err := fx.srv.relayEnable(context.Background(), fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	tk := newRelayTicker(t, fx, rc)
	tk.want("the first tick", true)
	tk.want("a quiet tick", false)
	rc.failIfChanged = func(key string) error {
		if key == release.ChangeIndexKey {
			return errRelayInjected
		}
		return nil
	}
	for i := range 2 {
		if sp := tk.want(fmt.Sprintf("unreadable tick %d", i), true); sp.authPuts != 0 {
			t.Fatalf("unreadable tick %d wrote the authority %d times with nothing to change", i, sp.authPuts)
		}
	}
	if st, _ := jobStatusOf(fx.srv, "StartRelay"); st.State != JobOK || !strings.Contains(st.Note, "change index") {
		t.Fatalf("job after an unreadable index = %+v, want OK with a note naming the index", st)
	}
	rc.failIfChanged = nil
	tk.want("the first readable tick after an unreadable one", true)
	tk.want("a quiet tick once the index vouches again", false)
}

// A write the index never saw (a failed bump) waits for the backstop: a
// tick inside release.ChangeIndexBackstop of the last full pass stays quiet,
// the first one past it runs in full and finishes the write.
func TestRelayTickBackstop(t *testing.T) {
	fx, rc := relayIndexedFixture(t, "code-relay-backstop", true)
	if _, err := fx.srv.relayEnable(context.Background(), fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	tk := newRelayTicker(t, fx, rc)
	tk.want("the first tick", true)
	relayPlantUnindexed(t, fx, rc, "titogo", relayInterruptedDisable)
	// Five-minute ticks up to the backstop: quiet until the last full pass
	// is the backstop old.
	quiet := int(release.ChangeIndexBackstop/relayReconcileInterval) - 1
	for i := range quiet {
		tk.want(fmt.Sprintf("quiet tick %d inside the backstop, a write the index missed", i), false)
	}
	if got := relayRecord(t, fx, "titogo"); got.Phase != relayPhaseConfig {
		t.Fatalf("record = %+v before the backstop, want the unseen disable still waiting", got)
	}
	tk.want("at the backstop", true)
	relayFinishedDisable(t, fx, "titogo")
	tk.want("after the backstop pass's own writes", true)
	tk.want("after a pass that wrote nothing", false)
}

// errRelayInjected is a test's transient bucket failure.
var errRelayInjected = errors.New("injected transient failure")

// A pass that could not converge or complete an app is not acknowledged: the
// next tick, one interval later, runs in full and retries (the backoff's
// first wait is the reconcile's cadence) rather than waiting for the
// backstop, though nothing under apps/ moved. An app skipped for want of a
// key (a keyless fleet) is retried the same way, without failing the job.
func TestRelayGateAcksOnlyCleanPasses(t *testing.T) {
	t.Run("converge failure", func(t *testing.T) {
		fx, rc := relayIndexedFixture(t, "code-relay-converge-fail", true)
		if _, err := fx.srv.relayEnable(context.Background(), fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
			t.Fatal(err)
		}
		tk := newRelayTicker(t, fx, rc)
		tk.want("the first tick", true)
		tk.want("a quiet tick", false)
		// The next pass fails to read titogo's config once. Only the
		// backstop or an unacknowledged pass can make it run: nothing moves.
		cfgKey := release.AppPrefix(fx.sqid, "titogo") + "config.json"
		failed := false
		rc.failGet = func(key string) error {
			if key == cfgKey && !failed {
				failed = true
				return errRelayInjected
			}
			return nil
		}
		tk.clock = tk.clock.Add(release.ChangeIndexBackstop)
		tk.want("past the backstop", true)
		if !failed {
			t.Fatal("the pass never read titogo's config, so nothing failed")
		}
		tk.want("after a failed convergence", true)
		tk.want("after a clean pass", false)
	})
	t.Run("completion failure", func(t *testing.T) {
		fx, rc := relayIndexedFixture(t, "code-relay-done-fail", true)
		relayEditRecord(t, fx, "titogo", relayInterruptedEnable)
		recKey := relay.RecordKey(fx.sqid, "titogo")
		// The pass writes titogo's record twice: phase aggregate, then done
		// after the publish. Fail the second.
		puts, failed := 0, false
		rc.failPut = func(key string) error {
			if key != recKey || failed {
				return nil
			}
			if puts++; puts == 2 {
				failed = true
				return errRelayInjected
			}
			return nil
		}
		tk := newRelayTicker(t, fx, rc)
		tk.want("the first tick", true)
		if !failed {
			t.Fatal("the pass never tried to mark titogo done")
		}
		if got := relayRecord(t, fx, "titogo"); got.Phase == relayPhaseDone {
			t.Fatal("the injected failure did not stop the completion")
		}
		// The pass's aggregate write moved titogo's scope, but even a gate
		// that acknowledged it would not see that: the retry runs because
		// the pass was not clean.
		tk.want("after a failed completion", true)
		if got := relayRecord(t, fx, "titogo"); got.Phase != relayPhaseDone {
			t.Fatalf("phase = %q after the retry, want done", got.Phase)
		}
	})
	t.Run("keyless fleet", func(t *testing.T) {
		w := fsrRelayPlatformShop(t, "code-relay-gate-keyless", false)
		fsrPlaceByColumn(t, w, "home")
		rc := &relayCountStore{listCountingStore: indexedDeployment(t, w.fx)}
		w.fx.srv.cfg.Releases = rc
		w.fx.srv.SetChangeWatch(release.NewChangeWatch(rc))
		tk := newRelayTicker(t, w.fx, rc)
		var fullAt []int
		for i := range 4 {
			if tk.tick(relayReconcileInterval).full() {
				fullAt = append(fullAt, i)
			}
		}
		// Full at start, retried at the cadence, then at twice it.
		if !slices.Equal(fullAt, []int{0, 1, 3}) {
			t.Fatalf("full passes at ticks %v, want [0 1 3]", fullAt)
		}
		if st, _ := jobStatusOf(w.fx.srv, "StartRelay"); st.State == JobFailed {
			t.Fatalf("a keyless fleet failed the job: %+v", st)
		}
	})
}

// A tick that waits out the backoff after a failed pass keeps the job
// Failed with that pass's error: the operator pages do not read a skipped
// retry as a recovery. The first clean pass clears it.
func TestRelayQuietTickKeepsAFailedPassFailed(t *testing.T) {
	fx, rc := relayIndexedFixture(t, "code-relay-job-failed", true)
	if _, err := fx.srv.relayEnable(context.Background(), fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	cfgKey := release.AppPrefix(fx.sqid, "titogo") + "config.json"
	rc.failGet = func(key string) error {
		if key == cfgKey {
			return errRelayInjected
		}
		return nil
	}
	tk := newRelayTicker(t, fx, rc)
	tk.want("the first tick", true)
	tk.want("the first retry", true)
	tk.want("waiting out the backoff", false)
	if st, _ := jobStatusOf(fx.srv, "StartRelay"); st.State != JobFailed || !strings.Contains(st.Err, "titogo") {
		t.Fatalf("job on a tick waiting out the backoff = %+v, want Failed naming titogo", st)
	}
	rc.failGet = nil
	tk.want("the retry at twice the cadence", true)
	if st, _ := jobStatusOf(fx.srv, "StartRelay"); st.State != JobOK {
		t.Fatalf("job after a clean pass = %+v, want OK", st)
	}
}

// The gate acknowledges only the generations it observed before a pass
// began (plan R1-1). An interrupted disable that lands, with its index
// bump, after the pass has marked an enable done but before the pass ends
// makes the next tick run in full and finish the disable: a gate that took
// its generations after the pass would have hidden it until the backstop.
func TestRelayReconcileSeesWriteDuringPass(t *testing.T) {
	fx, rc := relayIndexedFixture(t, "code-relay-during", true)
	relayEditRecord(t, fx, "titogo", relayInterruptedEnable)
	recKey := relay.RecordKey(fx.sqid, "titogo")
	puts, landed := 0, false
	rc.afterPut = func(key string) {
		if key != recKey || landed {
			return
		}
		// The second write of titogo's record is the pass marking the
		// enable done; the disable lands straight after it, through the
		// indexed store.
		if puts++; puts == 2 {
			landed = true
			relayEditRecord(t, fx, "titogo", relayInterruptedDisable)
		}
	}
	tk := newRelayTicker(t, fx, rc)
	tk.want("the first tick", true)
	if !landed {
		t.Fatal("the pass never marked the enable done")
	}
	if got := relayRecord(t, fx, "titogo"); got.Enabled || got.Phase != relayPhaseConfig {
		t.Fatalf("record = %+v, want the interrupted disable waiting", got)
	}
	tk.want("after a write during the pass", true)
	relayFinishedDisable(t, fx, "titogo")
}

// A relay reconcile that fails every time, with nothing under apps/ moving,
// retries under release.RetryBackoff (§3.8): the first retry is still the
// next tick, each further failure doubles the wait up to the backstop, so a
// simulated day of five-minute ticks runs about 50 full passes, not 288. A
// scope move while a retry is pending runs at once and starts the backoff
// again. Every wait in the test is bounded.
func TestRelayPersistentFailureBacksOff(t *testing.T) {
	fx, rc := relayIndexedFixture(t, "code-relay-persistent-fail", true)
	if _, err := fx.srv.relayEnable(context.Background(), fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	cfgKey := release.AppPrefix(fx.sqid, "titogo") + "config.json"
	rc.failGet = func(key string) error {
		if key == cfgKey {
			return errRelayInjected
		}
		return nil
	}
	tk := newRelayTicker(t, fx, rc)
	tick := func() bool {
		t.Helper()
		return tk.tick(relayReconcileInterval).full()
	}
	var fullAt []int
	const day = int(24 * time.Hour / relayReconcileInterval) // 288 ticks
	for i := range day {
		if tick() {
			fullAt = append(fullAt, i)
		}
	}
	if len(fullAt) < 2 || fullAt[0] != 0 || fullAt[1] != 1 {
		t.Fatalf("full passes at ticks %v, want the first tick and the next one (the first retry at the cadence)", fullAt)
	}
	if len(fullAt) > 50 {
		t.Fatalf("%d full passes in a day of persistent failure, want at most 50 (not %d)", len(fullAt), day)
	}
	for i := 1; i < len(fullAt); i++ {
		if gap := time.Duration(fullAt[i]-fullAt[i-1]) * relayReconcileInterval; gap > release.ChangeIndexBackstop {
			t.Fatalf("passes %d and %d are %v apart, want at most the backstop", i-1, i, gap)
		}
	}
	t.Logf("full passes at ticks %v", fullAt)

	// Line up just after a failed pass (the backoff at the backstop by now),
	// so that the move, not the backoff or the backstop, runs the next one.
	limit := int(release.ChangeIndexBackstop/relayReconcileInterval) + 2
	for n := 1; !tick(); n++ {
		if n >= limit {
			t.Fatalf("no full pass in %d ticks after the day, want one within the backstop (%d ticks)", n, limit-2)
		}
	}
	if tick() {
		t.Fatal("the tick after a failed pass at the backstop's wait ran in full")
	}
	relayEditRecord(t, fx, "titogo", func(*relay.Record) {})
	if !tick() {
		t.Fatal("a scope move while a retry was pending did not run the reconcile")
	}
	if !tick() {
		t.Fatal("the tick after a scope move's failed pass did not retry at the cadence")
	}
	if tick() {
		t.Fatal("the second retry after a scope move did not wait twice the cadence")
	}

	// Once the failure clears, the next due retry is a clean pass that
	// converges titogo; its own writes cost one more full pass (§3.2), and
	// then the gate is settled and quiet.
	rc.failGet = nil
	if !tick() {
		t.Fatal("the retry due at twice the cadence did not run")
	}
	tick()
	for i := range 3 {
		if tick() {
			t.Fatalf("quiet tick %d after a clean pass ran in full", i)
		}
	}
}

// ---- part 3 A4: a console write to a reconcile input outside apps/ makes
// the next tick a full reconcile (relayInputsMoved) ------------------------

// relayArmWorld swaps fx's deployment store for an indexed, counted one and
// arms the console's change watch over it, as relayIndexedFixture does for
// a fixture that is already built.
func relayArmWorld(t *testing.T, fx *consoleFixture) *relayCountStore {
	t.Helper()
	root := fx.rel.(*deletableStore).root
	rc := &relayCountStore{listCountingStore: indexedDeployment(t, fx), root: root}
	fx.srv.cfg.Releases = rc
	fx.srv.SetChangeWatch(release.NewChangeWatch(rc))
	return rc
}

// Registering a fleet's secrets key writes the registry and
// accounts/<acct>/fleets/, neither an apps/* scope. shop, placed on the
// keyless fleet, is skipped and retried under the backoff; the key lands
// while the backoff waits, and the very next tick re-seals shop's
// CARLOS_RELAY to it rather than the next due retry.
func TestRelayTickRunsAfterFleetKeyRegistered(t *testing.T) {
	w := fsrRelayPlatformShop(t, "code-relay-nudge-key", false)
	fsrPlaceByColumn(t, w, "home")
	tk := newRelayTicker(t, w.fx, relayArmWorld(t, w.fx))
	tk.want("the first tick, shop skipped", true)
	tk.want("the retry at the cadence", true)
	tk.want("waiting out twice the cadence", false)
	tk.want("the retry at twice the cadence", true)
	tk.want("waiting out four times the cadence", false)
	skRegister(t, w.fx, w.token, "home", w.fleet)
	tk.want("after the key was registered", true)
	if v := appVars(t, w.fx, "shop")[relayVar]; v.SealedTo != w.fleet.fp {
		t.Fatalf("shop's %s is sealed to %q, want the fleet's new key %q", relayVar, v.SealedTo, w.fleet.fp)
	}
}

// Placing an app writes its placement column, not an apps/* scope (shop
// has no instances to re-stamp). shop's CARLOS_RELAY, sealed to the
// deployment key while it was unplaced, is re-sealed to the fleet's key on
// the next tick after the place door, not at the backstop.
func TestRelayTickRunsAfterPlacement(t *testing.T) {
	w := fsrRelayPlatformShop(t, "code-relay-nudge-place", true)
	tk := newRelayTicker(t, w.fx, relayArmWorld(t, w.fx))
	tk.want("the first tick", true)
	tk.want("a quiet tick", false)
	if status, body := postJSON(t, placeURL(w.fx, "shop"), map[string]string{"target": "fleet/home"}, w.token); status != http.StatusOK {
		t.Fatalf("place shop on home = %d %v", status, body)
	}
	tk.want("after the place door", true)
	if v := appVars(t, w.fx, "shop")[relayVar]; v.SealedTo != w.fleet.fp {
		t.Fatalf("shop's %s is sealed to %q, want home's key %q", relayVar, v.SealedTo, w.fleet.fp)
	}
}

// A rotation moves control/relay-issuer.json, which has no change scope,
// then re-issues each app inline. An app whose re-issue fails before its
// first write (its record write refused here) is left on the old kid; the
// next tick runs in full and re-issues it from the new one.
func TestRelayTickRunsAfterIssuerMoved(t *testing.T) {
	fx, rc := relayIndexedFixture(t, "code-relay-nudge-rotate", true)
	ctx := context.Background()
	t.Setenv(relayMastersEnv("eu-west-1"), "k1:"+relayTestMaster(1)+",k2:"+relayTestMaster(2))
	if _, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	tk := newRelayTicker(t, fx, rc)
	tk.want("the first tick", true)
	tk.want("a quiet tick", false)
	// The relay has loaded both kids (a heartbeat outside apps/, fresh on
	// the test clock), so the rotation may move the pointer.
	hb := relay.Heartbeat{Box: "box1", Region: "eu-west-1", ReadAt: tk.clock,
		Listeners: []string{"udp:3478"}, Kids: []string{"k1", "k2"}}
	if err := relay.WriteHeartbeat(ctx, fx.rel, hb); err != nil {
		t.Fatal(err)
	}
	recKey := relay.RecordKey(fx.sqid, "titogo")
	rc.failPut = func(key string) error {
		if key == recKey {
			return errRelayInjected
		}
		return nil
	}
	res, err := fx.srv.relayRotate(ctx, "eu-west-1")
	if err != nil || res.Kid != "k2" || res.Apps != 0 {
		t.Fatalf("rotate = %+v, %v; want the pointer on k2 and titogo's re-issue failed", res, err)
	}
	rc.failPut = nil
	tk.want("after the issuer pointer moved", true)
	if got := relayRecord(t, fx, "titogo"); !strings.HasSuffix(got.IssuedSuffixes["eu-west-1"], ":k2") {
		t.Fatalf("issued %q after the tick, want the new kid", got.IssuedSuffixes["eu-west-1"])
	}
}

// ---- Task 6 fix round 1 --------------------------------------------------

// A pass whose publication could not read an app's record leaves that app
// out of what it publishes, so the pass is not settled even though its own
// listing and convergence read the record (review finding 1). Here every
// third read of titogo's record fails: the publication's, the last of each
// pass's three. The next tick retries at the cadence; while the backoff
// waits the job stays Failed naming titogo; once the read clears, the next
// due retry publishes titogo again.
func TestRelayPublicationMissedRecordIsNotSettled(t *testing.T) {
	fx, rc := relayIndexedFixture(t, "code-relay-publish-missed", true)
	if _, err := fx.srv.relayEnable(context.Background(), fx.account(t), "titogo", nil, "alice@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	tk := newRelayTicker(t, fx, rc)
	tk.want("the first tick", true)
	tk.want("a quiet tick", false)
	recKey := relay.RecordKey(fx.sqid, "titogo")
	reads := 0
	rc.failGet = func(key string) error {
		if key != recKey {
			return nil
		}
		if reads++; reads%3 == 0 {
			return errRelayInjected
		}
		return nil
	}
	// A write under titogo's prefix runs the next pass.
	relayEditRecord(t, fx, "titogo", func(*relay.Record) {})
	tk.want("after titogo's scope moved", true)
	if reads != 3 {
		t.Fatalf("the pass read titogo's record %d times, want 3 (listing, convergence, publication)", reads)
	}
	if _, ok := relayAuthority(t, fx).Lookup(fx.sqid, "titogo"); ok {
		t.Fatal("the publication that could not read titogo still published it: the injected read was not the publication's")
	}
	tk.want("the retry at the cadence", true)
	tk.want("waiting out twice the cadence", false)
	if st, _ := jobStatusOf(fx.srv, "StartRelay"); st.State != JobFailed || !strings.Contains(st.Err, "titogo") {
		t.Fatalf("job while the backoff waits = %+v, want Failed naming titogo", st)
	}
	rc.failGet = nil
	tk.want("the retry at twice the cadence", true)
	if _, ok := relayAuthority(t, fx).Lookup(fx.sqid, "titogo"); !ok {
		t.Fatal("the retry did not publish titogo again")
	}
	if st, _ := jobStatusOf(fx.srv, "StartRelay"); st.State != JobOK {
		t.Fatalf("job after a clean pass = %+v, want OK", st)
	}
}

// A create that adopts an app's existing objects inserts its live row, which
// no apps/* scope records (review finding 2). orphan's relay record outlived
// its console row (an interrupted enable), so each pass skips it, retried
// under the backoff; the adoption lands while the backoff waits, and the
// next tick finishes the enable.
func TestRelayTickRunsAfterAdoption(t *testing.T) {
	// The owner's token: only an owner's create adopts existing objects.
	fx, token, _ := fskFixture(t, "code-relay-nudge-adopt")
	armRelay(t, fx)
	relayEditRecord(t, fx, "orphan", relayInterruptedEnable)
	tk := newRelayTicker(t, fx, relayArmWorld(t, fx))
	tk.want("the first tick, orphan skipped", true)
	tk.want("the retry at the cadence", true)
	tk.want("waiting out twice the cadence", false)
	tk.want("the retry at twice the cadence", true)
	tk.want("waiting out four times the cadence", false)
	newApp := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/new"
	if status, out := postJSON(t, newApp, map[string]string{"name": "orphan"}, token); status != http.StatusOK {
		t.Fatalf("adopting orphan = %d %v", status, out)
	}
	tk.want("after the adoption", true)
	if got := relayRecord(t, fx, "orphan"); got.Phase != relayPhaseDone {
		t.Fatalf("orphan's record = %+v, want the enable finished", got)
	}
	if _, ok := relayAuthority(t, fx).Lookup(fx.sqid, "orphan"); !ok {
		t.Fatal("the adopted orphan is not published")
	}
}

// Ruling 3: the console that serves a mutation need not hold the relay
// lease. A second console over the same deployment store, database and
// registry places shop; its in-process signal never reaches the lease
// holder, but the control/relay-inputs bump does, and the holder's next
// tick re-seals shop's CARLOS_RELAY to the fleet's key. The scope is
// keyless: no key maps to it and no object is written at its name.
func TestRelayTickSeesInputsMovedByAnotherConsole(t *testing.T) {
	ctx := context.Background()
	if got, ok := release.ChangeScope(relayInputsScope); ok {
		t.Fatalf("ChangeScope(%q) = %q, want none: only an explicit bump moves it", relayInputsScope, got)
	}
	w := fsrRelayPlatformShop(t, "code-relay-nudge-remote", true)
	rc := relayArmWorld(t, w.fx)
	tk := newRelayTicker(t, w.fx, rc)
	tk.want("the first tick", true)
	tk.want("a quiet tick", false)

	other, err := NewServer(w.fx.srv.cfg, w.fx.st)
	if err != nil {
		t.Fatal(err)
	}
	if other.relayHold() {
		t.Fatal("the second console holds the relay lease")
	}
	epoch := w.fx.srv.relayEpoch.Load()
	if status, msg := other.placeAppTarget(ctx, w.fx.account(t), "shop", "fleet/home"); status != 0 {
		t.Fatalf("place shop on home on the second console = %d %s", status, msg)
	}
	if w.fx.srv.relayEpoch.Load() != epoch {
		t.Fatal("the second console's place moved the holder's in-process epoch; the test proves nothing")
	}
	tk.want("after another console placed shop", true)
	if v := appVars(t, w.fx, "shop")[relayVar]; v.SealedTo != w.fleet.fp {
		t.Fatalf("shop's %s is sealed to %q, want home's key %q", relayVar, v.SealedTo, w.fleet.fp)
	}
	if _, _, err := w.fx.rel.Get(ctx, relayInputsScope); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an object at %s: %v; the scope must stay keyless", relayInputsScope, err)
	}
}

// Fix round 2: an unplace writes the placement column, then clears the
// legacy rows that still name the old fleet; until both have landed the
// app's effective placement is still that fleet (appPlacement falls back to
// the rows). shop is placed on home the legacy way, by its route's region
// alone, so its CARLOS_RELAY is sealed to home's key. A second console
// unplaces it while the lease holder ticks between the column write and the
// row clear: that tick must not be the one that acknowledges the move, and
// the holder's next tick after the unplace re-seals shop off home's key.
func TestRelayUnplaceSignalFollowsLegacyRouteClear(t *testing.T) {
	ctx := context.Background()
	w := fsrRelayPlatformShop(t, "code-relay-unplace", true)
	reg := openTestReg(t, w.fx)
	if err := reg.Upsert(registry.Route{Host: "web.shop.example.net", Kind: "instance", App: "shop",
		Account: w.fx.sqid, Region: "fleet/home"}); err != nil {
		t.Fatal(err)
	}
	tk := newRelayTicker(t, w.fx, relayArmWorld(t, w.fx))
	tk.want("the first tick", true)
	if v := appVars(t, w.fx, "shop")[relayVar]; v.SealedTo != w.fleet.fp {
		t.Fatalf("shop's %s is sealed to %q, want home's key %q (its route places it there)", relayVar, v.SealedTo, w.fleet.fp)
	}
	tk.want("after the pass's own writes", true)
	tk.want("a quiet tick", false)

	other, err := NewServer(w.fx.srv.cfg, w.fx.st)
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	placeColumnWritten = func(_, app string) {
		if app == "shop" && !ran {
			ran = true
			tk.tick(relayReconcileInterval)
		}
	}
	t.Cleanup(func() { placeColumnWritten = nil })
	if status, msg := other.placeAppTarget(ctx, w.fx.account(t), "shop", ""); status != 0 {
		t.Fatalf("unplace shop on the second console = %d %s", status, msg)
	}
	if !ran {
		t.Fatal("the holder never ticked between the column write and the row clear")
	}
	if p, err := other.appPlacement(reg, w.fx.account(t), "shop"); err != nil || p != "" {
		t.Fatalf("shop's placement after the unplace = %q, %v; want none", p, err)
	}
	tk.want("after the unplace returned", true)
	if v := appVars(t, w.fx, "shop")[relayVar]; v.SealedTo == w.fleet.fp || v.SealedTo == "" {
		t.Fatalf("shop's %s is sealed to %q after the unplace, want the deployment key, not home's", relayVar, v.SealedTo)
	}
}
