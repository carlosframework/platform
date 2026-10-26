package provision

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The completeness report (edge asset cache design §4.2): Reconcile says
// which apps it read completely and applied, and the box's records
// confirmed time advances only for those. A wrong "complete" lets a stale
// asset generation stay published, so every doubt reads as incomplete.

// reportScene is two apps of one account on a store that can be told to
// fail one read: shop with instances a and b, notes with instance n, all
// minted by a first pass.
type reportScene struct {
	s    *viewCountingStore
	reg  *registry.Registry
	sqid string
	cfg  ReconcileConfig
}

func (x reportScene) key(app, host string) string { return RecordKey(x.sqid, app, host) }

func reportRecord(sqid, app, slug string) Record {
	return Record{Schema: 1, Host: slug + "." + app + ".example.com", Slug: slug, App: app,
		Account: sqid, Region: "ie", Channel: "stable", AssetGen: "0123456789abcdef", CreatedAt: time.Now()}
}

func newReportScene(t *testing.T, bucket bool) reportScene {
	t.Helper()
	s := &viewCountingStore{DirStore: dirStore(t), bucket: bucket}
	sqid := writeAccountManifest(t, s, acctID, "Shop")
	for _, app := range []string{"shop", "notes"} {
		if err := PutManifest(ctx, s, sqid, app, Manifest{Schema: 1, App: app, Domain: app + ".example.com"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []struct{ app, slug string }{{"shop", "a"}, {"shop", "b"}, {"notes", "n"}} {
		if err := CreateRecord(ctx, s, reportRecord(sqid, r.app, r.slug)); err != nil {
			t.Fatal(err)
		}
	}
	x := reportScene{s: s, reg: regWith(t), sqid: sqid, cfg: ReconcileConfig{Region: "ie", DataDir: "/data"}}
	if err := Reconcile(ctx, s, x.reg, x.cfg); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"a.shop.example.com", "b.shop.example.com", "n.notes.example.com"} {
		mustGet(t, x.reg, h)
	}
	return x
}

// pass runs one reported pass and returns its report.
func (x reportScene) pass(t *testing.T) (ReconcileReport, error) {
	t.Helper()
	rep := ReconcileReport{Complete: map[string]bool{"stale/entry": true}}
	cfg := x.cfg
	cfg.Report = &rep
	err := Reconcile(ctx, x.s, x.reg, cfg)
	return rep, err
}

func (x reportScene) mustPass(t *testing.T) ReconcileReport {
	t.Helper()
	rep, err := x.pass(t)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Complete["stale/entry"] {
		t.Fatal("the report kept an entry from before the pass")
	}
	return rep
}

// rewrite replaces a record's body with f applied to the stored record.
func (x reportScene) rewrite(t *testing.T, app, host string, f func(*Record)) {
	t.Helper()
	rec, err := GetRecord(ctx, x.s, x.sqid, app, host)
	if err != nil {
		t.Fatal(err)
	}
	f(rec)
	putReplace(t, x.s, x.key(app, host), mustJSON(t, rec))
}

func (x reportScene) shop() string  { return x.sqid + "/shop" }
func (x reportScene) notes() string { return x.sqid + "/notes" }

func TestReportCompleteOnACleanPass(t *testing.T) {
	x := newReportScene(t, false)
	x.rewrite(t, "shop", "a.shop.example.com", func(r *Record) { r.AssetGen = "fedcba9876543210" })
	rep := x.mustPass(t)
	if !rep.Complete[x.shop()] || !rep.Complete[x.notes()] || len(rep.Complete) != 2 {
		t.Fatalf("Complete = %v, want exactly %s and %s", rep.Complete, x.shop(), x.notes())
	}
	if got := mustGet(t, x.reg, "a.shop.example.com").AssetGen; got != "fedcba9876543210" {
		t.Fatalf("asset generation = %q, want the record's new one", got)
	}
}

func TestReportOmitsAnAppWithAnUnreadableRecord(t *testing.T) {
	x := newReportScene(t, false)
	x.s.setFailGet(x.key("shop", "b.shop.example.com"))
	rep := x.mustPass(t)
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete with one of its records unread: %v", rep.Complete)
	}
	if !rep.Complete[x.notes()] {
		t.Fatalf("notes, read in full, is not complete: %v", rep.Complete)
	}

	// A record with no row yet, so no kept retirement speaks for it: the
	// unread record alone keeps shop out.
	x.s.setFailGet("")
	if err := CreateRecord(ctx, x.s, reportRecord(x.sqid, "shop", "c")); err != nil {
		t.Fatal(err)
	}
	x.s.setFailGet(x.key("shop", "c.shop.example.com"))
	rep = x.mustPass(t)
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete with a new record unread: %v", rep.Complete)
	}
	if !rep.Complete[x.notes()] {
		t.Fatalf("notes is not complete: %v", rep.Complete)
	}
}

func TestReportOmitsAProtectedRecordsApp(t *testing.T) {
	x := newReportScene(t, false)
	putReplace(t, x.s, x.key("shop", "b.shop.example.com"), []byte("{not json"))
	rep := x.mustPass(t)
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete with a malformed record: %v", rep.Complete)
	}
	if !rep.Complete[x.notes()] {
		t.Fatalf("notes is not complete: %v", rep.Complete)
	}
	mustGet(t, x.reg, "b.shop.example.com") // protected, not retired

	// A malformed record with no row: nothing but the protection speaks for it.
	putReplace(t, x.s, x.key("shop", "b.shop.example.com"), mustJSON(t, reportRecord(x.sqid, "shop", "b")))
	if _, err := x.s.Put(ctx, x.key("shop", "c.shop.example.com"), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	rep = x.mustPass(t)
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete with a new malformed record: %v", rep.Complete)
	}
	if !rep.Complete[x.notes()] {
		t.Fatalf("notes is not complete: %v", rep.Complete)
	}
}

func TestReportOmitsEveryAppOnAPartialListing(t *testing.T) {
	x := newReportScene(t, true)
	x.s.setFailList("apps/" + x.sqid + "/notes/instances/")
	rep := x.mustPass(t)
	if len(rep.Complete) != 0 {
		t.Fatalf("Complete = %v after a partial listing, want nothing", rep.Complete)
	}
}

func TestReportEmptyWhenThePassFails(t *testing.T) {
	x := newReportScene(t, false)
	x.s.setFailList("accounts/")
	rep, err := x.pass(t)
	if err == nil {
		t.Fatal("the pass returned nil with its account listing refused")
	}
	if len(rep.Complete) != 0 {
		t.Fatalf("Complete = %v from a failed pass, want nothing", rep.Complete)
	}
}

func TestReportOmitsAnAppWhoseRecordWasSkipped(t *testing.T) {
	x := newReportScene(t, false)
	x.rewrite(t, "shop", "a.shop.example.com", func(r *Record) { r.AssetGen = "fedcba9876543210" })
	x.s.setFailGet(release.AppTombstoneKey(x.sqid, "shop"))
	rep := x.mustPass(t)
	if got := mustGet(t, x.reg, "a.shop.example.com").AssetGen; got != "0123456789abcdef" {
		t.Fatalf("fixture: asset generation = %q, want the old one kept (the record was skipped)", got)
	}
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete with its records skipped: %v", rep.Complete)
	}
	if !rep.Complete[x.notes()] {
		t.Fatalf("notes is not complete: %v", rep.Complete)
	}
}

func TestReportOmitsAnAppWhoseGateConvergenceFailed(t *testing.T) {
	x := newReportScene(t, false)
	hash, err := bcrypt.GenerateFromPassword([]byte("letmein"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	x.rewrite(t, "shop", "a.shop.example.com", func(r *Record) { r.Gate = string(hash) })
	addTrigger(t, x.reg.Path(), `CREATE TRIGGER nogate BEFORE UPDATE OF gate ON routes
WHEN NEW.host = 'a.shop.example.com' BEGIN SELECT RAISE(FAIL, 'injected'); END`)
	rep := x.mustPass(t)
	row := mustGet(t, x.reg, "a.shop.example.com")
	if row.Gate != "" || row.AssetGen != "0123456789abcdef" || row.AssetsOff {
		t.Fatalf("fixture: row = gate %q gen %q off %v, want the gate unwritten and the asset columns already equal", row.Gate, row.AssetGen, row.AssetsOff)
	}
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete with its gate unconverged: %v", rep.Complete)
	}
	if !rep.Complete[x.notes()] {
		t.Fatalf("notes is not complete: %v", rep.Complete)
	}
}

func TestReportOmitsAnAppWhoseRetirementFailed(t *testing.T) {
	x := newReportScene(t, false)
	if err := DeleteRecord(ctx, x.s, x.sqid, "shop", "a.shop.example.com"); err != nil {
		t.Fatal(err)
	}
	x.rewrite(t, "shop", "b.shop.example.com", func(r *Record) { r.AssetGen = "fedcba9876543210" })
	addTrigger(t, x.reg.Path(), `CREATE TRIGGER nodelete BEFORE DELETE ON routes
WHEN OLD.host = 'a.shop.example.com' BEGIN SELECT RAISE(FAIL, 'injected'); END`)
	rep := x.mustPass(t)
	mustGet(t, x.reg, "a.shop.example.com") // the retirement failed
	if got := mustGet(t, x.reg, "b.shop.example.com").AssetGen; got != "fedcba9876543210" {
		t.Fatalf("the sibling did not converge: asset generation %q", got)
	}
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete with a retired row left standing: %v", rep.Complete)
	}
	if !rep.Complete[x.notes()] {
		t.Fatalf("notes is not complete: %v", rep.Complete)
	}
}

func TestReportOmitsAnAppWhoseRetirementCouldNotBeConfirmed(t *testing.T) {
	x := newReportScene(t, false)
	if err := DeleteRecord(ctx, x.s, x.sqid, "shop", "a.shop.example.com"); err != nil {
		t.Fatal(err)
	}
	x.rewrite(t, "shop", "b.shop.example.com", func(r *Record) { r.AssetGen = "fedcba9876543210" })
	v := NewRecordView(x.s, release.NewChangeWatch(x.s))
	sn := completeSnapshot(t, v)
	// The snapshot holds every record; the bucket's own walk, which must
	// confirm a's absence, cannot read notes' record.
	x.s.setFailGet(x.key("notes", "n.notes.example.com"))
	rep := ReconcileReport{}
	cfg := x.cfg
	cfg.Report = &rep
	if err := Reconcile(ctx, sn.Store(x.s), x.reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, x.reg, "a.shop.example.com") // removal withheld
	if got := mustGet(t, x.reg, "b.shop.example.com").AssetGen; got != "fedcba9876543210" {
		t.Fatalf("the sibling did not converge: asset generation %q", got)
	}
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete with its retirement unconfirmed: %v", rep.Complete)
	}
	if !rep.Complete[x.notes()] {
		t.Fatalf("notes, read in full from the snapshot, is not complete: %v", rep.Complete)
	}
}

// convergeOwned reports a setter's failure to its caller (astra P7-1): it
// still logs it, still converges the columns on either side of it, and the
// pass around it still returns nil while leaving the app incomplete.
func TestConvergeOwnedReturnsASetterFailure(t *testing.T) {
	x := newReportScene(t, false)
	host := "a.shop.example.com"
	addTrigger(t, x.reg.Path(), `CREATE TRIGGER noassets BEFORE UPDATE OF asset_gen ON routes
WHEN NEW.host = '`+host+`' BEGIN SELECT RAISE(FAIL, 'injected'); END`)

	rec, err := GetRecord(ctx, x.s, x.sqid, "shop", host)
	if err != nil {
		t.Fatal(err)
	}
	rec.Steering, rec.AssetGen, rec.Updates = "latency", "fedcba9876543210", "manual"
	existing := *mustGet(t, x.reg, host)
	_, err = convergeOwned(x.reg, existing, *rec, nil, true, appPolicyCols{}, false)
	if err == nil || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("convergeOwned = %v, want the injected SetAssets failure", err)
	}
	row := mustGet(t, x.reg, host)
	if row.AssetGen != "0123456789abcdef" {
		t.Fatalf("fixture: asset generation = %q, want the failed write's old value", row.AssetGen)
	}
	if row.Steering != "latency" || row.UpdateSettings != EffectiveUpdates(*rec, nil).Column() {
		t.Fatalf("the columns around the failure did not converge: steering %q update settings %q", row.Steering, row.UpdateSettings)
	}
	if _, err := convergeOwned(x.reg, *row, *rec, nil, true, appPolicyCols{}, true); err != nil {
		t.Fatalf("a dry run wrote nothing yet failed: %v", err)
	}

	// Through the pass: nil, and shop is not complete.
	x.rewrite(t, "shop", host, func(r *Record) { r.AssetGen = "fedcba9876543210" })
	rep := x.mustPass(t)
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete with its asset columns unwritten: %v", rep.Complete)
	}
	if !rep.Complete[x.notes()] {
		t.Fatalf("notes is not complete: %v", rep.Complete)
	}
	if got := mustGet(t, x.reg, host).AssetGen; got != "0123456789abcdef" {
		t.Fatalf("fixture: the trigger did not hold: asset generation %q", got)
	}
}

// The report adds no reads to a snapshot pass (fix round 1). The probe
// stops at the first row it would remove, as it always has, so a later
// row whose app is trashed, and whose record the journal kept out of the
// record loop's trash lookup, is not asked about its production flag by
// the probe: only the bucket's own removal pass asks, once.
func TestReportSnapshotProbeMakesNoNewReads(t *testing.T) {
	_, pub := releaseKeys(t)
	s := &viewCountingStore{DirStore: dirStore(t)}
	sqid := writeAccountManifest(t, s, acctID, "Shop")
	for _, app := range []string{"shop", "notes"} {
		if err := PutManifest(ctx, s, sqid, app, Manifest{Schema: 1, App: app, Domain: app + ".example.com"}); err != nil {
			t.Fatal(err)
		}
	}
	// a.notes sorts before a.shop: the probe meets the removal first.
	gone := reportRecord(sqid, "notes", "a")
	imp := newImport(sqid) // a.shop.example.com
	for _, rec := range []Record{gone, imp} {
		if err := CreateRecord(ctx, s, rec); err != nil {
			t.Fatal(err)
		}
	}
	reg := regWith(t, RouteFor(gone, "/data", "", false, nil), addrRow(imp, sqid))
	original := mustGet(t, reg, imp.Host)
	if err := reg.SwapForImport(registry.ImportJournal{Host: imp.Host, SeedID: imp.Seed.ID, Original: *original,
		RecordKey: RecordKey(imp.Account, imp.App, imp.Host), At: 1}, importRow(imp, "/data", nil)); err != nil {
		t.Fatal(err)
	}
	if !mustGet(t, reg, imp.Host).Provisioned {
		t.Fatal("fixture: the import's row is not provisioned, so no pass would ask about its trash")
	}
	if err := DeleteRecord(ctx, s, sqid, "notes", gone.Host); err != nil {
		t.Fatal(err)
	}
	if err := release.TrashApp(ctx, s, sqid, "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	v := NewRecordView(s, release.NewChangeWatch(s))
	sn := completeSnapshot(t, v)
	s.reset()
	rep := ReconcileReport{}
	// No Seeds: the journal leaves the import's host alone, so the record
	// loop never looks up shop's trash.
	cfg := ReconcileConfig{Region: "ie", DataDir: "/data", ReleasePub: pub, Report: &rep}
	if err := Reconcile(ctx, sn.Store(s), reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get(gone.Host); err != nil || rt != nil {
		t.Fatalf("fixture: the removal did not happen: %+v %v", rt, err)
	}
	mustGet(t, reg, imp.Host) // journaled: kept
	flag := "Get " + release.ProductionKey(sqid, "shop")
	n := 0
	for _, c := range s.got() {
		if c == flag {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("shop's production flag was read %d times, want once (the bucket's removal pass); calls %v", n, s.got())
	}
	if rep.Complete[sqid+"/shop"] {
		t.Fatalf("shop, trashed and journaled, is complete: %v", rep.Complete)
	}
}

// An adopted row is not counted on the adopting pass (adoption converges
// neither gate nor seed) and is on the next, through the owned branch.
func TestReportAdoptionCompletesOnTheNextPass(t *testing.T) {
	s := &viewCountingStore{DirStore: dirStore(t)}
	sqid := writeAccountManifest(t, s, acctID, "Shop")
	if err := PutManifest(ctx, s, sqid, "shop", Manifest{Schema: 1, App: "shop", Domain: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	rec := reportRecord(sqid, "shop", "a")
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	hand := RouteFor(rec, "/data", "", false, nil)
	hand.Provisioned = false // added by hand: this pass did not mint it
	x := reportScene{s: s, reg: regWith(t, hand), sqid: sqid, cfg: ReconcileConfig{Region: "ie", DataDir: "/data"}}
	rep := x.mustPass(t)
	if !mustGet(t, x.reg, rec.Host).Provisioned {
		t.Fatal("fixture: the row was not adopted")
	}
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete on the adopting pass: %v", rep.Complete)
	}
	if rep = x.mustPass(t); !rep.Complete[x.shop()] {
		t.Fatalf("shop is not complete on the pass after adoption: %v", rep.Complete)
	}
}

// A record held by a running move is not counted; once the move lets go,
// the next pass counts it again.
func TestReportMoveHoldReleasedRestoresCompleteness(t *testing.T) {
	x := newReportScene(t, false)
	host := "a.shop.example.com"
	holding := true
	x.cfg.Hold = func(r Record) (string, string, bool) {
		if holding && r.Host == host {
			return "landing", "op-1", true
		}
		return "", "", false
	}
	rep := x.mustPass(t)
	if rep.Complete[x.shop()] {
		t.Fatalf("shop is complete with a record held by a move: %v", rep.Complete)
	}
	if !rep.Complete[x.notes()] {
		t.Fatalf("notes is not complete: %v", rep.Complete)
	}
	// The move finishes: the record stops asking for the hold and the
	// move's own release takes it off the row.
	holding = false
	if released, err := x.reg.ReleaseHold(host, "op-1"); err != nil || !released {
		t.Fatalf("fixture: the hold was not on the row to release: %v %v", released, err)
	}
	if rep = x.mustPass(t); !rep.Complete[x.shop()] {
		t.Fatalf("shop is not complete after the move let go: %v", rep.Complete)
	}
}

// An account manifest that will not read leaves every app of that account
// out. The ops account is the one whose records still read (it is known
// whatever its manifest says), so it is the case to pin; another account's
// records go unread with its manifest.
func TestReportOmitsAnAccountWhoseManifestFailed(t *testing.T) {
	s := &viewCountingStore{DirStore: dirStore(t)}
	ops := writeAccountManifest(t, s, 1, "Ops")
	other := writeAccountManifest(t, s, acctID, "Shop")
	for _, a := range []struct{ acct, app, slug string }{{ops, "shop", "a"}, {other, "notes", "n"}} {
		if err := PutManifest(ctx, s, a.acct, a.app, Manifest{Schema: 1, App: a.app, Domain: a.app + ".example.com"}); err != nil {
			t.Fatal(err)
		}
		if err := CreateRecord(ctx, s, reportRecord(a.acct, a.app, a.slug)); err != nil {
			t.Fatal(err)
		}
	}
	reg := regWith(t)
	rep := ReconcileReport{}
	cfg := ReconcileConfig{Region: "ie", DataDir: "/data", Report: &rep}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if !rep.Complete[ops+"/shop"] || !rep.Complete[other+"/notes"] {
		t.Fatalf("fixture: Complete = %v, want both apps", rep.Complete)
	}
	s.setFailGet("accounts/" + ops + "/account.json")
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rep.Complete[ops+"/shop"] {
		t.Fatalf("the ops account's app is complete with its account manifest unread: %v", rep.Complete)
	}
	if !rep.Complete[other+"/notes"] {
		t.Fatalf("the other account's app is not complete: %v", rep.Complete)
	}
}

// A nil Report is today's pass: the same rows, the same nil.
func TestReportNilKeepsTodaysBehaviour(t *testing.T) {
	x := newReportScene(t, false)
	x.rewrite(t, "shop", "a.shop.example.com", func(r *Record) { r.AssetGen = "fedcba9876543210" })
	if err := Reconcile(ctx, x.s, x.reg, x.cfg); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, x.reg, "a.shop.example.com").AssetGen; got != "fedcba9876543210" {
		t.Fatalf("asset generation = %q, want the record's", got)
	}
}
