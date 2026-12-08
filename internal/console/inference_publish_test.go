package console

// Plan 4 Task 4: the projection and the fenced publisher. The helpers here
// are shared with inference_publish_sim_test.go (the obligation simulation).

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
)

// inferenceTestBox is the gateway box every test console names.
const inferenceTestBox = "gw-1"

var inferenceT0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// soleInferenceHold is a directory deployment's holding: never refused.
var soleInferenceHold = policyHolding{n: 1, sole: true}

// inferenceClock is the publisher's fake clock (s.inferenceNow).
type inferenceClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *inferenceClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *inferenceClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func (c *inferenceClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// inferenceBucket wraps the console's store: it logs authority.Key reads
// ("get") and writes ("put"), every other write ("put:<key>"), lease
// acquisitions ("lease", from the leaser f.wire installs) and, while
// strict, any Get of another key. The hooks run before the store is
// called; an error from one is the call's answer.
type inferenceBucket struct {
	release.Store
	mu      sync.Mutex
	events  []string
	bodies  [][]byte // every authority.Key Put body, in order
	putsOK  int      // authority.Key Puts the store took
	strict  bool
	foreign []string
	getHook func(ctx context.Context) error
	putHook func(ctx context.Context, body []byte) error
	// reads logs every Get of another key as "read:<key>" (Task 5's bundle
	// reads). otherPut runs before the store takes a Put of another key and
	// afterOther after it took one; an error from either is the answer.
	reads      bool
	otherPut   func(ctx context.Context, key string) error
	afterOther func(key string) error
	// otherGet runs before the store is asked for another key; an error
	// from it is the answer.
	otherGet func(ctx context.Context, key string) error
}

func (b *inferenceBucket) Get(ctx context.Context, key string) ([]byte, string, error) {
	b.mu.Lock()
	hook, other := b.getHook, b.otherGet
	if key == authority.Key {
		b.events = append(b.events, "get")
	} else {
		if b.strict {
			b.foreign = append(b.foreign, key)
		}
		if b.reads {
			b.events = append(b.events, "read:"+key)
		}
	}
	b.mu.Unlock()
	if key == authority.Key && hook != nil {
		if err := hook(ctx); err != nil {
			return nil, "", err
		}
	}
	if key != authority.Key && other != nil {
		if err := other(ctx, key); err != nil {
			return nil, "", err
		}
	}
	return b.Store.Get(ctx, key)
}

func (b *inferenceBucket) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key != authority.Key {
		b.event("put:" + key)
		b.mu.Lock()
		before, after := b.otherPut, b.afterOther
		b.mu.Unlock()
		if before != nil {
			if err := before(ctx, key); err != nil {
				return "", err
			}
		}
		etag, err := b.Store.Put(ctx, key, body, ifMatch)
		if err == nil && after != nil {
			err = after(key)
		}
		return etag, err
	}
	b.mu.Lock()
	b.events = append(b.events, "put")
	b.bodies = append(b.bodies, bytes.Clone(body))
	hook := b.putHook
	b.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, body); err != nil {
			return "", err
		}
	}
	etag, err := b.Store.Put(ctx, key, body, ifMatch)
	if err == nil {
		b.mu.Lock()
		b.putsOK++
		b.mu.Unlock()
	}
	return etag, err
}

func (b *inferenceBucket) event(e string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, e)
}

// take is the events since the last take.
func (b *inferenceBucket) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.events
	b.events = nil
	return out
}

func (b *inferenceBucket) hooks(get func(context.Context) error, put func(context.Context, []byte) error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.getHook, b.putHook = get, put
}

func (b *inferenceBucket) okPuts() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.putsOK
}

// inferenceFx is a console set up to publish: the fixture's key and
// DirStore behind an inferenceBucket, a gateway URL and box, a fake clock
// and, when leased, a named bucket with a fake writer leaser.
type inferenceFx struct {
	*consoleFixture
	bucket *inferenceBucket
	clock  *inferenceClock
	leaser *fakePolicyLeaser
}

func newInferenceFx(t *testing.T, leased bool) *inferenceFx {
	t.Helper()
	b := &inferenceBucket{}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true,
		WrapReleases: func(r release.Store) release.Store { b.Store = r; return b },
		Tweak: func(c *Config) {
			c.InferenceURL = "https://inference.example.com"
			c.InferenceBox = inferenceTestBox
		}})
	f := &inferenceFx{consoleFixture: fx, bucket: b, clock: &inferenceClock{t: inferenceT0}}
	f.leaser = f.wire(fx.srv, leased)
	return f
}

// wire points s at f's clock and, when leased, names the bucket and gives
// s a fresh fake leaser that logs "lease" on each acquisition.
func (f *inferenceFx) wire(s *Server, leased bool) *fakePolicyLeaser {
	s.inferenceNow = f.clock.Now
	if !leased {
		s.cfg.Bucket, s.cfg.PolicyLease = "", nil
		return nil
	}
	l := &fakePolicyLeaser{}
	s.cfg.Bucket = "deploy"
	s.cfg.PolicyLease = func(ctx context.Context, bucket, prefix string, ttl time.Duration) (PolicyLease, error) {
		f.bucket.event("lease")
		return l.leaser(ctx, bucket, prefix, ttl)
	}
	return l
}

// another is a second console process on f's store and bucket (a restart,
// or a second console sharing them), with its own leaser when leased.
func (f *inferenceFx) another(t *testing.T, leased bool) (*Server, *fakePolicyLeaser) {
	t.Helper()
	s, err := NewServer(f.srv.cfg, f.st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.replicaKicks.Wait)
	return s, f.wire(s, leased)
}

// inferenceAccount is a live account whose sqid is name (3 to 16 letters).
func inferenceAccount(t *testing.T, st *Store, name string) *Account {
	t.Helper()
	id := testAccountID()
	if err := st.CreateAccount(id, name, name, "owner@example.com", inferenceT0); err != nil {
		t.Fatal(err)
	}
	return &Account{ID: id, Sqid: name}
}

// inferenceHex is n lower-case hex characters drawn from seed.
func inferenceHex(seed string, n int) string {
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:])[:n]
}

// inferenceApp creates app in acct with an inference row and returns its
// lifetime.
func inferenceApp(t *testing.T, st *Store, acct *Account, app string, enabled bool, phase string) string {
	t.Helper()
	if ok, err := st.CreateAppIn(acct.ID, app, "owner@example.com", inferenceT0); err != nil || !ok {
		t.Fatalf("CreateAppIn(%s/%s) = %v, %v", acct.Sqid, app, ok, err)
	}
	lt := inferenceAppLifetime(t, st, acct.ID, app)
	inferenceRow(t, st, lt, acct.ID, app, enabled, phase)
	return lt
}

// inferenceRow inserts an inference_apps row with one well-formed
// credential, op 1.
func inferenceRow(t *testing.T, st *Store, lifetime string, accountID int64, app string, enabled bool, phase string) {
	t.Helper()
	creds, err := json.Marshal([]inferenceCredential{{Generation: inferenceHex("gen"+lifetime, 16),
		Hash: inferenceHex("hash"+lifetime, 64), IssuedAt: inferenceT0.Unix()}})
	if err != nil {
		t.Fatal(err)
	}
	on := 0
	if enabled {
		on = 1
	}
	if _, err := st.db.Exec(`INSERT INTO inference_apps (lifetime, account_id, app, enabled, incarnation, credentials, op, phase)
VALUES (?, ?, ?, ?, ?, ?, 1, ?)`, lifetime, accountID, app, on, inferenceHex("inc"+lifetime, 16), string(creds), phase); err != nil {
		t.Fatal(err)
	}
}

// inferenceCreditRow fixes sqid's currency if unset and writes one credit
// at at, returning its id.
func inferenceCreditRow(t *testing.T, st *Store, sqid, currency string, amount int64, at time.Time) string {
	t.Helper()
	ctx := context.Background()
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO inference_accounts (account_sqid, currency, fixed_at) VALUES (?, ?, ?)`,
		sqid, currency, at.Unix()); err != nil {
		t.Fatal(err)
	}
	id, err := newInferenceCreditID()
	if err != nil {
		t.Fatal(err)
	}
	if err := insertInferenceCreditRowTx(ctx, tx, inferenceCredit{ID: id, AccountSqid: sqid, Amount: inference.Micro(amount),
		Currency: currency, Operator: "ops@example.com", CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return id
}

// inferenceAliasRow writes a valid alias.
func inferenceAliasRow(t *testing.T, st *Store, name string, inputCap int64) {
	t.Helper()
	if _, err := st.db.Exec(`INSERT INTO inference_aliases (name, vendor, model, input_cap, max_tokens_default, max_tokens_cap)
VALUES (?, 'openai', 'gpt-test', ?, 1000, 4000)
ON CONFLICT (name) DO UPDATE SET input_cap = excluded.input_cap`, name, inputCap); err != nil {
		t.Fatal(err)
	}
}

// inferencePriceRow writes one price row (currency "vendor" is VendorUSD).
func inferencePriceRow(t *testing.T, st *Store, alias, currency string, input, version int64) {
	t.Helper()
	if _, err := st.db.Exec(`INSERT INTO inference_prices (alias, currency, input, cached_input, output, version)
VALUES (?, ?, ?, 0, ?, ?)
ON CONFLICT (alias, currency) DO UPDATE SET input = excluded.input, version = excluded.version`,
		alias, currency, input, input*4, version); err != nil {
		t.Fatal(err)
	}
}

func inferenceExec(t *testing.T, st *Store, q string, args ...any) {
	t.Helper()
	if _, err := st.db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// inferenceProject is the projection at now, in its own read transaction.
func inferenceProject(t *testing.T, st *Store, now time.Time) authority.Object {
	t.Helper()
	ctx := context.Background()
	tx, err := st.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	o, err := inferenceProjectTx(ctx, tx, now, inferenceTestBox)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func inferenceState(t *testing.T, st *Store) inferencePublishState {
	t.Helper()
	p, err := st.inferencePublishStateContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func inferencePhaseOf(t *testing.T, st *Store, lifetime string) string {
	t.Helper()
	var phase string
	if err := st.db.QueryRow(`SELECT phase FROM inference_apps WHERE lifetime = ?`, lifetime).Scan(&phase); err != nil {
		t.Fatal(err)
	}
	return phase
}

// inferenceTickOn is one publisher tick on s, as the worker runs it.
func inferenceTickOn(s *Server) error {
	return s.jobs.Run(context.Background(), "StartInferencePublisher", s.inferencePublisherPass)
}

// inferenceBucketObject is the bucket's authority object, opened under
// the console's key; ok false when absent.
func inferenceBucketObject(t *testing.T, f *inferenceFx) (authority.Object, []byte, bool) {
	t.Helper()
	wire, _, err := f.rel.Get(context.Background(), authority.Key)
	if errors.Is(err, os.ErrNotExist) {
		return authority.Object{}, nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	o, err := authority.Open(f.srv.cfg.Key.Public().(ed25519.PublicKey), wire)
	if err != nil {
		t.Fatalf("the bucket's object does not open: %v", err)
	}
	return o, wire, true
}

// inferencePlant writes wire at authority.Key, over whatever is there.
func inferencePlant(t *testing.T, f *inferenceFx, wire []byte) {
	t.Helper()
	ctx := context.Background()
	_, etag, err := f.rel.Get(ctx, authority.Key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := f.rel.Put(ctx, authority.Key, wire, etag); err != nil {
		t.Fatal(err)
	}
}

// inferencePlanted is a validly shaped object at rev signed with key,
// carrying one app and one credit for account ghost.
func inferencePlanted(t *testing.T, key ed25519.PrivateKey, rev uint64) []byte {
	t.Helper()
	o := authority.Object{V: 1, Revision: rev, SignedAt: inferenceT0, ExpiresAt: inferenceT0.Add(time.Hour), GatewayBox: inferenceTestBox,
		Apps: []authority.App{{Account: "ghost", App: "phantom", Incarnation: inferenceHex("inc-ghost", 16),
			Credentials: []authority.Credential{{Generation: inferenceHex("gen-ghost", 16), Hash: inferenceHex("hash-ghost", 64)}}}},
		Accounts: map[string]authority.AccountState{"ghost": {Currency: "eur"}},
		Credits:  []authority.Credit{{ID: inferenceHex("credit-ghost", 32), Account: "ghost", Currency: "eur", Amount: 999, At: inferenceT0}}}
	wire, err := authority.Sign(key, o)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// inferenceNormalized is o as a comparison sees it: no revision or times,
// empty lists and maps nil, sell prices without their version, credit
// times in one representation.
func inferenceNormalized(o authority.Object) authority.Object {
	o.Revision, o.SignedAt, o.ExpiresAt = 0, time.Time{}, time.Time{}
	if len(o.Apps) == 0 {
		o.Apps = nil
	}
	apps := slices.Clone(o.Apps)
	for i := range apps {
		if len(apps[i].Regions) == 0 {
			apps[i].Regions = nil
		}
	}
	o.Apps = apps
	aliases := map[string]inference.Alias{}
	for k, a := range o.Aliases {
		if len(a.ReasoningEfforts) == 0 {
			a.ReasoningEfforts = nil
		}
		aliases[k] = a
	}
	o.Aliases = aliases
	byAlias := map[string]authority.AliasPrices{}
	for k, ap := range o.Prices.ByAlias {
		sell := map[string]inference.Price{}
		for c, p := range ap.Sell {
			p.Version = ""
			sell[c] = p
		}
		ap.Sell = sell
		byAlias[k] = ap
	}
	o.Prices.ByAlias = byAlias
	if o.Accounts == nil {
		o.Accounts = map[string]authority.AccountState{}
	}
	credits := []authority.Credit(nil)
	for _, c := range o.Credits {
		c.At = time.Unix(0, c.At.UnixNano()).UTC()
		credits = append(credits, c)
	}
	o.Credits = credits
	return o
}

func inferenceAppNames(o authority.Object) []string {
	var out []string
	for _, a := range o.Apps {
		out = append(out, a.Account+"/"+a.App)
	}
	return out
}

func inferenceWantEvents(t *testing.T, f *inferenceFx, step string, want ...string) {
	t.Helper()
	if got := f.bucket.take(); !slices.Equal(got, want) {
		t.Errorf("%s: events %q, want %q", step, got, want)
	}
}

func inferenceJob(t *testing.T, s *Server) JobStatus {
	t.Helper()
	st, ok := jobStatusOf(s, "StartInferencePublisher")
	if !ok {
		t.Fatal("no StartInferencePublisher job recorded")
	}
	return st
}

// inferenceKillLease marks l lost the way a real lease reports it: Err set
// and Lost closed.
func inferenceKillLease(l *fakePolicyLease) {
	if l == nil {
		return
	}
	l.set(errors.New("lease lost"), time.Now(), nil)
	select {
	case <-l.lost:
	default:
		close(l.lost)
	}
}

// inferenceLatestLease is the last lease l handed out, nil when none.
func inferenceLatestLease(l *fakePolicyLeaser) *fakePolicyLease {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.leases) == 0 {
		return nil
	}
	return l.leases[len(l.leases)-1]
}

// TestInferenceProjectionReadsOnlyTables (signing test 1, astra R1-1):
// nothing the console signs is read from the bucket. The only Get during a
// publication is authority.Key's; a planted, validly signed lower-revision
// object and a planted app inference record both appear nowhere in the
// next object; the projection takes no store and is no Server method.
func TestInferenceProjectionReadsOnlyTables(t *testing.T) {
	f := newInferenceFx(t, false)
	acct := inferenceAccount(t, f.st, "shopco")
	inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
	own := inferenceCreditRow(t, f.st, acct.Sqid, "eur", 5_000_000, inferenceT0)
	inferenceExec(t, f.st, `UPDATE inference_publish SET revision = 5 WHERE id = 1`)
	inferencePlant(t, f, inferencePlanted(t, f.srv.cfg.Key, 3))
	ctx := context.Background()
	if _, err := f.rel.Put(ctx, "apps/ghost/phantom/inference.json",
		[]byte(`{"account":"ghost","app":"phantom","credentials":[{"generation":"00","hash":"00"}]}`), ""); err != nil {
		t.Fatal(err)
	}
	f.bucket.mu.Lock()
	f.bucket.strict = true
	f.bucket.mu.Unlock()

	res, err := f.srv.publishInference(ctx, soleInferenceHold, false)
	if err != nil || !res.Wrote || res.Revision != 6 {
		t.Fatalf("publishInference = %+v, %v; want revision 6 written", res, err)
	}
	f.bucket.mu.Lock()
	foreign := f.bucket.foreign
	f.bucket.mu.Unlock()
	if len(foreign) != 0 {
		t.Errorf("the publication read other keys: %q", foreign)
	}
	o, wire, _ := inferenceBucketObject(t, f)
	if got := inferenceAppNames(o); !slices.Equal(got, []string{"shopco/shop"}) {
		t.Errorf("apps = %q, want the table's shopco/shop only", got)
	}
	if len(o.Credits) != 1 || o.Credits[0].ID != own {
		t.Errorf("credits = %+v, want the table's %s only", o.Credits, own)
	}
	if _, ok := o.Accounts["ghost"]; ok {
		t.Error("the planted object's account reached the signed object")
	}
	payload := inferenceWirePayload(t, wire)
	for _, planted := range []string{"ghost", "phantom", inferenceHex("credit-ghost", 32), inferenceHex("hash-ghost", 64)} {
		if strings.Contains(payload, planted) {
			t.Errorf("the signed payload carries the planted %q", planted)
		}
	}

	// The projection's shape: a plain function (a method could not be
	// named this way) of a context, a transaction, a clock and a box, none
	// of which reaches a store.
	ft := reflect.TypeOf(inferenceProjectTx)
	storeType := reflect.TypeOf((*release.Store)(nil)).Elem()
	want := []reflect.Type{reflect.TypeOf((*context.Context)(nil)).Elem(), reflect.TypeOf((*sql.Tx)(nil)),
		reflect.TypeOf(time.Time{}), reflect.TypeOf("")}
	if ft.NumIn() != len(want) {
		t.Fatalf("inferenceProjectTx takes %d arguments, want ctx, tx, now, box", ft.NumIn())
	}
	for i, w := range want {
		if in := ft.In(i); in != w || in.Implements(storeType) || in == reflect.TypeOf((*Server)(nil)) {
			t.Errorf("inferenceProjectTx argument %d is %v, want %v", i, in, w)
		}
	}
}

// inferenceWirePayload is the decoded payload of a signed object.
func inferenceWirePayload(t *testing.T, wire []byte) string {
	t.Helper()
	var w struct{ Payload, Sig string }
	if err := json.Unmarshal(wire, &w); err != nil {
		t.Fatal(err)
	}
	b, err := base64.StdEncoding.DecodeString(w.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestInferencePublishBehindEdge (Review Focus 1): the bucket at the
// database's revision is re-signed at +1; one above it makes the console
// behind and writes nothing, now and on later ticks; an object that does
// not verify counts as 0 and is overwritten at the database's revision + 1.
func TestInferencePublishBehindEdge(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) *inferenceFx {
		f := newInferenceFx(t, false)
		acct := inferenceAccount(t, f.st, "edgeco")
		inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
		inferenceExec(t, f.st, `UPDATE inference_publish SET revision = 4 WHERE id = 1`)
		return f
	}

	t.Run("equal", func(t *testing.T) {
		f := setup(t)
		inferencePlant(t, f, inferencePlanted(t, f.srv.cfg.Key, 4))
		res, err := f.srv.publishInference(ctx, soleInferenceHold, false)
		if err != nil || res.Revision != 5 || !res.Wrote {
			t.Fatalf("publishInference = %+v, %v; want revision 5 written", res, err)
		}
		if o, _, _ := inferenceBucketObject(t, f); o.Revision != 5 {
			t.Errorf("bucket revision %d, want 5", o.Revision)
		}
		if st := inferenceState(t, f.st); st.BehindSince != 0 {
			t.Errorf("behind_since %d after an equal revision", st.BehindSince)
		}
	})

	t.Run("ahead", func(t *testing.T) {
		f := setup(t)
		planted := inferencePlanted(t, f.srv.cfg.Key, 5)
		inferencePlant(t, f, planted)
		f.bucket.take()
		_, err := f.srv.publishInference(ctx, soleInferenceHold, false)
		if !errors.Is(err, errInferenceBehind) {
			t.Fatalf("publishInference = %v, want errInferenceBehind", err)
		}
		inferenceWantEvents(t, f, "found ahead", "get")
		st := inferenceState(t, f.st)
		if st.BehindSince != inferenceT0.Unix() || st.BehindSeenAt != inferenceT0.Unix() || st.Revision != 4 {
			t.Errorf("state %+v, want behind since and seen at t0, revision 4", st)
		}
		f.clock.add(time.Minute)
		err = inferenceTickOn(f.srv)
		if !errors.Is(err, errInferenceBehind) || err.Error() != inferenceBehindText {
			t.Errorf("a later tick = %v, want the D line", err)
		}
		inferenceWantEvents(t, f, "later tick")
		if st := inferenceState(t, f.st); st.BehindSince != inferenceT0.Unix() {
			t.Errorf("behind_since moved to %d", st.BehindSince)
		}
		if _, wire, _ := inferenceBucketObject(t, f); !bytes.Equal(wire, planted) {
			t.Error("the bucket's bytes changed while behind")
		}
	})

	for _, c := range []struct {
		name string
		wire func(t *testing.T, f *inferenceFx) []byte
	}{
		{"wrong key", func(t *testing.T, f *inferenceFx) []byte {
			_, other, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			return inferencePlanted(t, other, 1000)
		}},
		{"wrong domain", func(t *testing.T, f *inferenceFx) []byte {
			var w struct {
				Payload string `json:"payload"`
				Sig     string `json:"sig"`
			}
			if err := json.Unmarshal(inferencePlanted(t, f.srv.cfg.Key, 1000), &w); err != nil {
				t.Fatal(err)
			}
			w.Sig = base64.StdEncoding.EncodeToString(ed25519.Sign(f.srv.cfg.Key, []byte("carlos door keys v1\n"+w.Payload)))
			b, err := json.Marshal(w)
			if err != nil {
				t.Fatal(err)
			}
			return b
		}},
	} {
		t.Run("unverifiable "+c.name, func(t *testing.T) {
			f := setup(t)
			inferencePlant(t, f, c.wire(t, f))
			var logs syncBuffer
			restore := captureLogTo(&logs)
			res, err := f.srv.publishInference(ctx, soleInferenceHold, false)
			restore()
			if err != nil || res.Revision != 5 {
				t.Fatalf("publishInference = %+v, %v; want the unverifiable object overwritten at 5", res, err)
			}
			if o, _, _ := inferenceBucketObject(t, f); o.Revision != 5 {
				t.Errorf("bucket revision %d, want 5", o.Revision)
			}
			if want := "the list in the bucket does not verify ("; !strings.Contains(logs.String(), want) ||
				!strings.Contains(logs.String(), "overwriting it at revision 5") {
				t.Errorf("log %q, want the log.unverifiable line at revision 5", logs.String())
			}
		})
	}
}

// TestInferenceProjectionLiveOnly (Review Focus 2): one enabled row each,
// and only the live identity is signed. Each excluded fixture isolates one
// predicate of the join, and a failure names it.
func TestInferenceProjectionLiveOnly(t *testing.T) {
	f := newInferenceFx(t, false)
	st := f.st
	a := inferenceAccount(t, st, "liveco")
	inferenceApp(t, st, a, "live", true, inferencePhaseDone)
	inferenceApp(t, st, a, "trashed", true, inferencePhaseDone)
	inferenceApp(t, st, a, "purged", true, inferencePhaseDone)
	orphan := inferenceApp(t, st, a, "orphan", true, inferencePhaseDone)
	oldLife := inferenceApp(t, st, a, "again", true, inferencePhaseDone)
	inferenceApp(t, st, a, "off", false, inferencePhaseDone)
	// A tombstoned account whose apps row and enabled row stay: only
	// acc.deleted_at = 0 excludes it.
	tomb := inferenceAccount(t, st, "tombco")
	inferenceApp(t, st, tomb, "shop", true, inferencePhaseDone)
	inferenceExec(t, st, `UPDATE accounts SET deleted_at = ? WHERE id = ?`, inferenceT0.Unix(), tomb.ID)
	// A renamed app: the row's lifetime and account match a live apps row
	// with another name. Only a.app = ia.app excludes it.
	if ok, err := st.CreateAppIn(a.ID, "newname", "owner@example.com", inferenceT0); err != nil || !ok {
		t.Fatal(ok, err)
	}
	inferenceRow(t, st, inferenceAppLifetime(t, st, a.ID, "newname"), a.ID, "oldname", true, inferencePhaseDone)

	before := inferenceProject(t, st, inferenceT0)

	if err := st.TrashAppRow(a.ID, "trashed", inferenceT0); err != nil {
		t.Fatal(err)
	}
	if err := st.TrashAppRow(a.ID, "purged", inferenceT0); err != nil {
		t.Fatal(err)
	}
	if err := st.PurgeAppRow(a.ID, "purged"); err != nil {
		t.Fatal(err)
	}
	// demo_claim_transfer.go's finishDemoClaimAbort deletes the apps row
	// with neither forgetAppTx nor ReapAccount: the row is an orphan.
	inferenceExec(t, st, `DELETE FROM apps WHERE account_id = ? AND app = ?`, a.ID, "orphan")
	// The same name recreated with a new lifetime: the old row's account
	// and name match, only a.lifetime = ia.lifetime excludes it.
	inferenceExec(t, st, `DELETE FROM apps WHERE account_id = ? AND app = ?`, a.ID, "again")
	if ok, err := st.CreateAppIn(a.ID, "again", "owner@example.com", inferenceT0); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if inferenceAppLifetime(t, st, a.ID, "again") == oldLife {
		t.Fatal("the recreated app kept its lifetime")
	}

	excluded := []struct{ fixture, entry string }{
		{"trashed app (a.deleted_at = 0)", "liveco/trashed"},
		{"purged app (forgetAppTx)", "liveco/purged"},
		{"orphan (demo_claim_transfer.go's delete)", "liveco/orphan"},
		{"same-name app with a new lifetime (a.lifetime = ia.lifetime)", "liveco/again"},
		{"disabled row (ia.enabled = 1)", "liveco/off"},
		{"tombstoned account (acc.deleted_at = 0)", "tombco/shop"},
		{"renamed app (a.app = ia.app)", "liveco/oldname"},
	}
	check := func(step string, o authority.Object, want ...string) {
		t.Helper()
		got := inferenceAppNames(o)
		for _, x := range excluded {
			if slices.Contains(got, x.entry) && !slices.Contains(want, x.entry) {
				t.Errorf("%s: the %s is signed (%s)", step, x.fixture, x.entry)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: apps %q, want %q", step, got, want)
		}
	}
	check("projection", inferenceProject(t, st, inferenceT0), "liveco/live")

	// Published: the live app only, and the tick's orphan pass removes the
	// orphaned row while keeping the trashed one.
	if err := inferenceTickOn(f.srv); err != nil {
		t.Fatal(err)
	}
	o, _, _ := inferenceBucketObject(t, f)
	check("signed", o, "liveco/live")
	if n := inferenceCount(t, st, `SELECT COUNT(*) FROM inference_apps WHERE lifetime = ?`, orphan); n != 0 {
		t.Errorf("the orphaned row survived the tick (%d)", n)
	}
	if n := inferenceCount(t, st, `SELECT COUNT(*) FROM inference_apps WHERE app = 'trashed'`); n != 1 {
		t.Errorf("the trashed app's row is gone (%d)", n)
	}

	// Restored, the trashed app is signed again with its existing key: the
	// projection is the one from before it was trashed, apart from the
	// purged, orphaned and recreated rows.
	if err := st.RestoreAppRow(a.ID, "trashed"); err != nil {
		t.Fatal(err)
	}
	after := inferenceProject(t, st, inferenceT0)
	check("restored", after, "liveco/live", "liveco/trashed")
	want := before
	want.Apps = nil
	for _, app := range before.Apps {
		if app.App == "live" || app.App == "trashed" {
			want.Apps = append(want.Apps, app)
		}
	}
	if inferenceContentHash(after) != inferenceContentHash(want) {
		t.Errorf("the restored app's entry differs from before it was trashed:\n before %+v\n after  %+v", want.Apps, after.Apps)
	}
}

// TestInferencePublishRecordsBeforePut: the revision and content hash are
// recorded before the Put, so a failed Put leaves the database ahead of
// the bucket, which never reads as behind.
func TestInferencePublishRecordsBeforePut(t *testing.T) {
	f := newInferenceFx(t, false)
	acct := inferenceAccount(t, f.st, "recco")
	inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
	ctx := context.Background()
	f.bucket.hooks(nil, func(context.Context, []byte) error { return errors.New("injected put failure") })
	if _, err := f.srv.publishInference(ctx, soleInferenceHold, false); err == nil {
		t.Fatal("a failed Put published")
	}
	st := inferenceState(t, f.st)
	want := inferenceContentHash(inferenceProject(t, f.st, inferenceT0))
	if st.Revision != 1 || st.ContentHash != want || st.PublishedHash != "" || st.PublishedAt != 0 || st.PublishDue <= 0 {
		t.Fatalf("after a failed Put: %+v; want revision 1, content_hash %s, nothing published, still owed", st, want)
	}
	f.bucket.hooks(nil, nil)
	res, err := f.srv.publishInference(ctx, soleInferenceHold, false)
	if err != nil || res.Revision != 2 {
		t.Fatalf("the retry = %+v, %v; want revision 2", res, err)
	}
	if st := inferenceState(t, f.st); st.BehindSince != 0 || st.PublishedHash != want || st.PublishDue != 0 {
		t.Errorf("after the retry: %+v", st)
	}
}

// TestInferencePublishCompletesCapturedRows (R3 P1-1): the record
// transaction captures every row awaiting publication, disabled ones
// included, and the Put's success marks done only those still in the
// operation it captured. A row whose operation moved on, or that reached
// publish after the capture, waits for the next publication.
func TestInferencePublishCompletesCapturedRows(t *testing.T) {
	f := newInferenceFx(t, false)
	acct := inferenceAccount(t, f.st, "rowsco")
	on := inferenceApp(t, f.st, acct, "on", true, inferencePhasePublish)
	off := inferenceApp(t, f.st, acct, "off", false, inferencePhasePublish)
	moved := inferenceApp(t, f.st, acct, "moved", true, inferencePhasePublish)
	late := inferenceApp(t, f.st, acct, "late", true, inferencePhaseDone)
	inferenceOwe(t, f.st)
	ctx := context.Background()
	var once sync.Once
	f.bucket.hooks(nil, func(context.Context, []byte) error {
		once.Do(func() {
			inferenceExec(t, f.st, `UPDATE inference_apps SET op = op + 1 WHERE lifetime = ?`, moved)
			inferenceExec(t, f.st, `UPDATE inference_apps SET phase = 'publish', op = op + 1 WHERE lifetime = ?`, late)
			inferenceOwe(t, f.st)
		})
		return nil
	})
	if res, err := f.srv.publishInference(ctx, soleInferenceHold, false); err != nil || !res.Wrote {
		t.Fatalf("publishInference = %+v, %v", res, err)
	}
	for _, c := range []struct{ name, lifetime, want string }{
		{"enabled, captured", on, inferencePhaseDone},
		{"disabled, captured", off, inferencePhaseDone},
		{"operation moved on after the capture", moved, inferencePhasePublish},
		{"reached publish after the capture", late, inferencePhasePublish},
	} {
		if got := inferencePhaseOf(t, f.st, c.lifetime); got != c.want {
			t.Errorf("%s: phase %s, want %s", c.name, got, c.want)
		}
	}
	if st := inferenceState(t, f.st); st.PublishDue <= 0 {
		t.Fatalf("publish_due %d with a row raised after the capture", st.PublishDue)
	}
	f.bucket.hooks(nil, nil)
	if _, err := f.srv.publishInference(ctx, soleInferenceHold, false); err != nil {
		t.Fatal(err)
	}
	for _, lt := range []string{moved, late} {
		if got := inferencePhaseOf(t, f.st, lt); got != inferencePhaseDone {
			t.Errorf("%s: phase %s after the next publication, want done", lt, got)
		}
	}
	if st := inferenceState(t, f.st); st.PublishDue != 0 {
		t.Errorf("publish_due %d, want 0", st.PublishDue)
	}
}

// TestInferencePublisherStateMachine (Review Focus 4): one row per
// transition, each with an event log of lease acquisitions and
// authority.Key reads and writes.
func TestInferencePublisherStateMachine(t *testing.T) {
	ctx := context.Background()
	// published sets up a console whose tables were published at t0 by a
	// holding the tick under test does not have, so a Due tick's first
	// event is its own lease acquisition.
	published := func(t *testing.T) (*inferenceFx, string) {
		f := newInferenceFx(t, true)
		acct := inferenceAccount(t, f.st, "smco")
		lt := inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
		if res, err := f.srv.publishInference(ctx, soleInferenceHold, false); err != nil || !res.Wrote {
			t.Fatalf("publish at t0 = %+v, %v", res, err)
		}
		f.bucket.take()
		return f, lt
	}

	t.Run("1 off", func(t *testing.T) {
		f := newInferenceFx(t, true)
		for _, c := range []struct {
			name, line string
			edit       func(c *Config)
		}{
			{"host claim", inferenceOffClaimLog, func(c *Config) { c.HostClaim = true }},
			{"no url", fmt.Sprintf(inferenceOffLog, inferenceNoGatewayText), func(c *Config) { c.InferenceURL = "" }},
			{"no box", fmt.Sprintf(inferenceOffLog, inferenceNoBoxText), func(c *Config) { c.InferenceBox = "" }},
			{"no key", fmt.Sprintf(inferenceOffLog, inferenceNoSigningKeyText), func(c *Config) { c.Key = nil }},
			{"no leaser", fmt.Sprintf(inferenceOffLog, policyLeaseMissingMsg), func(c *Config) { c.PolicyLease = nil }},
		} {
			saved := f.srv.cfg
			c.edit(&f.srv.cfg)
			var logs syncBuffer
			restore := captureLogTo(&logs)
			done := make(chan struct{})
			go func() { defer close(done); f.srv.RunClaimWorker(ctx, "StartInferencePublisher") }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s: the worker did not return at once", c.name)
			}
			restore()
			f.srv.cfg = saved
			var lines []string
			for _, l := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
				if strings.Contains(l, "inference publisher") {
					lines = append(lines, l)
				}
			}
			if len(lines) != 1 || !strings.HasSuffix(lines[0], c.line) {
				t.Errorf("%s: log lines %q, want one ending %q", c.name, lines, c.line)
			}
			inferenceWantEvents(t, f, c.name)
			if _, ok := jobStatusOf(f.srv, "StartInferencePublisher"); ok {
				t.Errorf("%s: the job is still listed", c.name)
			}
		}
		if f.leaser.callCount() != 0 {
			t.Errorf("an Off worker called the leaser %d times", f.leaser.callCount())
		}
	})

	t.Run("2 quiet and 3 stale", func(t *testing.T) {
		f, _ := published(t)
		f.clock.set(inferenceT0.Add(time.Minute))
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatal(err)
		}
		inferenceWantEvents(t, f, "quiet at t0+1m")
		f.clock.set(inferenceT0.Add(15 * time.Minute))
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatal(err)
		}
		inferenceWantEvents(t, f, "stale at t0+15m", "lease", "get", "put")
		if st := inferenceState(t, f.st); st.PublishDue != 0 || st.PublishedAt != inferenceT0.Add(15*time.Minute).Unix() {
			t.Errorf("after the re-sign: %+v", st)
		}
	})

	t.Run("4 failed put after a good one", func(t *testing.T) {
		f, _ := published(t)
		good := inferenceState(t, f.st).PublishedHash
		f.clock.set(inferenceT0.Add(30 * time.Second))
		credit := inferenceCreditRow(t, f.st, "smco", "eur", 1_000_000, f.clock.Now())
		f.clock.set(inferenceT0.Add(time.Minute))
		f.bucket.hooks(nil, func(context.Context, []byte) error { return errors.New("injected put failure") })
		if err := inferenceTickOn(f.srv); err == nil {
			t.Fatal("the tick with a failing Put succeeded")
		}
		if st := inferenceState(t, f.st); st.PublishedHash != good || st.PublishDue <= 0 {
			t.Fatalf("after the failed Put: published_hash %s (t0's %s), publish_due %d", st.PublishedHash, good, st.PublishDue)
		}
		f.bucket.hooks(nil, nil)
		f.clock.set(inferenceT0.Add(2 * time.Minute))
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatal(err)
		}
		o, _, _ := inferenceBucketObject(t, f)
		if len(o.Credits) != 1 || o.Credits[0].ID != credit {
			t.Errorf("credits %+v, want the t0+30s credit", o.Credits)
		}
		if st := inferenceState(t, f.st); st.PublishDue != 0 {
			t.Errorf("publish_due %d after the retry, want 0", st.PublishDue)
		}
	})

	t.Run("4b forced, equal hash, failed", func(t *testing.T) {
		f, _ := published(t)
		f.clock.set(inferenceT0.Add(time.Minute))
		f.bucket.hooks(nil, func(context.Context, []byte) error { return errors.New("injected put failure") })
		if _, err := f.srv.publishInference(ctx, soleInferenceHold, true); err == nil {
			t.Fatal("the forced publication with a failing Put succeeded")
		}
		if st := inferenceState(t, f.st); st.PublishDue <= 0 {
			t.Fatalf("publish_due %d after a failed forced publication", st.PublishDue)
		}
		f.bucket.hooks(nil, nil)
		f.bucket.take()
		f.clock.set(inferenceT0.Add(2 * time.Minute))
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatal(err)
		}
		inferenceWantEvents(t, f, "the tick after", "lease", "get", "put")
		if st := inferenceState(t, f.st); st.PublishDue != 0 {
			t.Errorf("publish_due %d, want 0", st.PublishDue)
		}
	})

	t.Run("4c too large", func(t *testing.T) {
		if testing.Short() {
			t.Skip("builds 90,000 credits (preflight F29)")
		}
		f := newInferenceFx(t, true)
		inferenceManyCredits(t, f.st, 90_000, inferenceT0)
		err := inferenceTickOn(f.srv)
		if !errors.Is(err, errInferenceTooLarge) || !errors.Is(err, authority.ErrInvalid) ||
			!strings.HasPrefix(err.Error(), "the authority object cannot be signed: invalid object: signed object is ") {
			t.Fatalf("the oversized tick = %v, want the b.unsignable line over Sign's ErrInvalid", err)
		}
		inferenceWantEvents(t, f, "the oversized tick", "lease", "get")
		st := inferenceState(t, f.st)
		if st.UnsignableHash == "" || st.UnsignableAt != inferenceT0.Unix() || st.PublishDue <= 0 ||
			!strings.Contains(st.UnsignableReason, "MaxWireBytes") {
			t.Fatalf("state %+v, want the content refused and still owed", st)
		}
		if job := inferenceJob(t, f.srv); job.State != JobFailed || job.Err != err.Error() {
			t.Errorf("job %+v, want failed with the B line", job)
		}
		for m := 1; m <= 20; m++ {
			f.clock.set(inferenceT0.Add(time.Duration(m) * time.Minute))
			if err := inferenceTickOn(f.srv); !errors.Is(err, errInferenceTooLarge) {
				t.Fatalf("tick at t0+%dm = %v, want Too large", m, err)
			}
		}
		inferenceWantEvents(t, f, "20 minutes of Too large ticks")
		f.clock.set(inferenceT0.Add(91 * 24 * time.Hour))
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatalf("the tick after the credits left the window = %v", err)
		}
		if got := f.bucket.take(); !slices.Contains(got, "put") {
			t.Errorf("events %q at t0+91d, want a put", got)
		}
		if st := inferenceState(t, f.st); st.PublishDue != 0 {
			t.Errorf("publish_due %d after publishing, want 0", st.PublishDue)
		}
	})

	t.Run("5 refused", func(t *testing.T) {
		f, _ := published(t)
		inferenceCreditRow(t, f.st, "smco", "eur", 1_000_000, inferenceT0)
		f.leaser.mu.Lock()
		f.leaser.err = &lease.HeldError{Owner: "console-b", ExpiresAt: inferenceT0.Add(time.Hour)}
		f.leaser.mu.Unlock()
		f.clock.set(inferenceT0.Add(time.Minute))
		var logs syncBuffer
		restore := captureLogTo(&logs)
		err := inferenceTickOn(f.srv)
		restore()
		if err == nil || !strings.Contains(err.Error(), "console-b") || !strings.Contains(logs.String(), "console-b") {
			t.Fatalf("refused tick = %v, log %q; want the holder named", err, logs.String())
		}
		inferenceWantEvents(t, f, "refused", "lease")
		f.leaser.mu.Lock()
		f.leaser.err = nil
		f.leaser.mu.Unlock()
		f.clock.set(inferenceT0.Add(2 * time.Minute))
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatal(err)
		}
		inferenceWantEvents(t, f, "lease free", "lease", "get", "put")
		if st := inferenceState(t, f.st); st.PublishDue != 0 {
			t.Errorf("publish_due %d, want 0", st.PublishDue)
		}
	})

	t.Run("6 lost", func(t *testing.T) {
		f, lt := published(t)
		inferenceExec(t, f.st, `UPDATE inference_apps SET phase = 'publish', op = op + 1 WHERE lifetime = ?`, lt)
		inferenceOwe(t, f.st)
		before := inferenceState(t, f.st)
		f.bucket.hooks(nil, func(ctx context.Context, _ []byte) error {
			inferenceKillLease(inferenceLatestLease(f.leaser))
			<-ctx.Done()
			return nil
		})
		f.clock.set(inferenceT0.Add(time.Minute))
		if err := inferenceTickOn(f.srv); !errors.Is(err, errInferenceLeaseLost) {
			t.Fatalf("tick = %v, want errInferenceLeaseLost", err)
		}
		if job := inferenceJob(t, f.srv); job.State != JobFailed {
			t.Errorf("job %+v, want failed", job)
		}
		st := inferenceState(t, f.st)
		if st.PublishedHash != before.PublishedHash || st.PublishedAt != before.PublishedAt || st.PublishDue != before.PublishDue {
			t.Errorf("after the lost Put: %+v, want published and due as before (%+v)", st, before)
		}
		if p := inferencePhaseOf(t, f.st, lt); p != inferencePhasePublish {
			t.Errorf("row phase %s after a lost Put, want publish", p)
		}
		f.bucket.hooks(nil, nil)
		f.clock.set(inferenceT0.Add(2 * time.Minute))
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatal(err)
		}
		if st := inferenceState(t, f.st); st.PublishDue != 0 || !strings.HasSuffix(st.Holding, "/2") {
			t.Errorf("after the next tick: %+v, want published under holding 2", st)
		}
		if p := inferencePhaseOf(t, f.st, lt); p != inferencePhaseDone {
			t.Errorf("row phase %s, want done", p)
		}
	})

	t.Run("7 behind", func(t *testing.T) {
		f, _ := published(t)
		inferenceCreditRow(t, f.st, "smco", "eur", 1_000_000, inferenceT0)
		inferenceExec(t, f.st, `UPDATE inference_publish SET behind_since = ?, behind_seen_at = ? WHERE id = 1`,
			inferenceT0.Unix(), inferenceT0.Unix())
		f.clock.set(inferenceT0.Add(time.Minute))
		err := inferenceTickOn(f.srv)
		if !errors.Is(err, errInferenceBehind) || err.Error() != inferenceBehindText {
			t.Fatalf("tick = %v, want the D line", err)
		}
		inferenceWantEvents(t, f, "behind")
		if job := inferenceJob(t, f.srv); job.State != JobFailed || job.Err != inferenceBehindText {
			t.Errorf("job %+v, want failed with the D line", job)
		}
		if _, err := f.srv.publishInference(ctx, soleInferenceHold, true); !errors.Is(err, errInferenceBehind) {
			t.Errorf("a forced publication while behind = %v, want errInferenceBehind", err)
		}
		inferenceWantEvents(t, f, "forced while behind")
	})

	t.Run("8 failed get", func(t *testing.T) {
		f, _ := published(t)
		inferenceCreditRow(t, f.st, "smco", "eur", 1_000_000, inferenceT0)
		f.bucket.hooks(func(context.Context) error { return errors.New("injected get failure") }, nil)
		f.clock.set(inferenceT0.Add(time.Minute))
		if err := inferenceTickOn(f.srv); err == nil || !strings.Contains(err.Error(), "injected get failure") {
			t.Fatalf("tick = %v, want the Get failure", err)
		}
		inferenceWantEvents(t, f, "failed get", "lease", "get")
		if st := inferenceState(t, f.st); st.PublishDue <= 0 {
			t.Errorf("publish_due %d after a failed Get", st.PublishDue)
		}
		f.bucket.hooks(nil, nil)
		f.clock.set(inferenceT0.Add(2 * time.Minute))
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatal(err)
		}
		inferenceWantEvents(t, f, "the tick after", "get", "put")
		if st := inferenceState(t, f.st); st.PublishDue != 0 {
			t.Errorf("publish_due %d, want 0", st.PublishDue)
		}
	})

	// Rows 9 to 12 (Task 5): a row left in config, resumed by the tick.
	inferenceResumeStateRows(t)
}

// inferenceOwe raises the obligation in its own transaction, as a writer
// moving a row to publish does.
func inferenceOwe(t *testing.T, st *Store) {
	t.Helper()
	ctx := context.Background()
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := inferenceOweTx(ctx, tx, "test"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// inferenceManyCredits writes n credits at at, in accounts of 16 letters
// and with the widest amounts, so the signed object passes MaxWireBytes.
func inferenceManyCredits(t *testing.T, st *Store, n int, at time.Time) {
	t.Helper()
	ctx := context.Background()
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const sqid = "manycreditsacctz"
	if _, err := tx.ExecContext(ctx, `INSERT INTO inference_accounts (account_sqid, currency) VALUES (?, 'gbp')`, sqid); err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO inference_credits (id, account_sqid, amount, currency, created_at) VALUES (?, ?, ?, 'gbp', ?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%032x", i+1)
		if _, err := stmt.ExecContext(ctx, id, sqid, -inference.Micro(999_999_999_999), inferenceCreditStamp(at.Add(time.Duration(i)+123_456_789))); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// TestInferenceObligationWriters: an AST scan of every SQL literal in the
// package's production files finds publish_due written in exactly two
// places, inferenceOweTx's raise and the success transaction's lower.
func TestInferenceObligationWriters(t *testing.T) {
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	write := regexp.MustCompile(`(?is)^\s*(UPDATE|INSERT|REPLACE|DELETE|WITH)\b`)
	writers := map[string][]string{}
	seen := 0
	for _, n := range names {
		if strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, n, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			for _, q := range sqlStringsIn(d) {
				if !strings.Contains(q, "publish_due") {
					continue
				}
				seen++
				if write.MatchString(q) {
					unit := n + ":" + declUnit(d)
					writers[unit] = append(writers[unit], q)
				}
			}
		}
	}
	if seen < 3 {
		t.Fatalf("the scan found %d literals naming publish_due; it no longer reads the package", seen)
	}
	var units []string
	for u := range writers {
		units = append(units, u)
	}
	slices.Sort(units)
	want := []string{"inference_publish.go:inferenceOweTx", "inference_publish.go:inferencePublished"}
	if !slices.Equal(units, want) {
		t.Fatalf("publish_due is written in %q, want only %q", units, want)
	}
	raise := regexp.MustCompile(`publish_due\s*=\s*publish_due\s*\+\s*1\b`)
	lower := regexp.MustCompile(`publish_due\s*=\s*publish_due\s*-\s*\?`)
	if q := strings.Join(writers[want[0]], "\n"); !raise.MatchString(q) || lower.MatchString(q) {
		t.Errorf("inferenceOweTx's SQL %q is not the +1 raise", q)
	}
	if q := strings.Join(writers[want[1]], "\n"); !lower.MatchString(q) || raise.MatchString(q) || !strings.Contains(q, "revision = ?") {
		t.Errorf("inferencePublished's SQL %q is not the fenced lower by what the attempt saw", q)
	}
	// The lower runs only after a Put the store took: its one caller is the
	// attempt, after the Put.
	callers := inferenceCallersOf(t, fset, names, "inferencePublished")
	if !slices.Equal(callers, []string{"inferencePublishAttempt"}) {
		t.Errorf("inferencePublished is called from %q, want only the attempt after its Put", callers)
	}
}

// inferenceCallersOf is the functions of the production files that call
// the method or function name.
func inferenceCallersOf(t *testing.T, fset *token.FileSet, names []string, name string) []string {
	t.Helper()
	var out []string
	for _, n := range names {
		if strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, n, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			found := false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					switch fn := c.Fun.(type) {
					case *ast.SelectorExpr:
						found = found || fn.Sel.Name == name
					case *ast.Ident:
						found = found || fn.Name == name
					}
				}
				return !found
			})
			if found {
				out = append(out, fd.Name.Name)
			}
		}
	}
	return out
}

// TestInferencePublisherStartsAndStops: the worker started the way
// cmd/console starts it runs a tick at once (one recorded run, one Put),
// one more per s.inferenceTick, and returns within 5 s of its context
// ending.
func TestInferencePublisherStartsAndStops(t *testing.T) {
	f := newInferenceFx(t, false)
	acct := inferenceAccount(t, f.st, "startco")
	inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
	puts := make(chan struct{}, 4)
	f.bucket.hooks(nil, func(context.Context, []byte) error { puts <- struct{}{}; return nil })
	f.srv.inferenceTick = make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.srv.RunClaimWorker(ctx, "StartInferencePublisher") }()
	select {
	case <-puts:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the worker made no Put within 5 s")
	}
	// The worker takes the tick only once its first run is recorded.
	select {
	case f.srv.inferenceTick <- inferenceT0.Add(time.Minute):
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the worker did not take a tick within 5 s")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker did not return within 5 s of its context ending")
	}
	st := inferenceJob(t, f.srv)
	if st.Runs != 2 {
		t.Errorf("runs %d, want 2 (the start and one tick)", st.Runs)
	}
	if n := f.bucket.okPuts(); n != 1 {
		t.Errorf("%d Puts, want 1", n)
	}
	if _, _, ok := inferenceBucketObject(t, f); !ok {
		t.Error("no object in the bucket")
	}
}

// TestInferencePublishCASRebuilds: another writer changes the object
// between the Get and the Put; the next attempt reads again, rebuilds and
// signs at a new revision, never reusing signed bytes.
func TestInferencePublishCASRebuilds(t *testing.T) {
	f := newInferenceFx(t, false)
	acct := inferenceAccount(t, f.st, "casco")
	inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
	ctx := context.Background()
	var once sync.Once
	f.bucket.hooks(nil, func(context.Context, []byte) error {
		once.Do(func() { inferencePlant(t, f, []byte(`{"payload":"","sig":""}`)) })
		return nil
	})
	res, err := f.srv.publishInference(ctx, soleInferenceHold, false)
	if err != nil || res.Revision != 2 {
		t.Fatalf("publishInference = %+v, %v; want the second attempt to win at revision 2", res, err)
	}
	inferenceWantEvents(t, f, "two attempts", "get", "put", "get", "put")
	f.bucket.mu.Lock()
	bodies := f.bucket.bodies
	f.bucket.mu.Unlock()
	if len(bodies) != 2 || bytes.Equal(bodies[0], bodies[1]) {
		t.Fatalf("Put bodies: %d, the same bytes twice: %v", len(bodies), len(bodies) == 2 && bytes.Equal(bodies[0], bodies[1]))
	}
	if o, wire, _ := inferenceBucketObject(t, f); o.Revision != 2 || !bytes.Equal(wire, bodies[1]) {
		t.Errorf("bucket at revision %d, want the second attempt's 2", o.Revision)
	}
}

// TestInferencePublishHoldingLost (Review Focus 4): the lease is lost while
// the Put is in flight; the publication is errInferenceLeaseLost, nothing
// is recorded as published, the row stays in publish, and a second console
// on the same store takes a holding of its own and finishes it.
func TestInferencePublishHoldingLost(t *testing.T) {
	f := newInferenceFx(t, true)
	acct := inferenceAccount(t, f.st, "lostco")
	lt := inferenceApp(t, f.st, acct, "shop", true, inferencePhasePublish)
	inferenceOwe(t, f.st)
	ctx := context.Background()
	hold, ref := f.srv.policyWriter(ctx)
	if ref != nil {
		t.Fatal(ref.Msg)
	}
	f.bucket.hooks(nil, func(ctx context.Context, _ []byte) error {
		inferenceKillLease(f.leaser.lease(0))
		<-ctx.Done()
		return nil
	})
	if _, err := f.srv.publishInference(ctx, hold, false); !errors.Is(err, errInferenceLeaseLost) {
		t.Fatalf("publishInference = %v, want errInferenceLeaseLost", err)
	}
	if st := inferenceState(t, f.st); st.PublishedAt != 0 || st.PublishedHash != "" || st.PublishDue <= 0 {
		t.Fatalf("after the lost Put: %+v", st)
	}
	if p := inferencePhaseOf(t, f.st, lt); p != inferencePhasePublish {
		t.Fatalf("row phase %s, want publish", p)
	}
	f.bucket.hooks(nil, nil)
	other, _ := f.another(t, true)
	hold2, ref := other.policyWriter(ctx)
	if ref != nil {
		t.Fatal(ref.Msg)
	}
	res, err := other.publishInference(ctx, hold2, false)
	if err != nil || !res.Wrote {
		t.Fatalf("the second console = %+v, %v", res, err)
	}
	if p := inferencePhaseOf(t, f.st, lt); p != inferencePhaseDone {
		t.Errorf("row phase %s after the second console published, want done", p)
	}
	if st := inferenceState(t, f.st); st.PublishedAt == 0 || st.PublishDue != 0 || !strings.HasPrefix(st.Holding, other.inferenceHolder()+"/") {
		t.Errorf("state %+v, want published by the second console", st)
	}
}

// TestInferenceDisableBeatsResign (§17): two consoles share a store and a
// bucket. A builds a re-sign carrying the app and its Put is held; B
// disables and publishes; A's Put then fails its ETag, A rebuilds from the
// tables and writes. The final object lacks the app, above B's revision.
func TestInferenceDisableBeatsResign(t *testing.T) {
	f := newInferenceFx(t, false)
	acct := inferenceAccount(t, f.st, "raceco")
	lt := inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
	ctx := context.Background()
	if _, err := f.srv.publishInference(ctx, soleInferenceHold, false); err != nil {
		t.Fatal(err)
	}
	b, _ := f.another(t, false)
	f.clock.set(inferenceT0.Add(15 * time.Minute))

	entered, release := make(chan struct{}), make(chan struct{})
	var first, releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	f.bucket.hooks(nil, func(_ context.Context, body []byte) error {
		held := false
		first.Do(func() { held = true })
		if held {
			// No t.Fatal off the test goroutine: a bad body is an error.
			var w struct{ Payload string }
			err := json.Unmarshal(body, &w)
			payload, derr := base64.StdEncoding.DecodeString(w.Payload)
			if err != nil || derr != nil || !strings.Contains(string(payload), `"app":"shop"`) {
				t.Error("A's re-sign does not carry the app")
			}
			close(entered)
			<-release
		}
		return nil
	})
	type result struct {
		res inferencePublishResult
		err error
	}
	aDone, aExited := make(chan result, 1), make(chan struct{})
	// On every exit path, a failure included, A is let go and joined
	// before the fixture closes its store.
	t.Cleanup(func() {
		letGo()
		select {
		case <-aExited:
		case <-time.After(10 * time.Second):
			t.Error("A did not return after it was released")
		}
	})
	go func() {
		defer close(aExited)
		res, err := f.srv.publishInference(ctx, soleInferenceHold, false)
		aDone <- result{res, err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("A's Put never started")
	}
	tx, err := f.st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE inference_apps SET enabled = 0, credentials = '[]', op = op + 1, phase = 'publish' WHERE lifetime = ?`, lt); err != nil {
		t.Fatal(err)
	}
	if err := inferenceOweTx(ctx, tx, "publish phase"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	bRes, err := b.publishInference(ctx, soleInferenceHold, false)
	if err != nil || !bRes.Wrote {
		t.Fatalf("B's publication = %+v, %v", bRes, err)
	}
	letGo()
	var a result
	select {
	case a = <-aDone:
	case <-time.After(5 * time.Second):
		t.Fatal("A never finished")
	}
	if a.err != nil || !a.res.Wrote || a.res.Revision <= bRes.Revision {
		t.Fatalf("A = %+v, %v; want a write above B's revision %d", a.res, a.err, bRes.Revision)
	}
	o, _, _ := inferenceBucketObject(t, f)
	if len(o.Apps) != 0 || o.Revision != a.res.Revision {
		t.Errorf("final object at revision %d carries %q; want no app at %d", o.Revision, inferenceAppNames(o), a.res.Revision)
	}
	if p := inferencePhaseOf(t, f.st, lt); p != inferencePhaseDone {
		t.Errorf("row phase %s, want done", p)
	}
}

// TestInferenceResignEvery15Minutes: with the tables unchanged, 60 ticks a
// minute apart Put 4 times; a table change Puts at the next tick.
func TestInferenceResignEvery15Minutes(t *testing.T) {
	f := newInferenceFx(t, false)
	acct := inferenceAccount(t, f.st, "resignco")
	inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
	if err := inferenceTickOn(f.srv); err != nil {
		t.Fatal(err)
	}
	base := f.bucket.okPuts()
	for m := 1; m <= 60; m++ {
		f.clock.set(inferenceT0.Add(time.Duration(m) * time.Minute))
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatalf("tick at t0+%dm: %v", m, err)
		}
	}
	if n := f.bucket.okPuts() - base; n != 4 {
		t.Errorf("%d Puts over 60 unchanged ticks, want 4", n)
	}
	inferenceAliasRow(t, f.st, "fast", 8000)
	f.clock.set(inferenceT0.Add(61 * time.Minute))
	before := f.bucket.okPuts()
	if err := inferenceTickOn(f.srv); err != nil {
		t.Fatal(err)
	}
	if n := f.bucket.okPuts() - before; n != 1 {
		t.Errorf("%d Puts at the tick after a change, want 1", n)
	}
}

// TestInferenceSignedWithUnscopedKey: the object verifies under the
// console's own release key over authority.Domain, names the configured
// box and expires an hour after it was signed.
func TestInferenceSignedWithUnscopedKey(t *testing.T) {
	f := newInferenceFx(t, false)
	acct := inferenceAccount(t, f.st, "keyco")
	inferenceApp(t, f.st, acct, "shop", true, inferencePhaseDone)
	if _, err := f.srv.publishInference(context.Background(), soleInferenceHold, false); err != nil {
		t.Fatal(err)
	}
	o, wire, _ := inferenceBucketObject(t, f)
	var w struct{ Payload, Sig string }
	if err := json.Unmarshal(wire, &w); err != nil {
		t.Fatal(err)
	}
	sig, err := base64.StdEncoding.DecodeString(w.Sig)
	if err != nil {
		t.Fatal(err)
	}
	pub := f.srv.cfg.Key.Public().(ed25519.PublicKey)
	if !ed25519.Verify(pub, []byte(authority.Domain+w.Payload), sig) {
		t.Error("the signature does not verify under the console key over authority.Domain")
	}
	if !bytes.Equal(pub, f.pub) {
		t.Error("the console key is not the deployment root's")
	}
	if o.GatewayBox != inferenceTestBox || o.GatewayBox != f.srv.cfg.InferenceBox {
		t.Errorf("gateway_box %q, want CONSOLE_INFERENCE_BOX %q", o.GatewayBox, f.srv.cfg.InferenceBox)
	}
	if o.ExpiresAt.Sub(o.SignedAt) != authority.Lifetime || inferenceLifetime != authority.Lifetime || !o.SignedAt.Equal(inferenceT0) {
		t.Errorf("signed %s, expires %s; want t0 and an hour later", o.SignedAt, o.ExpiresAt)
	}
}

// TestInferenceAuthorityKeyMovesNoScope: authority.Key is in no change
// scope (§10), so writing it bumps no app's change index.
func TestInferenceAuthorityKeyMovesNoScope(t *testing.T) {
	if scope, ok := release.ChangeScope(authority.Key); ok {
		t.Errorf("ChangeScope(%s) = %q, true; want no scope", authority.Key, scope)
	}
}
