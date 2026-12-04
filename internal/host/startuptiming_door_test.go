package host

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// accountDoor answers like the fleet door: ListDirs("apps/") and List("apps/")
// are scoped to one account, and it records every List.
type accountDoor struct {
	doorShapedStore
	acct  string
	mu    sync.Mutex
	lists []string
}

func (s *accountDoor) List(ctx context.Context, p string) ([]string, error) {
	s.mu.Lock()
	s.lists = append(s.lists, p)
	s.mu.Unlock()
	if p == "apps/" {
		p = "apps/" + s.acct + "/"
	}
	return s.inner.List(ctx, p)
}

func (s *accountDoor) ListDirs(ctx context.Context, p string) ([]string, error) {
	if p == "apps/" {
		p = "apps/" + s.acct + "/"
	}
	return s.inner.ListDirs(ctx, p)
}

// The startup timing wrapper keeps the door's walk: the boot walk and the
// first full pass read through countStore, and a wrapper that hid the shape
// sent them back to listing the whole account (#1682, Astra R1).
func TestCountedDoorStillWalksPerApp(t *testing.T) {
	ctx := context.Background()
	dir := release.NewDirStore(t.TempDir())
	sqid := domains.Sqid(2)
	manifest := []byte(`{"id":2,"sqid":"` + sqid + `","name":"Eleven","created_at":"2026-08-02T09:00:00Z"}`)
	if _, err := dir.Put(ctx, "accounts/"+sqid+"/account.json", manifest, ""); err != nil {
		t.Fatal(err)
	}
	if err := provision.CreateRecord(ctx, dir, provision.Record{
		Schema: 1, Host: "acme.eleven.example.com", Slug: "acme", App: "eleven", Account: sqid,
		Region: "ie", Channel: "stable", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Put(ctx, "apps/"+sqid+"/eleven/logs/2026/12/03/chunk-1.jsonl", []byte("log"), ""); err != nil {
		t.Fatal(err)
	}
	door := &accountDoor{doorShapedStore: doorShapedStore{dir}, acct: sqid}
	counted, c := countStore(door)
	if c == nil {
		t.Fatal("the door was not counted")
	}
	recs, err := provision.ListAllRecords(ctx, counted)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Host != "acme.eleven.example.com" {
		t.Fatalf("records through the counted door = %+v", recs)
	}
	for _, p := range door.lists {
		if p == "apps/" || p == "apps/"+sqid+"/" {
			t.Fatalf("the counted door was listed whole (%q): %v", p, door.lists)
		}
		if strings.HasPrefix(p, "apps/") && !strings.HasSuffix(p, "/instances/") {
			t.Fatalf("the counted door listed %q", p)
		}
	}
}
