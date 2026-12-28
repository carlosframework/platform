package lease

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
)

func TestGenerationRefusedSnapshotReleasesWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	seedDB(t, path)
	db := litestream.NewDB(path)
	db.MonitorInterval = 0
	db.Replica = litestream.NewReplicaWithClient(db, lsfile.NewReplicaClient(t.TempDir()))
	db.Replica.MonitorEnabled = false
	if err := db.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	if err := db.SyncAndWait(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The first snapshot can open one more connection, which stays.
	if _, err := db.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	wal := path + "-wal"
	baseline := openDescriptors(t, wal)
	pos, reader, err := db.SnapshotReader(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pipe := reader.(*io.PipeReader)
	t.Cleanup(func() { pipe.Close() })
	// The encoder (litestream's goroutine) opens the WAL on its own
	// schedule, and later closes it as it returns: the waits are for
	// the descriptor itself, and only a real bug meets their guard (#1193).
	waitDescriptors(t, wal, "the snapshot did not hold its WAL descriptor",
		func(open int) bool { return open > baseline })
	client := &generationClient{client: db.Replica.Client, check: func(context.Context) error { return ErrLost }}
	if _, err := client.WriteLTXFile(t.Context(), litestream.SnapshotLevel, 1, pos.TXID, reader); !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	waitDescriptors(t, wal, "the refused snapshot retained its WAL descriptor",
		func(open int) bool { return open <= baseline })
}
