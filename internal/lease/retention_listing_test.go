package lease_test

import (
	"context"
	"errors"
	"testing"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

// failingList is a replica client whose every listing fails on its first
// page, as an S3 LIST that errors does: Next is false and Err says why.
type failingList struct {
	litestream.ReplicaClient
	deletes int
}

type failedIterator struct{ err error }

func (failedIterator) Close() error        { return nil }
func (failedIterator) Next() bool          { return false }
func (it failedIterator) Err() error       { return it.err }
func (failedIterator) Item() *ltx.FileInfo { return nil }
func (f *failingList) Type() string        { return "failing" }
func (f *failingList) LTXFiles(context.Context, int, ltx.TXID, bool) (ltx.FileIterator, error) {
	return failedIterator{err: errors.New("list page failed")}, nil
}
func (f *failingList) DeleteLTXFiles(context.Context, []*ltx.FileInfo) error {
	f.deletes++
	return nil
}

// #1766 (Astra round 1): a retention pass whose listing failed reports the
// failure. Before, the failed page ended the scan as an empty one, and with
// a writer that accepts an empty delete the pass looked like a success.
func TestRetentionReportsAFailedListing(t *testing.T) {
	f := &failingList{}
	c := litestream.NewCompactor(f, nil)
	if _, err := c.EnforceSnapshotRetention(t.Context(), 0); err == nil {
		t.Fatal("snapshot retention over a failed listing reported success")
	}
	if err := c.EnforceRetentionByTXID(t.Context(), 1, 10); err == nil {
		t.Fatal("L1 retention over a failed listing reported success")
	}
	if f.deletes != 0 {
		t.Fatalf("%d deletes after a failed listing", f.deletes)
	}
}
