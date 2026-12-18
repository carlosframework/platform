package console

// Plan 4 Task 5: enable, disable, key delivery, resume and drift. The
// events these tests read are inferenceBucket's, reduced by inferenceOps to
// the lease, the authority object's get and put, and each bundle's reads
// and writes.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/inference/creds"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const inferenceOpsBy = "owner@example.com"

// inferenceOpsFx is an inferenceFx that can seal: the deployment's secrets
// key, whose private half only the test holds, and account opsco with app
// shop.
type inferenceOpsFx struct {
	*inferenceFx
	priv string
	acct *Account
}

func newInferenceOpsFx(t *testing.T, leased bool) *inferenceOpsFx {
	t.Helper()
	f := newInferenceFx(t, leased)
	o := &inferenceOpsFx{inferenceFx: f, priv: inferenceArmSealing(t, f), acct: inferenceAccount(t, f.st, "opsco")}
	o.app(t, "shop")
	return o
}

// inferenceArmSealing gives f's console a deployment secrets key and
// returns its private half.
func inferenceArmSealing(t *testing.T, f *inferenceFx) string {
	t.Helper()
	pub, priv, _ := sealedFor(t, "irrelevant")
	f.srv.cfg.SecretsPub = pub
	return priv
}

// app creates name in o's account and returns its lifetime.
func (o *inferenceOpsFx) app(t *testing.T, name string) string {
	t.Helper()
	if ok, err := o.st.CreateAppIn(o.acct.ID, name, inferenceOpsBy, inferenceT0); err != nil || !ok {
		t.Fatalf("CreateAppIn(%s) = %v, %v", name, ok, err)
	}
	return inferenceAppLifetime(t, o.st, o.acct.ID, name)
}

func (o *inferenceOpsFx) enable(t *testing.T, acct *Account, app string) inferenceAppRow {
	t.Helper()
	row, err := o.srv.inferenceEnable(context.Background(), acct, app, inferenceOpsBy)
	if err != nil {
		t.Fatalf("enable %s/%s: %v", acct.Sqid, app, err)
	}
	if row == nil || !row.Enabled || row.Phase != inferencePhaseDone {
		t.Fatalf("enable %s/%s = %+v, want an enabled, done row", acct.Sqid, app, row)
	}
	return *row
}

func (o *inferenceOpsFx) disable(t *testing.T, acct *Account, app string) inferenceAppRow {
	t.Helper()
	row, err := o.srv.inferenceDisable(context.Background(), acct, app, inferenceOpsBy)
	if err != nil {
		t.Fatalf("disable %s/%s: %v", acct.Sqid, app, err)
	}
	if row == nil || row.Enabled || row.Phase != inferencePhaseDone || len(row.Credentials) != 0 {
		t.Fatalf("disable %s/%s = %+v, want a disabled, done row", acct.Sqid, app, row)
	}
	return *row
}

// overwrite is a member's own write of CARLOS_INFERENCE: a real envelope
// sealed to the app's key, which is not the one the console wrote.
func (o *inferenceOpsFx) overwrite(t *testing.T, app string) appconfig.Var {
	t.Helper()
	pub, err := appconfig.ParsePublicKey(o.srv.cfg.SecretsPub, "test")
	if err != nil {
		t.Fatal(err)
	}
	env, err := appconfig.SealBound(pub, appconfig.Binding{Account: o.acct.Sqid, App: app}, []byte("member value"))
	if err != nil {
		t.Fatal(err)
	}
	v := appconfig.Var{Kind: "secret", Envelope: env, SealedTo: appconfig.KeyFingerprint(pub)}
	if _, err := appconfig.Apply(context.Background(), o.rel, o.acct.Sqid, app, map[string]appconfig.Var{inferenceVar: v}, nil); err != nil {
		t.Fatal(err)
	}
	return v
}

func inferenceRowAt(t *testing.T, st *Store, lifetime string) inferenceAppRow {
	t.Helper()
	row, err := st.inferenceAppByLifetime(context.Background(), lifetime)
	if err != nil || row == nil {
		t.Fatalf("row %s = %+v, %v", lifetime, row, err)
	}
	return *row
}

// inferenceDelivered opens sqid/app's CARLOS_INFERENCE with priv: the value,
// the var and whether it is there. The value must be base64 of a JSON
// object with exactly url, key and identity.
func inferenceDelivered(t *testing.T, rel release.Store, priv, sqid, app string) (inferenceConfigValue, appconfig.Var, bool) {
	t.Helper()
	m, err := appconfig.Get(context.Background(), rel, sqid, app)
	if err != nil {
		t.Fatal(err)
	}
	v, ok := m.Vars[inferenceVar]
	if !ok {
		return inferenceConfigValue{}, v, false
	}
	pk, err := appconfig.ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := appconfigtest.Open(t, pk, appconfig.Binding{Account: sqid, App: app}, v.Envelope)
	if err != nil {
		t.Fatalf("open %s/%s's %s: %v", sqid, app, inferenceVar, err)
	}
	raw, err := base64.StdEncoding.DecodeString(string(plain))
	if err != nil {
		t.Fatalf("%s is not base64: %v", inferenceVar, err)
	}
	var fields map[string]string
	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) != 3 {
		t.Fatalf("%s holds %d fields (%v), want url, key and identity", inferenceVar, len(fields), err)
	}
	var val inferenceConfigValue
	if err := json.Unmarshal(raw, &val); err != nil {
		t.Fatal(err)
	}
	return val, v, true
}

// inferenceOps reduces bucket events to the lease, the authority object's
// get and put, and bundle reads and writes ("read <key>", "apply <key>").
func inferenceOps(events []string) []string {
	var out []string
	for _, e := range events {
		switch {
		case e == "lease" || e == "get" || e == "put":
			out = append(out, e)
		case strings.HasPrefix(e, "read:apps/") && strings.HasSuffix(e, "/config.json"):
			out = append(out, "read "+strings.TrimPrefix(e, "read:"))
		case strings.HasPrefix(e, "put:apps/") && strings.HasSuffix(e, "/config.json"):
			out = append(out, "apply "+strings.TrimPrefix(e, "put:"))
		}
	}
	return out
}

func inferenceWantOps(t *testing.T, f *inferenceFx, step string, want ...string) {
	t.Helper()
	if got := inferenceOps(f.bucket.take()); !slices.Equal(got, want) {
		t.Errorf("%s: events %q, want %q", step, got, want)
	}
}

func (b *inferenceBucket) logReads(on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reads = on
}

func (b *inferenceBucket) hooksOther(before func(context.Context, string) error, after func(string) error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.otherPut, b.afterOther = before, after
}

// inferenceEverSigned reports whether any authority object Put so far, from
// the n-th on, carried hash.
func inferenceEverSigned(t *testing.T, f *inferenceFx, from int, hash string) bool {
	t.Helper()
	f.bucket.mu.Lock()
	bodies := slices.Clone(f.bucket.bodies)
	f.bucket.mu.Unlock()
	for _, b := range bodies[min(from, len(bodies)):] {
		if strings.Contains(inferenceWirePayload(t, b), hash) {
			return true
		}
	}
	return false
}

func inferenceBodyCount(f *inferenceFx) int {
	f.bucket.mu.Lock()
	defer f.bucket.mu.Unlock()
	return len(f.bucket.bodies)
}

// inferenceSignedApp is the bucket object's entry for sqid/app.
func inferenceSignedApp(t *testing.T, f *inferenceFx, sqid, app string) (authority.App, bool) {
	t.Helper()
	o, _, ok := inferenceBucketObject(t, f)
	if !ok {
		t.Fatal("no authority object in the bucket")
	}
	for _, a := range o.Apps {
		if a.Account == sqid && a.App == app {
			return a, true
		}
	}
	return authority.App{}, false
}

func inferenceCountRows(t *testing.T, st *Store) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM inference_apps`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestInferenceEnableDeliversAndPublishes: the bundle var opens to {url,
// key, identity}; url is the origin plus /v1; the key parses and its hash
// is the row's credential; the identity names the row; the object signs
// that hash; the row is done; the audit names the identity, never the key.
func TestInferenceEnableDeliversAndPublishes(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	row := o.enable(t, o.acct, "shop")
	if len(row.Incarnation) != 16 || len(row.Credentials) != 1 || row.Op != 1 {
		t.Fatalf("row %+v, want a 16-hex incarnation, one credential, op 1", row)
	}
	val, v, ok := inferenceDelivered(t, o.rel, o.priv, "opsco", "shop")
	if !ok {
		t.Fatalf("no %s in the bundle", inferenceVar)
	}
	if val.URL != "https://inference.example.com/v1" {
		t.Errorf("url %q, want the origin plus /v1", val.URL)
	}
	k, err := creds.ParseAppKey(val.Key)
	if err != nil {
		t.Fatalf("the key does not parse: %v", err)
	}
	cred := row.Credentials[0]
	if k.Account != "opsco" || k.App != "shop" || k.Generation != cred.Generation || creds.Hash(k.Secret) != cred.Hash {
		t.Errorf("key %s/%s gen %s hash %s; row credential %+v", k.Account, k.App, k.Generation, creds.Hash(k.Secret), cred)
	}
	if want := inferenceIdentity("opsco", "shop", row.Incarnation, cred.Generation); val.Identity != want {
		t.Errorf("identity %q, want %q", val.Identity, want)
	}
	if row.IssuedDigest != relayEnvelopeDigest(v.Envelope) || row.SealedTo != v.SealedTo || v.SealedTo != o.srv.expectedSecretsFP() {
		t.Errorf("issued_digest %s sealed_to %s; the var's digest %s sealed to %s", row.IssuedDigest, row.SealedTo,
			relayEnvelopeDigest(v.Envelope), v.SealedTo)
	}
	signed, ok := inferenceSignedApp(t, o.inferenceFx, "opsco", "shop")
	if !ok || signed.Incarnation != row.Incarnation || len(signed.Credentials) != 1 ||
		signed.Credentials[0].Hash != cred.Hash || signed.Credentials[0].Generation != cred.Generation {
		t.Errorf("signed %+v, want the row's incarnation and hash", signed)
	}
	if st := inferenceState(t, o.st); st.PublishDue != 0 {
		t.Errorf("publish_due %d after the enable, want 0", st.PublishDue)
	}
	var detail string
	if err := o.st.db.QueryRow(`SELECT detail FROM audit WHERE action = 'inference-enable' AND app = 'shop'`).Scan(&detail); err != nil {
		t.Fatalf("no inference-enable audit row: %v", err)
	}
	if !strings.Contains(detail, val.Identity) || strings.Contains(detail, "cik1.") || strings.Contains(detail, k.Secret) {
		t.Errorf("audit detail %q, want the identity and never the key", detail)
	}
}

// TestInferenceEnableRepeatWritesNothing: a repeat enable of an enabled,
// done app reads its bundle once (drift) and writes nothing.
func TestInferenceEnableRepeatWritesNothing(t *testing.T) {
	o := newInferenceOpsFx(t, true)
	first := o.enable(t, o.acct, "shop")
	o.bucket.logReads(true)
	o.bucket.take()
	o.clock.set(inferenceT0.Add(time.Minute))
	again := o.enable(t, o.acct, "shop")
	if got, want := o.bucket.take(), []string{"read:" + appconfig.Key("opsco", "shop")}; !slices.Equal(got, want) {
		t.Errorf("events %q, want the one bundle read %q", got, want)
	}
	if !reflect.DeepEqual(again, first) {
		t.Errorf("row after the repeat %+v, want unchanged %+v", again, first)
	}
}

// TestInferenceReenableNewIncarnation: disable then enable gives a new
// incarnation and generation, and the old hash is in no later object.
func TestInferenceReenableNewIncarnation(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	r1 := o.enable(t, o.acct, "shop")
	from := inferenceBodyCount(o.inferenceFx)
	o.disable(t, o.acct, "shop")
	r2 := o.enable(t, o.acct, "shop")
	if r2.Incarnation == r1.Incarnation || r2.Credentials[0].Generation == r1.Credentials[0].Generation {
		t.Errorf("re-enable kept incarnation %s or generation %s", r2.Incarnation, r2.Credentials[0].Generation)
	}
	if inferenceEverSigned(t, o.inferenceFx, from, r1.Credentials[0].Hash) {
		t.Error("the first key's hash is in an object signed after the disable")
	}
	if a, ok := inferenceSignedApp(t, o.inferenceFx, "opsco", "shop"); !ok || a.Credentials[0].Hash != r2.Credentials[0].Hash {
		t.Errorf("signed %+v, want the new key", a)
	}
}

// TestInferenceEnableRefusals: each refusal answers its approved text and
// writes nothing to the bundle, the tables or the authority object.
func TestInferenceEnableRefusals(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, o *inferenceOpsFx)
		want  string
		is    error
	}{
		{"no url", func(t *testing.T, o *inferenceOpsFx) { o.srv.cfg.InferenceURL = "" }, inferenceNoGatewayText, errInferenceNoGateway},
		{"no box", func(t *testing.T, o *inferenceOpsFx) { o.srv.cfg.InferenceBox = "" }, inferenceNoBoxText, errInferenceNoBox},
		{"no key", func(t *testing.T, o *inferenceOpsFx) { o.srv.cfg.Key = nil }, inferenceNoSigningKeyText, errInferenceNoSigningKey},
		{"behind", func(t *testing.T, o *inferenceOpsFx) {
			inferenceExec(t, o.st, `UPDATE inference_publish SET behind_since = ? WHERE id = 1`, inferenceT0.Unix())
		}, inferenceBehindEnableText, errInferenceBehind},
		{"undeliverable tcp route", func(t *testing.T, o *inferenceOpsFx) {
			o.addRoute(t, registry.Route{Host: "x.shop.example.com", App: "shop", Account: "opsco",
				Kind: "service", Addr: "10.0.0.5:8080", Status: "ready"})
		}, fmt.Sprintf(inferenceUndeliverableText, "x.shop.example.com"), errInferenceUndelivered},
		{"no secrets key", func(t *testing.T, o *inferenceOpsFx) { o.srv.cfg.SecretsPub = "" }, inferenceNoSealKeyText, errInferenceNoSealKey},
		{"keyless fleet", func(t *testing.T, o *inferenceOpsFx) {
			reg, err := registry.Open(o.regPath)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := reg.CreateFleet(registry.Fleet{Name: "home", Account: "opsco", Bucket: "home-data"}); err != nil || !ok {
				t.Fatalf("CreateFleet = %v, %v", ok, err)
			}
			if err := o.st.SetAppPlacement(o.acct.ID, "shop", "fleet/home"); err != nil {
				t.Fatal(err)
			}
		}, fmt.Sprintf(inferenceKeylessFleetText, "home", "shop", "home"), errInferenceKeylessFleet},
		{"trashed app", func(t *testing.T, o *inferenceOpsFx) {
			if err := o.st.TrashAppRow(o.acct.ID, "shop", inferenceT0); err != nil {
				t.Fatal(err)
			}
		}, fmt.Sprintf(inferenceNoAppText, "shop"), errInferenceNoApp},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := newInferenceOpsFx(t, true)
			c.setup(t, o)
			before := inferenceState(t, o.st)
			o.bucket.take()
			row, err := o.srv.inferenceEnable(ctx, o.acct, "shop", inferenceOpsBy)
			if row != nil || err == nil || err.Error() != c.want || !errors.Is(err, c.is) {
				t.Fatalf("enable = %+v, %v; want %q (errors.Is %v)", row, err, c.want, c.is)
			}
			// Only the route check runs after the holding (step 3); every
			// other refusal comes before the lease is asked for.
			for _, e := range inferenceOps(o.bucket.take()) {
				if e != "lease" || !errors.Is(c.is, errInferenceUndelivered) {
					t.Errorf("a refused enable made bucket call %q", e)
				}
			}
			if n := inferenceCountRows(t, o.st); n != 0 {
				t.Errorf("%d inference_apps rows after a refusal", n)
			}
			if _, _, ok := inferenceDelivered(t, o.rel, o.priv, "opsco", "shop"); ok {
				t.Error("a refused enable delivered a key")
			}
			if _, _, ok := inferenceBucketObject(t, o.inferenceFx); ok {
				t.Error("a refused enable wrote an authority object")
			}
			if after := inferenceState(t, o.st); after != before {
				t.Errorf("publish state %+v after a refusal, want %+v", after, before)
			}
		})
	}
}

// TestInferenceEnableInterrupted: the bundle write lands but its answer is
// lost; the row stays in config; the tick's resume mints a fresh
// generation; the object signs the delivered key, and the first key was
// never signed.
func TestInferenceEnableInterrupted(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	ctx := context.Background()
	lt := inferenceAppLifetime(t, o.st, o.acct.ID, "shop")
	key := appconfig.Key("opsco", "shop")
	o.bucket.hooksOther(nil, func(k string) error {
		if k == key {
			return errors.New("injected: the answer to the bundle write was lost")
		}
		return nil
	})
	if _, err := o.srv.inferenceEnable(ctx, o.acct, "shop", inferenceOpsBy); err == nil || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("enable = %v, want the injected failure", err)
	}
	o.bucket.hooksOther(nil, nil)
	first := inferenceRowAt(t, o.st, lt)
	if first.Phase != inferencePhaseConfig || !first.Enabled {
		t.Fatalf("row %+v after the interrupted enable, want enabled in config", first)
	}
	val, _, ok := inferenceDelivered(t, o.rel, o.priv, "opsco", "shop")
	if k, err := creds.ParseAppKey(val.Key); !ok || err != nil || k.Generation != first.Credentials[0].Generation {
		t.Fatalf("delivered %v %v, want the first key in the bundle", ok, err)
	}

	o.clock.set(inferenceT0.Add(time.Minute))
	if err := inferenceTickOn(o.srv); err != nil {
		t.Fatalf("the resuming tick = %v", err)
	}
	row := inferenceRowAt(t, o.st, lt)
	if row.Phase != inferencePhaseDone || row.Incarnation != first.Incarnation ||
		row.Credentials[0].Generation == first.Credentials[0].Generation {
		t.Fatalf("row %+v after the resume, want done, the same incarnation, a fresh generation", row)
	}
	val, _, _ = inferenceDelivered(t, o.rel, o.priv, "opsco", "shop")
	k, err := creds.ParseAppKey(val.Key)
	if err != nil {
		t.Fatal(err)
	}
	signed, _ := inferenceSignedApp(t, o.inferenceFx, "opsco", "shop")
	if creds.Hash(k.Secret) != row.Credentials[0].Hash || signed.Credentials[0].Hash != row.Credentials[0].Hash {
		t.Errorf("bundle key hash %s, row %s, signed %+v: want one key", creds.Hash(k.Secret), row.Credentials[0].Hash, signed)
	}
	if inferenceEverSigned(t, o.inferenceFx, 0, first.Credentials[0].Hash) {
		t.Error("the first key's hash was signed")
	}
}

// TestInferenceDisableRetiresFirst: the bundle cannot be read, so the
// removal fails; the disable still publishes an object without the
// credential and answers the cleanup line; the row waits in config with its
// error; once the bundle reads again, the tick 5 minutes on removes the var
// and marks the row done.
func TestInferenceDisableRetiresFirst(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	ctx := context.Background()
	lt := inferenceAppLifetime(t, o.st, o.acct.ID, "shop")
	enabled := o.enable(t, o.acct, "shop")
	key := appconfig.Key("opsco", "shop")
	good, etag, err := o.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.rel.Put(ctx, key, []byte("{not json"), etag); err != nil {
		t.Fatal(err)
	}

	o.clock.set(inferenceT0.Add(time.Minute))
	from := inferenceBodyCount(o.inferenceFx)
	row, err := o.srv.inferenceDisable(ctx, o.acct, "shop", inferenceOpsBy)
	const head = "disabled, but removing CARLOS_INFERENCE from the app's config failed: "
	const tail = "; the key is retired either way, and the console retries the removal every 5 minutes"
	if err == nil || !errors.Is(err, errInferenceAccepted) || !strings.HasPrefix(err.Error(), head) || !strings.HasSuffix(err.Error(), tail) {
		t.Fatalf("disable = %v, want the cleanup line", err)
	}
	if inferenceBodyCount(o.inferenceFx) == from || inferenceEverSigned(t, o.inferenceFx, from, enabled.Credentials[0].Hash) {
		t.Error("the disable published nothing, or an object with the retired credential")
	}
	if _, ok := inferenceSignedApp(t, o.inferenceFx, "opsco", "shop"); ok {
		t.Error("the object the disable published still names the app")
	}
	if row == nil || row.Enabled || row.Phase != inferencePhaseConfig || len(row.Credentials) != 0 ||
		row.ResumeError == "" || row.ResumeFailedAt != inferenceT0.Add(time.Minute).Unix() {
		t.Fatalf("row %+v, want disabled in config with the cleanup error", row)
	}

	_, etag, err = o.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.rel.Put(ctx, key, good, etag); err != nil {
		t.Fatal(err)
	}
	o.bucket.logReads(true)
	o.bucket.take()
	for m := 2; m <= 5; m++ {
		o.clock.set(inferenceT0.Add(time.Duration(m) * time.Minute))
		if err := inferenceTickOn(o.srv); err != nil {
			t.Fatalf("tick at t0+%dm = %v", m, err)
		}
		inferenceWantOps(t, o.inferenceFx, fmt.Sprintf("t0+%dm, inside the retry wait", m))
	}
	o.clock.set(inferenceT0.Add(6 * time.Minute))
	if err := inferenceTickOn(o.srv); err != nil {
		t.Fatalf("the retry tick = %v", err)
	}
	inferenceWantOps(t, o.inferenceFx, "the retry at t0+6m", "read "+key, "read "+key, "apply "+key, "get", "put")
	if row := inferenceRowAt(t, o.st, lt); row.Phase != inferencePhaseDone || row.ResumeError != "" || row.ResumeFailedAt != 0 {
		t.Errorf("row %+v after the retry, want done with no error", row)
	}
	if _, _, ok := inferenceDelivered(t, o.rel, o.priv, "opsco", "shop"); ok {
		t.Errorf("%s is still in the bundle", inferenceVar)
	}
}

// inferenceWorker drives the real publisher worker (RunClaimWorker, ticked
// through s.inferenceTick) one run at a time. Its clock is t0 plus one
// minute per completed run, and each run stops at the detection seam until
// the test lets it go, so the events between two stops are exactly one
// run's and the job status is the finished run's. The worker's one-minute
// ticker is off (s.inferenceTicker), and next takes a run the worker
// started on its own as the next run all the same, so a real tick can
// never leave the test blocked on a tick the worker is not taking.
type inferenceWorker struct {
	t       *testing.T
	f       *inferenceFx
	s       *Server
	entered chan struct{}
	release chan struct{}
	cancel  context.CancelFunc
	done    chan struct{}
}

func startInferenceWorker(t *testing.T, f *inferenceFx, s *Server) *inferenceWorker {
	t.Helper()
	w := &inferenceWorker{t: t, f: f, s: s, entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	s.inferenceNow = func() time.Time {
		st, _ := jobStatusOf(s, "StartInferencePublisher")
		return inferenceT0.Add(time.Duration(st.Runs) * time.Minute)
	}
	s.inferenceAfterDetect = func() {
		w.entered <- struct{}{}
		<-w.release
	}
	s.inferenceTick = make(chan time.Time)
	s.inferenceTicker = func() (<-chan time.Time, func()) { return nil, func() {} }
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	f.bucket.take()
	go func() { defer close(w.done); s.RunClaimWorker(ctx, "StartInferencePublisher") }()
	t.Cleanup(w.stop)
	w.wait()
	return w
}

func (w *inferenceWorker) wait() {
	w.t.Helper()
	select {
	case <-w.entered:
	case <-time.After(5 * time.Second):
		w.t.Fatal("the worker did not reach its next run within 5 s")
	}
}

// next lets the stopped run finish, ticks once (or takes the run the
// worker started on a tick of its own), stops the next run at its seam and
// returns the finished run's events. The clock counts runs, so either way
// the next run is the next minute.
func (w *inferenceWorker) next() []string {
	w.t.Helper()
	w.release <- struct{}{}
	select {
	case w.s.inferenceTick <- time.Time{}:
		w.wait()
	case <-w.entered:
	case <-time.After(5 * time.Second):
		w.t.Fatal("the worker did not take a tick within 5 s")
	}
	return w.f.bucket.take()
}

func (w *inferenceWorker) stop() {
	if w.cancel == nil {
		return
	}
	w.cancel()
	w.cancel = nil
	for {
		select {
		case <-w.done:
			return
		case <-w.entered:
		case w.release <- struct{}{}:
		case <-time.After(5 * time.Second):
			w.t.Error("the worker did not stop within 5 s")
			return
		}
	}
}

// TestInferenceResumeFailureIsolated (R2 P1-2): apps A, B and C are enabled
// and published; A's bundle no longer parses; A and B are left in config
// (disabled past disable's first transaction, or, the second time, A an
// interrupted enable). The worker, restarted, resumes them: A fails alone,
// B and the publication go on; A waits 5 minutes between attempts and
// never holds the publication back.
func TestInferenceResumeFailureIsolated(t *testing.T) {
	for _, enabledA := range []bool{false, true} {
		t.Run(fmt.Sprintf("A enabled %v", enabledA), func(t *testing.T) {
			o := newInferenceOpsFx(t, true)
			ctx := context.Background()
			lts := map[string]string{}
			o.clock.set(inferenceT0.Add(-time.Hour))
			for _, app := range []string{"appa", "appb", "appc"} {
				lts[app] = o.app(t, app)
				o.enable(t, o.acct, app)
			}
			keyA, keyB := appconfig.Key("opsco", "appa"), appconfig.Key("opsco", "appb")
			_, etag, err := o.rel.Get(ctx, keyA)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := o.rel.Put(ctx, keyA, []byte("{not json"), etag); err != nil {
				t.Fatal(err)
			}
			if enabledA {
				inferenceExec(t, o.st, `UPDATE inference_apps SET phase = 'config', op = op + 1 WHERE lifetime = ?`, lts["appa"])
			} else if _, err := o.srv.inferenceRetireTx(ctx, lts["appa"], inferenceRowAt(t, o.st, lts["appa"]).Op); err != nil {
				t.Fatal(err)
			}
			if _, err := o.srv.inferenceRetireTx(ctx, lts["appb"], inferenceRowAt(t, o.st, lts["appb"]).Op); err != nil {
				t.Fatal(err)
			}

			s, _ := o.another(t, true) // the console restarted: no holding yet
			o.bucket.logReads(true)
			w := startInferenceWorker(t, o.inferenceFx, s)

			// Tick 1 (minute 0).
			got := inferenceOps(w.next())
			want := []string{"lease", "read " + keyA, "read " + keyB, "read " + keyB, "apply " + keyB, "get", "put"}
			if !slices.Equal(got, want) {
				t.Errorf("tick 1: events %q, want %q", got, want)
			}
			job := inferenceJob(t, s)
			if job.State != JobFailed || !strings.Contains(job.Err, "opsco/appa") ||
				strings.Contains(job.Err, "appb") || strings.Contains(job.Err, "appc") {
				t.Errorf("tick 1: job %+v, want failed naming A only", job)
			}
			names := inferenceAppNames(inferenceObject(t, o.inferenceFx))
			if wantNames := []string{"opsco/appc"}; enabledA {
				if !slices.Equal(names, []string{"opsco/appa", "opsco/appc"}) {
					t.Errorf("tick 1: object names %q, want A and C", names)
				}
			} else if !slices.Equal(names, wantNames) {
				t.Errorf("tick 1: object names %q, want %q", names, wantNames)
			}
			a, b := inferenceRowAt(t, o.st, lts["appa"]), inferenceRowAt(t, o.st, lts["appb"])
			if b.Phase != inferencePhaseDone || a.Phase != inferencePhaseConfig || a.ResumeError == "" || a.ResumeFailedAt != inferenceT0.Unix() {
				t.Errorf("tick 1: A %+v, B %+v; want B done, A in config with its error", a, b)
			}

			gen := ""
			if enabledA {
				gen = a.Credentials[0].Generation
			}
			var puts []int
			for m := 1; m <= 30; m++ {
				got := inferenceOps(w.next())
				readA := slices.Contains(got, "read "+keyA)
				if readA != (m%5 == 0) {
					t.Errorf("minute %d: read A %v (events %q), want a read every 5 minutes only", m, readA, got)
				}
				if slices.Contains(got, "put") {
					puts = append(puts, m)
				}
				job := inferenceJob(t, s)
				if failed := job.State == JobFailed; failed != (m%5 == 0) || (failed && !strings.Contains(job.Err, "opsco/appa")) {
					t.Errorf("minute %d: job %+v, want failed naming A every 5 minutes only", m, job)
				}
				if enabledA {
					now := inferenceRowAt(t, o.st, lts["appa"]).Credentials[0].Generation
					if m%5 != 0 && now != gen {
						t.Errorf("minute %d: A's generation moved between retries (%s to %s)", m, gen, now)
					}
					gen = now
				}
			}
			if !enabledA && !slices.Equal(puts, []int{15, 30}) {
				t.Errorf("puts at minutes %v, want 15 and 30", puts)
			}
		})
	}
}

// inferenceObject is the bucket's authority object, which must be there.
func inferenceObject(t *testing.T, f *inferenceFx) authority.Object {
	t.Helper()
	o, _, ok := inferenceBucketObject(t, f)
	if !ok {
		t.Fatal("no authority object in the bucket")
	}
	return o
}

// TestInferenceDisableWhileBehind: behind the bucket, or with no gateway
// (preflight F8), the credential still leaves the tables and the bundle;
// no object is read or written; the answer is b.disabled_unpublished.
// Behind, the row stays owed to the next publication; with no gateway no
// publication ever runs, so the door finishes it (Fable final P2-1).
func TestInferenceDisableWhileBehind(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(o *inferenceOpsFx)
		is    error
		phase string
	}{
		{"behind", func(o *inferenceOpsFx) {
			inferenceExec(t, o.st, `UPDATE inference_publish SET behind_since = ? WHERE id = 1`, inferenceT0.Unix())
		}, errInferenceBehind, inferencePhasePublish},
		{"no gateway", func(o *inferenceOpsFx) { o.srv.cfg.InferenceURL = "" }, errInferenceNoGateway, inferencePhaseDone},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := newInferenceOpsFx(t, false)
			lt := inferenceAppLifetime(t, o.st, o.acct.ID, "shop")
			o.enable(t, o.acct, "shop")
			c.setup(o)
			o.bucket.take()
			row, err := o.srv.inferenceDisable(context.Background(), o.acct, "shop", inferenceOpsBy)
			if err == nil || err.Error() != inferenceDisabledUnpubText || !errors.Is(err, errInferenceAccepted) || !errors.Is(err, c.is) {
				t.Fatalf("disable = %v, want b.disabled_unpublished over %v", err, c.is)
			}
			for _, e := range inferenceOps(o.bucket.take()) {
				if e == "get" || e == "put" {
					t.Errorf("the disable read or wrote the authority object (%s)", e)
				}
			}
			if row == nil || row.Enabled || len(row.Credentials) != 0 || row.Phase != c.phase {
				t.Errorf("row %+v, want disabled, no credential, phase %s", row, c.phase)
			}
			if stored := inferenceRowAt(t, o.st, lt); len(stored.Credentials) != 0 || stored.Enabled {
				t.Errorf("stored row %+v still holds the credential", stored)
			}
			if _, _, ok := inferenceDelivered(t, o.rel, o.priv, "opsco", "shop"); ok {
				t.Errorf("%s is still in the bundle", inferenceVar)
			}
		})
	}
}

// TestInferenceDisableCompletes (R3 P1-1): a disable through the door ends
// done at its own op through the publisher's captured completion, so the
// identity is no longer held and rename and move pass.
func TestInferenceDisableCompletes(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	ctx := context.Background()
	lt := inferenceAppLifetime(t, o.st, o.acct.ID, "shop")
	enabled := o.enable(t, o.acct, "shop")
	o.disable(t, o.acct, "shop")
	row := inferenceRowAt(t, o.st, lt)
	if row.Phase != inferencePhaseDone || row.Op != enabled.Op+1 {
		t.Fatalf("row %+v, want done at the disable's op %d", row, enabled.Op+1)
	}
	tx, err := o.st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	held, err := inferenceIdentityHeldTx(ctx, tx, o.acct.ID, "shop")
	tx.Rollback()
	if err != nil || held {
		t.Fatalf("identity held %v, %v after the disable finished", held, err)
	}
	if err := o.st.RenameAppIn(o.acct.ID, "shop", "store"); err != nil {
		t.Fatalf("rename after the disable: %v", err)
	}
	other := inferenceAccount(t, o.st, "otherco")
	if err := o.st.MoveApp("store", o.acct.ID, other.ID); err != nil {
		t.Fatalf("move after the disable: %v", err)
	}
}

// TestInferenceReenableAfterRename and ...AfterMove (preflight F12): after
// a finished disable, a rename or a move, enable writes the live name into
// the row, the object signs it, and forgetAppTx of the new name deletes it.
func TestInferenceReenableAfterRename(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	o.enable(t, o.acct, "shop")
	o.disable(t, o.acct, "shop")
	if err := o.st.RenameAppIn(o.acct.ID, "shop", "store"); err != nil {
		t.Fatal(err)
	}
	inferenceReenableMoved(t, o, o.acct, "store")
}

func TestInferenceReenableAfterMove(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	o.enable(t, o.acct, "shop")
	o.disable(t, o.acct, "shop")
	other := inferenceAccount(t, o.st, "otherco")
	if err := o.st.MoveApp("shop", o.acct.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	inferenceReenableMoved(t, o, other, "shop")
}

func inferenceReenableMoved(t *testing.T, o *inferenceOpsFx, acct *Account, app string) {
	t.Helper()
	row := o.enable(t, acct, app)
	if row.AccountID != acct.ID || row.App != app {
		t.Fatalf("row names %d/%s, want %d/%s", row.AccountID, row.App, acct.ID, app)
	}
	if got := inferenceAppNames(inferenceObject(t, o.inferenceFx)); !slices.Equal(got, []string{acct.Sqid + "/" + app}) {
		t.Fatalf("object names %q, want only %s/%s", got, acct.Sqid, app)
	}
	if err := o.st.TrashAppRow(acct.ID, app, inferenceT0); err != nil {
		t.Fatal(err)
	}
	if err := o.st.PurgeAppRow(acct.ID, app); err != nil {
		t.Fatal(err)
	}
	if n := inferenceCountRows(t, o.st); n != 0 {
		t.Errorf("%d inference_apps rows after the purge of the new name, want 0", n)
	}
}

// inferenceWatched gives o a change watch the test owns and polls (a stub
// for the console's shared one), and returns the bump that moves app's
// scope.
func inferenceWatched(t *testing.T, o *inferenceOpsFx, app string) func() {
	t.Helper()
	w := release.NewChangeWatch(inferenceIndexReader{o.rel})
	o.srv.SetChangeWatch(w)
	return func() {
		t.Helper()
		ctx := context.Background()
		if err := release.BumpChangeIndex(ctx, o.rel, appconfig.Key(o.acct.Sqid, app)); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// inferenceIndexReader gives the test's watch the conditional read a
// deployment store has, over the fixture's directory store.
type inferenceIndexReader struct{ release.Store }

func (r inferenceIndexReader) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	body, now, err := r.Get(ctx, key)
	if err != nil {
		return nil, "", false, err
	}
	return body, now, now != etag, nil
}

// TestInferenceDriftOnScopeMove: a member's own write of the var is drift
// once the app's scope moves: drifted_at is set once and kept, nothing else
// moves, a tick with no scope move reads no bundle, and disable then enable
// clears it.
func TestInferenceDriftOnScopeMove(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	lt := inferenceAppLifetime(t, o.st, o.acct.ID, "shop")
	key := appconfig.Key("opsco", "shop")
	bump := inferenceWatched(t, o, "shop")
	enabled := o.enable(t, o.acct, "shop")
	bump()
	o.bucket.logReads(true)
	o.bucket.take()
	tick := func(m int) {
		t.Helper()
		o.clock.set(inferenceT0.Add(time.Duration(m) * time.Minute))
		if err := inferenceTickOn(o.srv); err != nil {
			t.Fatalf("tick at t0+%dm = %v", m, err)
		}
	}
	tick(1)
	inferenceWantOps(t, o.inferenceFx, "the first comparison", "read "+key)
	tick(2)
	inferenceWantOps(t, o.inferenceFx, "no scope move")
	if row := inferenceRowAt(t, o.st, lt); row.DriftedAt != 0 {
		t.Fatalf("drifted_at %d before any drift", row.DriftedAt)
	}

	o.overwrite(t, "shop")
	bump()
	before := inferenceState(t, o.st)
	o.bucket.take()
	tick(3)
	inferenceWantOps(t, o.inferenceFx, "the scope moved", "read "+key)
	row := inferenceRowAt(t, o.st, lt)
	if row.DriftedAt != inferenceT0.Add(3*time.Minute).Unix() || row.Op != enabled.Op || row.Phase != inferencePhaseDone {
		t.Fatalf("row %+v, want drifted at t0+3m with op and phase unchanged", row)
	}
	if after := inferenceState(t, o.st); after != before {
		t.Errorf("publish state moved on drift: %+v, was %+v", after, before)
	}
	bump()
	tick(4)
	inferenceWantOps(t, o.inferenceFx, "a drifted row is not compared again")
	if again := inferenceRowAt(t, o.st, lt); again.DriftedAt != row.DriftedAt {
		t.Errorf("drifted_at %d, want the first %d kept", again.DriftedAt, row.DriftedAt)
	}

	o.disable(t, o.acct, "shop")
	re := o.enable(t, o.acct, "shop")
	if re.DriftedAt != 0 || re.Incarnation == enabled.Incarnation {
		t.Errorf("after disable then enable: %+v, want drift cleared and a new incarnation", re)
	}
}

// TestInferenceEnableOnDriftRefuses (P2-7, decision 15): enable on a
// drifted, done app answers the D line and changes nothing; disable then
// enable gives a new incarnation and clears drifted_at.
func TestInferenceEnableOnDriftRefuses(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	ctx := context.Background()
	lt := inferenceAppLifetime(t, o.st, o.acct.ID, "shop")
	enabled := o.enable(t, o.acct, "shop")
	member := o.overwrite(t, "shop")
	o.bucket.logReads(true)
	o.bucket.take()
	for i, wantReads := range []int{1, 0} {
		row, err := o.srv.inferenceEnable(ctx, o.acct, "shop", inferenceOpsBy)
		if row != nil || err == nil || err.Error() != inferenceDriftedText || !errors.Is(err, errInferenceDrifted) {
			t.Fatalf("enable %d on a drifted app = %+v, %v; want the D line", i+1, row, err)
		}
		ops := inferenceOps(o.bucket.take())
		reads := 0
		for _, e := range ops {
			switch {
			case strings.HasPrefix(e, "read "):
				reads++
			default:
				t.Errorf("enable %d on a drifted app made %q", i+1, e)
			}
		}
		if reads != wantReads {
			t.Errorf("enable %d read the bundle %d times, want %d", i+1, reads, wantReads)
		}
		now := inferenceRowAt(t, o.st, lt)
		if now.Incarnation != enabled.Incarnation || !reflect.DeepEqual(now.Credentials, enabled.Credentials) ||
			now.Op != enabled.Op || now.DriftedAt == 0 {
			t.Errorf("enable %d on a drifted app: row %+v, want unchanged but drifted", i+1, now)
		}
	}
	if m, err := appconfig.Get(ctx, o.rel, "opsco", "shop"); err != nil || !m.Vars[inferenceVar].Equal(member) {
		t.Errorf("the member's var was replaced: %v", err)
	}
	o.disable(t, o.acct, "shop")
	re := o.enable(t, o.acct, "shop")
	if re.Incarnation == enabled.Incarnation || re.DriftedAt != 0 {
		t.Errorf("after disable then enable: %+v, want a new incarnation and no drift", re)
	}
}

// TestInferenceDriftOnSealerChange: an envelope sealed to a key the app no
// longer has is drift, though its digest matches.
func TestInferenceDriftOnSealerChange(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	ctx := context.Background()
	row := o.enable(t, o.acct, "shop")
	if drifted, err := o.srv.inferenceDrift(ctx, row); err != nil || drifted {
		t.Fatalf("drift before any change = %v, %v", drifted, err)
	}
	pub, _, _ := sealedFor(t, "another key")
	o.srv.cfg.SecretsPub = pub
	if drifted, err := o.srv.inferenceDrift(ctx, row); err != nil || !drifted {
		t.Fatalf("drift after the app's key changed = %v, %v; want drifted", drifted, err)
	}
	if now := inferenceRowAt(t, o.st, row.Lifetime); now.DriftedAt == 0 || now.Op != row.Op || now.Phase != row.Phase {
		t.Errorf("row %+v, want drifted_at set and nothing else moved", now)
	}
}

// TestInferenceDriftNeverRepairs: drift is reported, never repaired: ten
// ticks with the scope moving make no bundle write.
func TestInferenceDriftNeverRepairs(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	lt := inferenceAppLifetime(t, o.st, o.acct.ID, "shop")
	bump := inferenceWatched(t, o, "shop")
	o.enable(t, o.acct, "shop")
	member := o.overwrite(t, "shop")
	bump()
	o.bucket.take()
	var first int64
	for m := 1; m <= 10; m++ {
		bump()
		o.clock.set(inferenceT0.Add(time.Duration(m) * time.Minute))
		if err := inferenceTickOn(o.srv); err != nil {
			t.Fatalf("tick %d = %v", m, err)
		}
		for _, e := range inferenceOps(o.bucket.take()) {
			if strings.HasPrefix(e, "apply ") || e == "put" {
				t.Errorf("tick %d after drift made %q", m, e)
			}
		}
		row := inferenceRowAt(t, o.st, lt)
		if m == 1 {
			first = row.DriftedAt
		}
		if row.DriftedAt == 0 || row.DriftedAt != first {
			t.Errorf("tick %d: drifted_at %d, want %d kept", m, row.DriftedAt, first)
		}
	}
	if m, err := appconfig.Get(context.Background(), o.rel, "opsco", "shop"); err != nil || !m.Vars[inferenceVar].Equal(member) {
		t.Errorf("the member's var was replaced: %v", err)
	}
}

// TestInferenceDriftReadBounded (Astra final P1-1): a bundle read that never
// returns cannot hold a quiet tick. One comparison ends on its own deadline,
// or the pass ends on its deadline and leaves the next row unvisited; the
// tick returns, the next due tick still re-signs, and no generation of a
// failed or unvisited row is kept, so a later quiet tick reads both again.
func TestInferenceDriftReadBounded(t *testing.T) {
	for _, tc := range []struct {
		name       string
		read, pass time.Duration
		wantReads  int // bundle reads the blocked tick starts
	}{
		{"each read", 20 * time.Millisecond, time.Hour, 2},
		{"the pass", time.Hour, 20 * time.Millisecond, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newInferenceOpsFx(t, false)
			ctx := context.Background()
			o.app(t, "cart")
			w := release.NewChangeWatch(inferenceIndexReader{o.rel})
			o.srv.SetChangeWatch(w)
			o.enable(t, o.acct, "shop")
			o.enable(t, o.acct, "cart")
			for _, app := range []string{"shop", "cart"} {
				if err := release.BumpChangeIndex(ctx, o.rel, appconfig.Key(o.acct.Sqid, app)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := w.Poll(ctx); err != nil {
				t.Fatal(err)
			}
			o.srv.inferenceDriftReadBudget, o.srv.inferenceDriftPassBudget = tc.read, tc.pass
			unblock := make(chan struct{})
			var once sync.Once
			free := func() { once.Do(func() { close(unblock) }) }
			t.Cleanup(free)
			blocked := func(ctx context.Context, key string) error {
				if !strings.HasSuffix(key, "/config.json") {
					return nil
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-unblock:
					return errors.New("released by the test")
				}
			}
			setGet := func(h func(context.Context, string) error) {
				o.bucket.mu.Lock()
				defer o.bucket.mu.Unlock()
				o.bucket.otherGet = h
			}
			setGet(blocked)
			o.bucket.logReads(true)
			o.bucket.take()
			tick := func(m int) ([]string, error) {
				t.Helper()
				o.clock.set(inferenceT0.Add(time.Duration(m) * time.Minute))
				done := make(chan error, 1)
				go func() { done <- inferenceTickOn(o.srv) }()
				select {
				case err := <-done:
					return inferenceOps(o.bucket.take()), err
				case <-time.After(5 * time.Second):
					free()
					<-done
					t.Fatalf("the tick at t0+%dm was still held by a bundle read after 5 s", m)
					return nil, nil
				}
			}
			reads := func(ops []string) int {
				n := 0
				for _, e := range ops {
					if strings.HasPrefix(e, "read ") {
						n++
					}
				}
				return n
			}

			ops, err := tick(1)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("the blocked tick = %v, want its deadline", err)
			}
			if n := reads(ops); n != tc.wantReads {
				t.Errorf("the blocked tick started %d bundle reads (%q), want %d", n, ops, tc.wantReads)
			}
			// Renewal: the object is due at t0+16m, and that tick signs it
			// though the reads still hang.
			if ops, err := tick(16); err != nil || !slices.Contains(ops, "put") {
				t.Fatalf("the due tick after a blocked read = %v, %q; want a re-sign", err, ops)
			}
			setGet(nil)
			// The defaults again: the short budgets were for the hung reads,
			// and real reads under -race can outlast them.
			o.srv.inferenceDriftReadBudget, o.srv.inferenceDriftPassBudget = 0, 0
			if ops, err := tick(17); err != nil || reads(ops) != 2 {
				t.Errorf("the quiet tick after the reads recover = %v, %q; want both rows read again", err, ops)
			}
			if ops, err := tick(18); err != nil || reads(ops) != 0 {
				t.Errorf("the next quiet tick = %v, %q; want no reads", err, ops)
			}
		})
	}
}

// TestInferenceLeaseRefusalWords: policyWriter's refusals in the inference
// words, the holder and its expiry in the approved time layout.
func TestInferenceLeaseRefusalWords(t *testing.T) {
	until := time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC)
	o := newInferenceOpsFx(t, true)
	for _, c := range []struct {
		owner, want string
	}{
		{"console-b", "another console (console-b) publishes inference for this deployment until 2026-12-01 13:00:00Z; use that console, or try again after that"},
		{" ", "another console publishes inference for this deployment until 2026-12-01 13:00:00Z; try again after that"},
	} {
		o.leaser.mu.Lock()
		o.leaser.err = &lease.HeldError{Owner: c.owner, ExpiresAt: until}
		o.leaser.mu.Unlock()
		for _, call := range []func() error{
			func() error {
				_, err := o.srv.inferenceEnable(context.Background(), o.acct, "shop", inferenceOpsBy)
				return err
			},
			func() error {
				inferenceRow(t, o.st, inferenceAppLifetime(t, o.st, o.acct.ID, "shop"), o.acct.ID, "shop", true, inferencePhaseDone)
				defer inferenceExec(t, o.st, `DELETE FROM inference_apps`)
				_, err := o.srv.inferenceDisable(context.Background(), o.acct, "shop", inferenceOpsBy)
				return err
			},
		} {
			if err := call(); err == nil || err.Error() != c.want || !errors.Is(err, errInferenceLeaseRefused) {
				t.Errorf("refused = %v, want %q", err, c.want)
			}
		}
	}
	o.leaser.mu.Lock()
	o.leaser.err = errors.New("network down")
	o.leaser.mu.Unlock()
	if _, err := o.srv.inferenceEnable(context.Background(), o.acct, "shop", inferenceOpsBy); err == nil ||
		err.Error() != inferenceLeaseUnavailableText {
		t.Errorf("unavailable = %v, want %q", err, inferenceLeaseUnavailableText)
	}
	if n := inferenceCountRows(t, o.st); n != 0 {
		t.Errorf("%d rows after refusals", n)
	}
}

// inferenceResumeStateRows are TestInferencePublisherStateMachine's rows 9
// to 12: an interrupted enable (an enabled row in config) on a console with
// a named bucket and no holding yet, resumed by the tick.
func inferenceResumeStateRows(t *testing.T) {
	// interrupted is a fresh leased console with smco/shop enabled in config,
	// as an enable that crashed between its row and its bundle write leaves
	// it.
	interrupted := func(t *testing.T) (*inferenceFx, string, string) {
		f := newInferenceFx(t, true)
		priv := inferenceArmSealing(t, f)
		acct := inferenceAccount(t, f.st, "smco")
		lt := inferenceApp(t, f.st, acct, "shop", true, inferencePhaseConfig)
		return f, lt, priv
	}
	key := appconfig.Key("smco", "shop")
	finished := func(t *testing.T, f *inferenceFx, lt, priv string, before inferenceAppRow) {
		t.Helper()
		row := inferenceRowAt(t, f.st, lt)
		if row.Phase != inferencePhaseDone || row.Incarnation != before.Incarnation ||
			row.Credentials[0].Generation == before.Credentials[0].Generation {
			t.Fatalf("row %+v, want done, the same incarnation, a new generation", row)
		}
		a, ok := inferenceSignedApp(t, f, "smco", "shop")
		val, _, delivered := inferenceDelivered(t, f.rel, priv, "smco", "shop")
		k, err := creds.ParseAppKey(val.Key)
		if !ok || !delivered || err != nil || a.Credentials[0].Generation != row.Credentials[0].Generation ||
			a.Credentials[0].Hash != creds.Hash(k.Secret) {
			t.Fatalf("signed %+v, delivered %v (%v): want the new generation's key in both", a, delivered, err)
		}
	}

	t.Run("9 interrupted enable, no holding yet", func(t *testing.T) {
		f, lt, priv := interrupted(t)
		before := inferenceRowAt(t, f.st, lt)
		if f.srv.policyCur != nil {
			t.Fatal("the console already holds the lease")
		}
		var holding uint64
		var bounded bool
		f.bucket.hooksOther(func(ctx context.Context, k string) error {
			if k == key {
				_, bounded = ctx.Deadline()
				f.srv.policyStateMu.Lock()
				if cur := f.srv.policyCur; cur != nil {
					holding = cur.h.n
				}
				f.srv.policyStateMu.Unlock()
			}
			return nil
		}, nil)
		f.bucket.take()
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatal(err)
		}
		inferenceWantOps(t, f, "row 9", "lease", "apply "+key, "get", "put")
		if holding != 1 || !bounded {
			t.Errorf("the bundle write ran under holding %d (bounded %v), want holding 1's attempt context", holding, bounded)
		}
		finished(t, f, lt, priv, before)
	})

	t.Run("10 refused", func(t *testing.T) {
		f, lt, priv := interrupted(t)
		before := inferenceRowAt(t, f.st, lt)
		f.leaser.mu.Lock()
		f.leaser.err = &lease.HeldError{Owner: "console-b", ExpiresAt: inferenceT0.Add(time.Hour)}
		f.leaser.mu.Unlock()
		f.bucket.take()
		if err := inferenceTickOn(f.srv); err == nil || !strings.Contains(err.Error(), "console-b") {
			t.Fatalf("refused tick = %v, want the holder named", err)
		}
		inferenceWantOps(t, f, "refused", "lease")
		if row := inferenceRowAt(t, f.st, lt); !reflect.DeepEqual(row, before) {
			t.Fatalf("row %+v after a refused tick, want unchanged %+v", row, before)
		}
		f.leaser.mu.Lock()
		f.leaser.err = nil
		f.leaser.mu.Unlock()
		f.clock.set(inferenceT0.Add(time.Minute))
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatal(err)
		}
		inferenceWantOps(t, f, "lease free", "lease", "apply "+key, "get", "put")
		finished(t, f, lt, priv, before)
	})

	t.Run("11 lost in the bundle write", func(t *testing.T) {
		f, lt, priv := interrupted(t)
		before := inferenceRowAt(t, f.st, lt)
		f.bucket.hooksOther(func(ctx context.Context, k string) error {
			if k == key {
				inferenceKillLease(inferenceLatestLease(f.leaser))
				<-ctx.Done()
			}
			return nil
		}, nil)
		f.bucket.take()
		if err := inferenceTickOn(f.srv); !errors.Is(err, errInferenceLeaseLost) {
			t.Fatalf("tick = %v, want errInferenceLeaseLost", err)
		}
		inferenceWantOps(t, f, "lost", "lease", "apply "+key)
		if row := inferenceRowAt(t, f.st, lt); row.Phase != inferencePhaseConfig {
			t.Fatalf("row phase %s after the lost write, want config", row.Phase)
		}
		f.bucket.hooksOther(nil, nil)
		f.clock.set(inferenceT0.Add(time.Minute))
		if err := inferenceTickOn(f.srv); err != nil {
			t.Fatal(err)
		}
		inferenceWantOps(t, f, "holding 2", "lease", "apply "+key, "get", "put")
		if st := inferenceState(t, f.st); !strings.HasSuffix(st.Holding, "/2") {
			t.Errorf("published under %s, want holding 2", st.Holding)
		}
		finished(t, f, lt, priv, before)
	})

	t.Run("12 behind", func(t *testing.T) {
		f, shop, _ := interrupted(t)
		acct := &Account{ID: inferenceRowAt(t, f.st, shop).AccountID, Sqid: "smco"}
		blog := inferenceApp(t, f.st, acct, "blog", false, inferencePhaseConfig)
		blogKey := appconfig.Key("smco", "blog")
		ctx := context.Background()
		if _, err := appconfig.Apply(ctx, f.rel, "smco", "blog",
			map[string]appconfig.Var{inferenceVar: {Kind: "env", Value: "left by the disable"}}, nil); err != nil {
			t.Fatal(err)
		}
		before := inferenceRowAt(t, f.st, shop)
		inferenceExec(t, f.st, `UPDATE inference_publish SET behind_since = ?, behind_seen_at = ? WHERE id = 1`,
			inferenceT0.Unix(), inferenceT0.Unix())
		f.bucket.take()
		if err := inferenceTickOn(f.srv); !errors.Is(err, errInferenceBehind) {
			t.Fatalf("tick = %v, want the D line", err)
		}
		inferenceWantOps(t, f, "behind", "lease", "apply "+blogKey)
		if row := inferenceRowAt(t, f.st, shop); !reflect.DeepEqual(row, before) {
			t.Errorf("the enabled row moved while behind: %+v, was %+v", row, before)
		}
		if row := inferenceRowAt(t, f.st, blog); row.Phase != inferencePhasePublish {
			t.Errorf("the disabled row is in %s, want publish", row.Phase)
		}
		if m, err := appconfig.Get(ctx, f.rel, "smco", "shop"); err != nil || len(m.Vars) != 0 {
			t.Errorf("the enabled app's bundle was written while behind: %v %v", m, err)
		}
	})
}

// inferenceTwoRetired is o with two apps enabled, published and then left
// disabled in config, as a crash past disable's first transaction leaves
// them: slow in account slowco (resumed first, by sqid) and shop in opsco.
func inferenceTwoRetired(t *testing.T, o *inferenceOpsFx) (slow *Account, slowLt, shopLt string) {
	t.Helper()
	ctx := context.Background()
	slow = inferenceAccount(t, o.st, "slowco")
	if ok, err := o.st.CreateAppIn(slow.ID, "appa", inferenceOpsBy, inferenceT0); err != nil || !ok {
		t.Fatalf("CreateAppIn = %v, %v", ok, err)
	}
	slowLt = inferenceAppLifetime(t, o.st, slow.ID, "appa")
	shopLt = inferenceAppLifetime(t, o.st, o.acct.ID, "shop")
	o.enable(t, slow, "appa")
	o.enable(t, o.acct, "shop")
	for _, lt := range []string{slowLt, shopLt} {
		if _, err := o.srv.inferenceRetireTx(ctx, lt, inferenceRowAt(t, o.st, lt).Op); err != nil {
			t.Fatal(err)
		}
	}
	return slow, slowLt, shopLt
}

// inferenceTickWithin runs one publisher tick, failing the test if it has
// not returned within 5 s.
func inferenceTickWithin(t *testing.T, s *Server) error {
	t.Helper()
	res := make(chan error, 1)
	go func() { res <- inferenceTickOn(s) }()
	select {
	case err := <-res:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("the tick did not return within 5 s")
		return nil
	}
}

// inferenceIsolatedAfter checks a tick that met one stuck row (slowco/appa):
// the run fails naming it alone with cause, shop's disable reached done
// through a publication, and the stuck row waits in config with its error.
func inferenceIsolatedAfter(t *testing.T, o *inferenceOpsFx, err error, slowLt, shopLt string, cause error) {
	t.Helper()
	if errors.Is(err, errInferenceLeaseLost) || !errors.Is(err, cause) || !strings.Contains(err.Error(), "slowco/appa") ||
		strings.Contains(err.Error(), "opsco/shop") {
		t.Fatalf("tick = %v, want slowco/appa's own failure (%v) and nothing else", err, cause)
	}
	if !slices.Contains(inferenceOps(o.bucket.take()), "put") {
		t.Error("the tick published nothing")
	}
	if row := inferenceRowAt(t, o.st, shopLt); row.Phase != inferencePhaseDone {
		t.Errorf("shop's disable is in %s behind the stuck row, want done", row.Phase)
	}
	if row := inferenceRowAt(t, o.st, slowLt); row.Phase != inferencePhaseConfig || row.ResumeError == "" ||
		row.ResumeFailedAt != o.clock.Now().Unix() {
		t.Errorf("stuck row %+v, want config with its error at the tick", row)
	}
}

// TestInferenceResumeSlowBundleIsolated (Astra r1-1): a bundle read that
// never answers, under a healthy lease, is that row's failure: the loop goes
// on to the next account's disable, the tick publishes, and the slow row
// waits 5 minutes before it is read again.
func TestInferenceResumeSlowBundleIsolated(t *testing.T) {
	o := newInferenceOpsFx(t, true)
	_, slowLt, shopLt := inferenceTwoRetired(t, o)
	o.srv.inferenceBundleBudget = 100 * time.Millisecond
	slowKey := appconfig.Key("slowco", "appa")
	var mu sync.Mutex
	reads := 0
	o.bucket.mu.Lock()
	o.bucket.otherGet = func(ctx context.Context, key string) error {
		if key != slowKey {
			return nil
		}
		mu.Lock()
		reads++
		mu.Unlock()
		<-ctx.Done() // the bundle never answers; only a deadline ends the wait
		return ctx.Err()
	}
	o.bucket.mu.Unlock()
	o.bucket.take()
	o.clock.set(inferenceT0.Add(time.Minute))
	err := inferenceTickWithin(t, o.srv)
	inferenceIsolatedAfter(t, o, err, slowLt, shopLt, context.DeadlineExceeded)
	if l := inferenceLatestLease(o.leaser); l == nil || l.Err() != nil {
		t.Fatal("the lease is not healthy; this case is about a slow bundle under a held lease")
	}
	for m := 2; m <= 6; m++ {
		mu.Lock()
		before := reads
		mu.Unlock()
		o.clock.set(inferenceT0.Add(time.Duration(m) * time.Minute))
		_ = inferenceTickWithin(t, o.srv)
		mu.Lock()
		read := reads > before
		mu.Unlock()
		if read != (m == 6) {
			t.Errorf("t0+%dm: slow bundle read %v, want a read only 5 minutes after the failure", m, read)
		}
	}
}

// TestInferenceResumeHeldLockIsolated (Astra r1-2): a row whose account or
// app lock another operation holds waits at most its row bound; the loop
// goes on to the next account's disable and the tick publishes, while the
// lock stays held.
func TestInferenceResumeHeldLockIsolated(t *testing.T) {
	for _, held := range []string{"account", "app"} {
		t.Run(held, func(t *testing.T) {
			o := newInferenceOpsFx(t, false)
			_, slowLt, shopLt := inferenceTwoRetired(t, o)
			o.srv.inferenceRowBudget = 200 * time.Millisecond
			var release func()
			if held == "account" {
				release = o.srv.lockAccount("slowco")
			} else {
				mu := o.srv.inferenceAppLock(slowLt)
				mu.Lock()
				release = mu.Unlock
			}
			t.Cleanup(release) // an operation that outlasts the tick
			o.bucket.take()
			o.clock.set(inferenceT0.Add(time.Minute))
			err := inferenceTickWithin(t, o.srv)
			inferenceIsolatedAfter(t, o, err, slowLt, shopLt, context.DeadlineExceeded)
		})
	}
}

// TestInferenceDriftPassRotates is Astra final round 2's fairness finding:
// a bundle read that always outlasts the pass must not starve the rows
// after it. cart (first in the pass's order) never answers; the pass
// budget fits one read, so a pass that always started at cart would never
// reach shop. The next tick starts after the last row attempted.
func TestInferenceDriftPassRotates(t *testing.T) {
	o := newInferenceOpsFx(t, false)
	ctx := context.Background()
	o.app(t, "cart")
	w := release.NewChangeWatch(inferenceIndexReader{o.rel})
	o.srv.SetChangeWatch(w)
	o.enable(t, o.acct, "shop")
	o.enable(t, o.acct, "cart")
	for _, app := range []string{"shop", "cart"} {
		if err := release.BumpChangeIndex(ctx, o.rel, appconfig.Key(o.acct.Sqid, app)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	o.srv.inferenceDriftReadBudget, o.srv.inferenceDriftPassBudget = time.Hour, 50*time.Millisecond
	cartKey := appconfig.Key(o.acct.Sqid, "cart")
	shopKey := appconfig.Key(o.acct.Sqid, "shop")
	o.bucket.mu.Lock()
	o.bucket.otherGet = func(ctx context.Context, key string) error {
		if key != cartKey {
			return nil
		}
		<-ctx.Done() // cart never answers inside the pass
		return ctx.Err()
	}
	o.bucket.mu.Unlock()
	o.bucket.logReads(true)
	o.bucket.take()
	var reads []string
	for m := 1; m <= 3; m++ {
		o.clock.set(inferenceT0.Add(time.Duration(m) * time.Minute))
		_ = inferenceTickOn(o.srv)
		for _, e := range inferenceOps(o.bucket.take()) {
			if strings.HasPrefix(e, "read ") {
				reads = append(reads, strings.TrimPrefix(e, "read "))
			}
		}
	}
	if len(reads) == 0 || reads[0] != cartKey {
		t.Fatalf("bundle reads = %q, want cart first (the pass's order)", reads)
	}
	if !slices.Contains(reads, shopKey) {
		t.Errorf("bundle reads over three ticks = %q: shop was never compared behind a cart read that never answers", reads)
	}
	if n := strings.Count(strings.Join(reads, " "), cartKey); n < 2 {
		t.Errorf("cart was read %d times, want it retried on a later tick (%q)", n, reads)
	}
}
