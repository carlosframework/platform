package lease

import (
	"context"
	"io"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

// pipeClosingClient is every store's replica client (newStore): its
// WriteLTXFile closes a pipe body on every outcome, as the fence gate
// and generationClient do, and as snapshotWithin closes its own reader.
//
// litestream's DB.Snapshot never closes its reader when the write fails
// (#811). The reader is a pipe whose encoder, a goroutine nothing can
// join, holds the WAL open. The store's snapshot monitor runs a pass at
// Open, so a teardown soon after a wake can land while that snapshot
// uploads: the store's Close cancels the monitor, and if the cancel comes
// after litestream has peeked the LTX header, the S3 uploader refuses the
// cancelled context before it reads the body. The encoder then waits on
// the pipe for good, holding the WAL descriptor (and its goroutine) for
// the life of the process, after a teardown that has otherwise closed
// the database (TestTeardownReleasesACancelledSnapshot). Closing the pipe
// fails the encoder's next write, and it closes the WAL as it returns.
//
// It hides the inner client's optional ReplicaClientV3, which litestream
// uses only to restore; nothing restores through a store's replica.
type pipeClosingClient struct{ litestream.ReplicaClient }

func (c pipeClosingClient) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if pipe, ok := r.(*io.PipeReader); ok {
		defer pipe.Close()
	}
	return c.ReplicaClient.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}
