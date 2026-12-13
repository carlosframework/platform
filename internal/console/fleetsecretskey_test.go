package console

// The fleet secrets key door (fleet secrets key spec §5.1, §5.6; plan Task
// 3): PUT /api/cli/fleets/{account}/{fleet}/secrets-key. The properties that
// matter, in the order they would hurt if lost: only an account owner sets a
// fleet's key (whoever sets it decides who can read the fleet's future
// secrets), no two fleets share a key, the deployment's own key is never a
// fleet's, the bucket owner record lists every key ever registered before
// the registry row commits, and a key is not replaced while an app on the
// fleet holds sealed values.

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
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fskKey mints a fresh fleet keypair's public half and its fingerprint.
func fskKey(t *testing.T) (pub, fp string) {
	t.Helper()
	_, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp, err = appconfig.PublicFingerprint(pub)
	if err != nil {
		t.Fatal(err)
	}
	return pub, fp
}

// fskURL is the key door of one fleet under one account segment.
func fskURL(fx *consoleFixture, acct, fleet string) string {
	return fleetsURL(fx, acct) + "/" + fleet + "/secrets-key"
}

// fskFixture is fleetOwnerFixture with a deployment secrets key and the
// owner's fleet home created through its door.
func fskFixture(t *testing.T, code string) (*consoleFixture, string, *fleetOwnerSpy) {
	t.Helper()
	fx, token, spy := fleetOwnerFixture(t, code)
	fx.srv.cfg.SecretsPub, _ = mustTestSecretsKey()
	if status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "home", "bucket": "home-data"}, token); status != http.StatusOK {
		t.Fatalf("create home = %d %v", status, body)
	}
	return fx, token, spy
}

// fskFleetRow reads a fleet's registry row through a second handle.
func fskFleetRow(t *testing.T, fx *consoleFixture, name string) registry.Fleet {
	t.Helper()
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	f, err := reg.GetFleet(name)
	if err != nil || f == nil {
		t.Fatalf("fleet %s: %+v, %v", name, f, err)
	}
	return *f
}

// fskAway gives bob his own account cdef with a fleet away, through the
// doors, and returns his token.
func fskAway(t *testing.T, fx *consoleFixture) string {
	t.Helper()
	if err := fx.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	bob := cliToken(t, fx, "bob@keymail.dev", "code-fsk-bob")
	if status, body := postJSON(t, fleetsURL(fx, "cdef")+"/new", map[string]string{"name": "away", "bucket": "away-data"}, bob); status != http.StatusOK {
		t.Fatalf("create away = %d %v", status, body)
	}
	return bob
}

// fskPlaceShop claims app shop in the fixture account and places it on
// fleet through the place door.
func fskPlaceShop(t *testing.T, fx *consoleFixture, token, fleet string) {
	t.Helper()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if status, body := postJSON(t, placeURL(fx, "shop"), map[string]string{"target": "fleet/" + fleet}, token); status != http.StatusOK {
		t.Fatalf("place shop = %d %v", status, body)
	}
}

// fskSeal is a real envelope for shop, sealed to the deployment key, marked
// sealed to sealedTo ("" for a value written before sealed_to existed).
func fskSeal(t *testing.T, fx *consoleFixture, sealedTo string) appconfig.Var {
	t.Helper()
	pub, err := appconfig.ParsePublicKey(fx.srv.cfg.SecretsPub, "test")
	if err != nil {
		t.Fatal(err)
	}
	env, err := appconfig.Seal(pub, appconfig.Binding{Account: fx.sqid, App: "shop"}, []byte("value"))
	if err != nil {
		t.Fatal(err)
	}
	return appconfig.Var{Kind: "secret", Envelope: env, SealedTo: sealedTo}
}

// fskSetSecrets writes sealed vars into shop's default bundle.
func fskSetSecrets(t *testing.T, fx *consoleFixture, vars map[string]appconfig.Var) {
	t.Helper()
	if err := appconfig.SetSecret(context.Background(), fx.rel, fx.sqid, "shop", vars); err != nil {
		t.Fatal(err)
	}
}

// fskOwnerFPs is the secrets_key_fps of home's owner record.
func fskOwnerFPs(t *testing.T, fx *consoleFixture) []string {
	t.Helper()
	rec, err := readFleetOwner(t, fx.rel, fx.sqid, "home")
	if err != nil {
		t.Fatalf("owner record: %v", err)
	}
	return rec.SecretsKeyFPs
}

// fskStale decodes the door's stale answer.
func fskStale(t *testing.T, body map[string]any) []staleApp {
	t.Helper()
	raw, err := json.Marshal(body["stale"])
	if err != nil {
		t.Fatal(err)
	}
	var out []staleApp
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("stale = %v: %v", body["stale"], err)
	}
	return out
}

func TestFleetSecretsKeyOwnerOnly(t *testing.T) {
	fx, owner, _ := fskFixture(t, "code-fsk-owner")
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member := cliToken(t, fx, "alice@keymail.dev", "code-fsk-member")
	stranger := cliToken(t, fx, "eve@keymail.dev", "code-fsk-stranger")
	pub, fp := fskKey(t)

	status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, member)
	if status != http.StatusForbidden || body["error"] != "only an account owner can set a fleet's secrets key" {
		t.Fatalf("member = %d %v, want 403 with the owner sentence", status, body)
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != "" || row.SecretsPub != "" {
		t.Fatalf("a member's request set the key: %+v", row)
	}
	if fps := fskOwnerFPs(t, fx); len(fps) != 0 {
		t.Fatalf("a member's request wrote the owner record: %v", fps)
	}
	want := canonicalNotFound(t)
	st, h, out := rawReq(t, http.MethodPut, fskURL(fx, fx.sqid, "home"), stranger, `{"pubkey":"`+pub+`"}`)
	assertNotFound(t, "a non-member", want, st, h, out)

	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, owner); status != http.StatusOK || body["fingerprint"] != fp || body["fleet"] != "home" {
		t.Fatalf("owner = %d %v, want 200 naming home and %s", status, body, fp)
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != fp || row.SecretsPub != pub || row.SecretsKeySetBy != "paul@keymail.dev" || row.SecretsKeySetAt == 0 {
		t.Fatalf("registry row = %+v, want the key, set by paul", row)
	}
}

func TestFleetSecretsKeyRefusals(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-fsk-refusals")
	bob := fskAway(t, fx)
	pub, _ := fskKey(t)

	// Unknown, and another account's: the same bytes.
	want := canonicalNotFound(t)
	for _, c := range []struct{ what, fleet string }{
		{"an unknown fleet", "ghost"},
		{"another account's fleet", "away"},
	} {
		st, h, out := rawReq(t, http.MethodPut, fskURL(fx, fx.sqid, c.fleet), token, `{"pubkey":"`+pub+`"}`)
		assertNotFound(t, c.what, want, st, h, out)
	}

	deployment, _ := mustTestSecretsKey()
	notAKey := "that is not a public secrets key. use the CARLOS_SECRETS_PUBKEY value that carlos secrets genkey prints"
	for _, c := range []struct {
		what, pubkey string
		status       int
		err          string
	}{
		{"no key at all", "", http.StatusBadRequest, notAKey},
		{"bad base64", "not base64!", http.StatusBadRequest, notAKey},
		{"base64 that is not a point", "aGVsbG8=", http.StatusBadRequest, notAKey},
		{"the deployment's own key", deployment, http.StatusBadRequest,
			"that is the platform's own secrets key, and a fleet needs its own. mint a new pair with carlos secrets genkey and register its public half"},
	} {
		status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": c.pubkey}, token)
		if status != c.status || body["error"] != c.err {
			t.Errorf("%s = %d %v, want %d %q", c.what, status, body, c.status, c.err)
		}
	}

	// A key another account's fleet already holds.
	if status, body := putJSON(t, fskURL(fx, "cdef", "away"), map[string]string{"pubkey": pub}, bob); status != http.StatusOK {
		t.Fatalf("bob registers away = %d %v", status, body)
	}
	status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token)
	if status != http.StatusConflict || body["error"] != "another fleet already uses this secrets key, and every fleet needs its own. mint a new pair with carlos secrets genkey and register its public half" {
		t.Fatalf("a key on another account's fleet = %d %v, want 409 with the in-use sentence", status, body)
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != "" {
		t.Fatalf("home took a key another fleet holds: %+v", row)
	}
	if row := fskFleetRow(t, fx, "away"); row.SecretsPub != pub {
		t.Fatalf("away lost its key: %+v", row)
	}
}

func TestFleetSecretsKeyIdempotent(t *testing.T) {
	fx, token, spy := fskFixture(t, "code-fsk-idempotent")
	fskPlaceShop(t, fx, token, "home")
	fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, "")})
	pub, fp := fskKey(t)
	status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token)
	if status != http.StatusOK || body["changed"] != true {
		t.Fatalf("first registration = %d %v, want 200 changed", status, body)
	}
	// Stamp the row with an earlier writer, so a second write would show.
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetSecretsKey("home", pub, fp, "earlier@keymail.dev", 1000); err != nil {
		t.Fatal(err)
	}
	spy.reset()
	status, body = putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token)
	if status != http.StatusOK || body["changed"] != false || body["fingerprint"] != fp || body["fleet"] != "home" {
		t.Fatalf("the same key again = %d %v, want 200 unchanged", status, body)
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeySetBy != "earlier@keymail.dev" || row.SecretsKeySetAt != 1000 {
		t.Fatalf("the no-op rewrote the row: %+v", row)
	}
	if _, puts := spy.counts(); puts != 0 {
		t.Fatalf("the no-op made %d owner record puts, want none", puts)
	}
	// The no-op still says what is left to fix.
	stale := fskStale(t, body)
	if len(stale) != 1 || stale[0].App != "shop" || strings.Join(stale[0].Vars, ",") != "API_KEY" {
		t.Fatalf("no-op stale = %+v, want shop's API_KEY", stale)
	}
}

func TestFleetSecretsKeyWritesTheOwnerRecordFirst(t *testing.T) {
	ctx := context.Background()
	fx, token, spy := fskFixture(t, "code-fsk-record-first")
	pub, fp := fskKey(t)
	key := release.FleetOwnerKey(fx.sqid, "home")
	before, _, err := fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}

	// A failed record write fails the registration, and the registry row
	// stays keyless. The write may have landed before it failed, so the
	// answer says the registration did not finish, never that nothing was
	// changed (fleetKeyMayHaveWritten).
	spy.mu.Lock()
	spy.failPuts = 1
	spy.mu.Unlock()
	status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token)
	wantErr := "the key registration for home did not finish. run carlos fleets secrets-key home " + pub + " again to complete it"
	if status != http.StatusBadGateway || body["error"] != wantErr {
		t.Fatalf("failed record write = %d %v, want 502 %q", status, body, wantErr)
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != "" || row.SecretsPub != "" {
		t.Fatalf("the registry took the key without the record: %+v", row)
	}

	// The retry appends to the existing record, in a shape the claim
	// boundary's classifier admits.
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token); status != http.StatusOK {
		t.Fatalf("retry = %d %v", status, body)
	}
	after, _, err := fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if fps := fskOwnerFPs(t, fx); len(fps) != 1 || fps[0] != fp {
		t.Fatalf("owner record fps = %v, want [%s]", fps, fp)
	}
	if c, err := hostops.ClassifyMutation(ctx, nil, nil, hostops.MutationTarget{Surface: "bucket", Method: "Put", Key: key, ETag: "e", Before: before, After: after}); err != nil || c.Family != "fleet-owner" {
		t.Fatalf("classifier on the append = %+v, %v", c, err)
	}
	if ok, err := boxOwns(fx.rel, "home", fx.sqid); !ok || err != nil {
		t.Fatalf("the box no longer reads the record: %v, %v", ok, err)
	}

	// A fleet whose record is missing gets one, created listing the key.
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := reg.CreateFleet(registry.Fleet{Name: "bare", Account: fx.sqid, Bucket: "bare-data", CreatedAt: 1761000000}); err != nil || !created {
		t.Fatalf("seed bare: %v, %v", created, err)
	}
	pub2, fp2 := fskKey(t)
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "bare"), map[string]string{"pubkey": pub2}, token); status != http.StatusOK {
		t.Fatalf("register on a fleet with no record = %d %v", status, body)
	}
	rec, err := readFleetOwner(t, fx.rel, fx.sqid, "bare")
	if err != nil {
		t.Fatalf("no record was created: %v", err)
	}
	if rec.Fleet != "bare" || rec.Account != fx.sqid || rec.CreatedAt != 1761000000 || len(rec.SecretsKeyFPs) != 1 || rec.SecretsKeyFPs[0] != fp2 {
		t.Fatalf("created record = %+v, want bare, %s, the row's creation time and [%s]", rec, fx.sqid, fp2)
	}
	stored, _, _ := fx.rel.Get(ctx, release.FleetOwnerKey(fx.sqid, "bare"))
	if c, err := hostops.ClassifyMutation(ctx, nil, nil, hostops.MutationTarget{Surface: "bucket", Method: "Put", Key: release.FleetOwnerKey(fx.sqid, "bare"), After: stored}); err != nil || c.Family != "fleet-owner" {
		t.Fatalf("classifier on the create = %+v, %v", c, err)
	}
}

func TestFleetSecretsKeyListsStaleValues(t *testing.T) {
	ctx := context.Background()
	fx, token, _ := fskFixture(t, "code-fsk-stale")
	fskPlaceShop(t, fx, token, "home")
	pub, fp := fskKey(t)
	fskSetSecrets(t, fx, map[string]appconfig.Var{
		"API_KEY":                 fskSeal(t, fx, ""),
		"CARLOS_STORE_SECRET_KEY": fskSeal(t, fx, ""),
		"CARLOS_RELAY":            fskSeal(t, fx, "sha256:"+strings.Repeat("e", 64)),
		"ALREADY_RIGHT":           fskSeal(t, fx, fp),
	})
	if err := appconfig.SetEnv(ctx, fx.rel, fx.sqid, "shop", map[string]string{"PLAIN": "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.ApplyEnvironment(ctx, fx.rel, fx.sqid, "shop", "staging", map[string]appconfig.Var{
		"DB_PASSWORD":      fskSeal(t, fx, "sha256:"+strings.Repeat("d", 64)),
		"CARLOS_SMTP_PASS": fskSeal(t, fx, ""),
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := appconfig.ApplyInstance(ctx, fx.rel, fx.sqid, "shop", "a.shop.example.com", map[string]appconfig.Var{
		"TENANT_TOKEN": fskSeal(t, fx, ""),
	}, nil); err != nil {
		t.Fatal(err)
	}
	// An app of the account that is not on home is not listed.
	if _, err := fx.st.CreateAppIn(OpsAccountID, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SetSecret(ctx, fx.rel, fx.sqid, "blog", map[string]appconfig.Var{"API_KEY": {Kind: "secret", Envelope: fskSeal(t, fx, "").Envelope}}); err != nil {
		t.Fatal(err)
	}

	status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token)
	if status != http.StatusOK || body["changed"] != true {
		t.Fatalf("register = %d %v", status, body)
	}
	stale := fskStale(t, body)
	if len(stale) != 1 || stale[0].App != "shop" {
		t.Fatalf("stale = %+v, want shop alone", stale)
	}
	if got := strings.Join(stale[0].Vars, ","); got != "API_KEY,DB_PASSWORD,TENANT_TOKEN" {
		t.Errorf("user-set stale vars = %s, want API_KEY,DB_PASSWORD,TENANT_TOKEN", got)
	}
	if got := strings.Join(stale[0].Minted, ","); got != "CARLOS_RELAY,CARLOS_SMTP_PASS,CARLOS_STORE_SECRET_KEY" {
		t.Errorf("minted stale vars = %s, want CARLOS_RELAY,CARLOS_SMTP_PASS,CARLOS_STORE_SECRET_KEY", got)
	}
}

func TestFleetSecretsKeyReplacementRefusedWhileSealed(t *testing.T) {
	_, fpThird := fskKey(t)
	for _, c := range []struct{ name, sealedTo string }{
		{"sealed to the old key", "old"},
		{"sealed before sealed_to existed", ""},
		{"sealed to a third key", fpThird},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, token, _ := fskFixture(t, "code-fsk-replace")
			pubA, fpA := fskKey(t)
			if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubA}, token); status != http.StatusOK {
				t.Fatalf("first key = %d %v", status, body)
			}
			fskPlaceShop(t, fx, token, "home")
			sealedTo := c.sealedTo
			if sealedTo == "old" {
				sealedTo = fpA
			}
			fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, sealedTo)})
			pubB, _ := fskKey(t)
			status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubB}, token)
			want := "home already has a different secrets key, and these apps hold sealed values: shop. replacing the key would leave them unreadable. unset each app's secrets with carlos secrets unset --app <app> <var>, then run this again"
			if status != http.StatusConflict || body["error"] != want {
				t.Fatalf("replacement = %d %v, want 409 %q", status, body, want)
			}
			if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != fpA || row.SecretsPub != pubA {
				t.Fatalf("the refused replacement changed the row: %+v", row)
			}
			if fps := fskOwnerFPs(t, fx); len(fps) != 1 || fps[0] != fpA {
				t.Fatalf("the refused replacement wrote the record: %v", fps)
			}
		})
	}
	// With no sealed value on the fleet the replacement goes through, and
	// the record keeps the old key listed.
	fx, token, _ := fskFixture(t, "code-fsk-replace-ok")
	pubA, fpA := fskKey(t)
	pubB, fpB := fskKey(t)
	for _, pub := range []string{pubA, pubB} {
		if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token); status != http.StatusOK || body["changed"] != true {
			t.Fatalf("register = %d %v", status, body)
		}
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != fpB {
		t.Fatalf("row = %+v, want the second key", row)
	}
	if fps := fskOwnerFPs(t, fx); strings.Join(fps, ",") != fpA+","+fpB {
		t.Fatalf("record fps = %v, want both, oldest first", fps)
	}
}

func fskRegister(t *testing.T, fx *consoleFixture, token, pub string) {
	t.Helper()
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token); status != http.StatusOK {
		t.Fatalf("register key = %d %v", status, body)
	}
}

func fskInstanceRefusal(apps string) string {
	return fmt.Sprintf("home already has a different secrets key, and these apps still have instances on it: %s. their sealed copies open only with the current key, so replacing it would make them unreadable. keep the current key, or delete those instances first. an app in the trash counts until it is purged, so restore it to delete its instances, or purge it", apps)
}

func fskEscrow(t *testing.T, fx *consoleFixture, privateKey string) *hostfiles.ItemSealer {
	t.Helper()
	ctx := context.Background()
	priv, err := appconfig.ParsePrivateKey(privateKey, "test")
	if err != nil {
		t.Fatal(err)
	}
	seal, err := hostfiles.NewItemSealer(appconfigtest.Keys(t, priv, nil), appconfig.Binding{Account: fx.sqid, App: "shop"}, ltOne)
	if err != nil {
		t.Fatal(err)
	}
	prefix := ltOne + "/files/0/"
	p, err := hostfiles.Open(ctx, fx.rel, prefix)
	if err != nil {
		t.Fatal(err)
	}
	rel, ok := pubclass.SealedPath(pubclass.Nested, ltOne, ltOne+"/instance.key")
	if !ok {
		t.Fatal("instance.key was not classified as sealed")
	}
	if err := p.StageSealed(ctx, rel, []byte("instance-secret"), seal); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	m, found, err := hostfiles.Load(ctx, fx.rel, prefix)
	if err != nil || !found {
		t.Fatalf("escrow manifest: found %v, %v", found, err)
	}
	if plain, err := hostfiles.ReadSealed(ctx, fx.rel, prefix, m, "instance.key.sealed", nil, seal); err != nil || string(plain) != "instance-secret" {
		t.Fatalf("escrow = %q, %v", plain, err)
	}
	return seal
}

func TestFleetKeyReplacementRefusedWhileAnInstanceIsPlaced(t *testing.T) {
	for _, escrow := range []bool{true, false} {
		t.Run(fmt.Sprintf("escrow=%v", escrow), func(t *testing.T) {
			fx, token, spy := fskFixture(t, "code-fsk-instance")
			fskPlaceShop(t, fx, token, "home")
			privA, pubA, err := appconfig.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			pubB, _ := fskKey(t)
			fskRegister(t, fx, token, pubA)
			legacyRecord(t, fx.rel, ltOne, "stable")
			if escrow {
				fskEscrow(t, fx, privA)
			}
			row := fskFleetRow(t, fx, "home")
			ownerKey := release.FleetOwnerKey(fx.sqid, "home")
			before, _, err := fx.rel.Get(context.Background(), ownerKey)
			if err != nil {
				t.Fatal(err)
			}
			spy.reset()
			status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubB}, token)
			if status != http.StatusConflict || body["error"] != fskInstanceRefusal("shop") {
				t.Errorf("replacement = %d %v, want 409 naming shop", status, body)
			}
			if after := fskFleetRow(t, fx, "home"); after != row {
				t.Errorf("refusal changed fleet row: before %+v, after %+v", row, after)
			}
			after, _, err := fx.rel.Get(context.Background(), ownerKey)
			if err != nil || string(after) != string(before) {
				t.Errorf("refusal changed owner record: %s, %v", after, err)
			}
			if _, puts := spy.counts(); puts != 0 {
				t.Errorf("refusal made %d owner record writes", puts)
			}
		})
	}
}

func TestFleetKeyReplacementRefusedWhileATrashedAppRetainsSecrets(t *testing.T) {
	for _, kind := range []string{"instance", "sealed values"} {
		t.Run(kind, func(t *testing.T) {
			fx, token, spy := fskFixture(t, "code-fsk-trash")
			fskPlaceShop(t, fx, token, "home")
			privA, pubA, err := appconfig.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			pubB, _ := fskKey(t)
			fskRegister(t, fx, token, pubA)
			want := fskInstanceRefusal("shop")
			var seal *hostfiles.ItemSealer
			if kind == "instance" {
				legacyRecord(t, fx.rel, ltOne, "stable")
				seal = fskEscrow(t, fx, privA)
			} else {
				pub, err := appconfig.ParsePublicKey(pubA, "test")
				if err != nil {
					t.Fatal(err)
				}
				envelope, err := appconfig.Seal(pub, appconfig.Binding{Account: fx.sqid, App: "shop"}, []byte("value"))
				if err != nil {
					t.Fatal(err)
				}
				fp, err := appconfig.PublicFingerprint(pubA)
				if err != nil {
					t.Fatal(err)
				}
				fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": {Kind: "secret", Envelope: envelope, SealedTo: fp}})
				want = "home already has a different secrets key, and these apps hold sealed values: shop. replacing the key would leave them unreadable. unset each app's secrets with carlos secrets unset --app <app> <var>, then run this again"
			}
			base := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/shop"
			if status, body := postJSON(t, base+"/delete", map[string]string{}, token); status != http.StatusOK {
				t.Fatalf("trash = %d %v", status, body)
			}
			live, err := fx.st.AppsIn(OpsAccountID)
			if err != nil || slices.Contains(live, "shop") {
				t.Fatalf("live apps = %v, %v", live, err)
			}
			before := fskFleetRow(t, fx, "home")
			ownerKey := release.FleetOwnerKey(fx.sqid, "home")
			owner, _, err := fx.rel.Get(context.Background(), ownerKey)
			if err != nil {
				t.Fatal(err)
			}
			spy.reset()
			status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubB}, token)
			if status != http.StatusConflict || body["error"] != want {
				t.Errorf("replacement = %d %v, want 409 %q", status, body, want)
			}
			if row := fskFleetRow(t, fx, "home"); row != before {
				t.Errorf("refusal changed row: %+v", row)
			}
			after, _, err := fx.rel.Get(context.Background(), ownerKey)
			if err != nil || string(after) != string(owner) {
				t.Errorf("refusal changed owner record: %s, %v", after, err)
			}
			if _, puts := spy.counts(); puts != 0 {
				t.Errorf("refusal made %d owner writes", puts)
			}
			if status, body := postJSON(t, base+"/restore", map[string]string{}, token); status != http.StatusOK {
				t.Fatalf("restore = %d %v", status, body)
			}
			if row := fskFleetRow(t, fx, "home"); row != before {
				t.Errorf("restored app has a different fleet key: %+v", row)
			}
			if kind == "instance" {
				if rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", ltOne); err != nil || rec == nil {
					t.Fatalf("restored record = %+v, %v", rec, err)
				}
				prefix := ltOne + "/files/0/"
				m, found, err := hostfiles.Load(context.Background(), fx.rel, prefix)
				if err != nil || !found {
					t.Fatalf("restored escrow manifest: %v, %v", found, err)
				}
				if plain, err := hostfiles.ReadSealed(context.Background(), fx.rel, prefix, m, "instance.key.sealed", nil, seal); err != nil || string(plain) != "instance-secret" {
					t.Errorf("restored escrow with A = %q, %v", plain, err)
				}
			} else {
				m, err := appconfig.Get(context.Background(), fx.rel, fx.sqid, "shop")
				if err != nil || m == nil {
					t.Fatalf("restored bundle = %+v, %v", m, err)
				}
				priv, err := appconfig.ParsePrivateKey(privA, "test")
				if err != nil {
					t.Fatal(err)
				}
				if plain, err := appconfigtest.Open(t, priv, appconfig.Binding{Account: fx.sqid, App: "shop"}, m.Vars["API_KEY"].Envelope); err != nil || string(plain) != "value" {
					t.Errorf("restored sealed value with A = %q, %v", plain, err)
				}
			}
		})
	}
}

func TestFleetKeyReplacementNamesEveryPlacedAppSorted(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-fsk-sorted-instances")
	pubA, _ := fskKey(t)
	pubB, _ := fskKey(t)
	fskRegister(t, fx, token, pubA)
	for _, app := range []string{"zebra", "shop", "alpha"} {
		if _, err := fx.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
		if status, body := postJSON(t, placeURL(fx, app), map[string]string{"target": "fleet/home"}, token); status != http.StatusOK {
			t.Fatalf("place %s = %d %v", app, status, body)
		}
		if err := provision.CreateRecord(context.Background(), fx.rel, provision.Record{Schema: 1, Account: fx.sqid, App: app, Host: "one." + app + ".example.com", Channel: "stable", CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubB}, token); status != http.StatusConflict || body["error"] != fskInstanceRefusal("alpha, shop, zebra") {
		t.Fatalf("replacement = %d %v, want sorted app names", status, body)
	}
}

func TestFleetKeyReplacementAllowedWithNoInstances(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-fsk-no-instance")
	fskPlaceShop(t, fx, token, "home")
	pubA, fpA := fskKey(t)
	pubB, fpB := fskKey(t)
	fskRegister(t, fx, token, pubA)
	// Other apps' records do not block this fleet's key replacement.
	if err := provision.CreateRecord(context.Background(), fx.rel, provision.Record{Schema: 1, Account: fx.sqid, App: "kass", Host: "one.kass.example.com", Channel: "stable", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	fskRegister(t, fx, token, pubB)
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != fpB || row.SecretsPub != pubB {
		t.Fatalf("row = %+v, want key B", row)
	}
	if fps := fskOwnerFPs(t, fx); strings.Join(fps, ",") != fpA+","+fpB {
		t.Fatalf("owner fingerprints = %v, want A then B", fps)
	}
}

func TestFleetKeyReplacementRefusedWhenARecordCannotBeRead(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-fsk-corrupt-instance")
	fskPlaceShop(t, fx, token, "home")
	pubA, fpA := fskKey(t)
	pubB, _ := fskKey(t)
	fskRegister(t, fx, token, pubA)
	if _, err := fx.rel.Put(context.Background(), provision.RecordKey(fx.sqid, "shop", ltOne), []byte("not a record"), ""); err != nil {
		t.Fatal(err)
	}
	status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubB}, token)
	if status != http.StatusConflict || body["error"] != fskInstanceRefusal("shop") {
		t.Fatalf("replacement with malformed record = %d %v, want 409 naming shop", status, body)
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != fpA {
		t.Fatalf("refusal changed key: %+v", row)
	}
}

type fskRecordsFailStore struct {
	release.Store
	prefix string
}

func (s fskRecordsFailStore) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == s.prefix {
		return nil, os.ErrPermission
	}
	return s.Store.List(ctx, prefix)
}

func TestFleetKeyReplacementFailsClosedOnRecordStoreError(t *testing.T) {
	for _, failure := range []string{"list", "get"} {
		t.Run(failure, func(t *testing.T) {
			fx, token, spy := fskFixture(t, "code-fsk-instance-error")
			fskPlaceShop(t, fx, token, "home")
			pubA, _ := fskKey(t)
			pubB, _ := fskKey(t)
			fskRegister(t, fx, token, pubA)
			legacyRecord(t, fx.rel, ltOne, "stable")
			before := fskFleetRow(t, fx, "home")
			if failure == "list" {
				fx.srv.cfg.Releases = fskRecordsFailStore{Store: spy, prefix: provision.RecordsPrefix(fx.sqid, "shop")}
			} else {
				st := &ltStore{Store: spy}
				st.setHook(failNth("get", provision.RecordKey(fx.sqid, "shop", ltOne), 1, true))
				fx.srv.cfg.Releases = st
			}
			spy.reset()
			status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubB}, token)
			wantStatus := http.StatusBadGateway
			want := fmt.Sprintf("the key was not recorded for home and nothing was changed. run carlos fleets secrets-key home %s again", pubB)
			if failure == "get" {
				wantStatus, want = http.StatusConflict, fskInstanceRefusal("shop")
				st := fx.srv.cfg.Releases.(*ltStore)
				st.mu.Lock()
				for _, op := range st.ops {
					if strings.HasPrefix(op, "get "+provision.RecordsPrefix(fx.sqid, "shop")) {
						t.Errorf("instance check fetched a body: %s", op)
					}
				}
				st.mu.Unlock()
			}
			if status != wantStatus || body["error"] != want {
				t.Errorf("record %s error = %d %v, want %d %q", failure, status, body, wantStatus, want)
			}
			if row := fskFleetRow(t, fx, "home"); row != before {
				t.Errorf("store error changed row: %+v", row)
			}
			if _, puts := spy.counts(); puts != 0 {
				t.Errorf("store error made %d owner record writes", puts)
			}
		})
	}
}

func TestFleetKeyFirstRegistrationWithAnInstanceIsAllowed(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-fsk-first-instance")
	fskPlaceShop(t, fx, token, "home")
	legacyRecord(t, fx.rel, ltOne, "stable")
	pub, _ := fskKey(t)
	fskRegister(t, fx, token, pub)
	// Re-registering the same key remains a no-op, even with instances.
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token); status != http.StatusOK || body["changed"] != false {
		t.Fatalf("same key with an instance = %d %v", status, body)
	}
}

func TestFleetSecretsKeyFailedReplacementKeepsTheOldFingerprintListed(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-fsk-failed-replace")
	bob := fskAway(t, fx)
	pubA, fpA := fskKey(t)
	pubB, fpB := fskKey(t)
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubA}, token); status != http.StatusOK {
		t.Fatalf("home = %d %v", status, body)
	}
	if status, body := putJSON(t, fskURL(fx, "cdef", "away"), map[string]string{"pubkey": pubB}, bob); status != http.StatusOK {
		t.Fatalf("away = %d %v", status, body)
	}
	// The registry refuses the replacement after the record write (the key
	// is away's): the registry keeps home's old key, and the record still
	// lists it beside the new one.
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubB}, token); status != http.StatusConflict {
		t.Fatalf("replacement with away's key = %d %v, want 409", status, body)
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != fpA || row.SecretsPub != pubA {
		t.Fatalf("registry row = %+v, want the old key", row)
	}
	if fps := fskOwnerFPs(t, fx); strings.Join(fps, ",") != fpA+","+fpB {
		t.Fatalf("record fps = %v, want the old key still listed, then the new", fps)
	}
}

// TestFleetSecretsKeyReplacedKeyStaysReserved: spec §2.1 I1 through the door.
// home's boxes still hold the private half of a key home replaced, so
// another account's fleet registering that key would seal its values to
// boxes it does not own: home registers K, replaces it with K2, and bob's
// fleet away is refused K with the in-use sentence and keeps no key. home
// may take K back.
func TestFleetSecretsKeyReplacedKeyStaysReserved(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-fsk-reserved")
	bob := fskAway(t, fx)
	pubK, fpK := fskKey(t)
	pubK2, fpK2 := fskKey(t)
	for _, pub := range []string{pubK, pubK2} {
		if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token); status != http.StatusOK || body["changed"] != true {
			t.Fatalf("home registers = %d %v", status, body)
		}
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != fpK2 {
		t.Fatalf("home = %+v, want K2", row)
	}
	status, body := putJSON(t, fskURL(fx, "cdef", "away"), map[string]string{"pubkey": pubK}, bob)
	if status != http.StatusConflict || body["error"] != "another fleet already uses this secrets key, and every fleet needs its own. mint a new pair with carlos secrets genkey and register its public half" {
		t.Fatalf("away registers home's replaced key = %d %v, want 409 with the in-use sentence", status, body)
	}
	if row := fskFleetRow(t, fx, "away"); row.SecretsKeyFP != "" || row.SecretsPub != "" {
		t.Fatalf("away took home's replaced key: %+v", row)
	}
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubK}, token); status != http.StatusOK || body["fingerprint"] != fpK {
		t.Fatalf("home takes its own earlier key back = %d %v", status, body)
	}
}

func TestFleetListShowsKeyFingerprint(t *testing.T) {
	fx, token, _ := fskFixture(t, "code-fsk-list")
	fskPlaceShop(t, fx, token, "home")
	fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, ""), "DB_PASSWORD": fskSeal(t, fx, "")})
	listed := func() map[string]any {
		t.Helper()
		status, body := getJSON(t, fleetsURL(fx, fx.sqid), token)
		list, _ := body["fleets"].([]any)
		if status != http.StatusOK || len(list) != 1 {
			t.Fatalf("list = %d %v", status, body)
		}
		return list[0].(map[string]any)
	}
	page := func() string {
		t.Helper()
		c := newBrowser(t)
		signUp(t, fx, c, "code-fsk-list-browser-"+time.Now().Format("150405.000000000"))
		status, _, body := get(t, c, fx.u("/fleets/home"))
		if status != http.StatusOK {
			t.Fatalf("fleet page = %d:\n%s", status, body)
		}
		return body
	}
	if f := listed(); f["secrets_key_fp"] != nil || f["stale_secrets"] != nil {
		t.Fatalf("keyless fleet listed as %v, want no key fields", f)
	}
	body := page()
	for _, want := range []string{"<h2>Secrets key</h2>", "No secrets key yet. Apps on this fleet cannot hold secrets until you run carlos fleets secrets-key home &lt;pubkey&gt; from a terminal signed in to this console."} {
		if !strings.Contains(body, want) {
			t.Fatalf("keyless fleet page missing %q:\n%s", want, body)
		}
	}

	pub, fp := fskKey(t)
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token); status != http.StatusOK {
		t.Fatalf("register = %d %v", status, body)
	}
	if f := listed(); f["secrets_key_fp"] != fp || f["stale_secrets"] != float64(2) {
		t.Fatalf("keyed fleet listed as %v, want %s and 2 stale", f, fp)
	}
	if body := page(); !strings.Contains(body, "Secrets for apps on this fleet are sealed to <code>"+fp+"</code>. Every box needs the matching private key as CARLOS_SECRETS_KEY in its host.env.") {
		t.Fatalf("keyed fleet page missing the fingerprint line:\n%s", body)
	}

	// Setting the two secrets again, sealed to the fleet's key, clears the
	// count.
	fskSetSecrets(t, fx, map[string]appconfig.Var{"API_KEY": fskSeal(t, fx, fp), "DB_PASSWORD": fskSeal(t, fx, fp)})
	if f := listed(); f["secrets_key_fp"] != fp || f["stale_secrets"] != nil {
		t.Fatalf("after re-sealing, listed as %v, want no stale count", f)
	}
}

// TestFleetBYOPageNamesTheSecretsKey: the host.env block carries the
// CARLOS_SECRETS_KEY line, and the sentence after it says where it comes
// from.
func TestFleetBYOPageNamesTheSecretsKey(t *testing.T) {
	fx := newConsoleFixture(t)
	c := newBrowser(t)
	signUp(t, fx, c, "code-fsk-byo")
	status, _, body := get(t, c, fx.u("/fleet/byo"))
	if status != http.StatusOK {
		t.Fatalf("byo page = %d:\n%s", status, body)
	}
	for _, want := range []string{
		"CARLOS_SECRETS_KEY=&lt;private key from carlos secrets genkey, on your boxes only&gt;",
		"CARLOS_SECRETS_KEY is the private half of your fleet's secrets key. Make the pair with carlos secrets genkey, put the private half on every box and nowhere else, then run systemctl restart carlos-edge. Register the public half with carlos fleets secrets-key &lt;name&gt; &lt;pubkey&gt;. Until you do, apps on this fleet cannot hold secrets.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("byo page missing %q", want)
		}
	}
}

type fskOneKeyStore struct {
	release.Store
	prefix string
	pages  int
}

func (s *fskOneKeyStore) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == s.prefix {
		return nil, fmt.Errorf("unbounded instance list")
	}
	return s.Store.List(ctx, prefix)
}

func (s *fskOneKeyStore) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	if prefix == s.prefix {
		s.pages++
		if after != "" || limit != 1 {
			return nil, fmt.Errorf("instance list after=%q limit=%d", after, limit)
		}
		return []string{prefix + "unreadable.json"}, nil
	}
	return s.Store.List(ctx, prefix)
}

func TestFleetKeyReplacementListsOnlyOneInstanceKey(t *testing.T) {
	fx, token, spy := fskFixture(t, "code-fsk-one-key")
	fskPlaceShop(t, fx, token, "home")
	pubA, _ := fskKey(t)
	pubB, _ := fskKey(t)
	fskRegister(t, fx, token, pubA)
	st := &fskOneKeyStore{Store: spy, prefix: provision.RecordsPrefix(fx.sqid, "shop")}
	fx.srv.cfg.Releases = st
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubB}, token); status != http.StatusConflict || body["error"] != fskInstanceRefusal("shop") {
		t.Errorf("replacement = %d %v, want 409", status, body)
	}
	if st.pages != 1 {
		t.Errorf("bounded instance lists = %d, want 1", st.pages)
	}
}

// TestFleetSecretsKeyCoreParity: the owner door through the extracted core
// (registerFleetSecretsKey) keeps its answers, its audit line and its
// replacement rule on a BYO fleet.
func TestFleetSecretsKeyCoreParity(t *testing.T) {
	fx, token, spy := fskFixture(t, "code-fsk-parity")
	pubA, fpA := fskKey(t)
	pubB, fpB := fskKey(t)
	status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubA}, token)
	if status != http.StatusOK || body["fleet"] != "home" || body["fingerprint"] != fpA || body["changed"] != true || len(body) != 4 {
		t.Fatalf("first key = %d %v, want fleet, fingerprint, changed and stale", status, body)
	}
	if _, ok := body["stale"]; !ok {
		t.Fatalf("no stale report: %v", body)
	}
	keyEvents := func() []Event {
		t.Helper()
		all, err := fx.st.Events(OpsAccountID, "home", 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []Event
		for _, e := range all {
			if e.Action == "fleet-secrets-key" {
				out = append(out, e)
			}
		}
		return out
	}
	if events := keyEvents(); len(events) != 1 || events[0].Address != "paul@keymail.dev" || events[0].Detail != "registered secrets key "+fpA+" for fleet home (cli)" {
		t.Fatalf("audit = %+v", events)
	}
	// The no-op writes and audits nothing.
	spy.reset()
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubA}, token); status != http.StatusOK || body["changed"] != false {
		t.Fatalf("same key = %d %v", status, body)
	}
	if _, puts := spy.counts(); puts != 0 {
		t.Fatalf("the no-op made %d puts", puts)
	}
	// Replacement with nothing sealed and no instances is still allowed.
	if status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubB}, token); status != http.StatusOK || body["changed"] != true || body["fingerprint"] != fpB {
		t.Fatalf("replacement = %d %v", status, body)
	}
	if events := keyEvents(); len(events) != 2 || events[0].Detail != "registered secrets key "+fpB+" for fleet home (cli)" {
		t.Fatalf("audit after replacement = %+v", events)
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != fpB || row.SecretsKeySetBy != "paul@keymail.dev" {
		t.Fatalf("row = %+v", row)
	}
	// The core itself: the owner path (initialOnly false) replaces, the
	// managed path (initialOnly true) on a BYO row changes nothing.
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	reg, err := openRegistry(fx.srv.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	key, err := appconfig.ParsePublicKey(pubA, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.registerFleetSecretsKey(context.Background(), acct, reg, "home", key, "x", true); err == nil {
		t.Fatal("the managed path registered on a BYO fleet")
	}
	if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != fpB {
		t.Fatalf("the managed path changed a BYO row: %+v", row)
	}
}

// TestFleetSecretsKeyOwnerDoorManaged: Paul's rule 10. The owner door
// refuses a managed fleet, whose first box registers its key, and writes
// nothing; the core refuses it again under the lock.
func TestFleetSecretsKeyOwnerDoorManaged(t *testing.T) {
	fx, token, spy := fskFixture(t, "code-fsk-managed")
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := reg.CreateFleet(registry.Fleet{Managed: true, Name: "drill", Account: fx.sqid, Bucket: "drill-data", CreatedAt: 1761000000}); err != nil || !created {
		t.Fatalf("seed drill: %v %v", created, err)
	}
	pub, fp := fskKey(t)
	spy.reset()
	status, body := putJSON(t, fskURL(fx, fx.sqid, "drill"), map[string]string{"pubkey": pub}, token)
	if status != http.StatusConflict || body["error"] != fleetKeyManagedRefusal("drill") {
		t.Fatalf("managed fleet = %d %v, want 409 with the managed sentence", status, body)
	}
	if row := fskFleetRow(t, fx, "drill"); row.SecretsKeyFP != "" || row.SecretsPub != "" {
		t.Fatalf("the owner door set a managed fleet's key: %+v", row)
	}
	if _, puts := spy.counts(); puts != 0 {
		t.Fatalf("the refusal made %d puts", puts)
	}
	// Even once the first box has registered it, the owner cannot replace
	// it, nor present it again.
	if err := reg.SetFleetSecretsKey("drill", pub, fp, "managed-box drill/box-1", 1); err != nil {
		t.Fatal(err)
	}
	other, _ := fskKey(t)
	for _, key := range []string{pub, other} {
		if status, body := putJSON(t, fskURL(fx, fx.sqid, "drill"), map[string]string{"pubkey": key}, token); status != http.StatusConflict || body["error"] != fleetKeyManagedRefusal("drill") {
			t.Fatalf("managed fleet with a key = %d %v", status, body)
		}
	}
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	key, err := appconfig.ParsePublicKey(other, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.registerFleetSecretsKey(context.Background(), acct, reg, "drill", key, "x", false); !errors.Is(err, errFleetKeyManaged) {
		t.Fatalf("core on a managed fleet = %v", err)
	}
	if row := fskFleetRow(t, fx, "drill"); row.SecretsKeyFP != fp {
		t.Fatalf("row = %+v", row)
	}
}

// TestFleetKeyOutcomeClasses: every error the core returns maps to exactly
// one class, and an error it does not name may have written.
func TestFleetKeyOutcomeClasses(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want fleetKeyClass
	}{
		{"success", nil, fleetKeyDone},
		{"platform key", errFleetKeyPlatformKey, fleetKeyWroteNothing},
		{"replacement refused", errFleetKeyReplaceRefused, fleetKeyWroteNothing},
		{"managed fleet", errFleetKeyManaged, fleetKeyWroteNothing},
		{"sealed apps", &fleetKeySealedApps{Fleet: "home", Apps: []string{"shop"}}, fleetKeyWroteNothing},
		{"instances", &fleetKeyInstances{Fleet: "home", Apps: []string{"shop"}}, fleetKeyWroteNothing},
		{"not recorded 500", &fleetKeyNotRecorded{Status: http.StatusInternalServerError}, fleetKeyWroteNothing},
		{"not recorded 502", &fleetKeyNotRecorded{Status: http.StatusBadGateway}, fleetKeyWroteNothing},
		{"key in use", errFleetKeyInUse, fleetKeyMayHaveWritten},
		{"incomplete 502", &fleetKeyIncomplete{Status: http.StatusBadGateway}, fleetKeyMayHaveWritten},
		{"incomplete 500", &fleetKeyIncomplete{Status: http.StatusInternalServerError}, fleetKeyMayHaveWritten},
		{"wrapped incomplete", fmt.Errorf("x: %w", &fleetKeyIncomplete{Status: 500}), fleetKeyMayHaveWritten},
		{"unknown", errors.New("something else"), fleetKeyMayHaveWritten},
	} {
		if got := fleetKeyErrClass(c.err); got != c.want {
			t.Errorf("%s: class %d, want %d", c.name, got, c.want)
		}
	}
}

// TestFleetSecretsKeyOwnerDoorIncomplete: on the owner door, a write that
// landed before a failure is never answered "nothing was changed": the
// owner record committed then the registry failed, and the registry
// committed then its answer was lost. The status and the retry command
// stay; the retry completes the registration.
func TestFleetSecretsKeyOwnerDoorIncomplete(t *testing.T) {
	for _, c := range []struct {
		name         string
		reg          *flakyKeyRegistry
		retryChanged bool
	}{
		{"owner record committed, registry failed", &flakyKeyRegistry{failSet: 1}, true},
		{"registry committed, answer lost", &flakyKeyRegistry{failSet: 1, commitSet: true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, token, _ := fskFixture(t, "code-fsk-incomplete")
			real, err := openRegistry(fx.srv.cfg.Registry)
			if err != nil {
				t.Fatal(err)
			}
			c.reg.consoleRegistry = real
			saved := fleetKeyCoreRegistry
			fleetKeyCoreRegistry = func(consoleRegistry) consoleRegistry { return c.reg }
			t.Cleanup(func() { fleetKeyCoreRegistry = saved })
			pub, fp := fskKey(t)
			status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token)
			msg, _ := body["error"].(string)
			if status != http.StatusInternalServerError || msg != fleetKeyIncompleteText("home", pub) || strings.Contains(msg, "nothing was changed") {
				t.Fatalf("= %d %q, want 500 with the did-not-finish sentence", status, msg)
			}
			if fps := fskOwnerFPs(t, fx); len(fps) != 1 || fps[0] != fp {
				t.Fatalf("owner record %v: the write did land", fps)
			}
			status, body = putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pub}, token)
			if status != http.StatusOK || body["changed"] != c.retryChanged || body["fingerprint"] != fp {
				t.Fatalf("retry = %d %v, want changed=%v", status, body, c.retryChanged)
			}
			if row := fskFleetRow(t, fx, "home"); row.SecretsKeyFP != fp {
				t.Fatalf("row = %+v", row)
			}
			if fps := fskOwnerFPs(t, fx); len(fps) != 1 {
				t.Fatalf("owner record %v after the retry", fps)
			}
		})
	}
	t.Run("before any write the sentence is still the no-change one", func(t *testing.T) {
		fx, token, _ := fskFixture(t, "code-fsk-nowrite")
		pubA, _ := fskKey(t)
		pubB, _ := fskKey(t)
		fskPlaceShop(t, fx, token, "home")
		fskRegister(t, fx, token, pubA)
		legacyRecord(t, fx.rel, ltOne, "stable")
		fx.srv.cfg.Releases = fskRecordsFailStore{Store: fx.rel, prefix: provision.RecordsPrefix(fx.sqid, "shop")}
		status, body := putJSON(t, fskURL(fx, fx.sqid, "home"), map[string]string{"pubkey": pubB}, token)
		if status != http.StatusBadGateway || body["error"] != "the key was not recorded for home and nothing was changed. run carlos fleets secrets-key home "+pubB+" again" {
			t.Fatalf("= %d %v", status, body)
		}
	})
}
