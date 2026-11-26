// Command vulnscan exists only for `make govulncheck` (#1443). The
// platform module replaces litestream and ltx with the pinned forks in
// third_party, and a directory replace has no version, so govulncheck
// cannot match upstream advisories against them. This module requires the
// upstream versions the forks are cut from, unreplaced, at the platform's
// other versions, and calls every entry point the platform calls into
// them (functions and methods, as grepped from its non-test code), so an
// advisory against either still fails the gate. Add a call here when the
// platform starts using another one; bump the versions with the forks.
// It is never built into anything.
package main

import (
	"bytes"
	"context"
	"io"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	lss3 "github.com/benbjohnson/litestream/s3"
	"github.com/superfly/ltx"
)

func main() {
	ctx := context.Background()

	// litestream: the DB, its store and replica.
	db := litestream.NewDB("app.db")
	db.SetMetaPath("meta")
	fc := lsfile.NewReplicaClient("replica")
	db.Replica = litestream.NewReplicaWithClient(db, fc)
	_ = db.Open()
	_ = db.ResetLocalState(ctx)
	_ = db.Sync(ctx)
	_ = db.SyncAndWait(ctx)
	_ = db.Checkpoint(ctx, litestream.CheckpointModeRestart)
	_, _ = db.Pos()
	_, _ = db.Snapshot(ctx)
	_, rd, _ := db.SnapshotReader(ctx)
	_ = rd
	_ = db.Replica.Sync(ctx)
	_, _ = db.Replica.MaxLTXFileInfo(ctx, litestream.SnapshotLevel)
	store := litestream.NewStore([]*litestream.DB{db}, litestream.DefaultCompactionLevels)
	store.SetRetentionEnabled(false)
	store.SetShutdownSyncTimeout(litestream.DefaultShutdownSyncTimeout)
	_ = store.Open(ctx)
	_ = store.Close(ctx)
	_ = db.Close(ctx)
	_ = litestream.LTXFilePath("replica", 0, 1, 1)
	_ = litestream.WriteTXIDFile("app.db", 1)

	// Replica clients: file and S3, every ReplicaClient method.
	sc := lss3.NewReplicaClient()
	for _, c := range []litestream.ReplicaClient{fc, sc} {
		_ = c.Init(ctx)
		itr, _ := c.LTXFiles(ctx, 0, 0, false)
		if itr != nil {
			_ = itr.Close()
		}
		rc, _ := c.OpenLTXFile(ctx, 0, 1, 1, 0, 0)
		if rc != nil {
			_ = rc.Close()
		}
		_, _ = c.WriteLTXFile(ctx, 0, 1, 1, bytes.NewReader(nil))
		_ = c.DeleteLTXFiles(ctx, nil)
		_ = c.DeleteAll(ctx)
	}

	// The S3 leaser.
	l := lss3.NewLeaser()
	lease, _ := l.AcquireLease(ctx)
	_, _ = l.RenewLease(ctx, lease)
	_ = l.ReleaseLease(ctx, lease)

	// Restores.
	r := litestream.NewReplicaWithClient(nil, sc)
	_ = r.Restore(ctx, litestream.NewRestoreOptions())
	_, _ = litestream.CalcRestorePlan(ctx, sc, 0, ltxZeroTime(), nil)

	// ltx: encode, decode, compact, checksums, names.
	enc, _ := ltx.NewEncoder(io.Discard)
	if enc != nil {
		_ = enc.EncodeHeader(ltx.Header{})
		_ = enc.EncodePage(ltx.PageHeader{}, nil)
		_ = enc.Close()
	}
	dec := ltx.NewDecoder(bytes.NewReader(nil))
	_ = dec.DecodeHeader()
	_ = dec.DecodePage(&ltx.PageHeader{}, nil)
	_ = dec.Verify()
	_ = dec.DecodeDatabaseTo(io.Discard)
	cmp, _ := ltx.NewCompactor(io.Discard, nil)
	_ = cmp.Compact(ctx)
	var h ltx.Header
	_ = h.UnmarshalBinary(nil)
	_, _, _ = ltx.PeekHeader(bytes.NewReader(nil))
	_, _, _ = ltx.ParseFilename("x")
	_ = ltx.FormatFilename(1, 1)
	_ = ltx.ChecksumPage(1, nil)
	_, _ = ltx.ChecksumReader(bytes.NewReader(nil), 4096)
	_ = ltx.NewFileInfoSliceIterator(nil)
	_ = ltx.IsContiguous(1, 2, 2)
	var spec ltx.FileSpec
	_, _ = spec.ReadFrom(bytes.NewReader(nil))
	_, _ = spec.WriteTo(io.Discard)
}

func ltxZeroTime() (t time.Time) { return t }
