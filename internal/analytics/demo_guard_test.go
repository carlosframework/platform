package analytics

import (
	"context"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// countStore counts every store call so a test can show UpsertDay did no I/O.
type countStore struct {
	release.Store
	calls int
}

func (c *countStore) Get(ctx context.Context, k string) ([]byte, string, error) {
	c.calls++
	return c.Store.Get(ctx, k)
}
func (c *countStore) Put(ctx context.Context, k string, b []byte, m string) (string, error) {
	c.calls++
	return c.Store.Put(ctx, k, b, m)
}

func TestUpsertDayDiscardsDemoApps(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 5, 9, 30, 0, 0, time.UTC)
	m := NewMeter(t.TempDir(), "box-1", func() time.Time { return now })
	const demoApp = "tmp-demo-plucky-coral-60"
	dk, ok := AppKey{Acct: "bab", App: demoApp}, AppKey{Acct: "bab", App: "web"}
	for _, k := range []AppKey{dk, ok} {
		o := obs("GET", 200, "text/html")
		o.Acct, o.App, o.When = k.Acct, k.App, now
		m.Observe(o)
	}
	drained := m.Drain()
	if len(drained[dk]) != 1 || len(drained[ok]) != 1 {
		t.Fatalf("drained %v", drained)
	}
	// A failed flush requeues the demo bucket; the next drain still holds it.
	m.Requeue(map[AppKey][]Delta{dk: drained[dk]})
	redrained := m.Drain()
	if len(redrained[dk]) != 1 {
		t.Fatalf("requeued demo bucket missing: %v", redrained)
	}

	st := &countStore{Store: release.NewDirStore(t.TempDir())}
	for _, d := range redrained[dk] {
		if err := UpsertDay(ctx, st, dk.Acct, dk.App, d); err != nil {
			t.Fatal(err)
		}
	}
	if st.calls != 0 {
		t.Fatalf("demo app did %d store calls", st.calls)
	}
	if keys, _ := st.List(ctx, ""); len(keys) != 0 {
		t.Fatalf("demo app wrote %v", keys)
	}
	if d := redrained[dk][0]; d.Box != "box-1" || d.Date != "2026-11-05" {
		t.Fatalf("delta = %+v", d)
	}

	for _, d := range drained[ok] {
		if err := UpsertDay(ctx, st, ok.Acct, ok.App, d); err != nil {
			t.Fatal(err)
		}
	}
	if st.calls == 0 {
		t.Fatal("ordinary app must still be written")
	}
	if keys, _ := st.List(ctx, ""); len(keys) != 1 {
		t.Fatalf("ordinary app wrote %v", keys)
	}
}
