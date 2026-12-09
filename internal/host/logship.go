// The log shipping loop — the box-side pump of `carlos logs` (spec
// 2026-08-10-carlos-logs-design.md §5). Producers (the activator's exec
// tees and platform events) buffer into one applog.Sink; every 10s — or
// within ~2s of a platform event, which is what lets `carlos deploy`'s
// timeout window see the wake error — this loop drains it and writes one
// immutable gzipped chunk per app into the deployment bucket. On each hour
// boundary it prunes ITS OWN box subtree per app: hours beyond the age
// floor, then oldest-first beyond the byte cap (sizes ride in the chunk
// keys — applog.ChunkKeySize — so no Store interface change). Both limits
// are the operator's, from host.env (logretention.go). The
// sampler/flush split mirrors metricsLoop for the same reason: the loop
// shares a process with the box's traffic, so it recovers panics and
// disables itself without a bucket rather than taking the box down.
package host

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/release"
)

const (
	logshipTick     = 10 * time.Second
	logshipDebounce = 2 * time.Second // event-poke settle: batch a wake's burst into one PUT
	// logshipMaxPending caps records held across failed flushes, per app.
	// The bucket being unwritable must not grow the agent's heap forever
	// (samplerMaxBuf's reasoning); oldest go first, silently — a box-wide
	// bucket outage is loudly visible elsewhere, and the gap in seq numbers
	// records that something is missing.
	logshipMaxPending = 4096
)

func logshipLoop(sink *applog.Sink, box string) {
	// Same rule as metricsLoop: this loop shares a process with the agent
	// serving traffic — log shipping stopping is a bad day, the box
	// stopping is an outage.
	defer func() {
		if r := recover(); r != nil {
			log.Printf("agent: logship loop panic, log shipping stopped for this process: %v", r)
		}
	}()

	ctx := context.Background()
	// Same store selection as statusLoop/metricsLoop (agent.go's
	// openStatusStore): a bucket wins, and a cut-over fleet box with no bucket
	// ships through the edge's store door instead of going silent.
	//
	// The keys stay UNPREFIXED — deliberately unlike status and metrics, which
	// rebase under CARLOS_STATUS_PREFIX. A log chunk is the app's own data
	// (applog.Prefix = release.AppPrefix + "logs/"), and the console reads it
	// straight from the platform layout (applog.ReadWindow over
	// apps/<sqid>/<app>/logs/**); rebasing under fleets/<name>/ would file a
	// fleet box's logs somewhere `carlos logs` never looks. The door's write
	// ACL admits exactly this shape for the box's own account (aclWrite's
	// segment-exact apps/<sqid>/<app>/logs/** scope).
	s, target, err := openStatusStore(ctx, os.Getenv)
	if err != nil {
		if errors.Is(err, errNoStatusStore) {
			log.Printf("agent: logship loop disabled: neither CARLOS_STATUS_BUCKET nor CARLOS_DEPLOYMENT_BUCKET is set")
		} else {
			log.Printf("agent: logship loop disabled: %v", err)
		}
		return
	}
	ret := logRetentionFromEnv(os.Getenv)
	log.Printf("agent: logship loop armed (10s ticks, event fast-flush), publishing to %s, keeping %s", target, ret)

	ledger := newPruneLedger(applog.FamilyLogs, box, ret)
	pending := make(map[applog.AppKey][]applog.Record)
	frozen := make(logshipFrozen)
	pruned := "" // last hour a prune ran for, "" = not yet
	ticker := time.NewTicker(logshipTick)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
		case <-sink.Wake():
			time.Sleep(logshipDebounce) // let the event's burst finish
		}
		logshipGather(sink, pending, frozen)
		logshipFlush(ctx, s, pending, ledger, frozen)

		if hour := applog.HourOf(time.Now()); hour != pruned {
			// Prune covers every app this box is CURRENTLY holding or has
			// just flushed; an app that stops logging entirely ages out via
			// other boxes' passes or the app's own deletion sweep. An app
			// with nothing to drop pays one ListDirs per hour.
			for _, k := range logshipKnownApps(pending, sink) {
				ledger.prune(ctx, s, k, time.Now())
			}
			pruned = hour
		}
	}
}

// logshipGather drains the sink into pending, enforcing the per-app cap:
// past logshipMaxPending records after a frozen chunk's records, the oldest
// of them go, so what survives a long bucket outage is the freshest tail.
// The frozen chunk's records at the head are never trimmed: the chunk may
// have landed, and it is retried exactly as it was. An app holds at most
// its frozen chunk's records plus logshipMaxPending.
func logshipGather(sink *applog.Sink, pending map[applog.AppKey][]applog.Record, frozen logshipFrozen) {
	for k, recs := range sink.Drain() {
		merged := append(pending[k], recs...)
		keep := 0
		if f := frozen[k]; f != nil && f.n <= len(merged) {
			keep = f.n
		}
		if over := len(merged) - keep - logshipMaxPending; over > 0 {
			merged = append(merged[:keep:keep], merged[keep+over:]...)
		}
		pending[k] = merged
	}
}

// logshipFrozen holds, per app, a chunk that may already be stored, or
// whose key is taken: any write that is not a confirmed delivery (a PUT
// that failed without saying, a conflict whose read-back failed, a
// conflict with other content). Its records stay at the head of the app's
// pending records, and every flush settles it before encoding anything
// newer: re-encoding its records with lines gathered since would make a
// second chunk, under another key, holding the same lines, and every
// reader would count them twice (spec 2026-12-09-logship-hour-cut-design.md
// §2).
type logshipFrozen map[applog.AppKey]*frozenChunk

type frozenChunk struct {
	key         string
	body        []byte
	n           int    // records at the head of pending it holds, all of them
	first, last uint64 // their seqs, to check they are still there
	// attempt is the re-key attempt this body is (0 = the plain encoding).
	// Each attempt after a collision is one more, and never repeats.
	attempt int
}

// logshipMaxRekeys bounds the re-encodings one flush tries for a chunk
// whose keys keep colliding; the next flush goes on from there.
const logshipMaxRekeys = 4

// logshipFlush writes each pending app's records as chunks — create-only,
// each keyed by its batch's first seq, so a retried batch can never
// overwrite a delivered one — and forgets what landed, telling ledger what
// it wrote. The batch is cut at every UTC hour turn of its records' times
// (logshipHourRuns: I1, every record of a chunk lies in its directory's
// hour), and within an hour where applog.EncodeChunks cuts (16 MiB of
// serialised JSONL), so every chunk stays readable by the console's
// decoder (H5-M7). The cut is made afresh from the held batch on every
// flush, so it holds for records held across failed flushes too. A failed
// app keeps the records from its first unwritten chunk on for the next
// round; other apps' flushes proceed regardless.
//
// A chunk whose write is not a confirmed delivery is frozen: the next flush
// settles it (logshipThaw) before anything else of the app's. frozen must
// be the caller's map, kept from flush to flush (logshipLoop keeps one); a
// nil map freezes for this call only, which loses the guarantee, so only a
// test that makes one call passes nil.
func logshipFlush(ctx context.Context, s release.Store, pending map[applog.AppKey][]applog.Record, ledger *pruneLedger, frozen logshipFrozen) {
	if frozen == nil {
		frozen = logshipFrozen{}
	}
	for k, recs := range pending {
		if len(recs) == 0 || strings.HasPrefix(k.App, demo.AppPrefix) {
			delete(pending, k)
			delete(frozen, k)
			continue
		}
		done, ok := logshipThaw(ctx, s, k, recs, ledger, frozen)
		if !ok {
			continue // still unsettled: nothing newer goes before it
		}
	hours:
		for _, hourRun := range logshipHourRuns(recs[done:]) {
			runs, bodies, err := applog.EncodeChunks(hourRun)
			if err != nil { // marshal of our own records — a bug, not a retry case
				log.Printf("agent: logship encode %s/%s: %v (dropping %d records)", k.Acct, k.App, err, len(recs)-done)
				done = len(recs)
				break
			}
			for i, run := range runs {
				key, err := applog.ChunkKey(k.Acct, k.App, run[0].Box, applog.HourOf(run[0].TS), run[0].Seq, len(bodies[i]))
				if err != nil {
					unshippable(applog.FamilyLogs, k, err)
					done = len(recs)
					break hours
				}
				out, err := shipChunk(ctx, s, "logship", key, bodies[i])
				if out == shipFound {
					// Already there, so a prune may have counted it: the
					// next prune sizes what is stored.
					ledger.forget(k)
				}
				if err != nil {
					log.Printf("agent: logship flush %s/%s: %v (%d records held)", k.Acct, k.App, err, len(recs)-done)
					// The Put may have committed all the same; the next
					// prune must walk and size the app, not skip on a total
					// that leaves this chunk out (spec §3.5).
					ledger.forget(k)
					frozen[k] = &frozenChunk{key: key, body: bodies[i], n: len(run), first: run[0].Seq, last: run[len(run)-1].Seq}
					break hours
				}
				if out == shipCreated {
					ledger.wrote(k, key, len(bodies[i]))
				}
				done += len(run)
			}
		}
		if done == len(recs) {
			delete(pending, k)
		} else {
			pending[k] = recs[done:]
		}
	}
}

// logshipThaw settles k's frozen chunk, if it has one, and reports how many
// records at the head of recs it settled and whether the rest may ship.
//
//   - Created by this retry, or found already there byte for byte: its
//     records are delivered. A found one may have been counted by a prune
//     since, so the ledger forgets the app rather than add it again.
//   - Its key holds other content (or more than a chunk could be): every
//     one of its records is re-shipped, in the next re-keyed form
//     (logshipRekey), whose key no earlier attempt used, retried at once a
//     few times and frozen in turn. No line is dropped, and an isolated
//     record cannot stall the app behind an occupied key. Delivery here is
//     at least once: other content at a key only this box writes means
//     another box of the account wrote into this box's folder (the store
//     door allows it), and if that content holds our lines they are read
//     twice (spec §2).
//   - Anything else (a failed PUT, a failed read-back): nothing is known,
//     it stays frozen, and everything behind it waits.
func logshipThaw(ctx context.Context, s release.Store, k applog.AppKey, recs []applog.Record, ledger *pruneLedger, frozen logshipFrozen) (int, bool) {
	f := frozen[k]
	if f == nil {
		return 0, true
	}
	if f.n > len(recs) || recs[0].Seq != f.first || recs[f.n-1].Seq != f.last {
		// Not the records it was made from; gather keeps them, so this
		// cannot happen.
		delete(frozen, k)
		return 0, true
	}
	for tries := 0; ; tries++ {
		out, err := shipChunk(ctx, s, "logship", f.key, f.body)
		switch out {
		case shipCreated:
			ledger.wrote(k, f.key, len(f.body))
			delete(frozen, k)
			return f.n, true
		case shipFound:
			ledger.forget(k)
			delete(frozen, k)
			return f.n, true
		case shipUnknown:
			log.Printf("agent: logship flush %s/%s: %v (%d records held)", k.Acct, k.App, err, len(recs))
			ledger.forget(k)
			return 0, false
		}
		if f.attempt >= logshipMaxRekeyAttempt {
			// Every key up to here was taken by other content: only forged
			// objects get here. Hold the records and say so; a stated
			// limit of the hour-cut spec.
			log.Printf("agent: logship %s/%s: %d re-keyed chunk keys all taken by other content; %d records held until an operator clears them", k.Acct, k.App, f.attempt, len(recs))
			return 0, false
		}
		if tries >= logshipMaxRekeys {
			log.Printf("agent: logship %s/%s: chunk keys keep colliding (attempt %d); %d records held", k.Acct, k.App, f.attempt, len(recs))
			return 0, false
		}
		next, err := logshipRekey(k, f, recs[:f.n])
		if err != nil { // marshal of our own records — a bug, not a retry case
			log.Printf("agent: logship encode %s/%s: %v (%d records held)", k.Acct, k.App, err, len(recs))
			return 0, false
		}
		frozen[k], f = next, next
	}
}

// logshipRekey is the frozen chunk's records, all of them, in re-keyed form
// f.attempt+1: the same JSONL in a gzip stream whose header comment is one
// byte longer for each attempt. Readers only gunzip, so the chunk reads
// the same, but its size, and so its key (first seq and size), strictly
// grows with the attempt: no attempt reuses an earlier one's key.
func logshipRekey(k applog.AppKey, f *frozenChunk, run []applog.Record) (*frozenChunk, error) {
	attempt := f.attempt + 1
	body, err := encodeRekeyed(run, attempt)
	if err != nil {
		return nil, err
	}
	key, err := applog.ChunkKey(k.Acct, k.App, run[0].Box, applog.HourOf(run[0].TS), run[0].Seq, len(body))
	if err != nil {
		return nil, err
	}
	return &frozenChunk{key: key, body: body, n: f.n, first: f.first, last: f.last, attempt: attempt}, nil
}

// logshipMaxRekeyAttempt is the last re-key attempt: the attempt's bytes go
// in a gzip header comment, and Go's gzip reader must find the comment's
// terminating NUL inside its 512-byte header buffer, so a comment of 511
// bytes or more makes a chunk no reader can open.
const logshipMaxRekeyAttempt = 500

// encodeRekeyed is applog.EncodeChunk with a gzip header comment of
// attempt bytes: the same records, a body attempt+1 bytes longer than with
// no comment (the comment and its terminating NUL; the compressed stream
// is the same).
func encodeRekeyed(recs []applog.Record, attempt int) ([]byte, error) {
	var lines bytes.Buffer
	enc := json.NewEncoder(&lines)
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			return nil, err
		}
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Comment = strings.Repeat("r", attempt)
	if _, err := zw.Write(lines.Bytes()); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// logshipHourRuns cuts recs, in order, at every change of the UTC hour of
// their record times, so each run's records share its first record's hour
// (I1). A clock stepped back across an hour turn makes a run of its own.
func logshipHourRuns(recs []applog.Record) [][]applog.Record {
	var out [][]applog.Record
	start := 0
	for i := 1; i <= len(recs); i++ {
		if i == len(recs) || !recs[i].TS.UTC().Truncate(time.Hour).Equal(recs[start].TS.UTC().Truncate(time.Hour)) {
			out = append(out, recs[start:i:i])
			start = i
		}
	}
	return out
}

// shipOutcome is what a chunk write established.
type shipOutcome int

const (
	shipCreated  shipOutcome = iota // this PUT created the object
	shipFound                       // the object was already there, byte for byte: an earlier write landed
	shipCollided                    // the key holds other content, read back (or more than a chunk can be)
	shipUnknown                     // nothing is known: the PUT failed without saying, or the read-back failed
)

// shipChunk writes body at key, create-only, and says what it established.
// A conflict is read back, bounded by the body's own size (sameObject), to
// compare: this very body is one an
// earlier flush delivered and lost the acknowledgement of (encoding is
// deterministic, and the key carries the first seq and the size), so it
// counts as delivered and the caller moves on to the next chunk; without
// this a lost acknowledgement on one chunk of a split batch stranded every
// later chunk behind it for good (H5-M7 review 2). Other content is
// shipCollided, with an error wrapping release.ErrCASConflict. The error
// is nil exactly when the body is stored.
func shipChunk(ctx context.Context, s release.Store, family, key string, body []byte) (shipOutcome, error) {
	_, err := s.Put(ctx, key, body, "")
	if err == nil {
		return shipCreated, nil
	}
	if !errors.Is(err, release.ErrCASConflict) {
		return shipUnknown, err
	}
	same, gerr := sameObject(ctx, s, key, body)
	switch {
	case gerr != nil:
		return shipUnknown, fmt.Errorf("%s chunk %s already exists and could not be read back to compare: %w", family, key, gerr)
	case same:
		return shipFound, nil
	}
	log.Printf("agent: %s chunk %s already exists with other content; not overwritten", family, key)
	return shipCollided, err
}

// sameObject reports whether key holds exactly body. It reads at most one
// byte more than body (streamed where the store can): an object larger
// than the body is other content, and is never read whole into memory.
//
// A read that ends before len(body) bytes proves nothing, so it is
// errReadBackShort (inconclusive: the chunk stays frozen), never a
// collision, which would ship a second copy of a chunk that landed. A
// chunk key names its body's size, so no shipper's object at our key is
// shorter than our body: a short read is a stream that broke, or an
// object no shipper wrote, whose records are held and logged until an
// operator clears it (a stated limit of the hour-cut spec).
func sameObject(ctx context.Context, s release.Store, key string, body []byte) (bool, error) {
	got, err := readBack(ctx, s, key, len(body)+1)
	if err != nil {
		return false, err
	}
	if len(got) < len(body) {
		return false, errReadBackShort
	}
	return bytes.Equal(got, body), nil
}

// readBack reads at most limit bytes of key.
func readBack(ctx context.Context, s release.Store, key string, limit int) ([]byte, error) {
	rc, _, err := release.OpenObject(ctx, s, key)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	got := make([]byte, limit)
	n, err := io.ReadFull(rc, got)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return got[:n], nil
}

// errReadBackShort is a read-back that ended before the size its key names.
var errReadBackShort = errors.New("read-back ended before the size its key names")

// logshipKnownApps is the union of apps with pending records and apps the
// sink has ever buffered for — the prune worklist. A demo app is left off:
// its chunks are never shipped, so listing them would cost requests for nothing.
func logshipKnownApps(pending map[applog.AppKey][]applog.Record, sink *applog.Sink) []applog.AppKey {
	seen := make(map[applog.AppKey]bool)
	var out []applog.AppKey
	for k := range pending {
		if !seen[k] && !strings.HasPrefix(k.App, demo.AppPrefix) {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, k := range sink.Known() {
		if !seen[k] && !strings.HasPrefix(k.App, demo.AppPrefix) {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// unshippableSeen remembers which (family, app) pairs unshippable has
// already reported, so a route that can never ship says so once per
// process rather than every tick. Bounded by the routes a box serves.
var unshippableSeen sync.Map

type unshippableKey struct {
	fam applog.Family
	app applog.AppKey
}

// unshippable reports, once per family and app, that the family's key
// builder refused the app (applog.ErrBadKeySegment): the records are
// dropped, and no write or prune happens for it. The case that put this
// here is a route with no app, filed under its account with an empty app
// name; writing it would make apps/<sqid>//..., which hostops.Apps refuses
// to walk.
func unshippable(fam applog.Family, k applog.AppKey, err error) {
	if _, dup := unshippableSeen.LoadOrStore(unshippableKey{fam, k}, true); dup {
		return
	}
	log.Printf("agent: %s: not shipping for account %q app %q, dropping its records (logged once): %v", fam, k.Acct, k.App, err)
}
