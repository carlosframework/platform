// The error shipping loop — the box-side pump of the Errors tab (spec
// 2026-09-07-errors-and-analytics-design.md §3.2), shaped exactly like
// logshipLoop: the edge and the activator coalesce into one apperr.Sink;
// every tick this drains it and writes one immutable chunk per app under
// apps/<sqid>/<app>/errors/<box>/<hour>/; on each hour boundary it prunes
// its own subtree with the log retention (§3.6: errors follow log
// retention, age and byte cap).
package host

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/release"
)

const errshipTick = 10 * time.Second

func errshipLoop(sink *apperr.Sink, box string) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("agent: errship loop panic, error shipping stopped for this process: %v", r)
		}
	}()
	ctx := context.Background()
	s, target, err := openStatusStore(ctx, os.Getenv)
	if err != nil {
		if errors.Is(err, errNoStatusStore) {
			log.Printf("agent: errship loop disabled: neither CARLOS_STATUS_BUCKET nor CARLOS_DEPLOYMENT_BUCKET is set")
		} else {
			log.Printf("agent: errship loop disabled: %v", err)
		}
		return
	}
	log.Printf("agent: errship loop armed (10s ticks), publishing to %s", target)

	ledger := newPruneLedger(applog.FamilyErrors, box, logRetentionFromEnv(os.Getenv))
	pending := make(map[applog.AppKey][]apperr.Record)
	pruned := ""
	ticker := time.NewTicker(errshipTick)
	defer ticker.Stop()
	for range ticker.C {
		errshipGather(sink, pending)
		errshipFlush(ctx, s, pending, ledger)
		if hour := applog.HourOf(time.Now()); hour != pruned {
			for _, k := range errshipKnownApps(pending, sink) {
				ledger.prune(ctx, s, k, time.Now())
			}
			pruned = hour
		}
	}
}

// errshipGather drains the sink into pending under the same per-app cap
// logship uses — oldest first.
func errshipGather(sink *apperr.Sink, pending map[applog.AppKey][]apperr.Record) {
	for k, recs := range sink.Drain() {
		merged := append(pending[k], recs...)
		if over := len(merged) - logshipMaxPending; over > 0 {
			merged = merged[over:]
		}
		pending[k] = merged
	}
}

// errshipFlush writes each pending app's records as create-only chunks, cut
// as logshipFlush cuts them, and forgets what landed; a failed app keeps
// the records from its first unwritten chunk on for the next round.
func errshipFlush(ctx context.Context, s release.Store, pending map[applog.AppKey][]apperr.Record, ledger *pruneLedger) {
	for k, recs := range pending {
		if len(recs) == 0 || strings.HasPrefix(k.App, demo.AppPrefix) {
			delete(pending, k)
			continue
		}
		runs, bodies, err := apperr.EncodeChunks(recs)
		if err != nil {
			log.Printf("agent: errship encode %s/%s: %v (dropping %d records)", k.Acct, k.App, err, len(recs))
			delete(pending, k)
			continue
		}
		done := 0
		for i, run := range runs {
			key, err := apperr.ChunkKey(k.Acct, k.App, run[0].Box, apperr.HourOf(run[0].TS), run[0].Seq, len(bodies[i]))
			if err != nil {
				unshippable(applog.FamilyErrors, k, err)
				done = len(recs)
				break
			}
			out, err := shipChunk(ctx, s, "errship", key, bodies[i])
			if err != nil {
				log.Printf("agent: errship flush %s/%s: %v (%d records held)", k.Acct, k.App, err, len(recs)-done)
				// The Put may have committed all the same; the next
				// prune must walk and size the app, not skip on a total
				// that leaves this chunk out (spec §3.5).
				ledger.forget(k)
				break
			}
			if out == shipFound {
				ledger.forget(k) // already there: a prune may have counted it
			} else {
				ledger.wrote(k, key, len(bodies[i]))
			}
			done += len(run)
		}
		if done == len(recs) {
			delete(pending, k)
		} else {
			pending[k] = recs[done:]
		}
	}
}

func errshipKnownApps(pending map[applog.AppKey][]apperr.Record, sink *apperr.Sink) []applog.AppKey {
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
