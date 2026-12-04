package domains_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/identity"
	"github.com/carlosframework/platform/internal/release"
)

// Account ids are SEQUENTIAL, and the sqid length is why: the frozen encoder
// is base-23, so a 40-bit id encodes to nine characters —
// kass.nyfbskdye.oncarlos.com — which nobody can read out, type, or trust.
// Sequential ids give bab, bac, bad…, growing a character every 23x.
func TestNextAccountIDIsTheNextFreeInteger(t *testing.T) {
	ctx := t.Context()
	s := release.NewDirStore(t.TempDir())

	// An empty bucket starts at 2: 0 is not an id and 1 is reserved for the
	// built-in ops account on every deployment.
	got, err := domains.NextAccountID(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if got != 2 {
		t.Errorf("NextAccountID(empty) = %d, want 2", got)
	}
	if len(domains.Sqid(got)) > 3 {
		t.Errorf("Sqid(%d) = %q — sequential ids exist to keep this short", got, domains.Sqid(got))
	}

	for _, id := range []int64{2, 7} {
		writeManifest(t, s, id, domains.Sqid(id))
	}
	if got, err := domains.NextAccountID(ctx, s); err != nil || got != 8 {
		t.Errorf("NextAccountID = %d (%v), want 8 — one past the highest claimed", got, err)
	}
}

// A manifest that disagrees with itself still CONSUMES its id. It is skipped
// for materialization (it is corruption, not an account), but handing its id
// to somebody else would make two objects claim one identity — the one thing
// the whole minting scheme exists to prevent.
func TestNextAccountIDCountsIdsItWouldNotMaterialize(t *testing.T) {
	ctx := t.Context()
	s := release.NewDirStore(t.TempDir())
	if _, err := s.Put(ctx, "accounts/wrong/account.json",
		[]byte(`{"id":9,"sqid":"wrong","name":"Corrupt"}`), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "accounts/junk/account.json", []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	if got, err := domains.NextAccountID(ctx, s); err != nil || got != 10 {
		t.Errorf("NextAccountID = %d (%v), want 10 — a claimed id is claimed", got, err)
	}
}

// Two boxes minting at once must never agree on an id. The listing that picks
// max+1 is not a lock, so the manifest write is CREATE-ONLY: the loser gets a
// CAS conflict, re-lists, and takes the next one. Overwriting would erase an
// account's identity and re-home every domain it owns.
func TestMintAccountLosesTheRaceAndTakesTheNextID(t *testing.T) {
	ctx := t.Context()
	inner := release.NewDirStore(t.TempDir())
	planted := false
	s := &racingStore{Store: inner, beforePut: func(key string) {
		if planted {
			return
		}
		planted = true
		// Another minter got there first, between our List and our Put.
		writeManifest(t, inner, 2, domains.Sqid(2))
	}}

	id, sqid, err := domains.MintAccount(ctx, s, "Kass", "", time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if id != 3 || sqid != domains.Sqid(3) {
		t.Errorf("minted (%d, %q), want the next free id 3 (%q)", id, sqid, domains.Sqid(3))
	}
	// The competitor's manifest is untouched.
	body, _, err := inner.Get(ctx, "accounts/"+domains.Sqid(2)+"/account.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &m); err != nil || m.Name != "Competitor" {
		t.Errorf("the racing minter's manifest was overwritten: %s", body)
	}
	// And ours landed, with the id in the body matching the sqid in the path.
	body, _, err = inner.Get(ctx, "accounts/"+sqid+"/account.json")
	if err != nil {
		t.Fatal(err)
	}
	var mine struct {
		ID   int64  `json:"id"`
		Sqid string `json:"sqid"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &mine); err != nil {
		t.Fatal(err)
	}
	if mine.ID != id || mine.Sqid != sqid || mine.Name != "Kass" {
		t.Errorf("minted manifest = %+v, want id %d sqid %q", mine, id, sqid)
	}
}

// Retries are BOUNDED. A store that conflicts forever is a broken deployment,
// not something to spin on: fail loudly rather than loop.
func TestMintAccountGivesUpLoudly(t *testing.T) {
	ctx := t.Context()
	inner := release.NewDirStore(t.TempDir())
	next := int64(2)
	s := &racingStore{Store: inner, beforePut: func(key string) {
		writeManifest(t, inner, next, domains.Sqid(next))
		next++
	}}
	_, _, err := domains.MintAccount(ctx, s, "Kass", "", time.Now())
	if err == nil {
		t.Fatal("minting against a permanently racing store succeeded")
	}
	if !strings.Contains(err.Error(), "account") {
		t.Errorf("give-up error does not say what failed: %v", err)
	}
}

// FOUND IN PRODUCTION: `carlos accounts create` recorded an owner NOWHERE, so
// the accounts kass and keymail were migrated into were unreachable through the
// console until someone ran `console member -add … -role owner` by hand. The
// operator hit exactly that and could not open either account.
//
// The manifest is where the fix lives, because the bucket is the control plane:
// whoever materializes the account — this box's console, or any other box's —
// reads the same object and lands on the same owner. An account created from
// the CLI and one created from the console now converge on the same end state.
func TestMintAccountRecordsTheOwnerInTheManifest(t *testing.T) {
	ctx := t.Context()
	s := release.NewDirStore(t.TempDir())
	_, sqid, err := domains.MintAccount(ctx, s, "Kass", "  Paul@Keymail.dev ", time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(ctx, domains.AccountManifestKey(sqid))
	if err != nil {
		t.Fatal(err)
	}
	var m domains.AccountManifest
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	// NORMALIZED at the mint, not at the reader: the console's memberships key
	// is literal text with no COLLATE NOCASE, so a manifest carrying
	// "Paul@Keymail.dev" would materialize a membership the real session can
	// never match — an owner who still cannot get in, which is the very failure
	// this field exists to end.
	if m.Owner != "paul@keymail.dev" {
		t.Errorf("manifest owner = %q, want the trimmed, lowercased address", m.Owner)
	}
}

// Absent is legal and means ownerless: every manifest written before this field
// existed has no owner, and they must keep materializing exactly as they did.
func TestMintAccountLeavesTheOwnerOutWhenThereIsNone(t *testing.T) {
	ctx := t.Context()
	s := release.NewDirStore(t.TempDir())
	_, sqid, err := domains.MintAccount(ctx, s, "Ownerless", "", time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(ctx, domains.AccountManifestKey(sqid))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "owner") {
		t.Errorf("manifest carries an owner key for an ownerless account: %s", body)
	}
}

// A manifest owner that keymail could never authenticate is a grant nobody can
// claim — the same reason `console member` refuses a malformed address. Caught
// at the MINT, because the manifest is written once and read forever: a bad
// address here is permanent, and the id it consumed is not reusable.
func TestMintAccountRefusesAnUnusableOwner(t *testing.T) {
	ctx := t.Context()
	// The last two are fold twins of ASCII identities (H4-M11): refused, never
	// lower-cased into kim@ or treated as sam@.
	for _, bad := range []string{"paul", "@keymail.dev", "paul@", "paul @keymail.dev", "\u212aim@keymail.dev", "ſam@keymail.dev"} {
		s := release.NewDirStore(t.TempDir())
		if _, _, err := domains.MintAccount(ctx, s, "Kass", bad, time.Now()); err == nil {
			t.Errorf("MintAccount with owner %q succeeded", bad)
		}
		// And nothing was written: a refused mint must not burn an id or leave
		// an account behind.
		if keys, err := s.List(ctx, "accounts/"); err != nil || len(keys) != 0 {
			t.Errorf("owner %q left %v in the bucket", bad, keys)
		}
	}
}

// One rule, in one place. The console's sign-in form, `console member -add` and
// now `carlos accounts create` must all accept and reject the same strings —
// an address one of them takes and another refuses is a membership somebody
// can create and nobody can use.
func TestAddressNormalizationAndValidity(t *testing.T) {
	if got, ok := identity.Canonical("  Paul@Keymail.dev\n"); !ok || got != "paul@keymail.dev" {
		t.Errorf("identity.Canonical = %q %v", got, ok)
	}
	for _, ok := range []string{"paul@keymail.dev", "a@b"} {
		if !domains.ValidAddress(ok) {
			t.Errorf("ValidAddress(%q) = false", ok)
		}
	}
	for _, bad := range []string{"", "paul", "@keymail.dev", "paul@", "paul@key mail.dev"} {
		if domains.ValidAddress(bad) {
			t.Errorf("ValidAddress(%q) = true", bad)
		}
	}
}

func writeManifest(t *testing.T, s release.Store, id int64, sqid string) {
	t.Helper()
	body := []byte(`{"id":` + itoa(id) + `,"sqid":"` + sqid + `","name":"Competitor",` +
		`"created_at":"2026-08-02T09:00:00Z"}`)
	if _, err := s.Put(context.Background(), "accounts/"+sqid+"/account.json", body, ""); err != nil {
		t.Fatal(err)
	}
}

func itoa(i int64) string {
	b, _ := json.Marshal(i)
	return string(b)
}

// racingStore runs a hook immediately before each Put, so a test can plant the
// object the minter is about to create — the one interleaving that matters and
// the one a sequential allocator has to survive.
type racingStore struct {
	release.Store
	beforePut func(key string)
}

func (r *racingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	r.beforePut(key)
	return r.Store.Put(ctx, key, body, ifMatch)
}

// failingGetStore refuses to read one key.
type failingGetStore struct {
	release.Store
	bad string
}

func (f failingGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.bad {
		return nil, "", errors.New("synthetic read failure")
	}
	return f.Store.Get(ctx, key)
}

// The manifests are read several at a time; the answer is still the highest
// claim over all of them, and one unreadable manifest still fails the mint
// (an id nobody can see must not be handed out).
func TestNextAccountIDReadsEveryManifest(t *testing.T) {
	ctx := t.Context()
	s := release.NewDirStore(t.TempDir())
	for id := int64(2); id <= 60; id++ {
		writeManifest(t, s, id, domains.Sqid(id))
	}
	// A manifest whose body claims more than its key says still counts.
	writeManifest(t, s, 90, domains.Sqid(30)+"x")
	got, err := domains.NextAccountID(ctx, s)
	if err != nil || got != 91 {
		t.Fatalf("NextAccountID = %d (%v), want 91", got, err)
	}
	bad := failingGetStore{Store: s, bad: domains.AccountManifestKey(domains.Sqid(41))}
	if got, err := domains.NextAccountID(ctx, bad); err == nil {
		t.Fatalf("NextAccountID with an unreadable manifest = %d, want an error", got)
	}
}

// The platform link tests below share a bucket shape: the ops account (id 1)
// and a platform account "bcd" (id 49) already have manifests, so the next
// mint is id 50.
const (
	mintA = "0123456789abcdef0123456789abcdef"
	mintB = "fedcba9876543210fedcba9876543210"
)

func linkBucket(t *testing.T) *release.DirStore {
	t.Helper()
	if domains.Sqid(49) != "bcd" {
		t.Fatalf("Sqid(49) = %q, the fixture expects bcd", domains.Sqid(49))
	}
	s := release.NewDirStore(t.TempDir())
	writeManifest(t, s, domains.ReservedAccountID, domains.Sqid(domains.ReservedAccountID))
	writeManifest(t, s, 49, "bcd")
	return s
}

func readManifest(t *testing.T, s release.Store, sqid string) domains.AccountManifest {
	t.Helper()
	body, _, err := s.Get(context.Background(), domains.AccountManifestKey(sqid))
	if err != nil {
		t.Fatal(err)
	}
	var m domains.AccountManifest
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func listAccounts(t *testing.T, s release.Store) []string {
	t.Helper()
	keys, err := s.List(context.Background(), "accounts/")
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// The link lands in the same create-only write that allocates the id, so
// there is never a moment when the customer account exists without it.
func TestMintLinkedAccountWritesTheLinkInTheCreateOnlyWrite(t *testing.T) {
	ctx := t.Context()
	s := linkBucket(t)
	now := time.Unix(1700000000, 0)
	id, sqid, existing, err := domains.MintLinkedAccount(ctx, s, "shop", "bcd", "4812", mintA, now)
	if err != nil {
		t.Fatal(err)
	}
	if existing {
		t.Error("a first mint reported existing")
	}
	if id != 50 || sqid != domains.Sqid(50) {
		t.Errorf("minted (%d, %q), want (50, %q)", id, sqid, domains.Sqid(50))
	}
	m := readManifest(t, s, sqid)
	if m.Platform != "bcd" || m.PlatformRef != "4812" || m.PlatformMint != mintA ||
		m.Owner != "" || m.ID != id || m.Sqid != sqid || m.Name != "shop" ||
		!m.CreatedAt.Equal(now) {
		t.Errorf("manifest = %+v", m)
	}
}

// A retry with the same mint id finds the account the first attempt made
// instead of minting a second one (Astra r1-1).
func TestMintLinkedAccountIsIdempotentOnItsMintID(t *testing.T) {
	ctx := t.Context()
	s := linkBucket(t)
	now := time.Unix(1700000000, 0)
	id, sqid, _, err := domains.MintLinkedAccount(ctx, s, "shop", "bcd", "4812", mintA, now)
	if err != nil {
		t.Fatal(err)
	}
	before := listAccounts(t, s)

	id2, sqid2, existing, err := domains.MintLinkedAccount(ctx, s, "other-name", "bcd", "4812", mintA, now)
	if err != nil {
		t.Fatal(err)
	}
	if !existing || id2 != id || sqid2 != sqid {
		t.Errorf("retry = (%d, %q, existing %v), want (%d, %q, true)", id2, sqid2, existing, id, sqid)
	}
	if after := listAccounts(t, s); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Errorf("retry wrote to the bucket: %v -> %v", before, after)
	}
	if m := readManifest(t, s, sqid); m.Name != "shop" {
		t.Errorf("retry changed the name to %q", m.Name)
	}

	id3, _, existing, err := domains.MintLinkedAccount(ctx, s, "shop", "bcd", "4813", mintB, now)
	if err != nil || existing || id3 != id+1 {
		t.Errorf("different mint id = (%d, existing %v, %v), want (%d, false, nil)", id3, existing, err, id+1)
	}

	// A retired account is not the one a retry is looking for.
	if err := domains.TombstoneAccount(ctx, s, sqid, now); err != nil {
		t.Fatal(err)
	}
	id4, _, existing, err := domains.MintLinkedAccount(ctx, s, "shop", "bcd", "4812", mintA, now)
	if err != nil || existing || id4 != id3+1 {
		t.Errorf("after tombstone = (%d, existing %v, %v), want (%d, false, nil)", id4, existing, err, id3+1)
	}
}

// ambiguousPutStore lands the first Put and then reports it failed: the
// write a caller cannot tell from one that never happened.
type ambiguousPutStore struct {
	release.Store
	failed bool
}

func (a *ambiguousPutStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := a.Store.Put(ctx, key, body, ifMatch)
	if err == nil && !a.failed {
		a.failed = true
		return "", errors.New("synthetic: connection reset after the write")
	}
	return etag, err
}

func TestMintLinkedAccountRetryAfterAFailedPut(t *testing.T) {
	ctx := t.Context()
	inner := linkBucket(t)
	s := &ambiguousPutStore{Store: inner}
	now := time.Unix(1700000000, 0)
	if _, _, _, err := domains.MintLinkedAccount(ctx, s, "shop", "bcd", "4812", mintA, now); err == nil {
		t.Fatal("first mint succeeded through a failing Put")
	}
	id, sqid, existing, err := domains.MintLinkedAccount(ctx, s, "shop", "bcd", "4812", mintA, now)
	if err != nil {
		t.Fatal(err)
	}
	if !existing || id != 50 || sqid != domains.Sqid(50) {
		t.Errorf("retry = (%d, %q, existing %v), want (50, %q, true)", id, sqid, existing, domains.Sqid(50))
	}
	carrying := 0
	for _, key := range listAccounts(t, inner) {
		sq, ok := domains.AccountManifestSqid(key)
		if !ok {
			continue
		}
		if readManifest(t, inner, sq).PlatformMint == mintA {
			carrying++
		}
	}
	if carrying != 1 {
		t.Errorf("%d manifests carry the mint id, want exactly 1", carrying)
	}
}

// free refuses the id the mint is about to write: nothing is written, and
// the refusal comes back as it is. A manifest found by its mint id is
// returned without asking.
func TestMintLinkedAccountIfFreeWritesNothingForAHeldID(t *testing.T) {
	ctx := t.Context()
	s := linkBucket(t)
	before := listAccounts(t, s)
	held := errors.New("held")
	var asked []int64
	_, _, _, err := domains.MintLinkedAccountIfFree(ctx, s, "shop", "bcd", "4812", mintA, time.Unix(1700000000, 0),
		func(id int64) error { asked = append(asked, id); return held })
	if !errors.Is(err, held) || len(asked) != 1 || asked[0] != 50 {
		t.Fatalf("mint over a held id = %v, asked %v; want the refusal for id 50", err, asked)
	}
	if after := listAccounts(t, s); len(after) != len(before) {
		t.Fatalf("a refused mint wrote: %v, was %v", after, before)
	}

	id, _, existing, err := domains.MintLinkedAccountIfFree(ctx, s, "shop", "bcd", "4812", mintA, time.Unix(1700000000, 0), nil)
	if err != nil || existing || id != 50 {
		t.Fatalf("mint = %d %v %v", id, existing, err)
	}
	id2, _, existing, err := domains.MintLinkedAccountIfFree(ctx, s, "shop", "bcd", "4812", mintA, time.Unix(1700000000, 0),
		func(int64) error { return held })
	if err != nil || !existing || id2 != id {
		t.Fatalf("the found manifest = %d %v %v, want %d found without asking", id2, existing, err, id)
	}
}

// A link the console could never honour is refused before anything is
// listed or written: a refused mint burns no id.
func TestMintLinkedAccountRefusesABadLink(t *testing.T) {
	ctx := t.Context()
	cases := []struct{ platform, mint string }{
		{"", mintA},
		{"not a sqid!", mintA},
		{domains.Sqid(domains.ReservedAccountID), mintA},
		{"bcd", ""},
		{"bcd", "0123456789abcdef"},
		{"bcd", mintA + "00"},
		{"bcd", "0123456789ABCDEF0123456789ABCDEF"},
		{"bcd", "0123456789abcdef0123456789abcdeg"},
	}
	for _, c := range cases {
		s := linkBucket(t)
		before := listAccounts(t, s)
		_, _, _, err := domains.MintLinkedAccount(ctx, s, "shop", c.platform, "4812", c.mint, time.Now())
		if !errors.Is(err, domains.ErrBadPlatformLink) {
			t.Errorf("platform %q mint %q: err = %v, want ErrBadPlatformLink", c.platform, c.mint, err)
		}
		if after := listAccounts(t, s); strings.Join(after, ",") != strings.Join(before, ",") {
			t.Errorf("platform %q mint %q wrote: %v -> %v", c.platform, c.mint, before, after)
		}
	}
}

// Wire shapes are additive: an unlinked manifest marshals exactly as it did
// before the link existed, and an old body parses with an empty link.
func TestUnlinkedManifestIsByteIdentical(t *testing.T) {
	t0 := time.Date(2026, 8, 2, 9, 0, 0, 0, time.UTC)
	body, err := json.Marshal(domains.AccountManifest{ID: 2, Sqid: "bab", Name: "a", CreatedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"id":2,"sqid":"bab","name":"a","created_at":"2026-08-02T09:00:00Z","deleted_at":"0001-01-01T00:00:00Z"}`
	if string(body) != want {
		t.Errorf("unlinked manifest = %s, want %s", body, want)
	}
	for _, key := range []string{`"platform"`, `"platform_ref"`, `"platform_mint"`} {
		if strings.Contains(string(body), key) {
			t.Errorf("unlinked manifest carries %s: %s", key, body)
		}
	}
	var m domains.AccountManifest
	if err := json.Unmarshal([]byte(`{"id":2,"sqid":"bab","name":"a","created_at":"2026-08-02T09:00:00Z"}`), &m); err != nil {
		t.Fatal(err)
	}
	if m.Platform != "" || m.PlatformRef != "" || m.PlatformMint != "" {
		t.Errorf("old body parsed with a link: %+v", m)
	}
}

func TestRenameAccountManifestKeepsEveryField(t *testing.T) {
	ctx := t.Context()
	s := linkBucket(t)
	_, sqid, _, err := domains.MintLinkedAccount(ctx, s, "shop", "bcd", "4812", mintA, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	before := readManifest(t, s, sqid)
	if err := domains.RenameAccountManifest(ctx, s, sqid, "shop-2"); err != nil {
		t.Fatal(err)
	}
	after := readManifest(t, s, sqid)
	if after.Name != "shop-2" {
		t.Errorf("name = %q, want shop-2", after.Name)
	}
	after.Name = before.Name
	if after != before {
		t.Errorf("rename changed more than the name:\n before %+v\n after  %+v", before, after)
	}

	err = domains.RenameAccountManifest(ctx, s, domains.Sqid(4000), "x")
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("renaming a missing manifest: err = %v, want one wrapping os.ErrNotExist", err)
	}
}

// A retired customer account still says which platform made it.
func TestTombstoneKeepsThePlatformLink(t *testing.T) {
	ctx := t.Context()
	s := linkBucket(t)
	_, sqid, _, err := domains.MintLinkedAccount(ctx, s, "shop", "bcd", "4812", mintA, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := domains.TombstoneAccount(ctx, s, sqid, time.Unix(1700000100, 0)); err != nil {
		t.Fatal(err)
	}
	m := readManifest(t, s, sqid)
	if !m.Deleted() || m.Owner != "" || m.Platform != "bcd" || m.PlatformRef != "4812" || m.PlatformMint != mintA {
		t.Errorf("tombstone = %+v", m)
	}
}
