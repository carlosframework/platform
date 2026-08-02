package domains_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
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

	id, sqid, err := domains.MintAccount(ctx, s, "Kass", time.Unix(1700000000, 0))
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
	_, _, err := domains.MintAccount(ctx, s, "Kass", time.Now())
	if err == nil {
		t.Fatal("minting against a permanently racing store succeeded")
	}
	if !strings.Contains(err.Error(), "account") {
		t.Errorf("give-up error does not say what failed: %v", err)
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
