// Log retention: how long, and how much, one box keeps of one app's shipped
// chunks (discussion #1024, slice 1). Both chunk families the box prunes,
// logs and errors, follow it (errors spec §3.6: errors follow log
// retention). The operator sets it in host.env; the defaults are what the
// constants were before the settings existed, so an unset box behaves as
// it always did.
//
// The prune no longer sizes every hour every hour. It used to LIST each
// hour it kept on every pass: ~168 LISTs per app per box per hour at 7
// days, ~2,160 at 90. pruneLedger remembers each hour's size after a walk,
// adds what this box's own flushes write, and between walks LISTs only the
// hours it deletes: one ListDirs per app per hour (paginated, 1,000 hours
// a page on S3) plus one List per deleted hour. The walk itself still
// costs one List per kept hour and runs once per process and once a day,
// to correct drift (an ambiguous Put that landed after reporting
// failure): at 90 days that averages ~90 LISTs per app per box per hour,
// against ~2,160 before. These counts are Store calls; a List over more
// than 1,000 keys pages too. Between walks the hourly ListDirs itself is
// skipped when the ledger shows nothing can be dropped (canSkip, S3
// polling part 5 §3.5): an app inside both limits costs no request until
// its oldest hour ages, its total passes the cap, or the daily walk.
package host

import (
	"context"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/release"
)

const (
	logRetentionDaysEnv = "CARLOS_LOG_RETENTION_DAYS"
	logRetentionMBEnv   = "CARLOS_LOG_RETENTION_MB"

	// The ceilings refuse a typo, not a policy: ten years, one TiB per app
	// per box.
	logRetentionMaxDays = 3660
	logRetentionMaxMB   = 1 << 20

	// pruneRewalk is how often the ledger forgets its sizes and LISTs every
	// hour again. Once a day bounds the drift the ledger can carry while
	// keeping the walk's cost to 1/24 of what every pass used to pay.
	pruneRewalk = 24 * time.Hour
)

// logRetention is one box's retention for one app's chunks per family.
type logRetention struct {
	maxAge   time.Duration
	maxBytes int64 // 0 = no byte cap ("off")
}

var defaultLogRetention = logRetention{maxAge: 7 * 24 * time.Hour, maxBytes: 50 << 20}

// logRetentionFromEnv reads the two settings. Each falls back to its default
// on its own when unset or refused, and a refusal is logged: an operator's
// typo must never stop the agent, and must never pass silently either
// (logRejectedAlertOverrides' rule).
func logRetentionFromEnv(getenv func(string) string) logRetention {
	r := defaultLogRetention
	if v := strings.TrimSpace(getenv(logRetentionDaysEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= logRetentionMaxDays {
			r.maxAge = time.Duration(n) * 24 * time.Hour
		} else {
			log.Printf("agent: %s=%q ignored: want whole days, 1-%d; keeping %d days", logRetentionDaysEnv, v, logRetentionMaxDays, int(defaultLogRetention.maxAge/(24*time.Hour)))
		}
	}
	if v := strings.TrimSpace(getenv(logRetentionMBEnv)); v != "" {
		if strings.EqualFold(v, "off") {
			r.maxBytes = 0
		} else if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= logRetentionMaxMB {
			r.maxBytes = int64(n) << 20
		} else {
			log.Printf("agent: %s=%q ignored: want whole MiB, 1-%d, or off; keeping %d", logRetentionMBEnv, v, logRetentionMaxMB, defaultLogRetention.maxBytes>>20)
		}
	}
	return r
}

func (r logRetention) String() string {
	limit := "no byte cap"
	if r.maxBytes > 0 {
		limit = strconv.FormatInt(r.maxBytes>>20, 10) + " MiB per app"
	}
	return strconv.Itoa(int(r.maxAge/(24*time.Hour))) + " days, " + limit
}

// pruneLedger enforces retention for one family on THIS box's subtrees only;
// each box owns what it wrote (logs spec §5). It belongs to one shipping
// loop's goroutine and is not safe for concurrent use.
type pruneLedger struct {
	fam  applog.Family
	box  string
	ret  logRetention
	apps map[applog.AppKey]*hourSizes
}

// hourSizes is what the ledger knows of one app's subtree as of walked plus
// this box's writes since: its hour directories (full prefixes,
// "/"-terminated) and their key-embedded byte totals (only under a byte
// cap; nil without one), the oldest hour name it holds ("" when the last
// listing found none, or dropped them all), and whether a write has been
// recorded since that listing.
type hourSizes struct {
	walked     time.Time
	bytes      map[string]int64
	oldest     string
	wroteSince bool
}

func newPruneLedger(fam applog.Family, box string, ret logRetention) *pruneLedger {
	return &pruneLedger{fam: fam, box: box, ret: ret, apps: map[applog.AppKey]*hourSizes{}}
}

// wrote records a chunk this box's flush has just put. Before the app's
// first walk there is nothing to add to; the walk will LIST it. A nil
// ledger (tests that only flush) ignores it. A write into an hour older than
// the oldest known one (records held through an outage) becomes the oldest,
// so the age check sees it.
func (l *pruneLedger) wrote(k applog.AppKey, key string, size int) {
	if l == nil {
		return
	}
	h := l.apps[k]
	if h == nil {
		return
	}
	i := strings.LastIndexByte(key, '/')
	if i < 0 {
		return
	}
	dir := key[:i+1]
	h.wroteSince = true
	if hour := applog.HourNameOfDir(dir); h.oldest != "" && hour < h.oldest {
		h.oldest = hour
	}
	if h.bytes != nil {
		h.bytes[dir] += int64(size)
	}
}

// forget drops what the ledger knows of k, so the next prune walks and sizes
// it afresh. The shippers call it on any Put error: a Put that reported
// failure may still have committed, and the ledger must not skip on a total
// that leaves that chunk out. A nil ledger ignores it.
func (l *pruneLedger) forget(k applog.AppKey) {
	if l == nil {
		return
	}
	delete(l.apps, k)
}

// canSkip reports whether a listing of k now could drop nothing: the ledger
// walked k within pruneRewalk, and either its oldest known hour is inside
// the age limit and its known total is at or under the byte cap, or the
// last listing found no hours and no write has been recorded since. This
// box is the only writer of its subtree and records every write it makes
// (forgetting the app on an uncertain one); a folder another pass deleted
// only makes the ledger overestimate, which leads to a listing, never to a
// missed drop.
func (l *pruneLedger) canSkip(k applog.AppKey, now time.Time) bool {
	h := l.apps[k]
	if h == nil || now.Sub(h.walked) >= pruneRewalk {
		return false
	}
	if h.oldest == "" {
		return !h.wroteSince
	}
	if applog.HourBefore(h.oldest, now.Add(-l.ret.maxAge)) {
		return false
	}
	if l.ret.maxBytes > 0 {
		var total int64
		for _, n := range h.bytes {
			total += n
		}
		if total > l.ret.maxBytes {
			return false
		}
	}
	return true
}

// prune drops k's hours that are older than the age floor or, oldest first,
// that keep the subtree over the byte cap. Hour granularity. Errors are
// logged and left for the next hourly pass; retention is idempotent. When
// the ledger shows nothing can be dropped (canSkip) it costs no request.
func (l *pruneLedger) prune(ctx context.Context, s release.Store, k applog.AppKey, now time.Time) {
	if l.canSkip(k, now) {
		return
	}
	prefix, err := applog.FamilyBoxPrefix(l.fam, k.Acct, k.App, l.box)
	if err != nil {
		unshippable(l.fam, k, err)
		return
	}
	dirs, err := s.ListDirs(ctx, prefix)
	if err != nil {
		log.Printf("agent: logship prune %s: %v", prefix, err)
		return
	}
	// Hour names are zero-padded UTC, so lexical order is chronological and
	// dirs[0] is the oldest.
	slices.Sort(dirs)

	h := l.apps[k]
	if h == nil || now.Sub(h.walked) >= pruneRewalk {
		delete(l.apps, k)
		h = &hourSizes{walked: now}
		if l.ret.maxBytes > 0 {
			h.bytes = make(map[string]int64, len(dirs))
			for _, dir := range dirs {
				n, ok := l.sizeOf(ctx, s, dir)
				if !ok {
					return // walk again next pass; nothing deleted on a partial view
				}
				h.bytes[dir] = n
			}
		}
		l.apps[k] = h
	} else if h.bytes != nil {
		// Forget hours that are gone (deleted by another pass, such as
		// the app's deletion sweep); size any hour the ledger has not
		// seen. After a walk every write goes through wrote, so the
		// second case is rare.
		listed := make(map[string]bool, len(dirs))
		for _, dir := range dirs {
			listed[dir] = true
			if _, ok := h.bytes[dir]; !ok {
				n, ok := l.sizeOf(ctx, s, dir)
				if !ok {
					return
				}
				h.bytes[dir] = n
			}
		}
		for dir := range h.bytes {
			if !listed[dir] {
				delete(h.bytes, dir)
			}
		}
	}
	sizes := h.bytes
	var total int64
	for _, dir := range dirs {
		total += sizes[dir]
	}
	// The ledger now holds this listing: oldest is its first hour, and each
	// drop below moves it on. A pass that stops early leaves oldest at the
	// hour it could not drop, so the next pass lists again.
	h.oldest, h.wroteSince = "", false

	cutoff := now.Add(-l.ret.maxAge)
	for i, dir := range dirs {
		h.oldest = applog.HourNameOfDir(dir)
		over := l.ret.maxBytes > 0 && total > l.ret.maxBytes
		if !applog.HourBefore(h.oldest, cutoff) && !over {
			break // oldest first: nothing further is droppable
		}
		keys, err := s.List(ctx, dir)
		if err != nil {
			log.Printf("agent: logship prune %s: %v", dir, err)
			return
		}
		for _, key := range keys {
			if err := s.Delete(ctx, key); err != nil {
				log.Printf("agent: logship prune %s: %v", key, err)
				// The hour is half gone; walk again next pass rather than
				// trust a size that no longer matches.
				delete(l.apps, k)
				return
			}
		}
		if sizes != nil {
			total -= sizes[dir]
			delete(sizes, dir)
		}
		if i == len(dirs)-1 {
			h.oldest = "" // every hour dropped
		}
	}
}

// sizeOf LISTs one hour directory and totals its key-embedded sizes.
func (l *pruneLedger) sizeOf(ctx context.Context, s release.Store, dir string) (int64, bool) {
	keys, err := s.List(ctx, dir)
	if err != nil {
		log.Printf("agent: logship prune %s: %v", dir, err)
		return 0, false
	}
	var b int64
	for _, key := range keys {
		if n, ok := applog.ChunkKeySize(key); ok {
			b += n
		}
	}
	return b, true
}
