package edge_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// doorListingStore is the bucket as the store door reaches it, recording
// every List prefix the door asks of it.
type doorListingStore struct {
	*release.DirStore
	mu    sync.Mutex
	lists []string
}

func (s *doorListingStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	s.lists = append(s.lists, prefix)
	s.mu.Unlock()
	return s.DirStore.List(ctx, prefix)
}

func (s *doorListingStore) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.lists
	s.lists = nil
	return out
}

// A fleet box's record readers walk its account per app through the real
// door, never listing the account whole, and find exactly its records
// (#1682: on Tito's fleet the account was 98% logs, and each flat listing
// through the door took ~25 s).
func TestFleetBoxRecordReadersWalkTheDoorPerApp(t *testing.T) {
	ctx := context.Background()
	var ls *doorListingStore
	w := newFleetDoorWorldWith(t, func(d *release.DirStore) release.Store {
		ls = &doorListingStore{DirStore: d}
		return ls
	})
	w.put(t, "accounts/"+w.sqid+"/account.json", fapiAccountManifest(fapiAcctID, w.sqid, "Orchard"))
	if err := provision.PutManifest(ctx, w.store, w.sqid, fapiApp, provision.Manifest{
		Schema: 1, App: fapiApp, Domain: fapiDomain, Regions: []string{fapiRegion}, Seed: []string{"serve"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := provision.CreateRecord(ctx, w.store, provision.Record{
		Schema: 1, Host: fapiHost, Slug: "acme", App: fapiApp, Account: w.sqid,
		Region: fapiRegion, Channel: fapiChannel, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		key, err := applog.ChunkKey(w.sqid, fapiApp, fapiBoxA, applog.HourOf(time.Now()), uint64(i+1), 9)
		if err != nil {
			t.Fatal(err)
		}
		w.put(t, key, fmt.Sprintf("log %d", i))
	}
	ls.take()

	recs, err := provision.ListAllRecords(ctx, w.boxA)
	if err != nil {
		t.Fatalf("ListAllRecords through the door: %v", err)
	}
	if len(recs) != 1 || recs[0].Host != fapiHost {
		t.Fatalf("ListAllRecords through the door = %+v, want the one %s record", recs, fapiHost)
	}
	acct := "apps/" + w.sqid + "/"
	for _, p := range ls.take() {
		if !strings.HasPrefix(p, "apps/") {
			continue // accounts/, the record reader's account manifest listing
		}
		if p == acct || p == "apps/" {
			t.Fatalf("the door listed %q whole for a record read", p)
		}
		if !strings.HasSuffix(p, "/instances/") {
			t.Fatalf("the door listed %q; a record read lists only apps/<acct>/<app>/instances/", p)
		}
	}
}
