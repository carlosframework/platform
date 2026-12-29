package dbreads

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

// readerClient makes a test's list-and-open reader a full client for a
// lease.Resolved; its writes have no body.
type readerClient struct{ dbdoor.ReplicaReader }

func (readerClient) Type() string               { return "dbreads-test" }
func (readerClient) Init(context.Context) error { return nil }
func (readerClient) SetLogger(*slog.Logger)     {}
func (readerClient) WriteLTXFile(context.Context, int, ltx.TXID, ltx.TXID, io.Reader) (*ltx.FileInfo, error) {
	return nil, lease.ErrReadOnlyReplica
}
func (readerClient) DeleteLTXFiles(context.Context, []*ltx.FileInfo) error {
	return lease.ErrReadOnlyReplica
}
func (readerClient) DeleteAll(context.Context) error { return lease.ErrReadOnlyReplica }

// resolvedRoot is a root-layout resolution over rd.
func resolvedRoot(rd dbdoor.ReplicaReader) lease.Resolved {
	if c, ok := rd.(litestream.ReplicaClient); ok {
		return lease.Resolved{Generation: replicagen.Root, Client: c}
	}
	return lease.Resolved{Generation: replicagen.Root, Client: readerClient{rd}}
}

// Spec §6.2: the read resolves the generation at the request's own time, at
// the whole second it reads the files to, as a direct read does (dbdoor), and a time before every generation the replica keeps is the reader's
// history-gone ending, naming the oldest point.
func TestDBReadsAtResolvesHistory(t *testing.T) {
	t.Parallel()
	fx := newFixture(t, 2)
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	var mu sync.Mutex
	var asked []time.Time
	a, _ := fx.agent("uk-1", func(cfg *AgentConfig, _ *inProcWorkers) {
		cfg.OpenReplica = func(_ context.Context, prefix string, at time.Time) (lease.Resolved, error) {
			mu.Lock()
			asked = append(asked, at)
			mu.Unlock()
			return resolvedRoot(lsfile.NewReplicaClient(fx.replica)), nil
		}
	})
	_, _, r := serveOne(t, a, fx, fx.request("SELECT count(*) AS n FROM t", at.Add(800*time.Millisecond).Format(time.RFC3339Nano)))
	if r.State != StateDone {
		t.Fatalf("result %+v", r)
	}
	mu.Lock()
	if len(asked) != 1 || !asked[0].Equal(at) {
		t.Fatalf("the opener was asked for %v, want the request's second, %s, once", asked, at)
	}
	mu.Unlock()

	oldest := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	fx2 := newFixture(t, 2)
	b, _ := fx2.agent("uk-1", func(cfg *AgentConfig, _ *inProcWorkers) {
		cfg.OpenReplica = func(context.Context, string, time.Time) (lease.Resolved, error) {
			return lease.Resolved{}, &lease.BeforeHistoryError{Oldest: oldest}
		}
	})
	_, s, r := serveOne(t, b, fx2, fx2.request("SELECT 1", oldest.Add(-time.Hour).Format(time.RFC3339)))
	if r.State != StateFailed || r.Code != CodeHistoryGone || !s.Oldest.Equal(oldest) {
		t.Fatalf("before history: result %+v summary %+v, want history-gone naming %s", r, s, oldest)
	}
}

// G4 across a retry: a planned file vanishes in the first attempt, and head
// switches to g-2 before the retry. The retry re-plans in g-1, the
// generation the read resolved, and the opener is never asked again.
func TestDBReadsRetryKeepsTheGeneration(t *testing.T) {
	t.Parallel()
	fx := newFixture(t, 2) // g-1: 20 rows
	g2 := t.TempDir()
	dbdoortest.Replicate(t, g2, 3) // g-2: 30 rows
	g1 := &vanishing{ReplicaReader: lsfile.NewReplicaClient(fx.replica), times: 1}
	var mu sync.Mutex
	var opened []string
	a, _ := fx.agent("uk-1", func(cfg *AgentConfig, _ *inProcWorkers) {
		cfg.OpenReplica = func(context.Context, string, time.Time) (lease.Resolved, error) {
			mu.Lock()
			defer mu.Unlock()
			opened = append(opened, "open")
			if len(opened) == 1 {
				return lease.Resolved{Generation: replicagen.Name(1), Client: readerClient{g1}, HeadFound: true}, nil
			}
			// head.json now names g-2.
			return lease.Resolved{Generation: replicagen.Name(2), Client: lsfile.NewReplicaClient(g2), HeadFound: true}, nil
		}
	})
	rows, _, r := serveOne(t, a, fx, fx.request("SELECT count(*) AS n FROM t", ""))
	if r.State != StateDone || string(rows) != "n\n20\n" {
		t.Fatalf("result %+v rows %q, want g-1's 20 rows after the retry", r, rows)
	}
	g1.mu.Lock()
	vanished := g1.times == 0
	g1.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	if !vanished || len(opened) != 1 {
		t.Fatalf("vanished=%v, resolutions %d; want one vanish and one resolution for the whole read", vanished, len(opened))
	}
}
