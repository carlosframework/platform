package provision

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The sign-in gate's converge half (#852, spec §5.2): the box compares and
// repairs the (gate, signin) pair whole, in mint and adoption alike.

// signinScene is one account with apps shop and blog, a sign-in record for
// each built by signinTestRecord, and a box in the records' region.
func signinScene(t *testing.T) (release.Store, func(app string) Record, ReconcileConfig) {
	t.Helper()
	s := dirStore(t)
	sqid := writeAccountManifest(t, s, acctID, "Shop owner")
	for _, app := range []string{"shop", "blog"} {
		if err := PutManifest(ctx, s, sqid, app, Manifest{Schema: 1, App: app, Domain: "apps.example.com", Seed: []string{"seed"}}); err != nil {
			t.Fatal(err)
		}
	}
	recFor := func(app string) Record {
		rec := signinTestRecord(t)
		rec.App, rec.Slug, rec.Account = app, app, sqid
		rec.Host = app + "." + sqid + ".apps.example.com"
		return rec
	}
	return s, recFor, ReconcileConfig{Region: "ie", DataDir: "/data"}
}

func wantPair(t *testing.T, reg *registry.Registry, rec Record, why string) {
	t.Helper()
	row := mustGet(t, reg, rec.Host)
	if row.Gate != rec.Gate || row.SignIn != rec.SignInColumn() {
		t.Fatalf("%s: row (gate, signin) = (%q, %q), want (%q, %q)", why, row.Gate, row.SignIn, rec.Gate, rec.SignInColumn())
	}
}

func TestSigninReconcileRepairsPair(t *testing.T) {
	s, recFor, cfg := signinScene(t)
	shop := recFor("shop")
	seedRaw(t, s, shop, nil)
	reg := regWith(t)
	logs := fwdLog(t)

	// Mint: the row is born with the pair.
	mustPass(t, s, reg, cfg)
	wantPair(t, reg, shop, "mint")
	logs.take()

	// An upgraded row: the right hash and an empty signin stays in password
	// mode unless the pair is compared whole.
	if err := reg.SetGate(shop.Host, shop.Gate, ""); err != nil {
		t.Fatal(err)
	}
	mustPass(t, s, reg, cfg)
	wantPair(t, reg, shop, "empty signin")
	out := logs.take()
	if !strings.Contains(out, "provision: converged "+shop.Host+" gate set -> signin") {
		t.Errorf("no set -> signin line; log:\n%s", out)
	}
	if strings.Contains(out, shop.Gate) || strings.Contains(out, signinTestGID) {
		t.Errorf("the hash or the gid reached the log:\n%s", out)
	}

	// Another console's signin, and a stale hash with the right signin.
	for _, pair := range [][2]string{{shop.Gate, "https://other.example.com " + signinTestGID}, {"$2a$10$stale", shop.SignInColumn()}} {
		if err := reg.SetGate(shop.Host, pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
		mustPass(t, s, reg, cfg)
		wantPair(t, reg, shop, "repair of "+pair[1])
	}
	logs.take()

	// A pass with the pair right writes nothing.
	mustPass(t, s, reg, cfg)
	if out := logs.take(); strings.Contains(out, "gate") {
		t.Errorf("a pass with the pair right logged a gate converge:\n%s", out)
	}

	// Adoption: a hand-added row with no gate is adopted on one pass and
	// takes the pair on the next, through the owned branch.
	blog := recFor("blog")
	seedRaw(t, s, blog, nil)
	hand := RouteFor(blog, cfg.DataDir, "", false, nil)
	hand.Provisioned, hand.Gate, hand.SignIn = false, "", ""
	if err := reg.Upsert(hand); err != nil {
		t.Fatal(err)
	}
	mustPass(t, s, reg, cfg)
	if out := logs.take(); !strings.Contains(out, "provision: adopted existing route "+blog.Host) {
		t.Fatalf("the hand-added row was not adopted; log:\n%s", out)
	}
	mustPass(t, s, reg, cfg)
	wantPair(t, reg, blog, "adopted")
	if out := logs.take(); !strings.Contains(out, "provision: converged "+blog.Host+" gate open -> signin") {
		t.Errorf("no open -> signin line; log:\n%s", out)
	}

	// The record's signin dropped (an older console's rewrite keeps the
	// hash): the pair follows the record, password mode.
	plain := shop
	plain.SignIn = nil
	putReplace(t, s, RecordKey(shop.Account, shop.App, shop.Host), marshalRec(t, plain))
	mustPass(t, s, reg, cfg)
	wantPair(t, reg, plain, "signin dropped")
	if out := logs.take(); !strings.Contains(out, "provision: converged "+shop.Host+" gate signin -> set") {
		t.Errorf("no signin -> set line; log:\n%s", out)
	}
}

// A forward row classes signin as forbidden: one carrying it is not inert,
// so the forward phase rewrites it and PutForward writes the column zero.
func TestSigninForwardRowClearsSignin(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	shop := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	mustCreate(t, s, shop)
	reg := regWith(t)
	cfg := hubCfg(map[string]string{"home": bah})
	mustPass(t, s, reg, cfg)
	wantForward(t, reg, shop)

	db, err := sql.Open("sqlite", reg.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE routes SET signin = ? WHERE host = ?`, "https://console.example.com "+signinTestGID, shop.Host); err != nil {
		t.Fatal(err)
	}
	if row := getRow(t, reg, shop.Host); row.InertForward() || !row.Gated() {
		t.Fatalf("a forward row carrying signin: inert %v, gated %v; want not inert and gated", row.InertForward(), row.Gated())
	}
	mustPass(t, s, reg, cfg)
	if row := wantForward(t, reg, shop); row.SignIn != "" {
		t.Fatalf("forward row signin = %q after the pass, want cleared", row.SignIn)
	}
}
