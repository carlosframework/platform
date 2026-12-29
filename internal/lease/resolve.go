package lease

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/replicagen"
)

// The one resolver every replica reader goes through (spec 2026-11-12
// region HA storage generations, §6.1, invariant G4). It reads
// `<loc>/head.json` once and binds the generation it names, so a read
// lists, downloads and retries in that generation alone; with no head
// the replica is the root layout, as before generations. A guard test
// (readers_guard_test.go) holds every reader to it.

// ErrReadOnlyReplica is every write a resolved replica client is asked
// for: readers never write a replica.
var ErrReadOnlyReplica = errors.New("lease: a resolved replica client is read-only")

// ErrBeforeHistory is a point-in-time read older than every generation
// head.json still keeps (spec §6.2). The error carrying it is a
// *BeforeHistoryError.
var ErrBeforeHistory = errors.New("lease: the time is before every generation the replica keeps")

// BeforeHistoryError is ErrBeforeHistory with the earliest time a kept
// generation covers.
type BeforeHistoryError struct{ Oldest time.Time }

func (e *BeforeHistoryError) Error() string {
	return fmt.Sprintf("%v (the oldest kept generation starts at %s)", ErrBeforeHistory, e.Oldest.UTC().Format(time.RFC3339))
}

func (e *BeforeHistoryError) Is(target error) bool { return target == ErrBeforeHistory }

// Resolved is one reader's binding: the generation it reads and a
// read-only Litestream client confined to that generation's prefix.
// Head is the head.json the resolution read, when HeadFound; a
// BindReplica reads none.
type Resolved struct {
	Generation string
	Client     litestream.ReplicaClient
	Head       Head
	HeadFound  bool
}

// ResolveReplica binds the current generation of s3://bucket/loc: the one
// head.json names, or the root when there is no head.json. loc carries
// no trailing slash. One GET of head.json; a head that cannot be read or
// does not decode is an error, never the root.
func ResolveReplica(ctx context.Context, bucket, loc, region string) (Resolved, error) {
	return ResolveReplicaAt(ctx, bucket, loc, region, time.Time{})
}

// ResolveReplicaAt binds the generation that was current at at (spec
// §6.2): the current one when at is zero or at or after its
// created_by.at; otherwise the history entry with created_at <= at <
// ended_at. A time older than every kept generation is a
// *BeforeHistoryError; a time no entry covers that is not older than
// all of them (a gap in history) is refused as an error too. With no
// head.json the root, whatever the time. Inside the bound generation a
// reader keeps today's CreatedAt rule, S3 LastModified (ruling on Task 6
// R1 finding 1, spec §6.2): a late file uploaded after at is not read.
func ResolveReplicaAt(ctx context.Context, bucket, loc, region string, at time.Time) (Resolved, error) {
	region, err := resolveRegion(ctx, region)
	if err != nil {
		return Resolved{}, err
	}
	st, err := NewFilesStore(ctx, bucket, region)
	if err != nil {
		return Resolved{}, err
	}
	h, _, found, err := ReadHead(ctx, st, loc)
	if err != nil {
		return Resolved{}, err
	}
	gen := replicagen.Root
	if found {
		if gen, err = generationAt(h, at); err != nil {
			return Resolved{}, fmt.Errorf("%s: %w", loc, err)
		}
	}
	client, err := readReplicaClient(bucket, loc, region, gen)
	if err != nil {
		return Resolved{}, err
	}
	if found {
		client = recorded(client, h.record(gen))
	}
	return Resolved{Generation: gen, Client: client, Head: h, HeadFound: found}, nil
}

// BindReplica binds generation of s3://bucket/loc without reading
// head.json: a reader whose flow spans requests carries the generation
// it resolved and binds it again for each one. generation must be
// replicagen.Valid (the root or a head.json name). Its client does not know
// when the generation became current, so a read at a time needs
// BindReplicaAt's.
func BindReplica(ctx context.Context, bucket, loc, region, generation string) (Resolved, error) {
	if !replicagen.Valid(generation) {
		return Resolved{}, fmt.Errorf("lease: bind %s: %q is not a generation name", loc, generation)
	}
	region, err := resolveRegion(ctx, region)
	if err != nil {
		return Resolved{}, err
	}
	client, err := readReplicaClient(bucket, loc, region, generation)
	if err != nil {
		return Resolved{}, err
	}
	return Resolved{Generation: generation, Client: client}, nil
}

// BindReplicaAt is BindReplica for a reader that goes by the files' times: one
// GET of head.json, for when generation became current. The binding stays
// generation, whatever head.json names now. HeadFound says that head.json
// names it or keeps it in its history; without that the client is BindReplica's.
func BindReplicaAt(ctx context.Context, bucket, loc, region, generation string) (Resolved, error) {
	res, err := BindReplica(ctx, bucket, loc, region, generation)
	if err != nil {
		return Resolved{}, err
	}
	region, err = resolveRegion(ctx, region)
	if err != nil {
		return Resolved{}, err
	}
	st, err := NewFilesStore(ctx, bucket, region)
	if err != nil {
		return Resolved{}, err
	}
	h, _, found, err := ReadHead(ctx, st, loc)
	if err != nil {
		return Resolved{}, err
	}
	if found && retained(h, generation) {
		res.Client, res.Head, res.HeadFound = recorded(res.Client, h.record(generation)), h, true
	}
	return res, nil
}

// recorded is c, a client readReplicaClient built, reading its generation as
// rec, head.json's record of it, says. A root that head.json has replaced
// goes by the store's times like any generation.
func recorded(c litestream.ReplicaClient, rec HeadHistory) litestream.ReplicaClient {
	switch ro := c.(type) {
	case readOnlyReplica:
		ro.rec, ro.storeTimes = rec, true
		return ro
	case readOnlyReplicaV3:
		ro.rec, ro.storeTimes = rec, true
		return ro
	}
	return c
}

// generationAt is §6.2's choice of generation for a read at at.
func generationAt(h Head, at time.Time) (string, error) {
	if at.IsZero() || !at.Before(h.CreatedBy.At) {
		return h.Generation, nil
	}
	oldest := h.CreatedBy.At
	for _, e := range h.History {
		if !at.Before(e.CreatedAt) && at.Before(e.EndedAt) {
			return e.Generation, nil
		}
		if e.CreatedAt.Before(oldest) {
			oldest = e.CreatedAt
		}
	}
	if at.Before(oldest) {
		return "", &BeforeHistoryError{Oldest: oldest}
	}
	return "", fmt.Errorf("lease: head.json names no generation current at %s", at.UTC().Format(time.RFC3339Nano))
}

// readReplicaClient is the read-only client for generation of loc, built
// as the writer's is (newReplicaClient: endpoint override, path style,
// the region already resolved). Its Path is replicagen.ClientPath, so
// every listing and download stays under the generation's prefix.
func readReplicaClient(bucket, loc, region, generation string) (litestream.ReplicaClient, error) {
	if loc == "" {
		return nil, errors.New("lease: a replica location is empty")
	}
	c, err := newReplicaClient(bucket, replicagen.ClientPath(loc, generation), region)
	if err != nil {
		return nil, err
	}
	ro := readOnlyReplica{c: c}
	// Only the root can hold Litestream v0.3 backups (<loc>/generations/):
	// a generation is a copy of LTX files. Keep the v0.3 restore path the
	// root layout has always had, and nothing more.
	if generation == replicagen.Root {
		return readOnlyReplicaV3{readOnlyReplica: ro, v3: c}, nil
	}
	ro.storeTimes = true
	return ro, nil
}

// readOnlyReplica forwards a replica client's reads and refuses its
// writes. It does not implement litestream.ReplicaClientV3.
type readOnlyReplica struct {
	c litestream.ReplicaClient
	// storeTimes dates every listed file by when the store received it,
	// whatever a planner asks for: by the time inside it, a late upload would
	// be part of a moment before it arrived (spec §6.2).
	storeTimes bool
	// rec is head.json's record of the generation, when the resolution read
	// one.
	rec HeadHistory
}

func (r readOnlyReplica) Type() string                   { return r.c.Type() }
func (r readOnlyReplica) Init(ctx context.Context) error { return r.c.Init(ctx) }
func (r readOnlyReplica) SetLogger(l *slog.Logger)       { r.c.SetLogger(l) }

func (r readOnlyReplica) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	itr, err := r.c.LTXFiles(ctx, level, seek, useMetadata && !r.storeTimes)
	if err != nil || !r.storeTimes {
		return itr, err
	}
	return &generationFiles{FileIterator: itr, rec: r.rec}, nil
}

// generationFiles is a listing of one generation as a restore may use it.
//
// The take's copy, up to rec.StartTXID, is there from the moment the
// generation is current: the store dates the copied files up to the second
// of the switch, and a restore to a time takes only what is older than it,
// so they are dated a second before.
type generationFiles struct {
	ltx.FileIterator
	rec  HeadHistory
	item *ltx.FileInfo
}

func (g *generationFiles) Next() bool {
	if !g.FileIterator.Next() {
		g.item = nil
		return false
	}
	f := *g.FileIterator.Item()
	if !g.rec.CreatedAt.IsZero() && uint64(f.MaxTXID) <= g.rec.StartTXID {
		if copied := g.rec.CreatedAt.Truncate(time.Second).Add(-time.Second); f.CreatedAt.After(copied) {
			f.CreatedAt = copied
		}
	}
	g.item = &f
	return true
}

func (g *generationFiles) Item() *ltx.FileInfo { return g.item }

func (r readOnlyReplica) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	return r.c.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
}

func (r readOnlyReplica) WriteLTXFile(_ context.Context, _ int, _, _ ltx.TXID, rd io.Reader) (*ltx.FileInfo, error) {
	if pipe, ok := rd.(*io.PipeReader); ok {
		pipe.Close() // never leave a writer blocked on a refused upload
	}
	return nil, ErrReadOnlyReplica
}

func (r readOnlyReplica) DeleteLTXFiles(context.Context, []*ltx.FileInfo) error {
	return ErrReadOnlyReplica
}

func (r readOnlyReplica) DeleteAll(context.Context) error { return ErrReadOnlyReplica }

// readOnlyReplicaV3 is readOnlyReplica for the root layout, which also
// reads Litestream v0.3 backups: every v0.3 method is a read.
type readOnlyReplicaV3 struct {
	readOnlyReplica
	v3 litestream.ReplicaClientV3
}

func (r readOnlyReplicaV3) GenerationsV3(ctx context.Context) ([]string, error) {
	return r.v3.GenerationsV3(ctx)
}

func (r readOnlyReplicaV3) SnapshotsV3(ctx context.Context, generation string) ([]litestream.SnapshotInfoV3, error) {
	return r.v3.SnapshotsV3(ctx, generation)
}

func (r readOnlyReplicaV3) WALSegmentsV3(ctx context.Context, generation string) ([]litestream.WALSegmentInfoV3, error) {
	return r.v3.WALSegmentsV3(ctx, generation)
}

func (r readOnlyReplicaV3) OpenSnapshotV3(ctx context.Context, generation string, index int) (io.ReadCloser, error) {
	return r.v3.OpenSnapshotV3(ctx, generation, index)
}

func (r readOnlyReplicaV3) OpenWALSegmentV3(ctx context.Context, generation string, index int, offset int64) (io.ReadCloser, error) {
	return r.v3.OpenWALSegmentV3(ctx, generation, index, offset)
}

var (
	_ litestream.ReplicaClient   = readOnlyReplica{}
	_ litestream.ReplicaClientV3 = readOnlyReplicaV3{}
)
