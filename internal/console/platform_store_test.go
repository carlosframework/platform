package console

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// platformNow is the platform store tests' clock, in whole seconds so the
// stored times read back equal.
var platformNow = time.Unix(1_700_000_000, 0)

// newPlatform records a platform account with sqid and an owner, and returns
// its id.
func newPlatform(t *testing.T, s *Store, sqid string) int64 {
	t.Helper()
	id := testAccountID()
	if err := s.CreateAccount(id, sqid, "Platform "+sqid, "owner-"+sqid+"@example.com", platformNow); err != nil {
		t.Fatal(err)
	}
	return id
}

// grantPlatform gives the account an active grant with no catalog.
func grantPlatform(t *testing.T, s *Store, id int64) {
	t.Helper()
	if err := s.PutPlatformGrant(context.Background(), PlatformGrant{AccountID: id, MaxCustomers: 10,
		Reason: "contract", GrantedBy: "operator@example.com"}, platformNow); err != nil {
		t.Fatal(err)
	}
}

// reserveMint promises a customer of platform under mintID.
func reserveMint(t *testing.T, s *Store, platform, mintID, ref string) {
	t.Helper()
	if err := s.ReservePlatformMint(context.Background(), PendingMint{MintID: mintID, Platform: platform, Ref: ref,
		Name: "Customer " + ref, By: "service:" + platform + "/cms", CreatedAt: platformNow}); err != nil {
		t.Fatalf("ReservePlatformMint(%s, %q): %v", mintID, ref, err)
	}
}

// linkedCount is LinkedCustomerCount, failing the test on error.
func linkedCount(t *testing.T, s *Store, platform string) int {
	t.Helper()
	n, err := s.LinkedCustomerCount(context.Background(), platform)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// pendingMints is PendingPlatformMints, failing the test on error.
func pendingMints(t *testing.T, s *Store, platform string) []PendingMint {
	t.Helper()
	m, err := s.PendingPlatformMints(context.Background(), platform)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// customerOf is a NewLinkedAccount for platform, finishing mintID.
func customerOf(platform, sqid, ref, mintID string) NewLinkedAccount {
	return NewLinkedAccount{ID: testAccountID(), Sqid: sqid, Name: "Customer " + sqid, Platform: platform,
		Ref: ref, MintID: mintID, Plan: "personal", PlanReason: "platform " + platform, By: "service:" + platform + "/cms"}
}

func TestPlatformGrantRoundTrip(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	if g, err := s.PlatformGrant(ctx, p); err != nil || g != nil {
		t.Fatalf("PlatformGrant before any grant = %+v, %v; want nil, nil", g, err)
	}
	put := PlatformGrant{AccountID: p, MaxCustomers: 50, Plans: []string{"team", "personal", "team"},
		DefaultPlan: "personal", Reason: "signed the reseller contract", GrantedBy: "operator@example.com"}
	if err := s.PutPlatformGrant(ctx, put, platformNow); err != nil {
		t.Fatal(err)
	}
	want := PlatformGrant{AccountID: p, State: PlatformGrantActive, Generation: 1, MaxCustomers: 50,
		Plans: []string{"personal", "team"}, DefaultPlan: "personal", Reason: "signed the reseller contract",
		GrantedBy: "operator@example.com", GrantedAt: platformNow}
	g, err := s.PlatformGrant(ctx, p)
	if err != nil || g == nil || !reflect.DeepEqual(*g, want) {
		t.Fatalf("PlatformGrant = %+v, %v; want %+v", g, err, want)
	}

	// A revoke, then a re-grant: active again, the revoke fields cleared,
	// and the generation the revoke moved to (Put never changes it).
	if _, err := s.RevokePlatformGrant(ctx, p, "operator@example.com", "contract ended", platformNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	later := platformNow.Add(2 * time.Hour)
	if err := s.PutPlatformGrant(ctx, PlatformGrant{AccountID: p, MaxCustomers: 5, Reason: "renewed",
		GrantedBy: "other@example.com"}, later); err != nil {
		t.Fatal(err)
	}
	want = PlatformGrant{AccountID: p, State: PlatformGrantActive, Generation: 2, MaxCustomers: 5,
		Reason: "renewed", GrantedBy: "other@example.com", GrantedAt: later}
	g, err = s.PlatformGrant(ctx, p)
	if err != nil || g == nil || !reflect.DeepEqual(*g, want) {
		t.Fatalf("PlatformGrant after re-grant = %+v, %v; want %+v", g, err, want)
	}
	// A second Put on an active grant keeps the generation too.
	if err := s.PutPlatformGrant(ctx, PlatformGrant{AccountID: p, MaxCustomers: 6, Reason: "more",
		GrantedBy: "other@example.com"}, later); err != nil {
		t.Fatal(err)
	}
	if g, err := s.PlatformGrant(ctx, p); err != nil || g.Generation != 2 || g.MaxCustomers != 6 {
		t.Fatalf("PlatformGrant after a second Put = %+v, %v; want generation 2, max 6", g, err)
	}
}

// insertToken writes a cli_tokens row with the columns the revoke sweep reads.
func insertToken(t *testing.T, s *Store, hash, kind, role string, accountID, platformID int64, expires time.Time) {
	t.Helper()
	var exp int64
	if !expires.IsZero() {
		exp = expires.Unix()
	}
	if _, err := s.db.ExecContext(context.Background(), `INSERT INTO cli_tokens
 (token_hash, address, created_at, expires_at, kind, account_id, role, name, platform_account_id, platform_generation)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1)`, hash, "svc@example.com", platformNow.Unix(), exp, kind, accountID, role,
		hash, platformID); err != nil {
		t.Fatal(err)
	}
}

func tokenRevokedAt(t *testing.T, s *Store, hash string) int64 {
	t.Helper()
	var at int64
	if err := s.db.QueryRowContext(context.Background(), `SELECT revoked_at FROM cli_tokens WHERE token_hash = ?`,
		hash).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func TestRevokePlatformGrantEndsItsGeneration(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	q := newPlatform(t, s, "bcf")
	grantPlatform(t, s, p)
	grantPlatform(t, s, q)
	cust := testAccountID()
	revokeAt := platformNow.Add(time.Hour)
	insertToken(t, s, "per-customer-1", "platform", "publish", cust, p, revokeAt.Add(time.Hour))
	insertToken(t, s, "per-customer-2", "platform", "deploy", cust, p, revokeAt.Add(time.Minute))
	insertToken(t, s, "platform-cred", cliKindService, "platform", p, 0, time.Time{})
	insertToken(t, s, "publish-cred", cliKindService, "publish", p, 0, time.Time{})
	insertToken(t, s, "other-platform", "platform", "publish", cust, q, revokeAt.Add(time.Hour))
	insertToken(t, s, "expired", "platform", "publish", cust, p, revokeAt.Add(-time.Minute))

	if sqid, ok := s.PlatformGenerationLive(ctx, s.db, p, 1); !ok || sqid != "bcd" {
		t.Fatalf("PlatformGenerationLive(P, 1) before revoke = %q, %v; want bcd, true", sqid, ok)
	}
	n, err := s.RevokePlatformGrant(ctx, p, "operator@example.com", "contract ended", revokeAt)
	if err != nil || n != 3 {
		t.Fatalf("RevokePlatformGrant = %d, %v; want 3 (the expired row is not counted)", n, err)
	}
	g, err := s.PlatformGrant(ctx, p)
	if err != nil || g.State != PlatformGrantRevoked || g.Generation != 2 || g.RevokedBy != "operator@example.com" ||
		g.RevokeReason != "contract ended" || !g.RevokedAt.Equal(revokeAt) {
		t.Fatalf("grant after revoke = %+v, %v", g, err)
	}
	for _, h := range []string{"per-customer-1", "per-customer-2", "platform-cred", "expired"} {
		if tokenRevokedAt(t, s, h) != revokeAt.Unix() {
			t.Errorf("%s not revoked by the sweep", h)
		}
	}
	for _, h := range []string{"publish-cred", "other-platform"} {
		if tokenRevokedAt(t, s, h) != 0 {
			t.Errorf("%s revoked; the sweep must not reach it", h)
		}
	}
	if _, ok := s.PlatformGenerationLive(ctx, s.db, p, 1); ok {
		t.Fatal("generation 1 still live after the revoke")
	}
	if _, ok := s.PlatformGenerationLive(ctx, s.db, p, 2); ok {
		t.Fatal("generation 2 live while the grant is revoked")
	}
	if _, ok := s.PlatformGenerationLive(ctx, s.db, q, 1); !ok {
		t.Fatal("the other platform's generation ended with this one")
	}
	// Revoking again finds no active grant, and nothing has one at all.
	if _, err := s.RevokePlatformGrant(ctx, p, "operator@example.com", "again", revokeAt); !errors.Is(err, ErrNotPlatform) {
		t.Fatalf("second revoke = %v, want ErrNotPlatform", err)
	}
	if _, err := s.RevokePlatformGrant(ctx, cust, "operator@example.com", "none", revokeAt); !errors.Is(err, ErrNotPlatform) {
		t.Fatalf("revoke with no grant = %v, want ErrNotPlatform", err)
	}

	grantPlatform(t, s, p)
	if sqid, ok := s.PlatformGenerationLive(ctx, s.db, p, 2); !ok || sqid != "bcd" {
		t.Fatalf("PlatformGenerationLive(P, 2) after re-grant = %q, %v; want bcd, true", sqid, ok)
	}
	if _, ok := s.PlatformGenerationLive(ctx, s.db, p, 1); ok {
		t.Fatal("generation 1 live again after the re-grant")
	}
	// The same question inside a transaction.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, ok := s.PlatformGenerationLive(ctx, tx, p, 2); !ok {
		t.Fatal("PlatformGenerationLive on a transaction disagrees with the pool")
	}
}

func TestPlatformGenerationLiveRefusesADeletedPlatform(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	grantPlatform(t, s, p)
	if err := s.DeleteAccount(p, platformNow); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.PlatformGenerationLive(ctx, s.db, p, 1); ok {
		t.Fatal("a deleted platform's generation is live")
	}
}

func TestPendingMintsCountAndHoldTheirRef(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	newPlatform(t, s, "bcd")
	reserveMint(t, s, "bcd", "aa11", "4812")
	if n := linkedCount(t, s, "bcd"); n != 1 {
		t.Fatalf("count with one pending mint = %d, want 1", n)
	}
	if err := s.ReservePlatformMint(ctx, PendingMint{MintID: "bb22", Platform: "bcd", Ref: "4812", Name: "Again",
		By: "service:bcd/cms", CreatedAt: platformNow}); !errors.Is(err, ErrPlatformRefTaken) {
		t.Fatalf("second reservation of ref 4812 = %v, want ErrPlatformRefTaken", err)
	}
	// Another platform's ref space is its own.
	reserveMint(t, s, "bcf", "cc33", "4812")

	c := customerOf("bcd", "bdf", "4812", "aa11")
	if err := s.CreateLinkedAccount(ctx, c, platformNow); err != nil {
		t.Fatal(err)
	}
	if n := linkedCount(t, s, "bcd"); n != 1 {
		t.Fatalf("count after finishing = %d, want 1", n)
	}
	if m := pendingMints(t, s, "bcd"); len(m) != 0 {
		t.Fatalf("pending mints after finishing = %+v, want none", m)
	}
	// A live customer holds its ref too.
	if err := s.ReservePlatformMint(ctx, PendingMint{MintID: "dd44", Platform: "bcd", Ref: "4812", Name: "Again",
		By: "service:bcd/cms", CreatedAt: platformNow}); !errors.Is(err, ErrPlatformRefTaken) {
		t.Fatalf("reservation of a live customer's ref = %v, want ErrPlatformRefTaken", err)
	}
	// Finishing twice is a no-op.
	before, _ := s.AccountPlan(c.ID)
	if err := s.CreateLinkedAccount(ctx, c, platformNow.Add(time.Hour)); err != nil {
		t.Fatalf("finishing twice = %v, want nil", err)
	}
	after, _ := s.AccountPlan(c.ID)
	if n := linkedCount(t, s, "bcd"); n != 1 || before.Revision != after.Revision || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("finishing twice changed something: count %d, plan %+v -> %+v", n, before, after)
	}
	// Ref-less mints never collide with each other.
	reserveMint(t, s, "bcd", "ee55", "")
	reserveMint(t, s, "bcd", "ff66", "")
	if m := pendingMints(t, s, "bcd"); len(m) != 2 || m[0].MintID != "ee55" || m[1].MintID != "ff66" {
		t.Fatalf("pending mints = %+v, want ee55 then ff66", m)
	}
	if n := linkedCount(t, s, "bcd"); n != 3 {
		t.Fatalf("count = %d, want 3", n)
	}
}

func TestPendingPlatformMintsRoundTrip(t *testing.T) {
	s := openTestStore(t)
	m := PendingMint{MintID: "0123456789abcdef0123456789abcdef", Platform: "bcd", Ref: "4812", Name: "Shop",
		Plan: "personal", PlanReason: "platform bcd", By: "service:bcd/cms", CreatedAt: platformNow}
	if err := s.ReservePlatformMint(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	older := m
	older.MintID, older.Ref, older.CreatedAt = "ffff", "", platformNow.Add(-time.Minute)
	if err := s.ReservePlatformMint(context.Background(), older); err != nil {
		t.Fatal(err)
	}
	if got := pendingMints(t, s, "bcd"); !reflect.DeepEqual(got, []PendingMint{older, m}) {
		t.Fatalf("PendingPlatformMints = %+v, want %+v oldest first", got, []PendingMint{older, m})
	}
	if got := pendingMints(t, s, ""); len(got) != 0 {
		t.Fatalf("PendingPlatformMints(\"\") = %+v, want none", got)
	}
}

func TestCreateLinkedAccountFinishesOverAMaterializedRow(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	newPlatform(t, s, "bcd")
	reserveMint(t, s, "bcd", "aa11", "4812")
	c := customerOf("bcd", "bdf", "4812", "aa11")
	if added, err := s.EnsureLinkedAccount(c.ID, c.Sqid, c.Name, "bcd", "4812", "aa11", platformNow); err != nil || !added {
		t.Fatalf("EnsureLinkedAccount = %v, %v", added, err)
	}
	if _, err := s.EnsureDefaultPlans("free", platformNow); err != nil {
		t.Fatal(err)
	}
	if row, err := s.AccountPlan(c.ID); err != nil || row == nil || row.Source != PlanSourceDefault {
		t.Fatalf("materialized plan row = %+v, %v; want the default row", row, err)
	}
	if err := s.CreateLinkedAccount(ctx, c, platformNow); err != nil {
		t.Fatal(err)
	}
	row, err := s.AccountPlan(c.ID)
	if err != nil || row == nil || row.Source != PlanSourcePlatform || row.Plan != "personal" {
		t.Fatalf("plan row after finishing = %+v, %v; want platform personal", row, err)
	}
	if m := pendingMints(t, s, "bcd"); len(m) != 0 {
		t.Fatalf("pending mints = %+v, want none", m)
	}
	if list, err := s.LinkedCustomers(ctx, "bcd"); err != nil || len(list) != 1 || list[0].ID != c.ID {
		t.Fatalf("LinkedCustomers = %+v, %v; want only %d", list, err, c.ID)
	}

	// A plan the platform did not set (an operator's) is never replaced.
	reserveMint(t, s, "bcd", "bb22", "4813")
	d := customerOf("bcd", "bdg", "4813", "bb22")
	if _, err := s.EnsureLinkedAccount(d.ID, d.Sqid, d.Name, "bcd", "4813", "bb22", platformNow); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetAccountPlan(d.ID, "team", nil, PlanSourceOperator, nil, "deal", "operator@example.com", platformNow); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateLinkedAccount(ctx, d, platformNow); err != nil {
		t.Fatal(err)
	}
	if row, err := s.AccountPlan(d.ID); err != nil || row.Source != PlanSourceOperator || row.Plan != "team" {
		t.Fatalf("operator plan after finishing = %+v, %v; want it kept", row, err)
	}

	// An id that belongs to another account is refused, and the promise kept.
	reserveMint(t, s, "bcd", "cc33", "4814")
	clash := customerOf("bcd", "bdh", "4814", "cc33")
	clash.ID = d.ID
	if err := s.CreateLinkedAccount(ctx, clash, platformNow); err == nil {
		t.Fatal("CreateLinkedAccount over another account's id succeeded")
	}
	if m := pendingMints(t, s, "bcd"); len(m) != 1 || m[0].MintID != "cc33" {
		t.Fatalf("pending mints after a refused finish = %+v, want cc33 kept", m)
	}
}

func TestLinkedCustomerCountSkipsAMaterializedPendingMint(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	newPlatform(t, s, "bcd")
	reserveMint(t, s, "bcd", "aa11", "4812")
	if n := linkedCount(t, s, "bcd"); n != 1 {
		t.Fatalf("count = %d, want 1", n)
	}
	c := customerOf("bcd", "bdf", "4812", "aa11")
	if _, err := s.EnsureLinkedAccount(c.ID, c.Sqid, c.Name, "bcd", "4812", "aa11", platformNow); err != nil {
		t.Fatal(err)
	}
	if n := linkedCount(t, s, "bcd"); n != 1 {
		t.Fatalf("count after the restart birth = %d, want 1", n)
	}
	if err := s.CreateLinkedAccount(ctx, c, platformNow); err != nil {
		t.Fatal(err)
	}
	if n, m := linkedCount(t, s, "bcd"), pendingMints(t, s, "bcd"); n != 1 || len(m) != 0 {
		t.Fatalf("after finishing: count %d, pending %+v; want 1, none", n, m)
	}

	// A ref-less mint materialized the same way also counts once.
	reserveMint(t, s, "bcd", "bb22", "")
	d := customerOf("bcd", "bdg", "", "bb22")
	if _, err := s.EnsureLinkedAccount(d.ID, d.Sqid, d.Name, "bcd", "", "bb22", platformNow); err != nil {
		t.Fatal(err)
	}
	if n := linkedCount(t, s, "bcd"); n != 2 {
		t.Fatalf("count with a materialized ref-less mint = %d, want 2", n)
	}
}

func TestCreateLinkedAccountHasNoMembersAndAPlatformPlan(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	newPlatform(t, s, "bcd")
	// The launch sponsorship rule is recorded, and every account below is
	// created before its cutoff: an ordinary insert would be sponsored.
	if _, err := SettleLaunchSponsorship(s, sponsorCatalog(t, sponsorCutoffAt), planNow); err != nil {
		t.Fatal(err)
	}
	reserveMint(t, s, "bcd", "aa11", "4812")
	c := customerOf("bcd", "bdf", "4812", "aa11")
	if err := s.CreateLinkedAccount(ctx, c, platformNow); err != nil {
		t.Fatal(err)
	}
	if m, err := s.Members(c.ID); err != nil || len(m) != 0 {
		t.Fatalf("Members = %+v, %v; want none", m, err)
	}
	if p, ref, err := s.AccountPlatform(ctx, c.ID); err != nil || p != "bcd" || ref != "4812" {
		t.Fatalf("AccountPlatform = %q, %q, %v; want bcd, 4812", p, ref, err)
	}
	row, err := s.AccountPlan(c.ID)
	if err != nil || row == nil || row.Source != PlanSourcePlatform || row.Plan != "personal" ||
		row.UpdatedBy != "service:bcd/cms" || row.Reason != "platform bcd" || row.Sponsored != nil {
		t.Fatalf("AccountPlan = %+v, %v", row, err)
	}
	// With no plan, no row at all: the launch rule wrote nothing either.
	reserveMint(t, s, "bcd", "bb22", "4813")
	d := customerOf("bcd", "bdg", "4813", "bb22")
	d.Plan, d.PlanReason = "", ""
	if err := s.CreateLinkedAccount(ctx, d, platformNow); err != nil {
		t.Fatal(err)
	}
	if row, err := s.AccountPlan(d.ID); err != nil || row != nil {
		t.Fatalf("AccountPlan with no plan = %+v, %v; want nil", row, err)
	}
	// Nor does a materialized birth get sponsored.
	e := testAccountID()
	if _, err := s.EnsureLinkedAccount(e, "bdh", "Born", "bcd", "4814", "cc33", platformNow); err != nil {
		t.Fatal(err)
	}
	if row, err := s.AccountPlan(e); err != nil || row != nil {
		t.Fatalf("AccountPlan of a materialized customer = %+v, %v; want nil", row, err)
	}
	// An unlinked account still is.
	if _, err := s.EnsureAccount(testAccountID(), "bdj", "Ordinary", platformNow); err != nil {
		t.Fatal(err)
	}
	if a, err := s.AccountBySqid("bdj"); err != nil || a == nil {
		t.Fatal(a, err)
	} else if row, err := s.AccountPlan(a.ID); err != nil || row == nil || row.Source != PlanSourceSponsored {
		t.Fatalf("an unlinked birth's plan = %+v, %v; want sponsored", row, err)
	}
	// An unlinked account reads as unlinked; an unknown one too.
	if p, ref, err := s.AccountPlatform(ctx, OpsAccountID); err != nil || p != "" || ref != "" {
		t.Fatalf("AccountPlatform(ops) = %q, %q, %v", p, ref, err)
	}
	if p, ref, err := s.AccountPlatform(ctx, 999_999); err != nil || p != "" || ref != "" {
		t.Fatalf("AccountPlatform(unknown) = %q, %q, %v", p, ref, err)
	}
}

func TestLinkedCustomerRefIsUniquePerPlatform(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	newPlatform(t, s, "bcd")
	newPlatform(t, s, "bcf")
	first := customerOf("bcd", "bdf", "4812", "")
	if err := s.CreateLinkedAccount(ctx, first, platformNow); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateLinkedAccount(ctx, customerOf("bcd", "bdg", "4812", ""), platformNow); !errors.Is(err, ErrPlatformRefTaken) {
		t.Fatalf("a second customer with ref 4812 on bcd = %v, want ErrPlatformRefTaken", err)
	}
	if err := s.CreateLinkedAccount(ctx, customerOf("bcf", "bdh", "4812", ""), platformNow); err != nil {
		t.Fatalf("ref 4812 on another platform: %v", err)
	}
	if err := s.DeleteAccount(first.ID, platformNow); err != nil {
		t.Fatal(err)
	}
	again := customerOf("bcd", "bdj", "4812", "")
	if err := s.CreateLinkedAccount(ctx, again, platformNow); err != nil {
		t.Fatalf("ref 4812 after its customer was deleted: %v", err)
	}
	if c, err := s.LinkedCustomerByRef(ctx, "bcd", "4812"); err != nil || c == nil || c.ID != again.ID {
		t.Fatalf("LinkedCustomerByRef = %+v, %v; want %d", c, err, again.ID)
	}
	if c, err := s.LinkedCustomerByRef(ctx, "bcd", ""); err != nil || c != nil {
		t.Fatalf("LinkedCustomerByRef(\"\") = %+v, %v; want nil", c, err)
	}
}

func TestLinkedCustomersListsOnlyThisPlatformsLiveAccounts(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	newPlatform(t, s, "bcd")
	newPlatform(t, s, "bcf")
	a := customerOf("bcd", "bdf", "4812", "")
	b := customerOf("bcd", "bdg", "", "")
	gone := customerOf("bcd", "bdh", "4813", "")
	other := customerOf("bcf", "bdj", "4812", "")
	for _, c := range []NewLinkedAccount{a, b, gone, other} {
		if err := s.CreateLinkedAccount(ctx, c, platformNow); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteAccount(gone.ID, platformNow); err != nil {
		t.Fatal(err)
	}
	// b is claimed: it has an owner.
	if err := s.AddMember(b.ID, "claimer@example.com", RoleOwner, platformNow); err != nil {
		t.Fatal(err)
	}
	list, err := s.LinkedCustomers(ctx, "bcd")
	if err != nil {
		t.Fatal(err)
	}
	want := []LinkedCustomer{
		{ID: a.ID, Sqid: "bdf", Name: a.Name, Ref: "4812", CreatedAt: platformNow},
		{ID: b.ID, Sqid: "bdg", Name: b.Name, CreatedAt: platformNow, Owners: 1},
	}
	if !reflect.DeepEqual(list, want) {
		t.Fatalf("LinkedCustomers = %+v, want %+v", list, want)
	}
	if n := linkedCount(t, s, "bcd"); n != 2 {
		t.Fatalf("LinkedCustomerCount = %d, want 2", n)
	}
	if c, err := s.LinkedCustomer(ctx, "bcd", "bdg"); err != nil || c == nil || !reflect.DeepEqual(*c, want[1]) {
		t.Fatalf("LinkedCustomer(bcd, bdg) = %+v, %v", c, err)
	}
	for _, q := range [][2]string{{"bcf", "bdf"}, {"bcd", "bdj"}, {"bcd", "bdh"}, {"bcd", "bcd"}, {"", "bcd"}} {
		if c, err := s.LinkedCustomer(ctx, q[0], q[1]); err != nil || c != nil {
			t.Errorf("LinkedCustomer(%s, %s) = %+v, %v; want nil", q[0], q[1], c, err)
		}
	}
	// "" names no platform: it must not list every unlinked account.
	if list, err := s.LinkedCustomers(ctx, ""); err != nil || len(list) != 0 {
		t.Fatalf("LinkedCustomers(\"\") = %+v, %v; want none", list, err)
	}
	if n := linkedCount(t, s, ""); n != 0 {
		t.Fatalf("LinkedCustomerCount(\"\") = %d, want 0", n)
	}
}

func TestEnsureLinkedAccountDropsAConflictingRef(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	first, second := testAccountID(), testAccountID()
	if added, err := s.EnsureLinkedAccount(first, "bdf", "One", "bcd", "4812", "aa11", platformNow); err != nil || !added {
		t.Fatalf("first birth = %v, %v", added, err)
	}
	if added, err := s.EnsureLinkedAccount(second, "bdg", "Two", "bcd", "4812", "bb22", platformNow); err != nil || !added {
		t.Fatalf("second birth = %v, %v; want added", added, err)
	}
	if p, ref, err := s.AccountPlatform(ctx, second); err != nil || p != "bcd" || ref != "" {
		t.Fatalf("second birth's link = %q, %q, %v; want bcd and no ref", p, ref, err)
	}
	if p, ref, err := s.AccountPlatform(ctx, first); err != nil || p != "bcd" || ref != "4812" {
		t.Fatalf("first birth's link = %q, %q, %v; want bcd, 4812", p, ref, err)
	}
	// A repeat is not a birth.
	if added, err := s.EnsureLinkedAccount(second, "bdg", "Two", "bcd", "4812", "bb22", platformNow); err != nil || added {
		t.Fatalf("repeat = %v, %v; want not added", added, err)
	}
}

func TestDeleteAccountRefusesAPlatformWithCustomers(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	c := customerOf("bcd", "bdf", "4812", "")
	if err := s.CreateLinkedAccount(ctx, c, platformNow); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAccount(p, platformNow); !errors.Is(err, ErrPlatformHasCustomers) {
		t.Fatalf("delete with a live customer = %v, want ErrPlatformHasCustomers", err)
	}
	if err := s.DeleteAccount(c.ID, platformNow); err != nil {
		t.Fatal(err)
	}
	reserveMint(t, s, "bcd", "aa11", "")
	if err := s.DeleteAccount(p, platformNow); !errors.Is(err, ErrPlatformHasCustomers) {
		t.Fatalf("delete with a pending mint alone = %v, want ErrPlatformHasCustomers", err)
	}
	if a, err := s.AccountByID(p); err != nil || a == nil {
		t.Fatalf("the refused platform = %+v, %v; want it live", a, err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM platform_pending_mints WHERE mint_id = 'aa11'`); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAccount(p, platformNow); err != nil {
		t.Fatalf("delete with nothing left = %v", err)
	}
}

func TestRenameAccount(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	if err := s.RenameAccount(ctx, p, "Shop platform"); err != nil {
		t.Fatal(err)
	}
	if a, err := s.AccountByID(p); err != nil || a.Name != "Shop platform" {
		t.Fatalf("after rename = %+v, %v", a, err)
	}
	if err := s.DeleteAccount(p, platformNow); err != nil {
		t.Fatal(err)
	}
	if err := s.RenameAccount(ctx, p, "Gone"); !errors.Is(err, ErrAccountGone) {
		t.Fatalf("rename of a deleted account = %v, want ErrAccountGone", err)
	}
}

func TestMigrateIsIdempotentWithPlatformTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p := newPlatform(t, s, "bcd")
	grantPlatform(t, s, p)
	reserveMint(t, s, "bcd", "aa11", "4812")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	if g, err := s.PlatformGrant(context.Background(), p); err != nil || g == nil || g.State != PlatformGrantActive {
		t.Fatalf("grant after reopen = %+v, %v", g, err)
	}
	if n := linkedCount(t, s, "bcd"); n != 1 {
		t.Fatalf("count after reopen = %d, want 1", n)
	}
}

// The new tables are classified for the host-claim SQL gate, and the
// customer writes pass it.
func TestPlatformTablesUnderTheGate(t *testing.T) {
	s := openGatedStore(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	grantPlatform(t, s, p)
	reserveMint(t, s, "bcd", "aa11", "4812")
	if err := s.CreateLinkedAccount(ctx, customerOf("bcd", "bdf", "4812", "aa11"), platformNow); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevokePlatformGrant(ctx, p, "operator@example.com", "ended", platformNow); err != nil {
		t.Fatal(err)
	}
}

// A per-customer Deploy credential is bound to an app, so under the armed
// gate its row is app-scoped. The revoke still ends the grant, moves the
// generation and marks that row revoked: a refused sweep must never roll
// the generation back and leave the grant active.
func TestRevokePlatformGrantUnderTheGateWithAnAppBoundCredential(t *testing.T) {
	s := openGatedStore(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	grantPlatform(t, s, p)
	cust := testAccountID()
	scope := claimSQLScope{AccountID: cust, App: "web", Mode: claimModeEffect}
	if err := s.withClaimSQL(ctx, []claimSQLScope{scope}, allowAllClaimSQL, func(v *Store) error {
		_, err := v.db.ExecContext(ctx, `INSERT INTO cli_tokens
 (token_hash, address, created_at, expires_at, kind, account_id, app, role, rungs, name, platform_account_id, platform_generation)
 VALUES ('deploy-web', 'svc@example.com', ?, ?, 'platform', ?, 'web', 'deploy', 'prod', 'deploy-web', ?, 1),
        ('service-web', 'svc@example.com', ?, 0, 'service', ?, 'web', 'deploy', 'prod', 'service-web', 0, 0)`,
			platformNow.Unix(), platformNow.Add(2*time.Hour).Unix(), cust, p, platformNow.Unix(), cust)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// The allowance is the platform rows' alone: an ordinary app-bound
	// service credential still needs a permit to be revoked.
	if _, err := s.db.ExecContext(ctx, `UPDATE cli_tokens SET revoked_at = 5 WHERE token_hash = 'service-web'`); err == nil {
		t.Fatal("an unpermitted revoke of an app-bound service credential passed the gate")
	}
	// The gate is armed: an ordinary write to that row is still refused.
	if _, err := s.db.ExecContext(ctx, `UPDATE cli_tokens SET name = 'renamed' WHERE token_hash = 'deploy-web'`); err == nil {
		t.Fatal("an unpermitted rename of an app-bound credential passed the gate")
	}
	revokeAt := platformNow.Add(time.Hour)
	n, err := s.RevokePlatformGrant(ctx, p, "operator@example.com", "ended", revokeAt)
	if err != nil || n != 1 {
		t.Fatalf("RevokePlatformGrant under the gate = %d, %v; want 1, nil", n, err)
	}
	g, err := s.PlatformGrant(ctx, p)
	if err != nil || g.State != PlatformGrantRevoked || g.Generation != 2 {
		t.Fatalf("grant after the gated revoke = %+v, %v; want revoked at generation 2", g, err)
	}
	if at := tokenRevokedAt(t, s, "deploy-web"); at != revokeAt.Unix() {
		t.Fatalf("app-bound credential revoked_at = %d, want %d", at, revokeAt.Unix())
	}
	// Revoked once is revoked for good: lowering it is not a revoke.
	if _, err := s.db.ExecContext(ctx, `UPDATE cli_tokens SET revoked_at = 0 WHERE token_hash = 'deploy-web'`); err == nil {
		t.Fatal("un-revoking an app-bound credential passed the gate")
	}
}

// A customer materialized from a pending mint and deleted before the mint
// was finished takes the mint with it: the capacity and the ref come back,
// a retried finish does not bring the account back, and the platform can be
// deleted.
func TestDeletingAMaterializedCustomerRetiresItsPendingMint(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	p := newPlatform(t, s, "bcd")
	reserveMint(t, s, "bcd", "aa11", "4812")
	c := customerOf("bcd", "bdf", "4812", "aa11")
	if _, err := s.EnsureLinkedAccount(c.ID, c.Sqid, c.Name, "bcd", "4812", "aa11", platformNow); err != nil {
		t.Fatal(err)
	}
	// Another platform's pending mint is not this customer's.
	reserveMint(t, s, "bcf", "bb22", "")
	if err := s.DeleteAccount(c.ID, platformNow); err != nil {
		t.Fatal(err)
	}
	if n, m := linkedCount(t, s, "bcd"), pendingMints(t, s, "bcd"); n != 0 || len(m) != 0 {
		t.Fatalf("after the delete: count %d, pending %+v; want 0, none", n, m)
	}
	if m := pendingMints(t, s, "bcf"); len(m) != 1 {
		t.Fatalf("the other platform's pending mints = %+v, want its one kept", m)
	}
	// The retried finish ends there: the account stays deleted.
	if err := s.CreateLinkedAccount(ctx, c, platformNow); !errors.Is(err, ErrAccountGone) {
		t.Fatalf("retried finish of a deleted customer = %v, want ErrAccountGone", err)
	}
	if a, err := s.AccountByID(c.ID); err != nil || a != nil {
		t.Fatalf("the deleted customer after the retry = %+v, %v; want still deleted", a, err)
	}
	if n := linkedCount(t, s, "bcd"); n != 0 {
		t.Fatalf("count after the retry = %d, want 0", n)
	}
	// The ref is free: a new customer takes it.
	reserveMint(t, s, "bcd", "cc33", "4812")
	d := customerOf("bcd", "bdg", "4812", "cc33")
	if err := s.CreateLinkedAccount(ctx, d, platformNow); err != nil {
		t.Fatalf("a new customer with the freed ref: %v", err)
	}
	if err := s.DeleteAccount(d.ID, platformNow); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAccount(p, platformNow); err != nil {
		t.Fatalf("deleting the platform afterwards = %v, want nil", err)
	}
}

// A finish whose pending mint a delete already retired, with the mint
// still recorded (an interrupted older path), drops the mint too.
func TestFinishingOverATombstoneDropsTheMint(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	// insertPending writes a promise as raw SQL: ReservePlatformMint refuses a
	// mint id a row already carries, and DeleteAccount retires the promise of
	// the row it deletes, so only a promise that outlived both reaches here.
	insertPending := func(mintID, ref string) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `INSERT INTO platform_pending_mints (mint_id, platform, ref, name, by, created_at)
 VALUES (?, 'bcd', ?, 'Customer', 'service:bcd/cms', ?)`, mintID, ref, platformNow.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	// This mint's own account, materialized and then deleted: the finish
	// drops the promise and the account stays deleted.
	c := customerOf("bcd", "bdf", "4812", "aa11")
	if _, err := s.EnsureLinkedAccount(c.ID, c.Sqid, c.Name, "bcd", "4812", "aa11", platformNow); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAccount(c.ID, platformNow); err != nil {
		t.Fatal(err)
	}
	insertPending("aa11", "4812")
	if err := s.CreateLinkedAccount(ctx, c, platformNow); !errors.Is(err, ErrAccountGone) {
		t.Fatalf("finish over a tombstone = %v, want ErrAccountGone", err)
	}
	if m := pendingMints(t, s, "bcd"); len(m) != 0 {
		t.Fatalf("pending mints = %+v, want the finished one gone", m)
	}

	// Another mint's tombstone at the id is not this mint's account: refused,
	// and the promise kept (mint identity, Task 8 fix round 1).
	d := customerOf("bcd", "bdg", "4813", "bb22")
	if _, err := s.EnsureLinkedAccount(d.ID, d.Sqid, d.Name, "bcd", "4813", "cc33", platformNow); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAccount(d.ID, platformNow); err != nil {
		t.Fatal(err)
	}
	insertPending("bb22", "4813")
	if err := s.CreateLinkedAccount(ctx, d, platformNow); !errors.Is(err, errLinkedIDTaken) {
		t.Fatalf("finish over another mint's tombstone = %v, want errLinkedIDTaken", err)
	}
	if m := pendingMints(t, s, "bcd"); len(m) != 1 || m[0].MintID != "bb22" {
		t.Fatalf("pending mints = %+v, want bb22 kept", m)
	}
}

func TestReservePlatformMintRefusesADuplicate(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	reserveMint(t, s, "bcd", "aa11", "4812")
	// A ref that only the unique index catches (the live-account check sees
	// no account) is still ErrPlatformRefTaken.
	if err := s.ReservePlatformMint(ctx, PendingMint{MintID: "bb22", Platform: "bcd", Ref: "4812", Name: "Again",
		By: "service:bcd/cms", CreatedAt: platformNow}); !errors.Is(err, ErrPlatformRefTaken) {
		t.Fatalf("a pending ref twice = %v, want ErrPlatformRefTaken", err)
	}
	// A mint id is one promise: reserving it again, with any ref, is
	// errPlatformMintUsed, and the first reservation is unchanged.
	for _, ref := range []string{"4812", "4813", ""} {
		if err := s.ReservePlatformMint(ctx, PendingMint{MintID: "aa11", Platform: "bcd", Ref: ref, Name: "Again",
			By: "service:bcd/cms", CreatedAt: platformNow}); !errors.Is(err, errPlatformMintUsed) {
			t.Fatalf("mint id aa11 again with ref %q = %v, want errPlatformMintUsed", ref, err)
		}
	}
	// So is an id a finished customer already carries.
	c := customerOf("bcd", "bdf", "4812", "aa11")
	if err := s.CreateLinkedAccount(ctx, c, platformNow); err != nil {
		t.Fatal(err)
	}
	if err := s.ReservePlatformMint(ctx, PendingMint{MintID: "aa11", Platform: "bcd", Ref: "4999", Name: "Again",
		By: "service:bcd/cms", CreatedAt: platformNow}); !errors.Is(err, errPlatformMintUsed) {
		t.Fatalf("a finished mint id again = %v, want errPlatformMintUsed", err)
	}
	if m := pendingMints(t, s, "bcd"); len(m) != 0 {
		t.Fatalf("pending mints = %+v, want none", m)
	}
}

// TestPendingMintConstraintReadsTheResultCode: the insert's constraint
// failures are told apart by SQLite's extended result code, not the
// message. The mint id path is reachable only in a race past the
// transaction's own check, so it is driven here with the raw insert.
func TestPendingMintConstraintReadsTheResultCode(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	reserveMint(t, s, "bcd", "aa11", "4812")
	insert := func(mintID, ref string) error {
		_, err := s.db.ExecContext(ctx, `INSERT INTO platform_pending_mints (mint_id, platform, ref, name, by, created_at)
 VALUES (?, 'bcd', ?, 'x', 'service:bcd/cms', 1)`, mintID, ref)
		return err
	}
	if err := pendingMintConstraint(insert("aa11", "4999")); !errors.Is(err, errPlatformMintUsed) {
		t.Errorf("a mint id twice = %v, want errPlatformMintUsed", err)
	}
	if err := pendingMintConstraint(insert("bb22", "4812")); !errors.Is(err, ErrPlatformRefTaken) {
		t.Errorf("a pending ref twice = %v, want ErrPlatformRefTaken", err)
	}
	other := errors.New("disk full")
	if err := pendingMintConstraint(other); err != other {
		t.Errorf("a non-SQLite error = %v, want it as it was", err)
	}
	// A constraint that is neither (name is NOT NULL) passes through.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO platform_pending_mints (mint_id, platform, ref, by, created_at)
 VALUES ('dd44', 'bcd', '4814', 'service:bcd/cms', 1)`); err == nil || pendingMintConstraint(err) != err {
		t.Errorf("a NOT NULL failure = %v, want it as it was", err)
	}
}

func TestPutPlatformGrantRefusesADeadAccount(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	if err := s.PutPlatformGrant(ctx, PlatformGrant{AccountID: 999_999, MaxCustomers: 1, Reason: "r",
		GrantedBy: "operator@example.com"}, platformNow); !errors.Is(err, ErrAccountGone) {
		t.Fatalf("grant to an unknown account = %v, want ErrAccountGone", err)
	}
	p := newPlatform(t, s, "bcd")
	if err := s.DeleteAccount(p, platformNow); err != nil {
		t.Fatal(err)
	}
	if err := s.PutPlatformGrant(ctx, PlatformGrant{AccountID: p, MaxCustomers: 1, Reason: "r",
		GrantedBy: "operator@example.com"}, platformNow); !errors.Is(err, ErrAccountGone) {
		t.Fatalf("grant to a deleted account = %v, want ErrAccountGone", err)
	}
	if g, err := s.PlatformGrant(ctx, p); err != nil || g != nil {
		t.Fatalf("grant row after the refusals = %+v, %v; want none", g, err)
	}
}

// The revoke allowance names real, non-scope columns, or the gate does not arm.
func TestClaimSQLCensusChecksTheRevokeAllowance(t *testing.T) {
	s := openGatedStore(t)
	for _, bad := range []claimSQLTable{
		{RevokeFree: "revoked_at"},
		{RevokeScope: "platform_account_id"},
		{RevokeFree: "revoked_at", RevokeScope: "no_such_column"},
		{RevokeFree: "revoked_at", RevokeScope: "account_id"},
		{RevokeFree: "app", RevokeScope: "platform_account_id"},
	} {
		tables := maps.Clone(claimSQLTables)
		spec := tables["cli_tokens"]
		spec.RevokeFree, spec.RevokeScope = bad.RevokeFree, bad.RevokeScope
		tables["cli_tokens"] = spec
		if _, err := claimSQLCensus(s.bootDB(), tables); !errors.Is(err, ErrClaimSQLCensus) {
			t.Errorf("census with RevokeFree %q, RevokeScope %q = %v, want ErrClaimSQLCensus", bad.RevokeFree, bad.RevokeScope, err)
		}
	}
}
