package lease

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

// listingClient is a replica client made of a listing: LTXFiles serves
// infos (listErr, when set, from the listing numbered failList on), and
// OpenLTXFile answers openErr. Nothing writes.
type listingClient struct {
	infos    []ltx.FileInfo
	openErr  error
	listErr  error
	failList int

	mu    sync.Mutex
	lists int
}

func (*listingClient) Type() string               { return "listing" }
func (*listingClient) Init(context.Context) error { return nil }
func (*listingClient) SetLogger(*slog.Logger)     {}

func (c *listingClient) LTXFiles(ctx context.Context, level int, seek ltx.TXID, m bool) (ltx.FileIterator, error) {
	c.mu.Lock()
	c.lists++
	n := c.lists
	c.mu.Unlock()
	if c.listErr != nil && n >= c.failList {
		return nil, c.listErr
	}
	return (&pinnedLTX{infos: c.infos}).LTXFiles(ctx, level, seek, m)
}

func (c *listingClient) OpenLTXFile(context.Context, int, ltx.TXID, ltx.TXID, int64, int64) (io.ReadCloser, error) {
	return nil, c.openErr
}
func (*listingClient) WriteLTXFile(context.Context, int, ltx.TXID, ltx.TXID, io.Reader) (*ltx.FileInfo, error) {
	return nil, ErrReadOnly
}
func (*listingClient) DeleteLTXFiles(context.Context, []*ltx.FileInfo) error { return ErrReadOnly }
func (*listingClient) DeleteAll(context.Context) error                       { return ErrReadOnly }

func l0Info(min, max ltx.TXID) ltx.FileInfo {
	return ltx.FileInfo{Level: 0, MinTXID: min, MaxTXID: max, Size: 4096}
}

// An instance's own replica with a gap in its chain stays stopped AND
// pages (#2053, review round 5, P2-1): restoreFrom answers ErrChainGap,
// an ErrNoRestorableBackup. Only litestream's planner can say so: the
// words are believed only once a plan over pinnedLTX, which reads nothing
// but a listing, finds the gap again. The same words from storage, over
// a chain with no gap, and a gap whose confirming listing fails, stay
// ordinary errors, which retry and never page.
func TestRestoreFromNamesAGapOnlyWhenThePlannerDoes(t *testing.T) {
	gap := []ltx.FileInfo{l0Info(1, 4), l0Info(7, 8)}
	whole := []ltx.FileInfo{l0Info(1, 4), l0Info(5, 8)}
	// How many listings litestream's restore makes, so the third case can
	// fail exactly the confirming ones after them.
	probe := &listingClient{infos: gap}
	opt := litestream.NewRestoreOptions()
	opt.OutputPath = filepath.Join(t.TempDir(), "probe.db")
	_ = litestream.NewReplicaWithClient(nil, probe).Restore(context.Background(), opt)
	restoreLists := probe.lists
	if restoreLists < 1 {
		t.Fatalf("the probe restore listed %d times", probe.lists)
	}
	for _, c := range []struct {
		name   string
		client *listingClient
		gap    bool
	}{
		{"a gap in the chain", &listingClient{infos: gap}, true},
		{"storage saying the words over a whole chain", &listingClient{infos: whole, openErr: errors.New("s3: get: non-contiguous ltx files in flight")}, false},
		{"a gap whose confirming listing fails", &listingClient{infos: gap, listErr: errors.New("s3: list: connection reset"), failList: restoreLists + 1}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := restoreFrom(context.Background(), c.client, filepath.Join(t.TempDir(), "out.db"), 0)
			if err == nil || !strings.Contains(err.Error(), litestreamGapWords) {
				t.Fatalf("restore = %v, want an error in the gap's words", err)
			}
			if got := errors.Is(err, ErrChainGap); got != c.gap {
				t.Fatalf("restoreFrom = %v; ErrChainGap %v, want %v", err, got, c.gap)
			}
			if !c.gap && errors.Is(err, ErrNoRestorableBackup) {
				t.Fatalf("restoreFrom = %v, an unusable-backup verdict from an error that is not the planner's", err)
			}
		})
	}
}
