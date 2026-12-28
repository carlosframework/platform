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
// The vendored DB.Snapshot closes its reader itself now. litestream 0.5.14's
// did not when the write failed (#811), and this stays for whoever reads a
// snapshot without it (writeSnapshot). The reader is a pipe whose encoder
// holds the WAL open and keeps checkpoints out. If an upload is cancelled
// after litestream has peeked the LTX header, the S3 uploader refuses the
// cancelled context before it reads the body, and the encoder waits on the
// pipe for good (TestTeardownReleasesACancelledSnapshot). Closing the pipe fails the
// encoder's next write, and it closes the WAL as it returns.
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
