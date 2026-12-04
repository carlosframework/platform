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
	"context"
	"errors"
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
	pruned := "" // last hour a prune ran for, "" = not yet
	ticker := time.NewTicker(logshipTick)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
		case <-sink.Wake():
			time.Sleep(logshipDebounce) // let the event's burst finish
		}
		logshipGather(sink, pending)
		logshipFlush(ctx, s, pending, ledger)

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

// logshipGather drains the sink into pending, enforcing the per-app cap —
// oldest first, so what survives a long bucket outage is the freshest tail.
func logshipGather(sink *applog.Sink, pending map[applog.AppKey][]applog.Record) {
	for k, recs := range sink.Drain() {
		merged := append(pending[k], recs...)
		if over := len(merged) - logshipMaxPending; over > 0 {
			merged = merged[over:]
		}
		pending[k] = merged
	}
}

// logshipFlush writes each pending app's records as chunks — create-only,
// each keyed by its batch's first seq, so a retried batch can never
// overwrite a delivered one — and forgets what landed, telling ledger what
// it wrote. The batch is cut where applog.EncodeChunks cuts (16 MiB of
// serialised JSONL), so every chunk stays readable by the console's
// decoder (H5-M7). A failed app keeps the records from its first unwritten
// chunk on for the next round; other apps' flushes proceed regardless.
func logshipFlush(ctx context.Context, s release.Store, pending map[applog.AppKey][]applog.Record, ledger *pruneLedger) {
	for k, recs := range pending {
		if len(recs) == 0 || strings.HasPrefix(k.App, demo.AppPrefix) {
			delete(pending, k)
			continue
		}
		runs, bodies, err := applog.EncodeChunks(recs)
		if err != nil { // marshal of our own records — a bug, not a retry case
			log.Printf("agent: logship encode %s/%s: %v (dropping %d records)", k.Acct, k.App, err, len(recs))
			delete(pending, k)
			continue
		}
		done := 0
		for i, run := range runs {
			key, err := applog.ChunkKey(k.Acct, k.App, run[0].Box, applog.HourOf(run[0].TS), run[0].Seq, len(bodies[i]))
			if err != nil {
				unshippable(applog.FamilyLogs, k, err)
				done = len(recs)
				break
			}
			if err := shipChunk(ctx, s, "logship", key, bodies[i]); err != nil {
				log.Printf("agent: logship flush %s/%s: %v (%d records held)", k.Acct, k.App, err, len(recs)-done)
				// The Put may have committed all the same; the next
				// prune must walk and size the app, not skip on a total
				// that leaves this chunk out (spec §3.5).
				ledger.forget(k)
				break
			}
			ledger.wrote(k, key, len(bodies[i]))
			done += len(run)
		}
		if done == len(recs) {
			delete(pending, k)
		} else {
			pending[k] = recs[done:]
		}
	}
}

// shipChunk writes body at key, create-only. A conflict is a chunk already
// there: when the existing object is this very body, it is one an earlier
// flush delivered and lost the acknowledgement of (encoding is
// deterministic, and the key carries the first seq and the size), so it
// counts as delivered and the caller moves on to the next chunk; otherwise
// the conflict stands and the records stay held. Without this a lost
// acknowledgement on one chunk of a split batch stranded every later chunk
// behind it for good (H5-M7 review 2).
func shipChunk(ctx context.Context, s release.Store, family, key string, body []byte) error {
	_, err := s.Put(ctx, key, body, "")
	if !errors.Is(err, release.ErrCASConflict) {
		return err
	}
	got, _, gerr := s.Get(ctx, key)
	if gerr == nil && bytes.Equal(got, body) {
		return nil
	}
	log.Printf("agent: %s chunk %s already exists with other content; not overwritten", family, key)
	return err
}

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
