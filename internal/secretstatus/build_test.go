package secretstatus

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/secretseal"
)

var errAccessDenied = errors.New("access denied")

const (
	tAcct = "bab"
	tApp  = "shop"
)

// recordingStore notes every call that reaches the store underneath, as
// "<Method> <key or prefix>".
type recordingStore struct {
	release.Store
	mu    sync.Mutex
	calls []string
}

func (r *recordingStore) note(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, s)
}

func (r *recordingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	r.note("Get " + key)
	return r.Store.Get(ctx, key)
}

func (r *recordingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	r.note("Put " + key)
	return r.Store.Put(ctx, key, body, ifMatch)
}

func (r *recordingStore) List(ctx context.Context, prefix string) ([]string, error) {
	r.note("List " + prefix)
	return r.Store.List(ctx, prefix)
}

func (r *recordingStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	r.note("ListDirs " + prefix)
	return r.Store.ListDirs(ctx, prefix)
}

func (r *recordingStore) Delete(ctx context.Context, key string) error {
	r.note("Delete " + key)
	return r.Store.Delete(ctx, key)
}

func (r *recordingStore) got(call string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.calls, call)
}

func (r *recordingStore) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = nil
}

func newStore(t *testing.T) *recordingStore {
	t.Helper()
	return &recordingStore{Store: release.NewDirStore(t.TempDir())}
}

// putRaw writes body at key as it is, past every write check.
func putRaw(t *testing.T, st release.Store, key string, body []byte) {
	t.Helper()
	if _, err := st.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
}

// putManifest writes a manifest of secret vars at key: each value is an
// envelope, or "envelope|claim" for one with a sealed_to.
func putManifest(t *testing.T, st release.Store, key string, vars map[string]string) {
	t.Helper()
	m := appconfig.Manifest{Schema: 1, App: tApp, Vars: map[string]appconfig.Var{}}
	for k, v := range vars {
		env, claim, _ := strings.Cut(v, "|")
		m.Vars[k] = appconfig.Var{Kind: "secret", Envelope: env, SealedTo: claim}
	}
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	putRaw(t, st, key, body)
}

func p256Key(t *testing.T) *ecdh.PrivateKey {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func kemKey(t *testing.T) *secretseal.PrivateKey {
	t.Helper()
	k, err := secretseal.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func sealV1(t *testing.T, k *ecdh.PrivateKey) string {
	t.Helper()
	e, err := appconfig.SealUnbound(k.PublicKey(), []byte("v1 value"))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func sealCSB2(t *testing.T, k *ecdh.PrivateKey) string {
	t.Helper()
	e, err := appconfig.SealBound(k.PublicKey(), appconfig.Binding{Account: tAcct, App: tApp}, []byte("csb2 value"))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func sealCSB3(t *testing.T, k *secretseal.PrivateKey) string {
	t.Helper()
	e, err := secretseal.Seal(k.PublicKey(), secretseal.Binding{Account: tAcct, App: tApp}, []byte("csb3 value"))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func build(t *testing.T, src Source) Report {
	t.Helper()
	r, err := Build(context.Background(), src)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return r
}

func marshal(t *testing.T, r Report) string {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func hasNotRead(r Report, what string, reason Reason) bool {
	return slices.Contains(r.NotRead, NotRead{What: what, Reason: reason})
}

var (
	defaultKey = appconfig.Key(tAcct, tApp)
	prodKey    = appconfig.EnvironmentKey(tAcct, tApp, "prod")
	hostKey    = appconfig.InstanceConfigKey(tAcct, tApp, "a.shop.example.com")
)

func TestBuildCountsEveryBundle(t *testing.T) {
	st := newStore(t)
	p := p256Key(t)
	putManifest(t, st, defaultKey, map[string]string{"OLD": sealV1(t, p), "NEW": sealCSB2(t, p)})
	putManifest(t, st, prodKey, map[string]string{"PROD": sealCSB2(t, p)})
	putManifest(t, st, hostKey, map[string]string{"HOST": sealCSB3(t, kemKey(t))})

	r := build(t, Source{Store: st})
	if want := (Counts{V1: 1, CSB2: 2, CSB3: 1}); r.Config != want {
		t.Errorf("Config = %+v, want %+v", r.Config, want)
	}
	want := []VarRef{{Account: tAcct, App: tApp, Bundle: "default", Var: "OLD"}}
	if !slices.Equal(r.V1, want) {
		t.Errorf("V1 = %+v, want %+v", r.V1, want)
	}
	if len(r.NotRead) != 0 {
		t.Errorf("NotRead = %+v, want none", r.NotRead)
	}
}

func TestBuildGroupsByClaim(t *testing.T) {
	st := newStore(t)
	p := p256Key(t)
	deploymentFP := appconfig.KeyFingerprint(p.PublicKey())
	fleetFP := appconfig.KeyFingerprint(p256Key(t).PublicKey())
	otherFP := kemKey(t).PublicKey().Fingerprint()
	putManifest(t, st, defaultKey, map[string]string{
		"DEPLOY":  sealCSB2(t, p) + "|" + deploymentFP,
		"FLEET":   sealCSB2(t, p) + "|" + fleetFP,
		"NONE":    sealV1(t, p),
		"OTHER":   sealCSB3(t, kemKey(t)) + "|" + otherFP,
		"UNKNOWN": sealCSB2(t, p) + "|junk\x1b[0m",
	})

	r := build(t, Source{Store: st, DeploymentFP: deploymentFP, FleetFPs: map[string]bool{fleetFP: true}})
	want := []ClaimRow{
		{Holder: HolderDeployment, Fingerprint: deploymentFP, Counts: Counts{CSB2: 1}},
		{Holder: HolderFleetHistory, Counts: Counts{CSB2: 1}},
		{Holder: HolderNone, Counts: Counts{V1: 1}},
		{Holder: HolderUnrecognised, Counts: Counts{CSB2: 1}},
		{Holder: HolderOtherKey, Counts: Counts{CSB3: 1}},
	}
	if !slices.Equal(r.ByClaim, want) {
		t.Errorf("ByClaim = %+v\nwant      %+v", r.ByClaim, want)
	}
	if want := (Counts{V1: 1, CSB2: 3, CSB3: 1}); r.Config != want {
		t.Errorf("Config = %+v, want %+v", r.Config, want)
	}
	js := marshal(t, r)
	if strings.Contains(js, "junk") {
		t.Errorf("the report carries the malformed claim: %s", js)
	}
	// A row names a holder and its formats; nothing counts fleets.
	if strings.Contains(js, `"fleets"`) || strings.Contains(js, `"fleet_count"`) {
		t.Errorf("the report counts fleets: %s", js)
	}
}

func TestBuildVerifiesWithWhateverKeysItHas(t *testing.T) {
	p, k := p256Key(t), kemKey(t)
	st := newStore(t)
	putManifest(t, st, defaultKey, map[string]string{
		"V1":   sealV1(t, p),
		"CSB2": sealCSB2(t, p),
		"CSB3": sealCSB3(t, k), // unclaimed: never Mismatched
	})

	cases := []struct {
		name string
		keys appconfig.Keys
		want Verified
	}{
		{"P-256 only", appconfigtest.Keys(t, p, nil), Verified{Opened: 2, NoKey: 1}},
		{"KEM only", appconfigtest.Keys(t, nil, k), Verified{Opened: 1, NoKey: 2}},
		{"both", appconfigtest.Keys(t, p, k), Verified{Opened: 3}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := build(t, Source{Store: st, Keys: c.keys})
			if r.Verified == nil {
				t.Fatal("Verified = nil with keys held")
			}
			got := *r.Verified
			if got.Opened != c.want.Opened || got.NoKey != c.want.NoKey || len(got.Failed) != 0 || len(got.Mismatched) != 0 {
				t.Errorf("Verified = %+v, want %+v", got, c.want)
			}
		})
	}

	t.Run("wrong keys", func(t *testing.T) {
		st := newStore(t)
		otherKEM := kemKey(t)
		putManifest(t, st, defaultKey, map[string]string{
			"ELSEWHERE": sealCSB2(t, p256Key(t)),                                          // unclaimed, another P-256 key
			"CLAIMED":   sealCSB3(t, otherKEM) + "|" + otherKEM.PublicKey().Fingerprint(), // claims another KEM key
			"MINE":      sealCSB3(t, k),
		})
		r := build(t, Source{Store: st, Keys: appconfigtest.Keys(t, p, k)})
		v := r.Verified
		ref := func(name string) []VarRef {
			return []VarRef{{Account: tAcct, App: tApp, Bundle: "default", Var: name}}
		}
		if v.Opened != 1 || !slices.Equal(v.Failed, ref("ELSEWHERE")) || !slices.Equal(v.Mismatched, ref("CLAIMED")) {
			t.Errorf("Verified = %+v", *v)
		}
	})

	t.Run("CSB2 claim checked before opening", func(t *testing.T) {
		st := newStore(t)
		putManifest(t, st, defaultKey, map[string]string{
			"OTHERCLAIM": sealCSB2(t, p) + "|" + appconfig.KeyFingerprint(p256Key(t).PublicKey()),
			"BADCLAIM":   sealCSB2(t, p) + "|not-a-fingerprint",
			"OWNCLAIM":   sealCSB2(t, p) + "|" + appconfig.KeyFingerprint(p.PublicKey()),
		})
		r := build(t, Source{Store: st, Keys: appconfigtest.Keys(t, p, nil)})
		v := r.Verified
		want := []VarRef{
			{Account: tAcct, App: tApp, Bundle: "default", Var: "BADCLAIM"},
			{Account: tAcct, App: tApp, Bundle: "default", Var: "OTHERCLAIM"},
		}
		if v.Opened != 1 || !slices.Equal(v.Mismatched, want) || len(v.Failed) != 0 {
			t.Errorf("Verified = %+v", *v)
		}
	})
}

func TestBuildUnverifiedWithoutKeys(t *testing.T) {
	st := newStore(t)
	putManifest(t, st, defaultKey, map[string]string{"A": sealCSB2(t, p256Key(t))})
	r := build(t, Source{Store: st})
	if r.Verified != nil {
		t.Errorf("Verified = %+v, want nil", *r.Verified)
	}
	if !strings.Contains(marshal(t, r), `"verified":null`) {
		t.Errorf("unverified report does not say so: %s", marshal(t, r))
	}
}

func TestBuildCountsMalformedAsOther(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString
	zeroPoint := append([]byte(secretseal.Prefix), make([]byte, secretseal.EncSize+20)...)
	st := newStore(t)
	putManifest(t, st, defaultKey, map[string]string{
		"EMPTY":   "",
		"HELLO":   b64([]byte("hello world")),
		"BARE2":   b64([]byte("CSB2")),
		"ZEROED":  b64(zeroPoint),
		"FUTURE":  b64([]byte("CSB9 something from a later release")),
		"NOTB64":  "not base64 at all!",
		"ALSOBAD": "%%%",
	})
	r := build(t, Source{Store: st, Keys: appconfigtest.Keys(t, p256Key(t), kemKey(t))})
	if want := (Counts{Other: 7}); r.Config != want {
		t.Errorf("Config = %+v, want %+v", r.Config, want)
	}
	if len(r.V1) != 0 {
		t.Errorf("V1 = %+v, want none", r.V1)
	}
	if v := r.Verified; v.Opened != 0 || v.NoKey != 0 || len(v.Failed) != 0 || len(v.Mismatched) != 0 {
		t.Errorf("a malformed secret was opened: %+v", *v)
	}
}

func TestBuildEnvironmentSuffixIsExact(t *testing.T) {
	st := newStore(t)
	p := p256Key(t)
	putManifest(t, st, prodKey, map[string]string{"PROD": sealCSB2(t, p)})
	noSuffix := strings.TrimSuffix(prodKey, ".json")
	body, _, err := st.Get(context.Background(), prodKey)
	if err != nil {
		t.Fatal(err)
	}
	putRaw(t, st, noSuffix, body)
	st.reset()

	r := build(t, Source{Store: st})
	if want := (Counts{CSB2: 1}); r.Config != want {
		t.Errorf("Config = %+v, want %+v", r.Config, want)
	}
	want := []NotRead{{What: tAcct + "/" + tApp + ` environment "prod"`, Reason: ReasonEnvNoJSON}}
	if !slices.Equal(r.NotRead, want) {
		t.Errorf("NotRead = %+v, want %+v", r.NotRead, want)
	}
	if st.got("Get " + noSuffix) {
		t.Errorf("Build read %s", noSuffix)
	}
}

func TestBuildRefusesBadShapesBeforeReading(t *testing.T) {
	st := newStore(t)
	p := p256Key(t)
	bad := []string{
		appconfig.EnvironmentsPrefix(tAcct, tApp) + "x/y.json",
		appconfig.EnvironmentsPrefix(tAcct, tApp) + "Prod.json",
		appconfig.InstancesConfigPrefix(tAcct, tApp) + "Bad Host.json",
		appconfig.InstancesConfigPrefix(tAcct, tApp) + "nested/a.json",
		appconfig.InstancesConfigPrefix(tAcct, tApp) + "a.shop.example.com",
	}
	for _, k := range bad {
		putManifest(t, st, k, map[string]string{"X": sealCSB2(t, p)})
	}
	st.reset()

	r := build(t, Source{Store: st})
	for _, k := range bad {
		if st.got("Get " + k) {
			t.Errorf("Build read %s", k)
		}
	}
	if r.Config != (Counts{}) {
		t.Errorf("Config = %+v, want nothing counted", r.Config)
	}
	app := tAcct + "/" + tApp
	want := []NotRead{
		{What: app, Reason: ReasonNotEnvBundle},
		{What: app, Reason: ReasonNotEnvBundle},
		{What: app, Reason: ReasonNotOverlay},
		{What: app, Reason: ReasonNotOverlay},
		{What: app, Reason: ReasonNotOverlay},
	}
	if !slices.Equal(r.NotRead, want) {
		t.Errorf("NotRead = %+v\nwant      %+v", r.NotRead, want)
	}
	if js := marshal(t, r); strings.Contains(js, "Bad Host") || strings.Contains(js, "nested") || strings.Contains(js, "Prod") {
		t.Errorf("the report names a refused key: %s", js)
	}
}

func TestBuildBadVarNameNotEchoed(t *testing.T) {
	st := newStore(t)
	p := p256Key(t)
	putManifest(t, st, defaultKey, map[string]string{
		"A\nB":    sealV1(t, p),
		"\x1b[2J": sealCSB2(t, p),
	})
	r := build(t, Source{Store: st, Keys: appconfigtest.Keys(t, p, nil)})
	if want := (Counts{V1: 1, CSB2: 1}); r.Config != want {
		t.Errorf("Config = %+v, want %+v", r.Config, want)
	}
	if want := []ClaimRow{{Holder: HolderNone, Counts: Counts{V1: 1, CSB2: 1}}}; !slices.Equal(r.ByClaim, want) {
		t.Errorf("ByClaim = %+v, want %+v", r.ByClaim, want)
	}
	if len(r.V1) != 0 {
		t.Errorf("V1 = %+v, want none", r.V1)
	}
	want := []NotRead{{What: tAcct + "/" + tApp + " default", Reason: ReasonBadVar}}
	if !slices.Equal(r.NotRead, want) {
		t.Errorf("NotRead = %+v, want %+v", r.NotRead, want)
	}
	if v := r.Verified; v.Opened != 0 || v.NoKey != 0 {
		t.Errorf("a badly named var was verified: %+v", *v)
	}
	js := marshal(t, r)
	for _, name := range []string{`A\nB`, `\u001b[2J`, "A\nB", "\x1b[2J"} {
		if strings.Contains(js, name) {
			t.Errorf("the report carries the name %q: %s", name, js)
		}
	}
}

func TestBuildReportsWhatItCouldNotRead(t *testing.T) {
	st := newStore(t)
	putRaw(t, st, defaultKey, []byte("{not json"))
	putRaw(t, st, "apps/Bad Account/x/config.json", []byte("{}"))
	putRaw(t, st, "apps/bab/Bad App/config.json", []byte("{}"))
	unread := []NotRead{{What: "bab/home", Reason: ReasonFleetRecord}}

	r, err := Build(context.Background(), Source{Store: st, Unread: unread})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []NotRead{
		{What: "bab/home", Reason: ReasonFleetRecord},
		{Reason: ReasonNotAppPath},
		{Reason: ReasonNotAppPath},
		{What: tAcct + "/" + tApp + " default", Reason: ReasonUnreadable},
	}
	if !slices.Equal(r.NotRead, want) {
		t.Errorf("NotRead = %+v\nwant      %+v", r.NotRead, want)
	}
	if st.got("ListDirs apps/Bad Account/") || st.got("Get apps/bab/Bad App/config.json") {
		t.Errorf("Build read under a path that is not an app: %v", st.calls)
	}
	if js := marshal(t, r); strings.Contains(js, "Bad") {
		t.Errorf("the report names a refused path: %s", js)
	}
}

func TestBuildFailsOnlyOnTheTopListing(t *testing.T) {
	st := &listDirsFailStore{Store: release.NewDirStore(t.TempDir())}
	if _, err := Build(context.Background(), Source{Store: st}); err == nil {
		t.Fatal("Build with an unlistable bucket returned no error")
	}
}

// lists is every List call r saw, in order.
func (r *recordingStore) lists() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.calls {
		if strings.HasPrefix(c, "List ") {
			out = append(out, c)
		}
	}
	return out
}

// localFixture is three accounts' shop app, each with a default bundle, an
// environment and an instance overlay, plus keys of the wrong shape under
// both folders.
func localFixture(t *testing.T) (*recordingStore, []string) {
	t.Helper()
	st := newStore(t)
	p := p256Key(t)
	for _, acct := range []string{"bab", "cab", "dab"} {
		putManifest(t, st, appconfig.Key(acct, tApp), map[string]string{"OLD": sealV1(t, p)})
		putManifest(t, st, appconfig.EnvironmentKey(acct, tApp, "prod"), map[string]string{"PROD": sealCSB2(t, p)})
		putManifest(t, st, appconfig.InstanceConfigKey(acct, tApp, "a.shop.example.com"), map[string]string{"HOST": sealCSB3(t, kemKey(t))})
	}
	bad := []string{
		appconfig.EnvironmentsPrefix("cab", tApp) + "x/y.json",
		appconfig.InstancesConfigPrefix("cab", tApp) + "Bad Host.json",
	}
	for _, k := range bad {
		putManifest(t, st, k, map[string]string{"X": sealCSB2(t, p)})
	}
	putRaw(t, st, release.ReleasesPrefix("bab", tApp)+"v1/manifest.json", []byte("{}"))
	st.reset()
	return st, bad
}

// A directory store's every List walks the whole deployment, so with
// LocalStore Build lists apps/ once and groups the keys by app, instead of
// two whole-tree walks per app. The report is the one per-app listings
// give, and a key of the wrong shape is still refused before it is read.
func TestBuildListsALocalStoreOnce(t *testing.T) {
	st, bad := localFixture(t)
	perApp := build(t, Source{Store: st})
	if got := len(st.lists()); got != 6 {
		t.Fatalf("per-app listings: %d List calls, want 6 (the fixture changed?)", got)
	}
	st.reset()

	once := build(t, Source{Store: st, LocalStore: true})
	if got, want := st.lists(), []string{"List apps/"}; !slices.Equal(got, want) {
		t.Errorf("List calls = %q, want %q", got, want)
	}
	if a, b := marshal(t, perApp), marshal(t, once); a != b {
		t.Errorf("the report differs:\nper app %s\nonce    %s", a, b)
	}
	if want := (Counts{V1: 3, CSB2: 3, CSB3: 3}); once.Config != want {
		t.Errorf("Config = %+v, want %+v", once.Config, want)
	}
	for _, k := range bad {
		if st.got("Get " + k) {
			t.Errorf("Build read %s", k)
		}
	}
	for _, c := range st.calls {
		if !strings.HasPrefix(c, "List ") && !strings.HasPrefix(c, "ListDirs ") && !strings.HasPrefix(c, "Get ") {
			t.Errorf("Build called %s", c)
		}
	}
}

// When the one listing fails, every app's two folders are unread, as each
// of their own listings would have been on the same store.
func TestBuildLocalStoreListingFails(t *testing.T) {
	st, _ := localFixture(t)
	perApp := build(t, Source{Store: listFailStore{st}})
	once := build(t, Source{Store: listFailStore{st}, LocalStore: true})
	if a, b := marshal(t, perApp), marshal(t, once); a != b {
		t.Errorf("the report differs:\nper app %s\nonce    %s", a, b)
	}
	if !hasNotRead(once, "cab/"+tApp+" environments/", ReasonUnreadable) || !hasNotRead(once, "dab/"+tApp+" instances-config/", ReasonUnreadable) {
		t.Errorf("NotRead = %+v, want each app's folders unreadable", once.NotRead)
	}
	if want := (Counts{V1: 3}); once.Config != want {
		t.Errorf("Config = %+v, want the default bundles still read (%+v)", once.Config, want)
	}
}

type listDirsFailStore struct{ release.Store }

func (listDirsFailStore) ListDirs(context.Context, string) ([]string, error) {
	return nil, errAccessDenied
}

func TestBuildStaleWritersUnknown(t *testing.T) {
	r := build(t, Source{Store: newStore(t)})
	if r.StaleWriters != "unknown" {
		t.Errorf("StaleWriters = %q, want unknown", r.StaleWriters)
	}
	if len(r.NotMeasured) == 0 || r.NotMeasured[0] != NotMeasuredEscrow {
		t.Errorf("NotMeasured = %q, want escrow first", r.NotMeasured)
	}
	if !slices.Contains(r.NotMeasured, NotMeasuredPlacement) {
		t.Errorf("NotMeasured = %q, want fleet placement named", r.NotMeasured)
	}
	want := []string{NotMeasuredEscrow, NotMeasuredPlacement, NotMeasuredVersions, NotMeasuredDBR1, NotMeasuredKeymail}
	if !slices.Equal(r.NotMeasured, want) {
		t.Errorf("NotMeasured = %q, want %q", r.NotMeasured, want)
	}
}

func TestFleetKeyFPsIsReadOnly(t *testing.T) {
	st := newStore(t)
	good := appconfig.KeyFingerprint(p256Key(t).PublicKey())
	rec := func(acct, fleet string, fps ...string) {
		body, err := json.Marshal(release.FleetOwner{Fleet: fleet, Account: acct, SecretsKeyFPs: fps})
		if err != nil {
			t.Fatal(err)
		}
		putRaw(t, st, release.FleetOwnerKey(acct, fleet), body)
	}
	rec("bab", "home", good, "junk\x1b[0m", "sha256:ABC")
	putRaw(t, st, release.FleetOwnerKey("xyz", "away"), []byte("{not json"))
	putRaw(t, st, release.FleetOwnerKey("Bad Acct", "away"), []byte("{not json"))
	putRaw(t, st, "accounts/bab/profile.json", []byte("{not json")) // not a fleet record
	st.reset()

	fps, unread, err := FleetKeyFPs(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	if len(fps) != 1 || !fps[good] {
		t.Errorf("fps = %v, want only %s", fps, good)
	}
	want := []NotRead{{Reason: ReasonFleetRecord}, {What: "xyz/away", Reason: ReasonFleetRecord}}
	if !slices.Equal(unread, want) {
		t.Errorf("unread = %+v, want %+v", unread, want)
	}
	for _, c := range st.calls {
		if !strings.HasPrefix(c, "List ") && !strings.HasPrefix(c, "Get ") {
			t.Errorf("FleetKeyFPs called %s", c)
		}
	}
	if st.got("Get accounts/bab/profile.json") {
		t.Error("FleetKeyFPs read an object that is not a fleet record")
	}

	if _, _, err := FleetKeyFPs(context.Background(), listFailStore{st}); err == nil {
		t.Error("a failed listing returned no error")
	}
}

type listFailStore struct{ release.Store }

func (listFailStore) List(context.Context, string) ([]string, error) {
	return nil, errAccessDenied
}

// A fleet record is credited only where the console would have written it:
// both path names pass their shape checks before anything reads it, and the
// record names the account and fleet its path does
// (Server.recordFleetKeyFP's errFleetOwnerConflict). Anything else is a
// NotRead, never a fingerprint.
func TestFleetKeyFPsCreditsOnlyRecordsTheConsoleWouldWrite(t *testing.T) {
	st := newStore(t)
	fp := func() string { return appconfig.KeyFingerprint(p256Key(t).PublicKey()) }
	put := func(key, acct, fleet, f string) {
		body, err := json.Marshal(release.FleetOwner{Fleet: fleet, Account: acct, SecretsKeyFPs: []string{f}})
		if err != nil {
			t.Fatal(err)
		}
		putRaw(t, st, key, body)
	}
	good, badAcct, badFleet, otherAcct, otherFleet := fp(), fp(), fp(), fp(), fp()
	put(release.FleetOwnerKey("bab", "home"), "bab", "home", good)
	badAcctKey := "accounts/Bad Acct/fleets/away.json"
	put(badAcctKey, "Bad Acct", "away", badAcct)
	badFleetKey := "accounts/bab/fleets/Bad Fleet.json"
	put(badFleetKey, "bab", "Bad Fleet", badFleet)
	put(release.FleetOwnerKey("xyz", "away"), "other", "away", otherAcct)
	put(release.FleetOwnerKey("xyz", "far"), "xyz", "near", otherFleet)
	st.reset()

	fps, unread, err := FleetKeyFPs(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	if len(fps) != 1 || !fps[good] {
		t.Errorf("fps = %v, want only the record whose path and body agree (%s)", fps, good)
	}
	want := []NotRead{
		{Reason: ReasonFleetRecord},
		{Reason: ReasonFleetRecord},
		{What: "xyz/away", Reason: ReasonFleetRecord},
		{What: "xyz/far", Reason: ReasonFleetRecord},
	}
	if !slices.Equal(unread, want) {
		t.Errorf("unread = %+v\nwant     %+v", unread, want)
	}
	for _, k := range []string{badAcctKey, badFleetKey} {
		if st.got("Get " + k) {
			t.Errorf("FleetKeyFPs read %s, whose path names no valid account and fleet", k)
		}
	}
}
