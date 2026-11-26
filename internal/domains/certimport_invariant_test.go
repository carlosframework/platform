package domains

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func putTestClaim(t *testing.T, s release.Store, c Claim) {
	t.Helper()
	c.Schema = 1
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	_, etag, _ := s.Get(context.Background(), ClaimKey(c.Host))
	if _, err := s.Put(context.Background(), ClaimKey(c.Host), raw, etag); err != nil {
		t.Fatal(err)
	}
}

func testEntry(t *testing.T, account, app string) func(Claim) []byte {
	pkcs8, leaf := simMaterial(t)
	return func(c Claim) []byte {
		return EncodeImport(ImportBinding{Host: simHost, Account: account, App: app, ClaimCreated: c.CreatedAt}, pkcs8, [][]byte{leaf})
	}
}

// noCondStore is a store that cannot delete conditionally.
type noCondStore struct{ release.Store }

func TestWriteImportRefusesWhatTheClaimDoesNotHold(t *testing.T) {
	ctx := context.Background()
	live := Claim{Host: simHost, Account: "acca", App: "web", Route: "r.example.net", CreatedAt: "2026-11-20T10:00:00Z"}
	for name, c := range map[string]*Claim{
		"no claim":      nil,
		"other account": {Host: simHost, Account: "accb", App: "web", Route: "r.example.net", CreatedAt: live.CreatedAt},
		"other app":     {Host: simHost, Account: "acca", App: "api", Route: "r.example.net", CreatedAt: live.CreatedAt},
		"pending":       {Host: simHost, Account: "acca", App: "web", Route: "r.example.net", CreatedAt: live.CreatedAt, Pending: true},
		"no created_at": {Host: simHost, Account: "acca", App: "web", Route: "r.example.net"},
		"quarantined":   {Host: simHost, Account: "acca", App: "web", Route: "r.example.net", CreatedAt: live.CreatedAt, OwnershipState: "quarantined"},
	} {
		s := release.NewDirStore(t.TempDir())
		if c != nil {
			putTestClaim(t, s, *c)
		}
		if _, err := WriteImport(ctx, s, simHost, "acca", "web", testEntry(t, "acca", "web")); !errors.Is(err, ErrImportNoClaim) {
			t.Errorf("%s: %v, want ErrImportNoClaim", name, err)
		}
		if _, _, err := s.Get(ctx, ImportKey(simHost)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: an entry was written", name)
		}
	}

	s := release.NewDirStore(t.TempDir())
	putTestClaim(t, s, live)
	got, err := WriteImport(ctx, s, simHost, "acca", "web", testEntry(t, "acca", "web"))
	if err != nil || got.CreatedAt != live.CreatedAt {
		t.Fatalf("live claim: %+v, %v", got, err)
	}
	raw, _, err := s.Get(ctx, ImportKey(simHost))
	if err != nil {
		t.Fatal(err)
	}
	if b, _, err := ParseImport(raw); err != nil || !b.Matches(live) {
		t.Fatalf("stored binding %+v (%v) does not match the claim", b, err)
	}
}

func TestRemoveImport(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	live := Claim{Host: simHost, Account: "acca", App: "web", Route: "r.example.net", CreatedAt: "2026-11-20T10:00:00Z"}
	putTestClaim(t, s, live)
	if removed, _, _, err := RemoveImport(ctx, s, simHost, "acca", "web"); removed || err != nil {
		t.Fatalf("nothing to remove: %v, %v", removed, err)
	}
	if _, err := WriteImport(ctx, s, simHost, "acca", "web", testEntry(t, "acca", "web")); err != nil {
		t.Fatal(err)
	}
	// Another app of the account may not remove it.
	if _, _, _, err := RemoveImport(ctx, s, simHost, "acca", "api"); !errors.Is(err, ErrImportNoClaim) {
		t.Fatalf("other app: %v, want ErrImportNoClaim", err)
	}
	// A store that cannot delete conditionally deletes nothing.
	if _, _, _, err := RemoveImport(ctx, noCondStore{s}, simHost, "acca", "web"); !errors.Is(err, release.ErrConditionalDeleteUnsupported) {
		t.Fatalf("no conditional delete: %v", err)
	}
	if _, _, err := s.Get(ctx, ImportKey(simHost)); err != nil {
		t.Fatalf("entry gone after a refused delete: %v", err)
	}
	removed, b, cert, err := RemoveImport(ctx, s, simHost, "acca", "web")
	if !removed || err != nil || b.Account != "acca" || cert == nil || cert.Leaf == nil {
		t.Fatalf("remove: %v %+v %v %v", removed, b, cert, err)
	}
	if _, _, err := s.Get(ctx, ImportKey(simHost)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("entry still there: %v", err)
	}
}

func TestStaleImport(t *testing.T) {
	pkcs8, leaf := simMaterial(t)
	created := "2026-11-20T10:00:00Z"
	b := ImportBinding{Host: simHost, Account: "acca", App: "web", ClaimCreated: created}
	raw := EncodeImport(b, pkcs8, [][]byte{leaf})
	live := Claim{Host: simHost, Account: "acca", App: "web", CreatedAt: created}
	now := time.Now()
	claim := func(f func(*Claim)) *Claim { c := live; f(&c); return &c }
	for _, c := range []struct {
		name   string
		host   string
		raw    []byte
		claim  *Claim
		unread bool
		now    time.Time
		want   string
	}{
		{"matching", simHost, raw, &live, false, now, ""},
		{"claim unread", simHost, raw, nil, true, now, ""},
		{"claim unread, other owner", simHost, raw, claim(func(c *Claim) { c.Account = "accb" }), true, now, ""},
		{"claim gone", simHost, raw, nil, false, now, ImportStaleNoClaim},
		{"other account", simHost, raw, claim(func(c *Claim) { c.Account = "accb" }), false, now, ImportStaleOtherOwner},
		{"other app", simHost, raw, claim(func(c *Claim) { c.App = "api" }), false, now, ImportStaleOtherOwner},
		{"pending", simHost, raw, claim(func(c *Claim) { c.Pending = true }), false, now, ImportStaleNotHeld},
		{"re-acquired", simHost, raw, claim(func(c *Claim) { c.CreatedAt = "2026-11-21T10:00:00Z" }), false, now, ImportStaleReacquired},
		{"unparseable", simHost, []byte("not an entry"), &live, false, now, ImportStaleUnreadable},
		{"other host", "other.example.com", raw, &live, false, now, ImportStaleOtherHost},
		{"expired past grace, claim unread", simHost, raw, nil, true, now.Add(200 * 24 * time.Hour), ImportStaleExpired},
		{"expired within grace", simHost, raw, &live, false, now.Add(91 * 24 * time.Hour), ""},
	} {
		reason, stale := StaleImport(c.host, c.raw, c.claim, c.unread, c.now, 30*24*time.Hour)
		if reason != c.want || stale != (c.want != "") {
			t.Errorf("%s: %q %v, want %q", c.name, reason, stale, c.want)
		}
	}
}

// TestReconcileImportKeepsOnUnreadClaim: a claim that cannot be read is
// never taken for a detached one.
func TestReconcileImportKeepsOnUnreadClaim(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	live := Claim{Host: simHost, Account: "acca", App: "web", Route: "r.example.net", CreatedAt: "2026-11-20T10:00:00Z"}
	putTestClaim(t, s, live)
	if _, err := WriteImport(ctx, s, simHost, "acca", "web", testEntry(t, "acca", "web")); err != nil {
		t.Fatal(err)
	}
	// A claim that does not parse is unread, not absent.
	if _, err := s.Put(ctx, ClaimKey(simHost), []byte("{"), mustETag(t, s, ClaimKey(simHost))); err != nil {
		t.Fatal(err)
	}
	if deleted, _, err := ReconcileImport(ctx, s, simHost, time.Now(), 0); deleted || err == nil {
		t.Fatalf("unread claim: deleted %v, err %v; want kept with the read error", deleted, err)
	}
	if err := s.Delete(ctx, ClaimKey(simHost)); err != nil {
		t.Fatal(err)
	}
	deleted, reason, err := ReconcileImport(ctx, s, simHost, time.Now(), 0)
	if !deleted || reason != ImportStaleNoClaim || err != nil {
		t.Fatalf("claim gone: %v %q %v", deleted, reason, err)
	}
}

func mustETag(t *testing.T, s release.Store, key string) string {
	t.Helper()
	_, etag, err := s.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return etag
}

// flipStore answers the confirm read with another owner's claim and fails
// every conditional delete, so a write can be neither confirmed nor
// withdrawn.
type flipStore struct {
	*release.DirStore
	puts int
}

func (f *flipStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := f.DirStore.Put(ctx, key, body, ifMatch)
	if err == nil && key == ImportKey(simHost) {
		f.puts++
	}
	return etag, err
}

func (f *flipStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	raw, etag, err := f.DirStore.Get(ctx, key)
	if err == nil && key == ClaimKey(simHost) && f.puts > 0 {
		var c Claim
		if json.Unmarshal(raw, &c) == nil {
			c.Account = "accb"
			raw, _ = json.Marshal(c)
		}
	}
	return raw, etag, err
}

func (f *flipStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	return errors.New("delete failed")
}

func TestWriteImportWithdrawFailedIsItsOwnError(t *testing.T) {
	ctx := context.Background()
	s := &flipStore{DirStore: release.NewDirStore(t.TempDir())}
	putTestClaim(t, s.DirStore, Claim{Host: simHost, Account: "acca", App: "web", Route: "r.example.net", CreatedAt: "2026-11-20T10:00:00Z"})
	_, err := WriteImport(ctx, s, simHost, "acca", "web", testEntry(t, "acca", "web"))
	if !errors.Is(err, ErrImportWithdrawFailed) || errors.Is(err, ErrImportNoClaim) {
		t.Fatalf("err = %v, want ErrImportWithdrawFailed and not ErrImportNoClaim", err)
	}
	if _, err := WriteImport(ctx, noCondStore{s.DirStore}, simHost, "acca", "web", testEntry(t, "acca", "web")); !errors.Is(err, ErrImportStoreUnsupported) {
		t.Fatalf("no conditional delete: %v, want ErrImportStoreUnsupported", err)
	}
}
