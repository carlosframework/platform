package console

// Region secrets key spec (2026-12-17), review rounds 1 and 2: the
// key-separation check at start and the evidence it demands of every fleet
// owner record, the stale check on the view an instance renders, that no
// refusal names a secret to any principal, the create door on the final
// environment, the keyless console, and the trusted-sealer boundary.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// rskStart runs the console's start checks with regions as its
// CONSOLE_REGION_SECRETS_PUBKEYS, against the fixture's registry and
// bucket.
func rskStart(t *testing.T, fx *consoleFixture, regions map[string]string) error {
	t.Helper()
	cfg := fx.srv.cfg
	cfg.RegionSecretsPub = regions
	keys, err := checkRegionSecretsKeys(cfg)
	if err != nil {
		t.Fatal(err)
	}
	prev := fx.srv.regionKeys
	fx.srv.regionKeys = keys
	defer func() { fx.srv.regionKeys = prev }()
	return fx.srv.checkRegionKeysAtStart()
}

// R1, key separation: a key a fleet registered, now or ever, cannot become
// a region's key. The fleet key door refuses the other order
// (TestFleetKeyDoorRefusesARegionKey).
func TestRegionKeyThatWasAFleetKeyStopsTheConsole(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-rsk-fleetfirst")
	ctx := context.Background()
	first, second, own := skNewKey(t), skNewKey(t), skNewKey(t)
	skRegister(t, fx, token, "home", first)

	if err := rskStart(t, fx, map[string]string{"uk": own.pub}); err != nil {
		t.Fatalf("a region with a key of its own: %v", err)
	}
	wantClash := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "region uk is given a key that fleet home of account "+fx.sqid+" registered as its own") {
			t.Fatalf("%s: err = %v, want the fleet key refusal", what, err)
		}
	}
	wantClash("the fleet's current key", rskStart(t, fx, map[string]string{"uk": first.pub}))

	// The fleet replaces its key: the old one is still a key a customer's
	// boxes held, and the new one is the fleet's now.
	skRegister(t, fx, token, "home", second)
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != second.fp {
		t.Fatalf("the fleet's row holds %s, want the second key", row.SecretsKeyFP)
	}
	wantClash("a key the fleet replaced", rskStart(t, fx, map[string]string{"uk": first.pub}))
	wantClash("the fleet's new key", rskStart(t, fx, map[string]string{"uk": second.pub}))

	keys := func(k skFleetKey) map[string]regionSecretsKey {
		return map[string]regionSecretsKey{"uk": {Code: "uk", FP: k.fp}}
	}
	// A fleet gone from the registry leaves its record, and its key.
	wantClash("a fleet with a record and no row", checkRegionKeysAgainstFleets(ctx, fx.rel, nil, keys(first)))
	// A row whose record cannot be seen still counts.
	wantClash("a row with no bucket", checkRegionKeysAgainstFleets(ctx, nil,
		[]registry.Fleet{{Name: "home", Account: fx.sqid, SecretsKeyFP: second.fp}}, keys(second)))

	// What cannot be read refuses, and a console with no region keys reads
	// nothing at all.
	if err := checkRegionKeysAgainstFleets(ctx, listFailStore{fx.rel}, nil, keys(own)); err == nil || !strings.Contains(err.Error(), "could not check the regions' keys against the fleets' keys") {
		t.Fatalf("an unlistable bucket: err = %v", err)
	}
	if err := checkRegionKeysAgainstFleets(ctx, listFailStore{fx.rel}, nil, nil); err != nil {
		t.Fatalf("no region keys: %v", err)
	}
}

// rskPutOver writes body over whatever key holds.
func rskPutOver(t *testing.T, fx *consoleFixture, key string, body []byte) {
	t.Helper()
	_, etag, err := fx.rel.Get(context.Background(), key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), key, body, etag); err != nil {
		t.Fatal(err)
	}
}

// vanishStore is a store whose Get answers os.ErrNotExist for one key it
// still lists: a record deleted between the list and the read.
type vanishStore struct {
	release.Store
	key string
}

func (v vanishStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == v.key {
		return nil, "", os.ErrNotExist
	}
	return v.Store.Get(ctx, key)
}

// R1, key separation: the start check takes a fleet owner record as
// evidence of the fleet's keys only when the record is there and is one the
// console and a box would both accept. For a deleted fleet the record is
// the only evidence left, so anything less stops the start. No region key
// here clashes with a fleet's: each case fails on the evidence alone.
func TestRegionKeyStartCheckDemandsWholeFleetHistory(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-rsk-history")
	ctx := context.Background()
	held, own := skNewKey(t), skNewKey(t)
	skRegister(t, fx, token, "home", held)
	keys := map[string]regionSecretsKey{"uk": {Code: "uk", FP: own.fp}}
	row := []registry.Fleet{{Name: "home", Account: fx.sqid, SecretsKeyFP: held.fp}}
	key := release.FleetOwnerKey(fx.sqid, "home")
	good, _, err := fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var whole release.FleetOwner
	if err := json.Unmarshal(good, &whole); err != nil {
		t.Fatal(err)
	}
	wantUnread := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "could not check the regions' keys against the fleets' keys ("+key) {
			t.Fatalf("%s: err = %v, want the start refused over %s", what, err, key)
		}
	}
	if err := checkRegionKeysAgainstFleets(ctx, fx.rel, row, keys); err != nil {
		t.Fatalf("a whole record and its row: %v", err)
	}
	if err := checkRegionKeysAgainstFleets(ctx, fx.rel, nil, keys); err != nil {
		t.Fatalf("a deleted fleet's whole record: %v", err)
	}

	// The row is gone. A second list must not erase the only evidence
	// that this fleet held the proposed region key.
	for _, field := range []string{"secrets_key_fps", "Secrets_Key_Fps"} {
		t.Run(field, func(t *testing.T) {
			body := strings.TrimSuffix(strings.TrimSpace(string(good)), "}") + `,"` + field + `":[]}`
			rskPutOver(t, fx, key, []byte(body))
			proposed := map[string]regionSecretsKey{"uk": {Code: "uk", FP: held.fp}}
			if err := checkRegionKeysAgainstFleets(ctx, fx.rel, nil, proposed); err == nil {
				t.Fatal("accepted a deleted fleet's repeated key history")
			}
		})
	}
	rskPutOver(t, fx, key, good)

	// Listed, and gone at the read.
	wantUnread("a record that vanished mid-read", checkRegionKeysAgainstFleets(ctx, vanishStore{fx.rel, key}, nil, keys))

	rec := func(edit func(*release.FleetOwner)) string {
		r := whole
		r.SecretsKeyFPs = slices.Clone(whole.SecretsKeyFPs)
		edit(&r)
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, c := range []struct{ what, body string }{
		{"not JSON", "{not json"},
		{"null", "null"},
		{"an empty object", "{}"},
		{"a record naming another fleet", rec(func(r *release.FleetOwner) { r.Fleet = "other" })},
		{"a record naming another account", rec(func(r *release.FleetOwner) { r.Account = "zzz" })},
		{"an empty fingerprint", rec(func(r *release.FleetOwner) { r.SecretsKeyFPs = append(r.SecretsKeyFPs, "") })},
		{"a malformed fingerprint", rec(func(r *release.FleetOwner) { r.SecretsKeyFPs = append(r.SecretsKeyFPs, "sha256:abc") })},
		{"a fingerprint listed twice", rec(func(r *release.FleetOwner) { r.SecretsKeyFPs = append(r.SecretsKeyFPs, held.fp) })},
		{"a field the record does not have", strings.Replace(string(good), "{", `{"extra":1,`, 1)},
	} {
		rskPutOver(t, fx, key, []byte(c.body))
		wantUnread(c.what+", a deleted fleet", checkRegionKeysAgainstFleets(ctx, fx.rel, nil, keys))
		wantUnread(c.what+", a fleet with a row", checkRegionKeysAgainstFleets(ctx, fx.rel, row, keys))
	}

	// A record that lists no key is a fleet that never registered one, unless
	// its row holds a key: then the history has a hole in it.
	rskPutOver(t, fx, key, []byte(rec(func(r *release.FleetOwner) { r.SecretsKeyFPs = nil })))
	if err := checkRegionKeysAgainstFleets(ctx, fx.rel, nil, keys); err != nil {
		t.Fatalf("a fleet that never registered a key: %v", err)
	}
	wantUnread("a row holding a key its record does not list", checkRegionKeysAgainstFleets(ctx, fx.rel, row, keys))
	// And a row with a key and no record at all.
	if err := checkRegionKeysAgainstFleets(ctx, fx.rel, []registry.Fleet{{Name: "elsewhere", Account: fx.sqid, SecretsKeyFP: held.fp}}, keys); err == nil || !strings.Contains(err.Error(), "does not list the key the fleet holds now") {
		t.Fatalf("a row with no record: err = %v", err)
	}

	// The whole record back: the start goes through again.
	rskPutOver(t, fx, key, good)
	if err := checkRegionKeysAgainstFleets(ctx, fx.rel, row, keys); err != nil {
		t.Fatalf("the record restored: %v", err)
	}
}

// rskAccount is the fixture's account row.
func rskAccount(t *testing.T, fx *consoleFixture) *Account {
	t.Helper()
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account: %v %v", acct, err)
	}
	return acct
}

// rskStaleSentence is the stale refusal, whole, for n secrets: the only
// sentence the door has, whoever asks.
func rskStaleSentence(n int) string {
	are := "are"
	if n == 1 {
		are = "is"
	}
	return fmt.Sprintf("region uk has its own secrets key, and %d of shop's secrets %s not sealed for it. "+
		"an operator can list them with carlos secrets list. set them again with carlos secrets set, and rotate any credential the platform made (carlos store rotate, carlos email rotate)", n, are)
}

// The stale check reads the view the instance renders: an owned
// environment alone, a named one over the default. Its refusal counts what
// that view lacks and names none of it.
func TestRegionStaleReadsWhatTheInstanceRenders(t *testing.T) {
	fx, _, uk, _ := rskFixture(t, "code-rsk-view")
	ctx := context.Background()
	dep, depFP := mustTestSecretsKey()
	acct := rskAccount(t, fx)
	rskRegions(t, fx, "uk")
	stale := func() appconfig.Var {
		return appconfig.Var{Kind: "secret", Envelope: skSeal(t, fx, dep, true), SealedTo: depFP}
	}
	forUK := func() appconfig.Var {
		v := stale()
		v.SealedAlso = map[string]string{uk.fp: skSeal(t, fx, uk.pub, true)}
		return v
	}
	apply := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	want := func(what, env string, n int) {
		t.Helper()
		ref := fx.srv.regionStaleRefusal(ctx, acct, "shop", env, "uk")
		if n == 0 {
			if ref != nil {
				t.Fatalf("%s: %+v, want no refusal", what, ref)
			}
			return
		}
		if ref == nil || ref.Status != http.StatusConflict || ref.Msg != rskStaleSentence(n) {
			t.Fatalf("%s: %+v, want %q", what, ref, rskStaleSentence(n))
		}
	}
	// The default bundle holds a secret uk's boxes cannot open.
	_, err := appconfig.Apply(ctx, fx.rel, fx.sqid, "shop", map[string]appconfig.Var{"DEFAULT_KEY": stale()}, nil)
	apply(err)
	// An owned environment whose own secret is sealed for uk renders alone,
	// so the default's stale secret is not its business.
	_, err = appconfig.ApplyEnvironmentOwned(ctx, fx.rel, fx.sqid, "shop", "alta-env", "alta", map[string]appconfig.Var{"TEAM_KEY": forUK()}, nil)
	apply(err)
	want("an owned environment sealed for uk", "alta-env", 0)

	// Its own stale secret counts, and the default's still does not.
	_, err = appconfig.ApplyEnvironmentOwned(ctx, fx.rel, fx.sqid, "shop", "alta-env", "alta", map[string]appconfig.Var{"TEAM_OLD": stale()}, nil)
	apply(err)
	want("an owned environment with one stale secret", "alta-env", 1)

	// A named environment reads over the default: its own and the default's.
	_, err = appconfig.ApplyEnvironment(ctx, fx.rel, fx.sqid, "shop", "staging", map[string]appconfig.Var{"STAGING_OLD": stale()}, nil)
	apply(err)
	want("a named environment over the default", "staging", 2)
	want("the default bundle", "", 1)
	// The environment's value wins over the default's, as it does on a box.
	_, err = appconfig.ApplyEnvironment(ctx, fx.rel, fx.sqid, "shop", "staging", map[string]appconfig.Var{"DEFAULT_KEY": forUK(), "STAGING_OLD": forUK()}, nil)
	apply(err)
	want("an environment that seals both for uk", "staging", 0)
	// An environment that does not exist yet reads as the default.
	want("an environment not made yet", "not-made-yet", 1)
}

// rskDoorFixture is rskFixture with the store plane armed and shop's
// instances enabled under the private-storage policy, so the create door
// runs to its end.
func rskDoorFixture(t *testing.T, code string, regions ...string) (*consoleFixture, string, skFleetKey, *objstore.MemProvisioner) {
	t.Helper()
	fx, token, uk, _ := rskFixture(t, code)
	fake := objstore.NewMemProvisioner("eu-west-1")
	fx.srv.cfg.StoreProvisioner = fake
	fx.srv.cfg.StoreDeployment = objstore.Deployment{Backend: "mem", Region: "eu-west-1", BucketPrefix: "carlos-"}
	approveStoreAccount(t, fx, "operator@keymail.dev")
	enableInstances(t, fx, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com",
		Channel: "stable", Regions: regions, PrivateStorage: true})
	return fx, token, uk, fake
}

func rskCreate(t *testing.T, fx *consoleFixture, token, body string) (int, string) {
	t.Helper()
	status, _, out := rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "shop"), token, body)
	return status, out
}

func rskNoRecord(t *testing.T, fx *consoleFixture, host string) {
	t.Helper()
	if _, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", host); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused create left a record for %s: %v", host, err)
	}
}

// The create door asks about the record's FINAL environment, the one the
// private-storage policy derives from the host, and before it provisions
// anything.
func TestCreateDoorChecksTheFinalEnvironmentForRegionKeys(t *testing.T) {
	fx, token, uk, _ := rskDoorFixture(t, "code-rsk-door", "uk")
	ctx := context.Background()
	dep, depFP := mustTestSecretsKey()
	const host = "acme.shop.example.com"

	// The bundle the instance will be bound to, by its derived name, holds
	// a secret from before the app named uk. The request names no
	// environment.
	old := appconfig.Var{Kind: "secret", Envelope: skSeal(t, fx, dep, true), SealedTo: depFP}
	if _, err := appconfig.ApplyEnvironment(ctx, fx.rel, fx.sqid, "shop", "acme", map[string]appconfig.Var{"OLD_KEY": old}, nil); err != nil {
		t.Fatal(err)
	}
	status, out := rskCreate(t, fx, token, `{"host":"`+host+`","region":"uk"}`)
	if status != http.StatusConflict || !strings.Contains(out, rskStaleSentence(1)) || strings.Contains(out, "OLD_KEY") {
		t.Fatalf("create = %d %s, want 409 counting one secret and naming none", status, out)
	}
	rskNoRecord(t, fx, host)
	if rec, _, err := objstore.GetIn(ctx, fx.rel, fx.sqid, "shop", "acme"); err == nil && rec != nil {
		t.Fatalf("a refused create provisioned a store: %+v", rec)
	}

	// Sealed for uk as well: the create goes through, and the credentials
	// the console mints for the instance's store are sealed for uk too, so
	// uk's box can open every secret of the bundle.
	old.SealedAlso = map[string]string{uk.fp: skSeal(t, fx, uk.pub, true)}
	if _, err := appconfig.ApplyEnvironment(ctx, fx.rel, fx.sqid, "shop", "acme", map[string]appconfig.Var{"OLD_KEY": old}, nil); err != nil {
		t.Fatal(err)
	}
	if status, out := rskCreate(t, fx, token, `{"host":"`+host+`","region":"uk"}`); status != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", status, out)
	}
	m, err := appconfig.LoadEnvironment(ctx, fx.rel, fx.sqid, "shop", "acme")
	if err != nil {
		t.Fatal(err)
	}
	secrets := 0
	for name, v := range m.Vars {
		if v.Kind != "secret" {
			continue
		}
		secrets++
		if _, err := rskOpen(t, fx, uk, v); err != nil {
			t.Fatalf("uk's box cannot open %s: %v", name, err)
		}
	}
	if secrets < 2 {
		t.Fatalf("the bundle holds %d secrets, want OLD_KEY and the store's credentials: %v", secrets, m.SortedKeys())
	}
}

// An app whose region list does not name the region is refused, in words
// that send the caller to an operator: the signed-in CLI cannot change the
// list.
func TestCreateDoorRefusesAKeyedRegionTheAppDoesNotName(t *testing.T) {
	fx, token, _, _ := rskDoorFixture(t, "code-rsk-door-unnamed")
	const host = "acme.shop.example.com"
	status, out := rskCreate(t, fx, token, `{"host":"`+host+`","region":"uk"}`)
	want := "region uk has its own secrets key, and shop is not set up to run there. ask the people who run your platform to add uk to shop's regions"
	if status != http.StatusConflict || !strings.Contains(out, want) {
		t.Fatalf("create = %d %s, want 409 %q", status, out, want)
	}
	if strings.Contains(out, "instances enable") {
		t.Fatalf("the refusal names a command the signed-in CLI refuses: %s", out)
	}
	rskNoRecord(t, fx, host)
	// A region with no key of its own is created as ever.
	if status, out := rskCreate(t, fx, token, `{"host":"`+host+`","region":"se"}`); status != http.StatusCreated {
		t.Fatalf("create in a region with no key = %d %s, want 201", status, out)
	}
}

// The scope rule (spec §2): no refusal names a secret, to anyone. Every
// kind of principal asks the create door and the set-environment door for
// an instance that would read secrets with no copy for uk, and the answer
// holds the count and no name: not of the bundle asked about, and not of
// any other. The doors hold no principal to branch on, so this sweep is the
// witness that none grew back.
func TestRegionalRefusalsNameNoSecretToAnyPrincipal(t *testing.T) {
	fx, owner, uk, _ := rskFixture(t, "code-rsk-principals")
	ctx := context.Background()
	dep, depFP := mustTestSecretsKey()
	enableInstances(t, fx, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com", Channel: "stable", Regions: []string{"uk"}})
	stale := func() appconfig.Var {
		return appconfig.Var{Kind: "secret", Envelope: skSeal(t, fx, dep, true), SealedTo: depFP}
	}
	forUK := stale()
	forUK.SealedAlso = map[string]string{uk.fp: skSeal(t, fx, uk.pub, true)}
	names := []string{"RSK_DEFAULT_NAME", "RSK_STAGING_NAME", "RSK_TEAM_NAME", "RSK_TEAM_OTHER", "RSK_SEALED_NAME"}
	apply := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	apply(appconfig.Apply(ctx, fx.rel, fx.sqid, "shop", map[string]appconfig.Var{"RSK_DEFAULT_NAME": stale(), "RSK_SEALED_NAME": forUK}, nil))
	apply(appconfig.ApplyEnvironment(ctx, fx.rel, fx.sqid, "shop", "staging", map[string]appconfig.Var{"RSK_STAGING_NAME": stale()}, nil))
	apply(appconfig.ApplyEnvironmentOwned(ctx, fx.rel, fx.sqid, "shop", "alta-env", "alta", map[string]appconfig.Var{"RSK_TEAM_NAME": stale(), "RSK_TEAM_OTHER": stale()}, nil))
	// Two bundles every secret of which uk can open, for the instances the
	// set-environment door is asked to rebind.
	apply(appconfig.ApplyEnvironment(ctx, fx.rel, fx.sqid, "shop", "clean", map[string]appconfig.Var{"RSK_DEFAULT_NAME": forUK}, nil))
	apply(appconfig.ApplyEnvironmentOwned(ctx, fx.rel, fx.sqid, "shop", "alta-clean", "alta", map[string]appconfig.Var{"RSK_SEALED_NAME": forUK}, nil))
	for _, body := range []string{
		`{"host":"bound.shop.example.com","region":"uk","environment":"clean"}`,
		`{"host":"team.shop.example.com","region":"uk","environment":"alta-clean","scope":"alta"}`,
	} {
		if status, out := rskCreate(t, fx, owner, body); status != http.StatusCreated {
			t.Fatalf("seed %s = %d %s", body, status, out)
		}
	}

	// Replicas ask the same function (TestRegionKeyCreateRefusalCoversReplicas),
	// and a rebind to no environment is not asked at all (spec §8.8), so
	// neither is a door of its own here.
	type ask struct {
		what, method, url, body string
		n                       int
	}
	create := instancesURL(fx, fx.sqid, "shop")
	person := []ask{
		{"create on the default bundle", http.MethodPost, create, `{"host":"a.shop.example.com","region":"uk"}`, 1},
		{"create on a named environment", http.MethodPost, create, `{"host":"b.shop.example.com","region":"uk","environment":"staging"}`, 2},
		{"set-environment to a named environment", http.MethodPatch, updateURL(fx, fx.sqid, "shop", "bound.shop.example.com"), `{"environment":"staging"}`, 2},
	}
	team := []ask{
		{"create on the team's environment", http.MethodPost, create, `{"host":"d.shop.example.com","region":"uk","environment":"alta-env"}`, 2},
		{"set-environment to the team's environment", http.MethodPatch, updateURL(fx, fx.sqid, "shop", "team.shop.example.com"), `{"environment":"alta-env"}`, 2},
	}
	for _, p := range []struct {
		kind  string
		token string
		asks  []ask
		// admitted is whether the doors let this kind of principal in at
		// all. One they do not is refused before the regional check, and is
		// still told no name.
		admitted bool
	}{
		{"a user session", owner, person, true},
		{"an admin credential", serviceToken(t, fx.st, OpsAccountID, "rsk-admin", "shop", svcrole.Admin), person, true},
		{"an instance credential", serviceToken(t, fx.st, OpsAccountID, "rsk-instance", "shop", svcrole.Instance), person, true},
		{"an operate credential", serviceToken(t, fx.st, OpsAccountID, "rsk-operate", "shop", svcrole.Operate), person, false},
		{"a team credential", teamToken(t, fx.st, OpsAccountID, "rsk-team", "shop", "alta"), team, true},
		// A team asking about bundles that are not its own.
		{"a team credential outside its scope", teamToken(t, fx.st, OpsAccountID, "rsk-team-beta", "shop", "beta"), append(slices.Clone(person), team...), false},
	} {
		for _, a := range p.asks {
			status, _, out := rawReq(t, a.method, a.url, p.token, a.body)
			for _, name := range names {
				if strings.Contains(out, name) {
					t.Errorf("%s, %s: the answer names %s: %d %s", p.kind, a.what, name, status, out)
				}
			}
			if status/100 == 2 {
				t.Errorf("%s, %s = %d %s, want a refusal", p.kind, a.what, status, out)
			}
			if p.admitted && (status != http.StatusConflict || !strings.Contains(out, rskStaleSentence(a.n))) {
				t.Errorf("%s, %s = %d %s, want 409 %q", p.kind, a.what, status, out, rskStaleSentence(a.n))
			}
		}
	}
}

// A console with no deployment key has no region keys, and stores no
// further envelope; the primary envelope it accepts as it always has.
func TestKeylessConsoleRefusesFurtherEnvelopes(t *testing.T) {
	fx, token, uk, _ := rskFixture(t, "code-rsk-keyless")
	dep, depFP := mustTestSecretsKey()
	primary := skSeal(t, fx, dep, true)
	fx.srv.cfg.SecretsPub, fx.srv.regionKeys = "", nil

	also := appconfig.Var{Kind: "secret", Envelope: primary, SealedTo: depFP,
		SealedAlso: map[string]string{uk.fp: skSeal(t, fx, uk.pub, true)}}
	status, body := rskPut(t, fx, token, "API_KEY", also)
	if status == http.StatusOK || !strings.Contains(body["error"].(string), "API_KEY was sealed to a key that is not one of shop's") {
		t.Fatalf("a further envelope on a keyless console = %d %v", status, body)
	}
	if m, err := appconfig.Get(context.Background(), fx.rel, fx.sqid, "shop"); err == nil && len(m.Vars) != 0 {
		t.Fatalf("the refused write stored %v", m.SortedKeys())
	}
	if status, body := rskPut(t, fx, token, "API_KEY", appconfig.Var{Kind: "secret", Envelope: primary, SealedTo: depFP}); status != http.StatusOK {
		t.Fatalf("the primary envelope alone = %d %v", status, body)
	}
}

// The trusted-sealer boundary (spec §2). The write door checks that a
// client's further envelopes are filed under the fingerprints of the keys
// the app names, and that each is a well-formed bound envelope. It cannot
// see what a ciphertext holds or who can open it, and it does not claim to.
// This pins both halves: what a client can file, and that no box is handed
// an envelope filed under another key's name.
func TestFurtherEnvelopeLabelsAreNotProofOfRecipient(t *testing.T) {
	fx, token, uk, de := rskFixture(t, "code-rsk-labels")
	dep, depFP := mustTestSecretsKey()
	rskRegions(t, fx, "uk")

	// A client files, under uk's fingerprint, an envelope it sealed to
	// de's key. The labels are right, so the door stores it.
	mislabelled := appconfig.Var{Kind: "secret", Envelope: skSeal(t, fx, dep, true), SealedTo: depFP,
		SealedAlso: map[string]string{uk.fp: skSeal(t, fx, de.pub, true)}}
	if status, body := rskPut(t, fx, token, "API_KEY", mislabelled); status != http.StatusOK {
		t.Fatalf("PUT = %d %v, want 200: the door checks labels", status, body)
	}
	m, err := appconfig.Get(context.Background(), fx.rel, fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	v := m.Vars["API_KEY"]
	// uk's box takes the envelope under its own name and fails closed.
	if _, err := rskOpen(t, fx, uk, v); err == nil {
		t.Fatal("uk's box opened an envelope sealed to another key")
	}
	// de's box is never handed the envelope under uk's name: it has none
	// under its own, tries the primary, and is refused as any box without
	// the deployment key is.
	_, err = rskOpen(t, fx, de, v)
	var mismatch *appconfig.RecipientMismatchError
	if !errors.As(err, &mismatch) || mismatch.Claimed != depFP || mismatch.Held != de.fp {
		t.Fatalf("de's box: err = %v, want a mismatch against the deployment key", err)
	}
	// What the console seals itself goes to uk's key and no other.
	sealer, err := fx.srv.sealKeyFor(context.Background(), fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if also := sealer.Also(); len(also) != 1 || also[0] != uk.fp {
		t.Fatalf("the console's own further keys = %v, want uk's alone", also)
	}
}

func TestRegionKeyLegacyMoveRefusal(t *testing.T) {
	for _, tc := range []struct{ from, to string }{{"ie", "uk"}, {"uk", "ie"}} {
		t.Run(tc.from+"-"+tc.to, func(t *testing.T) {
			fx, token, _, _ := rskFixture(t, "code-rsk-move")
			fx.srv.cfg.MovesEnabled = false
			enableInstances(t, fx, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com",
				Channel: "stable", Regions: []string{"ie", "uk"}})
			const host = "acme.shop.example.com"
			if status, out := rskCreate(t, fx, token, `{"host":"`+host+`","region":"`+tc.from+`"}`); status != http.StatusCreated {
				t.Fatalf("create = %d %s", status, out)
			}
			ctx := context.Background()
			edge := `{"v":1,"box":"target","eip":"192.0.2.1","placement":"` + tc.to + `","data_bucket":"data-target","data_bucket_region":"eu-west-2","hosts":{}}`
			if _, err := fx.rel.Put(ctx, "control/edges/target.json", []byte(edge), ""); err != nil {
				t.Fatal(err)
			}
			record := func() string {
				t.Helper()
				body, _, err := fx.rel.Get(ctx, provision.RecordKey(fx.sqid, "shop", host))
				if err != nil {
					t.Fatal(err)
				}
				return string(body)
			}
			before := record()
			url := instancesURL(fx, fx.sqid, "shop") + "/" + host + "/move"
			status, _, out := rawReq(t, http.MethodPost, url, token, `{"region":"`+tc.to+`"}`)
			if status != http.StatusConflict || !strings.Contains(out, msgRegionKeyMove("uk")) {
				t.Errorf("move = %d %s, want regional key conflict", status, out)
			}
			if record() != before {
				t.Error("move changed the instance record")
			}
		})
	}
}
