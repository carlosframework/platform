package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
)

// Region secrets key spec: a region's own key, and the further envelope an
// app's secrets get for each such region its instances manifest names.

// rskFixture is fskFixture (a deployment key, account bab, an unplaced app
// shop, a keyless fleet home) on a console whose regions uk and de have a
// secrets key of their own.
func rskFixture(t *testing.T, code string) (fx *consoleFixture, token string, uk, de skFleetKey) {
	t.Helper()
	fx, token, _ = fskFixture(t, code)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	uk, de = skNewKey(t), skNewKey(t)
	fx.srv.cfg.RegionSecretsPub = map[string]string{"uk": uk.pub, "de": de.pub}
	keys, err := checkRegionSecretsKeys(fx.srv.cfg)
	if err != nil {
		t.Fatal(err)
	}
	fx.srv.regionKeys = keys
	return fx, token, uk, de
}

// rskRegions writes shop's instances manifest with the given allow-list.
func rskRegions(t *testing.T, fx *consoleFixture, regions ...string) {
	t.Helper()
	m := provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com", Regions: regions}
	if err := provision.PutManifest(context.Background(), fx.rel, fx.sqid, "shop", m); err != nil {
		t.Fatal(err)
	}
}

// rskOpen opens v as a box holding k would, rendering bab/shop.
func rskOpen(t *testing.T, fx *consoleFixture, k skFleetKey, v appconfig.Var) (string, error) {
	t.Helper()
	priv, err := appconfig.ParsePrivateKey(k.priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := appconfig.OpenVar(appconfigtest.Keys(t, priv, nil), appconfig.Binding{Account: fx.sqid, App: "shop"}, v)
	return string(plain), err
}

// rskPut sends one sealed var, with its further envelopes, to shop's door.
func rskPut(t *testing.T, fx *consoleFixture, token, name string, v appconfig.Var) (int, map[string]any) {
	t.Helper()
	return putJSON(t, configURL(fx, "shop"), map[string]any{"set": map[string]any{name: v}}, token)
}

func TestParseRegionSecretsKeys(t *testing.T) {
	a, b := skNewKey(t), skNewKey(t)
	got, err := ParseRegionSecretsKeys(" uk=" + a.pub + " , de=" + b.pub + ",")
	if err != nil || len(got) != 2 || got["uk"] != a.pub || got["de"] != b.pub {
		t.Fatalf("parse = %v, %v", got, err)
	}
	if got, err := ParseRegionSecretsKeys("  "); err != nil || got != nil {
		t.Fatalf("empty = %v, %v", got, err)
	}
	for name, raw := range map[string]string{
		"no key":         "uk=",
		"no region":      "=" + a.pub,
		"no equals":      "uk",
		"a bad region":   "U K=" + a.pub,
		"a fleet":        "fleet/home=" + a.pub,
		"twice":          "uk=" + a.pub + ",uk=" + b.pub,
		"not a key":      "uk=bm90IGEga2V5",
		"a private key":  "uk=" + a.priv,
		"not base64":     "uk=!!!",
		"second is bad":  "uk=" + a.pub + ",de=zzz",
		"an empty value": "uk= ",
	} {
		got, err := ParseRegionSecretsKeys(raw)
		if err == nil {
			t.Fatalf("%s: parsed to %v", name, got)
		}
		if strings.Contains(err.Error(), a.priv) {
			t.Fatalf("%s: the error quotes a key: %v", name, err)
		}
	}
}

func TestCheckRegionSecretsKeysRefusals(t *testing.T) {
	dep, _ := mustTestSecretsKey()
	a, b := skNewKey(t), skNewKey(t)
	ok := Config{SecretsPub: dep, HomeRegion: "ie", RegionSecretsPub: map[string]string{"uk": a.pub, "de": b.pub}}
	keys, err := checkRegionSecretsKeys(ok)
	if err != nil || len(keys) != 2 || keys["uk"].FP != a.fp || keys["de"].FP != b.fp || keys["uk"].Code != "uk" {
		t.Fatalf("keys = %+v, %v", keys, err)
	}
	if keys, err := checkRegionSecretsKeys(Config{SecretsPub: dep}); err != nil || keys != nil {
		t.Fatalf("no region keys = %v, %v", keys, err)
	}
	for name, cfg := range map[string]Config{
		"no deployment key":  {HomeRegion: "ie", RegionSecretsPub: map[string]string{"uk": a.pub}},
		"the home region":    {SecretsPub: dep, HomeRegion: "ie", RegionSecretsPub: map[string]string{"ie": a.pub}},
		"the deployment key": {SecretsPub: dep, HomeRegion: "ie", RegionSecretsPub: map[string]string{"uk": dep}},
		"one key, two":       {SecretsPub: dep, HomeRegion: "ie", RegionSecretsPub: map[string]string{"uk": a.pub, "de": a.pub}},
		"an empty code":      {SecretsPub: dep, HomeRegion: "ie", RegionSecretsPub: map[string]string{"": a.pub}},
		"a fleet":            {SecretsPub: dep, HomeRegion: "ie", RegionSecretsPub: map[string]string{"fleet/home": a.pub}},
		"not a key":          {SecretsPub: dep, HomeRegion: "ie", RegionSecretsPub: map[string]string{"uk": "zzz"}},
	} {
		if keys, err := checkRegionSecretsKeys(cfg); err == nil {
			t.Fatalf("%s: accepted as %v", name, keys)
		}
	}
	// NewServer refuses the same configuration: a console never starts
	// sealing to a key it should not.
	fx := newConsoleFixture(t)
	cfg := fx.srv.cfg
	cfg.SecretsPub, cfg.HomeRegion, cfg.RegionSecretsPub = dep, "ie", map[string]string{"ie": a.pub}
	if _, err := NewServer(cfg, fx.st); err == nil || !strings.Contains(err.Error(), "home region") {
		t.Fatalf("NewServer with a key for the home region: %v", err)
	}
}

// R1: the further keys of an app's sealer are the keys of the regions its
// manifest names, and nothing else.
func TestSealKeyForSealsForTheRegionsTheAppNames(t *testing.T) {
	fx, _, uk, de := rskFixture(t, "code-rsk-sealkey")
	ctx := context.Background()
	_, depFP := mustTestSecretsKey()
	also := func() []string {
		t.Helper()
		s, err := fx.srv.sealKeyFor(ctx, fx.sqid, "shop")
		if err != nil {
			t.Fatal(err)
		}
		if s.Fingerprint() != depFP {
			t.Fatalf("the first key is %s, want the deployment key", s.Fingerprint())
		}
		return s.Also()
	}
	if got := also(); len(got) != 0 {
		t.Fatalf("no manifest: further keys %v", got)
	}
	rskRegions(t, fx)
	if got := also(); len(got) != 0 {
		t.Fatalf("an empty allow-list (any region): further keys %v, want none", got)
	}
	rskRegions(t, fx, "ie", "se")
	if got := also(); len(got) != 0 {
		t.Fatalf("regions with no key of their own: further keys %v", got)
	}
	rskRegions(t, fx, "uk", "ie", "uk")
	if got := also(); len(got) != 1 || got[0] != uk.fp {
		t.Fatalf("names uk: further keys %v, want uk's", got)
	}
	rskRegions(t, fx, "uk", "de")
	if got := also(); len(got) != 2 || got[0] != de.fp || got[1] != uk.fp {
		t.Fatalf("names uk and de: further keys %v, want de's then uk's (by region code)", got)
	}

	// What a console seal site then writes: uk's box reads it, de's does
	// not once the app stops naming de.
	rskRegions(t, fx, "uk")
	sealer, err := fx.srv.sealKeyFor(ctx, fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	v, err := sealer.Seal(sealer.Binding(), []byte("minted"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := rskOpen(t, fx, uk, v); err != nil || got != "minted" {
		t.Fatalf("uk box: %q, %v", got, err)
	}
	var mismatch *appconfig.RecipientMismatchError
	if got, err := rskOpen(t, fx, de, v); err == nil || !errors.As(err, &mismatch) || mismatch.Held != de.fp {
		t.Fatalf("de box read a secret sealed for uk: %q, %v", got, err)
	}

	// A manifest that cannot be read refuses the seal: never "no regions".
	if _, err := fx.rel.Put(ctx, provision.ManifestKey(fx.sqid, "shop"), []byte("{not json"), ""); err == nil {
		// create-only may refuse over the existing object; overwrite below.
	}
	if _, etag, err := fx.rel.Get(ctx, provision.ManifestKey(fx.sqid, "shop")); err == nil {
		if _, err := fx.rel.Put(ctx, provision.ManifestKey(fx.sqid, "shop"), []byte("{not json"), etag); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fx.srv.sealKeyFor(ctx, fx.sqid, "shop"); err == nil || sealKeyAbsent(err) {
		t.Fatalf("an unreadable manifest: err = %v, want a failure that no walk skips quietly", err)
	}
}

// An app on a fleet is sealed to the fleet's key alone, whatever regions a
// manifest names.
func TestFleetAppGetsNoRegionCopies(t *testing.T) {
	fx, token, _, _ := rskFixture(t, "code-rsk-fleet")
	k := skNewKey(t)
	skRegister(t, fx, token, "home", k)
	if status, body := postJSON(t, placeURL(fx, "shop"), map[string]string{"target": "fleet/home"}, token); status != http.StatusOK {
		t.Fatalf("place shop = %d %v", status, body)
	}
	rskRegions(t, fx, "uk")
	s, err := fx.srv.sealKeyFor(context.Background(), fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if s.Fingerprint() != k.fp || len(s.Also()) != 0 {
		t.Fatalf("fleet app: sealed to %s with further keys %v", s.Fingerprint(), s.Also())
	}
	// And its door refuses a further envelope.
	good := skSeal(t, fx, k.pub, true)
	extra := skSeal(t, fx, skNewKey(t).pub, true)
	status, body := rskPut(t, fx, token, "API_KEY", appconfig.Var{Kind: "secret", Envelope: good, SealedTo: k.fp, SealedAlso: map[string]string{skNewKey(t).fp: extra}})
	if msg, _ := body["error"].(string); status != http.StatusBadRequest || !strings.Contains(msg, "more keys than home's boxes hold") {
		t.Fatalf("a further envelope for a fleet app = %d %v", status, body)
	}
}

// A region's key cannot be registered as a fleet's: the fleet's boxes would
// read every app that names the region.
func TestFleetKeyDoorRefusesARegionKey(t *testing.T) {
	fx, token, uk, _ := rskFixture(t, "code-rsk-fleetdoor")
	status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": uk.pub}, token)
	if status == http.StatusOK {
		t.Fatalf("a region's key registered as a fleet's: %v", body)
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsPub != "" {
		t.Fatalf("the fleet row holds a key after the refusal: %+v", row)
	}
}

// The config GET tells a client which region keys to seal to, and which
// stored secrets are missing a copy.
func TestConfigGetNamesRegionKeys(t *testing.T) {
	fx, token, uk, _ := rskFixture(t, "code-rsk-get")
	dep, depFP := mustTestSecretsKey()
	status, out := getJSON(t, configURL(fx, "shop"), token)
	if status != http.StatusOK || out["secrets_pubkey"] != dep {
		t.Fatalf("GET = %d %v", status, out)
	}
	if _, has := out["secrets_region_keys"]; has {
		t.Fatalf("an app naming no region is told region keys: %v", out["secrets_region_keys"])
	}

	// A secret stored before the app named uk: no copy.
	if status, body := skPutSecret(t, fx, token, "OLD_KEY", skSeal(t, fx, dep, true), depFP); status != http.StatusOK {
		t.Fatalf("seed = %d %v", status, body)
	}
	rskRegions(t, fx, "uk")
	status, out = getJSON(t, configURL(fx, "shop"), token)
	if status != http.StatusOK {
		t.Fatalf("GET = %d %v", status, out)
	}
	keys, _ := out["secrets_region_keys"].([]any)
	if len(keys) != 1 {
		t.Fatalf("secrets_region_keys = %v, want uk's alone", out["secrets_region_keys"])
	}
	k, _ := keys[0].(map[string]any)
	if k["region"] != "uk" || k["pubkey"] != uk.pub || k["fingerprint"] != uk.fp {
		t.Fatalf("region key = %v", k)
	}
	rows, _ := out["vars"].([]any)
	if len(rows) != 1 {
		t.Fatalf("vars = %v", out["vars"])
	}
	row, _ := rows[0].(map[string]any)
	if missing, _ := row["missing_regions"].([]any); row["key"] != "OLD_KEY" || len(missing) != 1 || missing[0] != "uk" {
		t.Fatalf("row = %v, want OLD_KEY missing for uk", row)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), uk.priv) {
		t.Fatal("the GET carries a private key")
	}
}

// The config PUT stores further envelopes only for the keys the app's
// regions have (R1), requires one for each (R2), and stores nothing when it
// refuses.
func TestConfigPutChecksFurtherEnvelopes(t *testing.T) {
	fx, token, uk, de := rskFixture(t, "code-rsk-put")
	dep, depFP := mustTestSecretsKey()
	rskRegions(t, fx, "uk")
	primary := skSeal(t, fx, dep, true)
	forUK, forDE := skSeal(t, fx, uk.pub, true), skSeal(t, fx, de.pub, true)
	stranger := skNewKey(t)
	v1UK := skSeal(t, fx, uk.pub, false)
	sealed := func(also map[string]string) appconfig.Var {
		return appconfig.Var{Kind: "secret", Envelope: primary, SealedTo: depFP, SealedAlso: also}
	}
	const (
		notSealedForUK = "API_KEY is not sealed for region uk"
		notOneOfShops  = "API_KEY was sealed to a key that is not one of shop's"
		badEnvelope    = "var API_KEY: "
	)
	for _, c := range []struct {
		name string
		v    appconfig.Var
		want string
	}{
		{"no copy for uk (an older CLI)", sealed(nil), notSealedForUK},
		{"a copy for de, which the app does not name", sealed(map[string]string{uk.fp: forUK, de.fp: forDE}), notOneOfShops},
		{"a copy for a key the console does not know", sealed(map[string]string{uk.fp: forUK, stranger.fp: skSeal(t, fx, stranger.pub, true)}), notOneOfShops},
		{"only a stranger's copy", sealed(map[string]string{stranger.fp: skSeal(t, fx, stranger.pub, true)}), notSealedForUK},
		{"an unbound copy", sealed(map[string]string{uk.fp: v1UK}), badEnvelope},
		{"a copy filed under no fingerprint", sealed(map[string]string{"uk": forUK}), badEnvelope},
		{"a copy under the deployment key", sealed(map[string]string{depFP: primary, uk.fp: forUK}), badEnvelope},
	} {
		status, body := rskPut(t, fx, token, "API_KEY", c.v)
		if msg, _ := body["error"].(string); status != http.StatusBadRequest || !strings.Contains(msg, c.want) {
			t.Fatalf("%s: PUT = %d %v, want a refusal saying %q", c.name, status, body, c.want)
		}
		raw, _ := json.Marshal(body)
		for _, env := range []string{primary, forUK, forDE, v1UK} {
			if strings.Contains(string(raw), env) {
				t.Fatalf("%s: the refusal echoes an envelope", c.name)
			}
		}
		if m := skStored(t, fx); len(m.Vars) != 0 {
			t.Fatalf("%s: a refused write stored %v", c.name, m.Vars)
		}
	}
	want := sealed(map[string]string{uk.fp: forUK})
	if status, body := rskPut(t, fx, token, "API_KEY", want); status != http.StatusOK {
		t.Fatalf("a secret sealed for uk = %d %v", status, body)
	}
	got := skStored(t, fx).Vars["API_KEY"]
	if !got.Equal(want) {
		t.Fatalf("stored = %+v, want the var with its uk copy", got)
	}
	if plain, err := rskOpen(t, fx, uk, got); err != nil || plain != "value" {
		t.Fatalf("uk box: %q, %v", plain, err)
	}
	if plain, err := rskOpen(t, fx, de, got); err == nil {
		t.Fatalf("de box read it: %q", plain)
	}

	// An app that names no region with a key takes no further envelope at
	// all, and an ordinary secret exactly as before.
	rskRegions(t, fx, "ie")
	status, body := rskPut(t, fx, token, "OTHER", sealed(map[string]string{uk.fp: forUK}))
	if msg, _ := body["error"].(string); status != http.StatusBadRequest || !strings.Contains(msg, "not one of shop's") {
		t.Fatalf("a copy for a region the app does not name = %d %v", status, body)
	}
	if status, body := rskPut(t, fx, token, "OTHER", sealed(nil)); status != http.StatusOK {
		t.Fatalf("an ordinary secret = %d %v", status, body)
	}
	if status, body := skPutSecret(t, fx, token, "LEGACY", primary, ""); status != http.StatusOK {
		t.Fatalf("a secret with no sealed_to (an older CLI) = %d %v", status, body)
	}
}

// A region with a key of its own is served only by boxes that publish that
// key; every other region still needs the deployment key.
func TestRegionCandidatesCompareEachRegionsOwnKey(t *testing.T) {
	_, depFP := mustTestSecretsKey()
	uk := skNewKey(t)
	regionFPs := map[string]string{"uk": uk.fp}
	box := func(name, placement, fp string) string {
		return edgeJSON(name, "203.0.113."+name[len(name)-1:], "eu-west-2", placement, edgeOpts{fp: fp, hib: bp(true), shared: bp(true), inbound: bp(true)})
	}
	find := func(cands []regionCandidate, code string) regionCandidate {
		t.Helper()
		c, ok := findCandidate(cands, code)
		if !ok {
			t.Fatalf("no candidate %q in %+v", code, cands)
		}
		return c
	}
	// uk's box holds uk's key, de's the deployment key: both serve.
	snap := views(t, box("box-1", "uk", uk.fp), box("box-2", "de", depFP))
	cands := regionCandidatesKeyed(snap, "ie", depFP, regionFPs)
	if c := find(cands, "uk"); !c.KeyOK || !c.Eligible || c.NoKeyProven {
		t.Fatalf("uk with its own key: %+v", c)
	}
	if c := find(cands, "de"); !c.KeyOK || !c.Eligible {
		t.Fatalf("de with the deployment key: %+v", c)
	}
	// uk's box still holding the deployment key does not serve uk, and de's
	// box holding uk's key does not serve de.
	snap = views(t, box("box-1", "uk", depFP), box("box-2", "de", uk.fp))
	cands = regionCandidatesKeyed(snap, "ie", depFP, regionFPs)
	if c := find(cands, "uk"); c.KeyOK || c.Eligible || !c.NoKeyProven || c.unavailableReason() != "no-secrets-key" {
		t.Fatalf("uk on the deployment key: %+v (%s)", c, c.unavailableReason())
	}
	if c := find(cands, "de"); c.KeyOK || c.Eligible {
		t.Fatalf("de on uk's key: %+v", c)
	}
	// With no region keys the fold is regionCandidates, unchanged.
	plain := regionCandidates(snap, "ie", depFP)
	keyed := regionCandidatesKeyed(snap, "ie", depFP, nil)
	if len(plain) != len(keyed) {
		t.Fatalf("nil region keys changed the fold: %+v vs %+v", plain, keyed)
	}
	for i := range plain {
		if plain[i] != keyed[i] {
			t.Fatalf("nil region keys changed %q: %+v vs %+v", plain[i].Code, plain[i], keyed[i])
		}
	}
	if c := find(plain, "uk"); !c.KeyOK {
		t.Fatalf("without region keys uk on the deployment key serves: %+v", c)
	}
}

func TestExpectedSecretsFPFor(t *testing.T) {
	fx, _, uk, de := rskFixture(t, "code-rsk-expected")
	_, depFP := mustTestSecretsKey()
	for code, want := range map[string]string{"uk": uk.fp, "de": de.fp, "se": depFP, "": depFP} {
		if got := fx.srv.expectedSecretsFPFor(code); got != want {
			t.Fatalf("expected fingerprint for %q = %s, want %s", code, got, want)
		}
	}
}

// R2 at the create door: an instance in a region with its own key is
// refused while it would read a secret that has no envelope for that key.
func TestRegionStaleRefusal(t *testing.T) {
	fx, token, uk, _ := rskFixture(t, "code-rsk-stale")
	ctx := context.Background()
	dep, depFP := mustTestSecretsKey()
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account: %v %v", acct, err)
	}
	// An app that does not name uk gets no instance there, secrets or not:
	// nothing would seal its later secrets for uk's key.
	notNamed := "region uk has its own secrets key, and shop is not set up to run there. ask the people who run your platform to add uk to shop's regions"
	if ref := fx.srv.regionStaleRefusal(ctx, acct, "shop", "", "uk"); ref == nil || ref.Status != http.StatusConflict || ref.Msg != notNamed {
		t.Fatalf("an app that names no region: %+v", ref)
	}
	// Named, and nothing sealed: nothing to refuse.
	rskRegions(t, fx, "uk")
	if ref := fx.srv.regionStaleRefusal(ctx, acct, "shop", "", "uk"); ref != nil {
		t.Fatalf("no secrets: %+v", ref)
	}
	// A secret from before the app named uk. A region with no key: never.
	rskRegions(t, fx)
	if status, body := skPutSecret(t, fx, token, "OLD_KEY", skSeal(t, fx, dep, true), depFP); status != http.StatusOK {
		t.Fatalf("seed = %d %v", status, body)
	}
	if ref := fx.srv.regionStaleRefusal(ctx, acct, "shop", "", "se"); ref != nil {
		t.Fatalf("a region with no key of its own: %+v", ref)
	}
	if ref := fx.srv.regionStaleRefusal(ctx, acct, "shop", "", ""); ref != nil {
		t.Fatalf("the home region: %+v", ref)
	}
	rskRegions(t, fx, "uk")
	ref := fx.srv.regionStaleRefusal(ctx, acct, "shop", "", "uk")
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != rskStaleSentence(1) {
		t.Fatalf("a secret with no uk copy: %+v", ref)
	}
	// Set again now that the app names uk: the door passes.
	v := appconfig.Var{Kind: "secret", Envelope: skSeal(t, fx, dep, true), SealedTo: depFP, SealedAlso: map[string]string{uk.fp: skSeal(t, fx, uk.pub, true)}}
	if status, body := rskPut(t, fx, token, "OLD_KEY", v); status != http.StatusOK {
		t.Fatalf("set again = %d %v", status, body)
	}
	if ref := fx.srv.regionStaleRefusal(ctx, acct, "shop", "", "uk"); ref != nil {
		t.Fatalf("every secret sealed for uk: %+v", ref)
	}
	// The sentence takes a count, so it has no name to give.
	if msg := msgRegionStale("shop", "uk", 12); msg != rskStaleSentence(12) {
		t.Fatalf("msgRegionStale = %q", msg)
	}
}

// A move into or out of a region with its own key is refused by name,
// before anything is staged.
func TestRegionKeyMoveRefusal(t *testing.T) {
	fx, _, _, _ := rskFixture(t, "code-rsk-move")
	for _, c := range []struct {
		from, to string
		refused  string
	}{
		{"", "uk", "uk"}, {"uk", "", "uk"}, {"de", "uk", "uk"}, {"", "se", ""}, {"se", "", ""},
	} {
		msg := fx.srv.regionKeyMoveRefusal(c.from, c.to)
		if (msg != "") != (c.refused != "") || (c.refused != "" && !strings.Contains(msg, "region "+c.refused)) {
			t.Fatalf("move %q -> %q: %q", c.from, c.to, msg)
		}
	}
	plain := newConsoleFixture(t)
	if msg := plain.srv.regionKeyMoveRefusal("", "uk"); msg != "" {
		t.Fatalf("a console with no region keys refuses a move: %q", msg)
	}
}

// The console's record lists each region key's fingerprint, for direct-mode
// CLIs, and never a key.
func TestConsoleRecordListsRegionKeyFingerprints(t *testing.T) {
	fx, _, uk, de := rskFixture(t, "code-rsk-record")
	ctx := context.Background()
	if err := fx.srv.PublishMovesConsole(ctx); err != nil {
		t.Fatal(err)
	}
	body, _, err := fx.rel.Get(ctx, moves.ConsoleKey)
	if err != nil {
		t.Fatal(err)
	}
	var rec moves.ConsoleRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatal(err)
	}
	_, depFP := mustTestSecretsKey()
	if rec.SecretsKeyFP != depFP || len(rec.RegionSecretsKeyFPs) != 2 || rec.RegionSecretsKeyFPs["uk"] != uk.fp || rec.RegionSecretsKeyFPs["de"] != de.fp {
		t.Fatalf("record = %+v", rec)
	}
	if strings.Contains(string(body), uk.pub) {
		t.Fatal("the record carries a public key, not only its fingerprint")
	}
	// A console with no region keys writes the record it always wrote.
	plain, _, _ := fskFixture(t, "code-rsk-record-plain")
	if err := plain.srv.PublishMovesConsole(ctx); err != nil {
		t.Fatal(err)
	}
	body, _, err = plain.rel.Get(ctx, moves.ConsoleKey)
	if err != nil || strings.Contains(string(body), "region_secrets_key_fps") {
		t.Fatalf("a console with no region keys wrote %s, %v", body, err)
	}
}

// The settings page seals to one key in the browser, so for an app whose
// secrets need a region's envelope too it offers no secret editing and
// points at the CLI. An app that names no such region keeps the form.
func TestSettingsPageSendsRegionKeyedAppsToTheCLI(t *testing.T) {
	fx, _, _, _ := rskFixture(t, "code-rsk-page")
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/apps/shop/settings/environments"))
	mustContain(t, envSection(t, body), "data-seal-pub")

	rskRegions(t, fx, "uk")
	_, _, body = get(t, c, fx.u("/apps/shop/settings/environments"))
	form := envSection(t, body)
	mustContain(t, form, "This app runs in a region with its own secrets key, so set its secrets with carlos from your terminal. Regular settings still work.")
	mustNotContain(t, form, "data-seal-pub", "data-secret-", `name="sealed_to"`)
}

// The create door's check covers the instance's region and each region its
// replicas go to, and asks nothing of a fleet-placed app or of a console
// with no region keys.
func TestRegionKeyCreateRefusalCoversReplicas(t *testing.T) {
	fx, _, _, _ := rskFixture(t, "code-rsk-create")
	ctx := context.Background()
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account: %v %v", acct, err)
	}
	rskRegions(t, fx, "uk")
	if ref := fx.srv.regionKeyCreateRefusal(ctx, acct, "shop", "", "", "", []string{"uk"}); ref != nil {
		t.Fatalf("home with a replica in a named region: %+v", ref)
	}
	ref := fx.srv.regionKeyCreateRefusal(ctx, acct, "shop", "", "", "", []string{"uk", "de"})
	if ref == nil || ref.Status != http.StatusConflict || !strings.Contains(ref.Msg, "region de has its own secrets key") {
		t.Fatalf("a replica in a keyed region the app does not name: %+v", ref)
	}
	if ref := fx.srv.regionKeyCreateRefusal(ctx, acct, "shop", "", "", "de", nil); ref == nil {
		t.Fatal("an instance in a keyed region the app does not name was allowed")
	}
	if ref := fx.srv.regionKeyCreateRefusal(ctx, acct, "shop", "fleet/home", "", "de", []string{"de"}); ref != nil {
		t.Fatalf("a fleet-placed app: %+v", ref)
	}
	fx.srv.regionKeys = nil
	if ref := fx.srv.regionKeyCreateRefusal(ctx, acct, "shop", "", "", "de", []string{"uk"}); ref != nil {
		t.Fatalf("a console with no region keys: %+v", ref)
	}
}
