package console

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The image key doors (edge image resize plan 1, Task 6) over the asset
// tests' fixture: account abc, app shop, a deployment secrets key whose
// private half is imgTestPriv.

var imgHosts = []string{"shop.example.com", "shop-2.example.com", "shop-3.example.com"}

func imgTestPriv(t *testing.T) *ecdh.PrivateKey {
	t.Helper()
	priv, err := ecdh.P256().NewPrivateKey(bytes.Repeat([]byte{1}, 32)) // mustTestSecretsKey's
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

func imgFixture(t *testing.T, code string, hosts ...string) (*consoleFixture, string) {
	t.Helper()
	fx, token := assetsFixture(t, code)
	for _, h := range hosts {
		putAssetRecord(t, fx, h, "")
	}
	return fx, token
}

func imgURL(fx *consoleFixture, path string) string {
	return fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/images/" + path
}

func imgDo(t *testing.T, fx *consoleFixture, token, method, path string) (int, imageKeyReply, string) {
	t.Helper()
	status, _, out := rawReq(t, method, imgURL(fx, path), token, `{}`)
	var r imageKeyReply
	_ = json.Unmarshal([]byte(out), &r)
	return status, r, out
}

func imgMint(t *testing.T, fx *consoleFixture, token string) imageKeyReply {
	t.Helper()
	status, r, out := imgDo(t, fx, token, http.MethodPost, "key")
	if status != http.StatusOK || !r.Complete || r.Kid == "" {
		t.Fatalf("images key = %d %s, want 200, complete, a kid", status, out)
	}
	return r
}

func imgState(t *testing.T, fx *consoleFixture) *imageKeyState {
	t.Helper()
	st, _, err := readImageKeyState(context.Background(), fx.rel, shipAssetsAccount, assetsApp)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func imgConfigVar(t *testing.T, fx *consoleFixture) (appconfig.Var, bool) {
	t.Helper()
	m, err := appconfig.Get(context.Background(), fx.rel, shipAssetsAccount, assetsApp)
	if err != nil {
		t.Fatal(err)
	}
	v, ok := m.Vars[imageKeyEnv]
	return v, ok
}

func imgKids(st *imageKeyState) string {
	if st == nil {
		return ""
	}
	var kids []string
	for _, e := range st.Keys {
		kids = append(kids, e.Kid)
	}
	return strings.Join(kids, ",")
}

// imgRequireConverged: the default bundle and every record hold the state.
func imgRequireConverged(t *testing.T, fx *consoleFixture, hosts ...string) {
	t.Helper()
	st := imgState(t, fx)
	want := provision.EncodeImageKeys(st.recordKeys())
	for _, h := range hosts {
		if got := provision.EncodeImageKeys(assetRecord(t, fx, h).ImageKeys); got != want {
			t.Fatalf("%s holds %q, want the state's %q", h, got, want)
		}
	}
	v, ok := imgConfigVar(t, fx)
	switch cur := st.current(); {
	case cur == nil && ok:
		t.Fatalf("no key state, but %s is still set", imageKeyEnv)
	case cur != nil && (!ok || v.Kind != "secret" || v.Envelope != cur.Sealed || v.SealedTo != cur.SealedTo):
		t.Fatalf("%s = %+v, want the state's envelope", imageKeyEnv, v)
	}
}

// imgOpen opens an envelope with the deployment's private key.
func imgOpen(t *testing.T, sealed string) imageurl.Key {
	t.Helper()
	b := appconfig.Binding{Account: shipAssetsAccount, App: assetsApp}
	plain, err := appconfigtest.Open(t, imgTestPriv(t), b, sealed)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	k, err := imageurl.ParseKeyValue(string(plain))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestImagesKeyMintsAndFansOut(t *testing.T) {
	fx, token := imgFixture(t, "code-img-mint", imgHosts...)
	before := serial(t, fx)
	r := imgMint(t, fx, token)
	st := imgState(t, fx)
	if len(st.Keys) != 1 || st.Keys[0].Kid != r.Kid || r.PreviousKid != "" || !r.Created {
		t.Fatalf("state %+v, reply %+v: want one entry, the reply's kid", st, r)
	}
	if len(r.Instances) != 3 || !r.Config.OK {
		t.Fatalf("reply %+v, want three instances and the config", r)
	}
	imgRequireConverged(t, fx, imgHosts...)
	if k := imgOpen(t, st.Keys[0].Sealed); k.Kid != r.Kid {
		t.Fatalf("the sealed value holds kid %s, want %s", k.Kid, r.Kid)
	}
	if appconfig.EnvelopeVersionOf(st.Keys[0].Sealed) != appconfig.EnvelopeCSB2 {
		t.Fatal("the key is not sealed in a bound CSB2 envelope")
	}
	if got := serial(t, fx); got != before+1 {
		t.Fatalf("serial = %d, want one bump past %d", got, before)
	}
	if rows := assetEventDetails(t, fx, "images-key"); len(rows) != 1 || !strings.Contains(rows[0], r.Kid) {
		t.Fatalf("images-key rows = %q, want one naming %s", rows, r.Kid)
	}
}

// TestImagesKeyTwiceConvergesWithoutRotating (gap 4): a second ensure keeps
// the kid and writes the same state.
func TestImagesKeyTwiceConvergesWithoutRotating(t *testing.T) {
	fx, token := imgFixture(t, "code-img-twice", imgHosts...)
	first := imgMint(t, fx, token)
	second := imgMint(t, fx, token)
	if second.Kid != first.Kid || second.Created || second.PreviousKid != "" || imgKids(imgState(t, fx)) != first.Kid {
		t.Fatalf("second ensure %+v after %+v: want the same single key", second, first)
	}
	imgRequireConverged(t, fx, imgHosts...)
}

// TestKeyRetryAfterConfigFailureInAFreshConsole (P1-4): the state write
// lands and the config write fails. A new console over the same bucket,
// holding no private key, finishes it from the state's envelope.
func TestKeyRetryAfterConfigFailureInAFreshConsole(t *testing.T) {
	fx, token := imgFixture(t, "code-img-config-fail", imgHosts...)
	fs := failRecords(fx)
	fs.fail(appconfig.Key(shipAssetsAccount, assetsApp))
	laxImageKeyWitness(t)
	status, r, out := imgDo(t, fx, token, http.MethodPost, "key")
	if status != http.StatusOK || r.Complete || r.Config.OK || r.Kid == "" {
		t.Fatalf("ensure with the config failing = %d %s, want 200, not complete, the config not reached", status, out)
	}
	if _, ok := imgConfigVar(t, fx); ok {
		t.Fatal("the failed config write left a value")
	}
	fs.fail("")
	// A fresh console: the same bucket and registry, and no key of any
	// kind beyond the public one.
	fx.srv.cfg.Key = nil
	fresh, err := NewServer(fx.srv.cfg, fx.st)
	if err != nil {
		t.Fatal(err)
	}
	fresh.instances.timeout = fx.srv.instances.timeout
	fresh.startedAt = fx.srv.startedAt
	witnessServer(t, fx.rel, fresh)
	ts := httptest.NewServer(fresh)
	t.Cleanup(ts.Close)
	before := imgState(t, fx).Keys[0]
	status, _, out = rawReq(t, http.MethodPost, ts.URL+"/api/cli/apps/"+shipAssetsAccount+"/"+assetsApp+"/images/key", token, `{}`)
	var retry imageKeyReply
	_ = json.Unmarshal([]byte(out), &retry)
	if status != http.StatusOK || !retry.Complete || retry.Kid != r.Kid {
		t.Fatalf("the fresh console's retry = %d %s, want complete with the stored %s", status, out, r.Kid)
	}
	if after := imgState(t, fx).Keys; len(after) != 1 || after[0] != before {
		t.Fatalf("the retry changed the state: %+v, was %+v", after, before)
	}
	imgRequireConverged(t, fx, imgHosts...)
}

func TestImagesRotateKeepsOnePrevious(t *testing.T) {
	fx, token := imgFixture(t, "code-img-rotate", imgHosts...)
	first := imgMint(t, fx, token)
	status, r, out := imgDo(t, fx, token, http.MethodPost, "rotate-key")
	if status != http.StatusOK || !r.Complete || r.Kid == first.Kid || !r.Created || r.PreviousKid != first.Kid {
		t.Fatalf("rotate = %d %s, want a new kid with %s previous", status, out, first.Kid)
	}
	if got := imgKids(imgState(t, fx)); got != r.Kid+","+first.Kid {
		t.Fatalf("state kids %q", got)
	}
	imgRequireConverged(t, fx, imgHosts...)
	if rows := assetEventDetails(t, fx, "images-rotate-key"); len(rows) != 1 {
		t.Fatalf("images-rotate-key rows = %q, want one", rows)
	}
}

func TestRotateTwiceRetiresTheOldest(t *testing.T) {
	fx, token := imgFixture(t, "code-img-rotate2", imgHosts...)
	k0 := imgMint(t, fx, token).Kid
	_, r1, _ := imgDo(t, fx, token, http.MethodPost, "rotate-key")
	_, r2, out := imgDo(t, fx, token, http.MethodPost, "rotate-key")
	if r2.PreviousKid != r1.Kid || r2.Kid == r1.Kid || r2.Kid == k0 {
		t.Fatalf("second rotation %s", out)
	}
	if got := imgKids(imgState(t, fx)); got != r2.Kid+","+r1.Kid {
		t.Fatalf("state kids %q, want %s,%s (and %s gone)", got, r2.Kid, r1.Kid, k0)
	}
	imgRequireConverged(t, fx, imgHosts...)
}

func TestImagesDeleteRemovesStateRecordsAndConfig(t *testing.T) {
	fx, token := imgFixture(t, "code-img-delete", imgHosts...)
	imgMint(t, fx, token)
	status, r, out := imgDo(t, fx, token, http.MethodDelete, "key")
	if status != http.StatusOK || !r.Complete || r.Kid != "" || r.Created {
		t.Fatalf("delete = %d %s, want 200, complete, no kid", status, out)
	}
	if st := imgState(t, fx); st != nil {
		t.Fatalf("state after delete: %+v", st)
	}
	if _, _, err := fx.rel.Get(context.Background(), imageKeyStateKey(shipAssetsAccount, assetsApp)); err == nil {
		t.Fatal("the state object is still there")
	}
	imgRequireConverged(t, fx, imgHosts...)
	if rows := assetEventDetails(t, fx, "images-key-delete"); len(rows) != 1 {
		t.Fatalf("images-key-delete rows = %q, want one", rows)
	}
}

// TestDeleteTwiceSucceedsAndFinishesAPartialDelete: the first delete's
// second record write fails; the second, with no state left, clears it.
func TestDeleteTwiceSucceedsAndFinishesAPartialDelete(t *testing.T) {
	fx, token := imgFixture(t, "code-img-delete2", imgHosts...)
	imgMint(t, fx, token)
	fs := failRecords(fx)
	fs.fail(provision.RecordKey(shipAssetsAccount, assetsApp, imgHosts[1]))
	status, r, out := imgDo(t, fx, token, http.MethodDelete, "key")
	if status != http.StatusOK || r.Complete {
		t.Fatalf("partial delete = %d %s, want 200, not complete", status, out)
	}
	if len(assetRecord(t, fx, imgHosts[1]).ImageKeys) == 0 {
		t.Fatal("the failing record lost its keys")
	}
	fs.fail("")
	status, r, out = imgDo(t, fx, token, http.MethodDelete, "key")
	if status != http.StatusOK || !r.Complete {
		t.Fatalf("second delete = %d %s, want 200, complete", status, out)
	}
	imgRequireConverged(t, fx, imgHosts...)
}

func TestRotateWithNoKeyIsRefused(t *testing.T) {
	fx, token := imgFixture(t, "code-img-rotate-none", imgHosts...)
	status, _, out := imgDo(t, fx, token, http.MethodPost, "rotate-key")
	want := "shop has no image key to rotate. run carlos images key --app shop to create one."
	if status != http.StatusConflict || !strings.Contains(out, want) {
		t.Fatalf("rotate with no key = %d %s, want 409 IMG-16", status, out)
	}
	if imgState(t, fx) != nil {
		t.Fatal("a refused rotation wrote state")
	}
}

func TestFleetAppWithOwnKeyIsRefused(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-img-fleet")
	k := skNewKey(t)
	skRegister(t, fx, token, "home", k)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/shop/images/"
	// A key minted while shop is placed nowhere, then the value the place
	// door refuses unset (its own guidance) and shop placed on home.
	if status, _, out := rawReq(t, http.MethodPost, u+"key", token, `{}`); status != http.StatusOK {
		t.Fatalf("mint before placement = %d %s", status, out)
	}
	if _, err := appconfig.Apply(ctx, fx.rel, fx.sqid, "shop", nil, []string{imageKeyEnv}); err != nil {
		t.Fatal(err)
	}
	if status, body := postJSON(t, placeURL(fx, "shop"), map[string]string{"target": "fleet/home"}, token); status != http.StatusOK {
		t.Fatalf("place shop = %d %v", status, body)
	}
	stateBefore, _, _ := fx.rel.Get(ctx, imageKeyStateKey(fx.sqid, "shop"))
	want := "shop runs on a fleet with its own secrets key, so it cannot have an image key yet. nothing was changed. unsigned URLs at the sizes it declares still work."
	for _, path := range []string{"key", "rotate-key"} {
		status, _, out := rawReq(t, http.MethodPost, u+path, token, `{}`)
		if status != http.StatusConflict || !strings.Contains(out, want) {
			t.Fatalf("%s on a fleet app with a key = %d %s, want 409 IMG-17", path, status, out)
		}
	}
	if stateAfter, _, _ := fx.rel.Get(ctx, imageKeyStateKey(fx.sqid, "shop")); !bytes.Equal(stateBefore, stateAfter) {
		t.Fatal("a refusal changed the key state")
	}
	if m := skStored(t, fx); m != nil {
		if _, ok := m.Vars[imageKeyEnv]; ok {
			t.Fatal("a refusal put the deployment-sealed key back in the fleet app's config")
		}
	}
	// Delete is still allowed: it clears what is left.
	if status, _, out := rawReq(t, http.MethodDelete, u+"key", token, `{}`); status != http.StatusOK {
		t.Fatalf("delete on the fleet app = %d %s", status, out)
	}
	// And a fleet app with no key cannot mint one.
	if status, _, out := rawReq(t, http.MethodPost, u+"key", token, `{}`); status != http.StatusConflict || !strings.Contains(out, want) {
		t.Fatalf("mint on a fleet app = %d %s, want 409 IMG-17", status, out)
	}
}

// TestOwnedEnvironmentRefusesMintAndRotationFirst (R3 P2-2).
func TestOwnedEnvironmentRefusesMintAndRotationFirst(t *testing.T) {
	fx, token := imgFixture(t, "code-img-owned", imgHosts[0])
	ctx := context.Background()
	// A key minted before the owned binding, so rotation has one to rotate.
	first := imgMint(t, fx, token)
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, fx.rel, shipAssetsAccount, assetsApp, "team", "alta",
		map[string]appconfig.Var{"A": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	const owned = "shop-team.example.com"
	rec := provision.Record{
		Schema: 1, Host: owned, Slug: "shop-team", App: assetsApp, Account: shipAssetsAccount, Environment: "team",
		Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(), CreatedBy: "paul@keymail.dev",
	}
	if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	stateBefore, _, _ := fx.rel.Get(ctx, imageKeyStateKey(shipAssetsAccount, assetsApp))
	configBefore, _, _ := fx.rel.Get(ctx, appconfig.Key(shipAssetsAccount, assetsApp))
	status, _, out := imgDo(t, fx, token, http.MethodPost, "rotate-key")
	want := "these instances of shop use an environment a team scope owns, which the image key cannot reach yet: " + owned + ". nothing was changed."
	if status != http.StatusConflict || !strings.Contains(out, want) {
		t.Fatalf("rotate = %d %s, want 409 IMG-28", status, out)
	}
	stateAfter, _, _ := fx.rel.Get(ctx, imageKeyStateKey(shipAssetsAccount, assetsApp))
	configAfter, _, _ := fx.rel.Get(ctx, appconfig.Key(shipAssetsAccount, assetsApp))
	if !bytes.Equal(stateBefore, stateAfter) || !bytes.Equal(configBefore, configAfter) {
		t.Fatal("a refused rotation changed the state or the config")
	}
	if len(assetRecord(t, fx, owned).ImageKeys) != 0 {
		t.Fatal("a refused rotation wrote a record")
	}
	// Ensure on the existing key converges; delete succeeds.
	if r := imgMint(t, fx, token); r.Kid != first.Kid {
		t.Fatalf("ensure minted %s, want the existing %s", r.Kid, first.Kid)
	}
	if status, _, out := imgDo(t, fx, token, http.MethodDelete, "key"); status != http.StatusOK {
		t.Fatalf("delete = %d %s", status, out)
	}
	// With no key, a mint is refused the same way.
	status, _, out = imgDo(t, fx, token, http.MethodPost, "key")
	if status != http.StatusConflict || !strings.Contains(out, want) {
		t.Fatalf("mint = %d %s, want 409 IMG-28", status, out)
	}
	if imgState(t, fx) != nil {
		t.Fatal("a refused mint wrote state")
	}
}

// TestRenderedConfigCarriesTheKey: the configuration an ordinary instance
// receives through appconfig's merge holds the key, and the new one after a
// rotation.
func TestRenderedConfigCarriesTheKey(t *testing.T) {
	fx, token := imgFixture(t, "code-img-rendered", imgHosts[0])
	rendered := func() string {
		t.Helper()
		m, _, err := appconfig.LoadMergedHost(context.Background(), fx.rel, shipAssetsAccount, assetsApp, "", imgHosts[0])
		if err != nil {
			t.Fatal(err)
		}
		v, ok := m.Vars[imageKeyEnv]
		if !ok {
			t.Fatalf("the rendered config has no %s", imageKeyEnv)
		}
		return imgOpen(t, v.Envelope).Kid
	}
	first := imgMint(t, fx, token)
	if got := rendered(); got != first.Kid {
		t.Fatalf("rendered kid %s, want %s", got, first.Kid)
	}
	_, r, _ := imgDo(t, fx, token, http.MethodPost, "rotate-key")
	if got := rendered(); got != r.Kid {
		t.Fatalf("rendered kid after rotation %s, want %s", got, r.Kid)
	}
}

func TestFanOutReportsPartialAndKeyRetryCompletes(t *testing.T) {
	fx, token := imgFixture(t, "code-img-partial", imgHosts...)
	fs := failRecords(fx)
	fs.fail(provision.RecordKey(shipAssetsAccount, assetsApp, imgHosts[1]))
	laxImageKeyWitness(t)
	status, r, out := imgDo(t, fx, token, http.MethodPost, "key")
	if status != http.StatusOK || r.Complete || len(r.Instances) != 3 {
		t.Fatalf("partial = %d %s, want 200, not complete, three instances", status, out)
	}
	for _, in := range r.Instances {
		if (in.Host == imgHosts[1]) == in.OK {
			t.Fatalf("instance %+v", in)
		}
	}
	fs.fail("")
	if again := imgMint(t, fx, token); again.Kid != r.Kid {
		t.Fatalf("the retry minted %s, want %s", again.Kid, r.Kid)
	}
	imgRequireConverged(t, fx, imgHosts...)
}

// TestShipConvergesImageKeys: a record whose key write failed takes the keys
// at the next ship, whether or not the release declares asset folders.
func TestShipConvergesImageKeys(t *testing.T) {
	fx, token := imgFixture(t, "code-img-ship", imgHosts...)
	laxImageKeyWitness(t)
	u := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/releases"
	missed := provision.RecordKey(shipAssetsAccount, assetsApp, imgHosts[2])
	fs := failRecords(fx)
	ship := func(version string, assets bool) {
		t.Helper()
		meta := metaPart(t, version, "binary")
		if assets {
			meta = metaPartAssets(t, version, "binary", "/assets/")
		}
		if code, out := postShip(t, u, token, []shipPart{meta, {name: "linux-arm64", body: randomBytes(t, 64)}}); code != http.StatusCreated {
			t.Fatalf("ship %s = %d %v", version, code, out)
		}
	}

	fs.fail(missed)
	if status, r, out := imgDo(t, fx, token, http.MethodPost, "key"); status != http.StatusOK || r.Complete {
		t.Fatalf("mint with a record failing = %d %s, want 200, not complete", status, out)
	}
	fs.fail("")
	if len(assetRecord(t, fx, imgHosts[2]).ImageKeys) != 0 {
		t.Fatal("the failing record took the keys anyway")
	}
	ship("v1", false)
	imgRequireConverged(t, fx, imgHosts...)

	// A rotation's failed write, and a release that declares folders.
	fs.fail(missed)
	if status, r, out := imgDo(t, fx, token, http.MethodPost, "rotate-key"); status != http.StatusOK || r.Complete {
		t.Fatalf("rotation with a record failing = %d %s, want 200, not complete", status, out)
	}
	fs.fail("")
	if len(assetRecord(t, fx, imgHosts[2]).ImageKeys) != 1 {
		t.Fatal("the failing record took the rotation anyway")
	}
	ship("v2", true)
	imgRequireConverged(t, fx, imgHosts...)
}

// TestSignerReadingTheKeyAfterRotationSignsValidURLs: the app opens
// CARLOS_IMAGE_KEY, signs, and the record entries verify it; a URL signed
// with the previous key verifies too.
func TestSignerReadingTheKeyAfterRotationSignsValidURLs(t *testing.T) {
	fx, token := imgFixture(t, "code-img-signer", imgHosts[0])
	first := imgMint(t, fx, token)
	v0, _ := imgConfigVar(t, fx)
	old := imgOpen(t, v0.Envelope)
	status, r, out := imgDo(t, fx, token, http.MethodPost, "rotate-key")
	if status != http.StatusOK || !r.Complete || r.PreviousKid != first.Kid {
		t.Fatalf("rotate = %d %s", status, out)
	}
	v1, _ := imgConfigVar(t, fx)
	signer := imgOpen(t, v1.Envelope)
	if signer.Kid != r.Kid || old.Kid != first.Kid || signer.Kid == old.Kid || bytes.Equal(signer.Secret, old.Secret) {
		t.Fatalf("signer %s and previous %s are not the rotation's two distinct keys", signer.Kid, old.Kid)
	}
	var keys []imageurl.Key
	for _, e := range assetRecord(t, fx, imgHosts[0]).ImageKeys {
		keys = append(keys, imgOpen(t, e.Sealed))
	}
	const opts, src = "w=80,h=80,fit=cover", "/media/a.jpg"
	for _, k := range []imageurl.Key{signer, old} {
		s := imageurl.Sign(k, opts, src, "")
		if !imageurl.Verify(keys, opts, src, "", s) {
			t.Fatalf("a URL signed with %s does not verify against the record", k.Kid)
		}
	}
}

// TestEveryCreatedRecordEndsWithTheStateKeys: an instance created after a
// mint holds the state's keys (the witness checks every fixture; this names
// the create door's case).
func TestEveryCreatedRecordEndsWithTheStateKeys(t *testing.T) {
	fx, token := imgFixture(t, "code-img-create", imgHosts[0])
	imgMint(t, fx, token)
	u := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/instances"
	if status, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"shop-new.example.com","region":"ie"}`); status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, out)
	}
	imgRequireConverged(t, fx, imgHosts[0], "shop-new.example.com")
}

// imgPauseStore stops the key door once, just after the nth operation named
// target ("put <key>", or "list <prefix>" from the fan-out), until release.
type imgPauseStore struct {
	release.Store
	target  string
	nth     int
	mu      sync.Mutex
	seen    int
	reached chan struct{}
	resume  chan struct{}
	once    sync.Once
}

func newImgPauseStore(s release.Store, target string, nth int) *imgPauseStore {
	return &imgPauseStore{Store: s, target: target, nth: nth, reached: make(chan struct{}), resume: make(chan struct{})}
}

// release lets the door go on, now or when it gets there. Safe to repeat.
func (p *imgPauseStore) release() { p.once.Do(func() { close(p.resume) }) }

func (p *imgPauseStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := p.Store.Put(ctx, key, body, ifMatch)
	p.step("put "+key, "imageKeyDoor")
	return etag, err
}

func (p *imgPauseStore) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := p.Store.List(ctx, prefix)
	p.step("list "+prefix, "imageKeysFanOut")
	return keys, err
}

// step pauses only an operation inside the console function named: the
// create running beside the door waits on the locks, never here.
func (p *imgPauseStore) step(what, inside string) {
	if what != p.target || !stackHasConsoleFunc(inside) {
		return
	}
	p.mu.Lock()
	p.seen++
	here := p.seen == p.nth
	p.mu.Unlock()
	if here {
		close(p.reached)
		<-p.resume
	}
}

// imgAsync runs one request on its own goroutine: its status arrives on the
// channel, which is closed however the request ends.
func imgAsync(t *testing.T, method, u, token, body string) <-chan int {
	done := make(chan int, 1)
	go func() {
		defer close(done)
		status, _, _ := rawReq(t, method, u, token, body)
		done <- status
	}()
	return done
}

// TestCreationInterleavedWithRotationAtEachStep (spec §5): a rotation
// paused after each of its steps in turn (the state, the config, the
// fan-out's first listing, each record, its second listing) while an
// instance create runs from another goroutine; once both finish, every
// record holds the state's keys. Each step has its own fixture, so the
// records are the same three every time, and a step the rotation never
// reaches fails.
func TestCreationInterleavedWithRotationAtEachStep(t *testing.T) {
	listing := "list " + provision.RecordsPrefix(shipAssetsAccount, assetsApp)
	steps := []struct {
		name, target string
		nth          int
	}{
		{"state", "put " + imageKeyStateKey(shipAssetsAccount, assetsApp), 1},
		{"config", "put " + appconfig.Key(shipAssetsAccount, assetsApp), 1},
		{"first-listing", listing, 1},
		{"record-1", "put " + provision.RecordKey(shipAssetsAccount, assetsApp, imgHosts[0]), 1},
		{"record-2", "put " + provision.RecordKey(shipAssetsAccount, assetsApp, imgHosts[1]), 1},
		{"record-3", "put " + provision.RecordKey(shipAssetsAccount, assetsApp, imgHosts[2]), 1},
		{"second-listing", listing, 2},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			fx, token := imgFixture(t, "code-img-interleave-"+step.name, imgHosts...)
			imgMint(t, fx, token)
			ps := newImgPauseStore(fx.rel, step.target, step.nth)
			fx.srv.cfg.Releases = ps
			// On every exit, before the fixture's own cleanup waits for its
			// handlers: let the rotation go, and join both requests.
			var rotated, created <-chan int
			t.Cleanup(func() {
				ps.release()
				for _, done := range []<-chan int{rotated, created} {
					if done != nil {
						for range done {
						}
					}
				}
				fx.srv.cfg.Releases = fx.rel
			})
			rotated = imgAsync(t, http.MethodPost, imgURL(fx, "rotate-key"), token, `{}`)
			select {
			case <-ps.reached:
			case status := <-rotated:
				t.Fatalf("the rotation finished (%d) without reaching %s #%d", status, step.target, step.nth)
			case <-time.After(30 * time.Second):
				t.Fatalf("the rotation never reached %s #%d", step.target, step.nth)
			}
			const host = "shop-new.example.com"
			created = imgAsync(t, http.MethodPost,
				fx.ts.URL+"/api/cli/apps/"+shipAssetsAccount+"/"+assetsApp+"/instances", token, `{"host":"`+host+`","region":"ie"}`)
			// The create door takes the account lock before the app lock, so
			// that is where it waits behind the paused rotation.
			if !imgAwaitLockWaiter(fx.srv, shipAssetsAccount) {
				t.Fatal("the create never waited behind the paused rotation")
			}
			ps.release()
			if status := <-rotated; status != http.StatusOK {
				t.Fatalf("rotation = %d", status)
			}
			if status := <-created; status != http.StatusCreated {
				t.Fatalf("create = %d", status)
			}
			imgRequireConverged(t, fx, append([]string{host}, imgHosts...)...)
		})
	}
}

// TestDeletedAppLosesItsImageKeyState: deleting the app (the Trash's delete
// now, purgeSweep under it) takes apps/<acct>/<app>/image-keys.json with
// the app's other objects, so the recreated app starts with no key state
// and its records with no entry.
func TestDeletedAppLosesItsImageKeyState(t *testing.T) {
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(cfg *Config) {
		cfg.SecretsPub, _ = mustTestSecretsKey()
	}})
	token := cliToken(t, fx, "paul@keymail.dev", "code-img-deleted-app")
	ctx := context.Background()
	putKass := func(host string) {
		t.Helper()
		if err := provision.PutManifest(ctx, fx.rel, fx.sqid, "kass", provision.Manifest{Schema: 1, App: "kass", Domain: "example.com"}); err != nil {
			t.Fatal(err)
		}
		rec := provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: "kass", Account: fx.sqid,
			Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(), CreatedBy: "paul@keymail.dev"}
		if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
			t.Fatal(err)
		}
	}
	putKass("kass-a.example.com")
	keyURL := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/images/key"
	if status, _, out := rawReq(t, http.MethodPost, keyURL, token, `{}`); status != http.StatusOK {
		t.Fatalf("images key = %d %s", status, out)
	}
	stateKey := imageKeyStateKey(fx.sqid, "kass")
	if _, _, err := fx.rel.Get(ctx, stateKey); err != nil {
		t.Fatalf("no key state after the mint: %v", err)
	}
	c := newBrowser(t)
	signUp(t, fx, c, "code-img-deleted-app-web")
	trashKass(t, fx, "paul@keymail.dev", time.Now())
	if st, _, body := postGated(t, fx, c, fx.u("/trash/delete"),
		url.Values{"csrf": {sessionToken(t, fx, c)}, "app": {"kass"}, "confirm": {"kass"}}); st != http.StatusSeeOther {
		t.Fatalf("delete now = %d:\n%s", st, body)
	}
	if _, _, err := fx.rel.Get(ctx, stateKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the key state outlived the app (err %v)", err)
	}
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", map[string]string{"name": "kass"}, token); st != http.StatusOK {
		t.Fatalf("recreate = %d %v", st, out)
	}
	if err := provision.PutManifest(ctx, fx.rel, fx.sqid, "kass", provision.Manifest{Schema: 1, App: "kass", Domain: "example.com", Channel: "stable", Regions: []string{"ie"}}); err != nil {
		t.Fatal(err)
	}
	if status, _, out := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/instances", token, `{"host":"kass-b.example.com","region":"ie"}`); status != http.StatusCreated {
		t.Fatalf("create on the recreated app = %d %s", status, out)
	}
	if st, _, err := readImageKeyState(ctx, fx.rel, fx.sqid, "kass"); err != nil || st != nil {
		t.Fatalf("the recreated app's key state = %+v %v", st, err)
	}
	rec, err := provision.GetRecord(ctx, fx.rel, fx.sqid, "kass", "kass-b.example.com")
	if err != nil || len(rec.ImageKeys) != 0 {
		t.Fatalf("the recreated app's record = %+v %v, want no image keys", rec, err)
	}
}

// imgSealedEntry is a key-state entry for acct/app sealed to the test
// deployment key, as a mint writes one.
func imgSealedEntry(t *testing.T, acct, app string) imageKeyEntry {
	t.Helper()
	pubB64, fp := mustTestSecretsKey()
	pub, err := appconfig.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	k, err := imageurl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	env, err := appconfig.SealBound(pub, appconfig.Binding{Account: acct, App: app}, []byte(k.Value()))
	if err != nil {
		t.Fatal(err)
	}
	return imageKeyEntry{Kid: k.Kid, Sealed: env, SealedTo: fp, CreatedAt: time.Now().UTC()}
}

// TestRotationBeforeAllocationRecovery: an allocation's record write fails
// (pending), the app's keys are rotated, and recovery's replay then writes
// the record: it ends with the current keys, through allocRecordLocked's
// call under the app lock recovery holds.
func TestRotationBeforeAllocationRecovery(t *testing.T) {
	l := newLtOn(t)
	l.pendingCreate(t, ltOne, "record")
	ctx := context.Background()
	st := &imageKeyState{V: 1, Keys: []imageKeyEntry{imgSealedEntry(t, "bab", ltApp), imgSealedEntry(t, "bab", ltApp)}}
	if err := writeImageKeyState(ctx, l.fx.rel, "bab", ltApp, st, ""); err != nil {
		t.Fatal(err)
	}
	recoverOn(t, l.restart(t))
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	rec, err := provision.GetRecord(ctx, l.fx.rel, "bab", ltApp, ltOne)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := provision.EncodeImageKeys(rec.ImageKeys), provision.EncodeImageKeys(st.recordKeys()); got != want {
		t.Fatalf("the replayed record holds %q, want the state's %q", got, want)
	}
}

// TestLandedRecordTakesTheStateBeforeAndAfterRecovery: an allocation whose
// record landed but whose commit failed already holds the app's keys (the
// apply comes before the commit), and when the keys are deleted before
// recovery, recovery's landed branch clears them from the record.
func TestLandedRecordTakesTheStateBeforeAndAfterRecovery(t *testing.T) {
	l := newLtOn(t)
	ctx := context.Background()
	st := &imageKeyState{V: 1, Keys: []imageKeyEntry{imgSealedEntry(t, "bab", ltApp)}}
	if err := writeImageKeyState(ctx, l.fx.rel, "bab", ltApp, st, ""); err != nil {
		t.Fatal(err)
	}
	held := func() string {
		t.Helper()
		rec, err := provision.GetRecord(ctx, l.fx.rel, "bab", ltApp, ltOne)
		if err != nil {
			t.Fatal(err)
		}
		return provision.EncodeImageKeys(rec.ImageKeys)
	}
	l.pendingCreate(t, ltOne, "commit")
	if got, want := held(), provision.EncodeImageKeys(st.recordKeys()); got != want {
		t.Fatalf("after the failed commit the record holds %q, want the state's %q", got, want)
	}
	_, etag, err := readImageKeyState(ctx, l.fx.rel, "bab", ltApp)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeImageKeyState(ctx, l.fx.rel, "bab", ltApp, nil, etag); err != nil {
		t.Fatal(err)
	}
	recoverOn(t, l.restart(t))
	oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
	if got := held(); got != "" {
		t.Fatalf("recovery left %q on the record of an app with no key state", got)
	}
}

// imgAwaitLockWaiter reports whether a second holder came to wait on the
// account lock of sqid within a few seconds.
func imgAwaitLockWaiter(srv *Server, sqid string) bool {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		srv.acctLocks.mu.Lock()
		e := srv.acctLocks.m[sqid]
		waiting := e != nil && e.refs > 1
		srv.acctLocks.mu.Unlock()
		if waiting {
			return true
		}
		runtime.Gosched()
	}
	return false
}

// TestDeleteWithNoConfigBundleCompletes: an app with no default bundle and
// no key: delete answers complete, twice, and creates no bundle.
func TestDeleteWithNoConfigBundleCompletes(t *testing.T) {
	fx, token := imgFixture(t, "code-img-delete-nobundle", imgHosts[0])
	for i := 0; i < 2; i++ {
		status, r, out := imgDo(t, fx, token, http.MethodDelete, "key")
		if status != http.StatusOK || !r.Complete || !r.Config.OK {
			t.Fatalf("delete %d = %d %s, want 200, complete", i+1, status, out)
		}
	}
	if _, _, err := fx.rel.Get(context.Background(), appconfig.Key(shipAssetsAccount, assetsApp)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("delete created a config bundle (err %v)", err)
	}
}

// TestImageKeyDoorOnAReplacedAppIs404: the app is removed and made again
// under the same name while the request, already past the gate, waits for
// the account lock. The door answers 404 and the replacement has no key
// state and no config value. (Admitting the app again after that lock, as
// appSettingMutation would, admits the replacement and fails this.)
func TestImageKeyDoorOnAReplacedAppIs404(t *testing.T) {
	fx, token := imgFixture(t, "code-img-replaced", imgHosts[0])
	unlock := sync.OnceFunc(fx.srv.lockAccount(shipAssetsAccount))
	var done <-chan int
	t.Cleanup(func() {
		unlock()
		if done != nil {
			for range done {
			}
		}
	})
	done = imgAsync(t, http.MethodPost, imgURL(fx, "key"), token, `{}`)
	if !imgAwaitLockWaiter(fx.srv, shipAssetsAccount) {
		t.Fatal("the request never waited on the account lock")
	}
	now := time.Now()
	if err := fx.st.TrashAppRow(shipAssetsAccountID, assetsApp, now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(shipAssetsAccountID, assetsApp); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(shipAssetsAccountID, assetsApp, "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	unlock()
	if status := <-done; status != http.StatusNotFound {
		t.Fatalf("ensure on a replaced app = %d, want 404", status)
	}
	if st := imgState(t, fx); st != nil {
		t.Fatalf("the replacement has key state %+v", st)
	}
	if _, ok := imgConfigVar(t, fx); ok {
		t.Fatal("the replacement has the config value")
	}
	if keys := assetRecord(t, fx, imgHosts[0]).ImageKeys; len(keys) != 0 {
		t.Fatalf("the record has image keys %+v", keys)
	}
}

// TestInvalidKeyStateIsNeverSpread: a state that does not decode, or fails
// its check, makes ensure and rotation fail with nothing written; delete
// removes it and clears what the config and records already held. Each
// state but the first two decodes, and has one defect.
func TestInvalidKeyStateIsNeverSpread(t *testing.T) {
	good := imgSealedEntry(t, shipAssetsAccount, assetsApp)
	entry := func(sealed, sealedTo, createdAt string) string {
		return `{"v":1,"keys":[{"kid":"` + good.Kid + `","sealed":"` + sealed + `","sealed_to":"` + sealedTo + `","created_at":"` + createdAt + `"}]}`
	}
	const at = "2026-12-01T00:00:00Z"
	for _, c := range []struct{ name, body string }{
		{"truncated", `{"v":1,"keys":[`},
		{"bad-timestamp", entry(good.Sealed, good.SealedTo, "yesterday")},
		{"envelope", entry("Q1NCMg==", good.SealedTo, at)},
		{"fingerprint", entry(good.Sealed, "x", at)},
		{"fingerprint-case", entry(good.Sealed, "sha256:"+strings.ToUpper(strings.TrimPrefix(good.SealedTo, "sha256:")), at)},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, token := imgFixture(t, "code-img-invalid-"+c.name, imgHosts[0])
			ctx := context.Background()
			imgMint(t, fx, token)
			heldKeys := provision.EncodeImageKeys(assetRecord(t, fx, imgHosts[0]).ImageKeys)
			heldVar, _ := imgConfigVar(t, fx)
			key := imageKeyStateKey(shipAssetsAccount, assetsApp)
			_, etag, err := fx.rel.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fx.rel.Put(ctx, key, []byte(c.body), etag); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{"key", "rotate-key"} {
				if status, _, out := imgDo(t, fx, token, http.MethodPost, path); status != http.StatusBadGateway {
					t.Fatalf("%s over an invalid state = %d %s, want 502", path, status, out)
				}
			}
			if got := provision.EncodeImageKeys(assetRecord(t, fx, imgHosts[0]).ImageKeys); got != heldKeys {
				t.Fatalf("an invalid state changed the record to %q", got)
			}
			if v, _ := imgConfigVar(t, fx); !v.Equal(heldVar) {
				t.Fatalf("an invalid state changed the config to %+v", v)
			}
			if status, r, out := imgDo(t, fx, token, http.MethodDelete, "key"); status != http.StatusOK || !r.Complete {
				t.Fatalf("delete over an invalid state = %d %s, want 200, complete", status, out)
			}
			if _, _, err := fx.rel.Get(ctx, key); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the invalid state is still there (err %v)", err)
			}
			imgRequireConverged(t, fx, imgHosts[0])
		})
	}
}

// TestImageKeyDoorsRefuseOnAHostClaimConsole: the three doors answer the
// claimUnsupported 409 and write nothing.
func TestImageKeyDoorsRefuseOnAHostClaimConsole(t *testing.T) {
	fx, token := imgFixture(t, "code-img-claims", imgHosts[0])
	fx.srv.cfg.HostClaim = true
	defer func() { fx.srv.cfg.HostClaim = false }()
	for _, c := range []struct{ method, path string }{{http.MethodPost, "key"}, {http.MethodPost, "rotate-key"}, {http.MethodDelete, "key"}} {
		if status, _, out := imgDo(t, fx, token, c.method, c.path); status != http.StatusConflict || !strings.Contains(out, msgImageKeysClaimUnsupported) {
			t.Fatalf("%s %s on a host-claim console = %d %s", c.method, c.path, status, out)
		}
	}
	if imgState(t, fx) != nil {
		t.Fatal("a refused door wrote state")
	}
}

// TestImageKeyDoorsRecordTheMessage: the caller's reason is on the activity
// row of each change, and a bad one is refused before anything is written.
func TestImageKeyDoorsRecordTheMessage(t *testing.T) {
	fx, token := imgFixture(t, "code-img-message", imgHosts...)
	if status, _, out := rawReq(t, http.MethodPost, imgURL(fx, "key"), token, `{"message":"two\nlines"}`); status != http.StatusBadRequest || imgState(t, fx) != nil {
		t.Fatalf("a bad message = %d %s, want 400 and no key", status, out)
	}
	for _, tc := range []struct{ method, path, body, action, header string }{
		{http.MethodPost, "key", `{"message":"for avatars"}`, "images-key", ""},
		{http.MethodPost, "rotate-key", `{"message":"yearly"}`, "images-rotate-key", ""},
		{http.MethodDelete, "key", "", "images-key-delete", "not used"},
	} {
		var hdr map[string]string
		want := tc.header
		if tc.header != "" {
			hdr = map[string]string{activityMessageHeader: tc.header}
		} else {
			var in struct{ Message string }
			_ = json.Unmarshal([]byte(tc.body), &in)
			want = in.Message
		}
		if status, _, out := rawReqHeader(t, tc.method, imgURL(fx, tc.path), token, tc.body, hdr); status != http.StatusOK {
			t.Fatalf("%s %s = %d %s", tc.method, tc.path, status, out)
		}
		if rows := assetEvents(t, fx, tc.action); len(rows) != 1 || rows[0].Message != want {
			t.Fatalf("%s rows = %+v, want one saying %q", tc.action, rows, want)
		}
	}
}
