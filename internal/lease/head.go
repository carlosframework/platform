package lease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// HeadVersion is head.json's format version. A body of any other version is
// an error, never a missing head.
const HeadVersion = 1

// headName is head.json's key under a location.
const headName = "head.json"

// Head is `<loc>/head.json`, the pointer to a location's current replica
// generation (spec 2026-11-12 region HA storage generations, §3.1). Absent
// means the root layout. It holds no version ids, so a move can copy it as
// it is.
type Head struct {
	V int `json:"v"`
	// Generation is the current generation, always a Name: the root
	// generation is never written once head.json exists.
	Generation string      `json:"generation"`
	CreatedBy  HeadCreator `json:"created_by"`
	// StartTXID is the TXID the take's copy ended at; the generation's own
	// writes begin after it. 0 on a first wake.
	StartTXID uint64 `json:"start_txid"`
	// StartSnapshot says the copy ends at StartTXID in a snapshot the take
	// trusted, with no upload that ends there (StartPlan.fromSnapshot).
	StartSnapshot bool `json:"start_snapshot,omitempty"`
	// Predecessor is the generation the take copied from: a Name, Root
	// (the migration) or "" (a first wake).
	Predecessor string `json:"predecessor"`
	// History is the earlier generations still inside the restore window,
	// newest first (TrimHistory).
	History []HeadHistory `json:"history"`
}

// HeadCreator is the take that created Head's generation.
type HeadCreator struct {
	LockGeneration int64     `json:"lock_generation"`
	Box            string    `json:"box"`
	IID            string    `json:"iid"`
	Lifetime       string    `json:"lifetime"`
	At             time.Time `json:"at"`
	// Writer is what the generation's snapshots can be trusted for
	// (WriterOneMoment). Absent, 0, is a release from before the number.
	Writer int `json:"writer,omitempty"`
}

// WriterOneMoment is HeadCreator.Writer of a take whose release stores only
// snapshots of one moment, the daily ones and a start's own (#2144): such a
// snapshot is a place its generation can end (generationEnd), uploads or
// not. A take, and only a take's own process, writes its generation, so the
// number stands for every file it holds past the take's copy, which ends at
// StartTXID. The copy may hold an older release's snapshots (generationEnd).
const WriterOneMoment = 1

// record is what h says of gen, its own generation or one in its history;
// the zero entry, whose writer nothing is known of, for any other.
func (h Head) record(gen string) HeadHistory {
	if gen == h.Generation {
		return h.ended(time.Time{})
	}
	for _, e := range h.History {
		if e.Generation == gen {
			return e
		}
	}
	return HeadHistory{}
}

// WriterOf is the Writer of gen, h's generation or one in its history, and 0
// for any other.
func (h Head) WriterOf(gen string) int { return h.record(gen).Writer }

// ended is h's own generation as a history entry, ended at at.
func (h Head) ended(at time.Time) HeadHistory {
	return HeadHistory{Generation: h.Generation, StartTXID: h.StartTXID, StartSnapshot: h.StartSnapshot,
		CreatedAt: h.CreatedBy.At, EndedAt: at, Writer: h.CreatedBy.Writer}
}

// HeadHistory is an earlier generation and the time it stopped being
// current.
type HeadHistory struct {
	Generation string    `json:"generation"`
	StartTXID  uint64    `json:"start_txid"`
	CreatedAt  time.Time `json:"created_at"`
	EndedAt    time.Time `json:"ended_at"`
	Writer     int       `json:"writer,omitempty"` // HeadCreator.Writer
	// StartSnapshot is Head.StartSnapshot.
	StartSnapshot bool `json:"start_snapshot,omitempty"`
	// LeftOut is the highest TXID the generation held when the next start
	// took over, if that start could not use everything up to it
	// (StartPlan.LeftOut); 0 otherwise.
	LeftOut uint64 `json:"left_out,omitempty"`
}

// validate refuses a head that is not version 1 or names a generation that
// is not replicagen.Valid.
func (h Head) validate() error {
	if h.V != HeadVersion {
		return fmt.Errorf("head.json: version %d, want %d", h.V, HeadVersion)
	}
	if h.Generation == replicagen.Root || !replicagen.Valid(h.Generation) {
		return fmt.Errorf("head.json: generation %q is not a generation name", h.Generation)
	}
	if h.Predecessor != "" && !replicagen.Valid(h.Predecessor) {
		return fmt.Errorf("head.json: predecessor %q is not a generation name", h.Predecessor)
	}
	for i, e := range h.History {
		if !replicagen.Valid(e.Generation) {
			return fmt.Errorf("head.json: history[%d] generation %q is not a generation name", i, e.Generation)
		}
	}
	return nil
}

// headKey is loc's head.json key. loc is a location without a trailing
// slash, such as instances/shop.example.com.
func headKey(loc string) (string, error) {
	if loc == "" || strings.HasSuffix(loc, "/") {
		return "", fmt.Errorf("head.json: location %q: want a location without a trailing slash", loc)
	}
	return loc + "/" + headName, nil
}

// ReadHead reads loc's head.json with its ETag. An absent head.json is
// found false and a nil error (the root layout); any other read failure,
// or a body that does not decode, is not version 1 or names an invalid
// generation, is an error and never reads as absent.
func ReadHead(ctx context.Context, st release.Store, loc string) (h Head, etag string, found bool, err error) {
	key, err := headKey(loc)
	if err != nil {
		return Head{}, "", false, err
	}
	body, etag, err := st.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return Head{}, "", false, nil
	}
	if err != nil {
		return Head{}, "", false, fmt.Errorf("head.json: read %s: %w", key, err)
	}
	// Unmarshal checks the whole body is one JSON value: trailing data,
	// even a lone "]" or "}", is an error (Decoder.More misses those).
	if err := json.Unmarshal(body, &h); err != nil {
		return Head{}, "", false, fmt.Errorf("head.json: decode %s: %w", key, err)
	}
	if err := h.validate(); err != nil {
		return Head{}, "", false, fmt.Errorf("%s: %w", key, err)
	}
	return h, etag, true, nil
}

// ErrGenerationsMove refuses a move of a storage-generations host, one
// whose location has head.json: v1 moves only the root layout (spec
// 2026-11-12 region HA storage generations, §6.3). Every move step that
// would list, copy, tombstone or delete such a host's replica asks HasHead
// first and returns an error wrapping this one.
var ErrGenerationsMove = errors.New("moves of a storage-generations host are not supported yet (region HA storage generations, spec §6.3)")

// HasHead reports whether s3://bucket/loc has a head.json, that is,
// whether the host is a storage-generations host: one GET, ReadHead over
// NewFilesStore. Absent is false and a nil error. Any other read failure,
// or a head.json that does not decode or validate, is an error and never
// reads as absent, so a caller never goes on from an unknown answer.
func HasHead(ctx context.Context, bucket, loc, region string) (bool, error) {
	st, err := NewFilesStore(ctx, bucket, region)
	if err != nil {
		return false, err
	}
	_, _, found, err := ReadHead(ctx, st, loc)
	return found, err
}

// PutHead writes loc's head.json and returns its new ETag. ifMatch "" is
// create-only (If-None-Match: *); otherwise it replaces only the head with
// that ETag. A lost race is release.ErrCASConflict. A head that is not
// version 1 or names an invalid generation is refused before any write.
func PutHead(ctx context.Context, st release.Store, loc string, h Head, ifMatch string) (string, error) {
	etag, _, err := PutHeadAt(ctx, st, loc, h, ifMatch)
	return etag, err
}

// PutHeadAt is PutHead, also returning the store's time of the write: the
// response's Date header when st reports one (release.StoreTimer, as the
// production S3Store does), else the zero time. A take's switch uses it as
// retirement's now; the zero time skips retirement (ErrNoStoreTime),
// never falling back to the box's clock.
func PutHeadAt(ctx context.Context, st release.Store, loc string, h Head, ifMatch string) (string, time.Time, error) {
	key, err := headKey(loc)
	if err != nil {
		return "", time.Time{}, err
	}
	body, err := headBody(h)
	if err != nil {
		return "", time.Time{}, err
	}
	var etag string
	var at time.Time
	if tm, ok := st.(release.StoreTimer); ok {
		etag, at, err = tm.PutAt(ctx, key, body, ifMatch)
	} else {
		etag, err = st.Put(ctx, key, body, ifMatch)
	}
	if err != nil {
		return "", time.Time{}, fmt.Errorf("head.json: write %s: %w", key, err)
	}
	return etag, at, nil
}

// headBody is the exact body PutHeadAt writes for h: h validated, with a
// nil history written as [].
func headBody(h Head) ([]byte, error) {
	if err := h.validate(); err != nil {
		return nil, err
	}
	if h.History == nil {
		h.History = []HeadHistory{}
	}
	body, err := json.Marshal(h)
	if err != nil {
		return nil, fmt.Errorf("head.json: encode: %w", err)
	}
	return body, nil
}

// TrimHistory keeps the entries of h whose EndedAt is after now-window, in
// their order (newest first). It returns a new, non-nil slice and never
// changes h.
func TrimHistory(h []HeadHistory, now time.Time, window time.Duration) []HeadHistory {
	cutoff := now.Add(-window)
	out := make([]HeadHistory, 0, len(h))
	for _, e := range h {
		if e.EndedAt.After(cutoff) {
			out = append(out, e)
		}
	}
	return out
}
