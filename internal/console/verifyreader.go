package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/release"
)

// The restore-test reader (member backups slice 2b, Task 2): the console's
// copy of every box's restore-drill record, control/verify/<ref>.json, which
// each box publishes for itself (slice 2a). Every surface that shows a
// restore test (the instance page, its door, the CLI, /fleet/backups) reads
// this copy; nothing reads the bucket while rendering.
//
// Request budget (spec §9). At start: one LIST of control/verify/, one GET
// per record and one ListMod of status/boxes/. Then, while the change index
// can vouch, one conditional GET per moved control/verify/<ref> scope (the
// reader never polls the index itself: it reads what the record view's
// polls observed). Every relist, at most every 6 hours: one LIST, one
// ListMod and a conditional GET per known record. With no index, or a watch
// that cannot vouch, only the start and the relists read: never a
// per-minute read. Failures back off to the maximum age: a failed start is
// tried again at the next relist time, a failed record read 6 hours later or
// at the relist, whichever is first. There is no fast retry.
const (
	verifyScopePrefix = "control/verify/"
	// verifyReadMaxAge is the ReadGate's maximum age and the longest relist
	// period.
	verifyReadMaxAge = 6 * time.Hour
	// verifyRecordMax caps one record's body; a bigger one is skipped. The
	// drill fits its record to the same limit (dbverify.RecordMax).
	verifyRecordMax = dbverify.RecordMax
	// verifyRosterGone is how long ago a box may have been last seen
	// before its record is dropped (B-5).
	verifyRosterGone = 7 * 24 * time.Hour
	verifyTick       = time.Minute
	// verifySeenMaxAge prunes the memory of earlier verdicts (B-6).
	verifySeenMaxAge = 30 * 24 * time.Hour
	// verifyRosterPrefix is every box's status object,
	// status/boxes/<ref>.json, under the same ref as its verify record.
	verifyRosterPrefix = "status/boxes/"
)

// verifyBox is one listed record as the reader last read it.
type verifyBox struct {
	Ref string
	// Rec is the record, nil when it has never been read or the last body
	// read was skipped (Err says why). A record that read before and then
	// failed to read keeps its last good Rec, with Err set.
	Rec  *dbverify.Record
	ETag string
	// ReadAt is the last read that answered (changed or not).
	ReadAt time.Time
	// LastSeen is the later of the box's status object's modified time and
	// the record's CheckedAt (B-5). Zero when neither is known.
	LastSeen time.Time
	Err      string
}

// boxVerdict is one box's verdict for a host, with when the box was last
// seen, for the acceptance rule (Task 3).
type boxVerdict struct {
	Box      string
	LastSeen time.Time
	V        dbverify.Verdict
}

// verifyReader keeps the records. tick, start and relist run one at a time
// (op); For, Boxes and Loaded take only mu, which is never held across a
// request.
type verifyReader struct {
	store release.Store
	watch *release.ChangeWatch
	gate  *release.ReadGate
	now   func() time.Time

	op sync.Mutex

	mu         sync.RWMutex
	loaded     bool
	boxes      map[string]*verifyBox // ref -> listed record
	gens       map[string]uint64     // ref -> scope generation captured before its last read that answered
	roster     map[string]time.Time  // ref -> status object modified time
	nextTry    map[string]time.Time  // scope -> no attempt before (R1-2)
	nextStart  time.Time
	nextRelist time.Time
	absentAt   map[string]uint64 // scope -> generation it was read absent at (R1-2)
	gone       map[string]uint64 // ref -> generation when it was last read gone (B-5, R3-3)
	// seen is the memory of earlier reads (B-6): per host, per box, the
	// newest decided verdict read from that box. It outlives the verdict
	// leaving the box's record, so a host reassigned between boxes keeps
	// its last test until the new box tests it. Lost on restart.
	seen           map[string]map[string]dbverify.Verdict
	verdictsByHost map[string][]boxVerdict
	badLogged      map[string]bool // ref + etag of a skipped record already logged
}

func newVerifyReader(store release.Store, watch *release.ChangeWatch, now func() time.Time) *verifyReader {
	if now == nil {
		now = time.Now
	}
	return &verifyReader{
		store:          store,
		watch:          watch,
		gate:           release.NewReadGate(watch, verifyReadMaxAge),
		now:            now,
		boxes:          map[string]*verifyBox{},
		gens:           map[string]uint64{},
		nextTry:        map[string]time.Time{},
		absentAt:       map[string]uint64{},
		gone:           map[string]uint64{},
		seen:           map[string]map[string]dbverify.Verdict{},
		verdictsByHost: map[string][]boxVerdict{},
		badLogged:      map[string]bool{},
	}
}

// verifyRelistPeriod is the maximum age less up to 10%: in (5h24m, 6h],
// never later than the maximum age.
func verifyRelistPeriod() time.Duration {
	return verifyReadMaxAge - rand.N(verifyReadMaxAge/10)
}

// Loaded reports whether a start has listed the records.
func (r *verifyReader) Loaded() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.loaded
}

// For is every verdict the reader holds for host: each listed box's current
// one and each remembered one (B-6) that differs from it. Boxes last seen
// over 7 days ago contribute nothing. The verdicts are unfiltered: the
// acceptance rule (Task 3) decides which count.
func (r *verifyReader) For(host string) []boxVerdict {
	r.mu.RLock()
	defer r.mu.RUnlock()
	src := r.verdictsByHost[host]
	if len(src) == 0 {
		return nil
	}
	return append([]boxVerdict(nil), src...)
}

// Boxes is a copy of every listed record, sorted by ref, for the operator
// view's box diagnostics. Rec is shared and must not be modified.
func (r *verifyReader) Boxes() []verifyBox {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]verifyBox, 0, len(r.boxes))
	for _, b := range r.boxes {
		out = append(out, *b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

// start is the first read: LIST, every record, the roster. The reader is
// loaded only when the LIST succeeds; a failed one is tried again at the
// next relist time.
func (r *verifyReader) start(ctx context.Context) error {
	r.op.Lock()
	defer r.op.Unlock()
	return r.startLocked(ctx, r.now())
}

func (r *verifyReader) startLocked(ctx context.Context, now time.Time) error {
	next := now.Add(verifyRelistPeriod())
	keys, err := r.store.List(ctx, verifyScopePrefix)
	r.mu.Lock()
	r.nextRelist = next
	if err != nil {
		r.nextStart = next
		r.mu.Unlock()
		log.Printf("console: restore tests: listing %s: %v; next try at %s", verifyScopePrefix, err, next.UTC().Format(time.RFC3339))
		return err
	}
	r.mu.Unlock()
	r.refreshRoster(ctx)
	for _, ref := range verifyRefsOf(keys) {
		r.readRef(ctx, ref, now)
	}
	r.mu.Lock()
	r.loaded = true
	r.settleLocked(now)
	r.mu.Unlock()
	return nil
}

// tick is the once-a-minute step. Before the reader is loaded it only
// starts, when the start is due. Then the relist when due, then, while the
// watch can vouch, one conditional read of each moved scope.
func (r *verifyReader) tick(ctx context.Context, now time.Time) {
	r.op.Lock()
	defer r.op.Unlock()
	r.mu.RLock()
	loaded, nextStart, nextRelist := r.loaded, r.nextStart, r.nextRelist
	r.mu.RUnlock()
	if !loaded {
		if !now.Before(nextStart) {
			_ = r.startLocked(ctx, now)
		}
		return
	}
	// The relist first: it marks the gate for every record it reads, so a
	// scope whose maximum age ends on the same minute is read once.
	if !now.Before(nextRelist) {
		r.relistLocked(ctx, now)
	}
	if r.watch == nil || !r.watch.Usable() {
		return
	}
	obs, ok := r.watch.Observed()
	if !ok {
		return
	}
	r.mu.RLock()
	cand := map[string]bool{}
	for ref := range r.boxes {
		cand[ref] = true
	}
	r.mu.RUnlock()
	for scope := range obs {
		if ref, ok := verifyRefOfScope(scope); ok {
			cand[ref] = true
		}
	}
	refs := make([]string, 0, len(cand))
	for ref := range cand {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	read := false
	for _, ref := range refs {
		scope := verifyScopePrefix + ref
		r.mu.RLock()
		absent, isAbsent := r.absentAt[scope]
		goneGen, isGone := r.gone[ref]
		notBefore := r.nextTry[scope]
		r.mu.RUnlock()
		switch {
		case isAbsent && obs[scope] == absent:
			continue // deleted, and nothing has moved since
		case isGone && obs[scope] == goneGen:
			continue // last seen over 7 days ago, and nothing has moved since
		case now.Before(notBefore):
			continue // a failed read backs off (R1-2)
		}
		if _, due := r.gate.Due(scope, now); !due {
			continue
		}
		r.readRef(ctx, ref, now)
		read = true
	}
	if read {
		r.mu.Lock()
		r.settleLocked(now)
		r.mu.Unlock()
	}
}

// relist is the backstop: LIST, drop records no longer listed, refresh the
// roster, conditionally read every listed record except gone ones (read
// again only when their generation moves), prune the memory, and draw the
// next relist time. A failed LIST is logged and waits for the next relist.
func (r *verifyReader) relist(ctx context.Context, now time.Time) {
	r.op.Lock()
	defer r.op.Unlock()
	r.relistLocked(ctx, now)
}

func (r *verifyReader) relistLocked(ctx context.Context, now time.Time) {
	// The observation is taken before the LIST: a record published after
	// the LIST bumps its scope past what is recorded absent here.
	var obs map[string]uint64
	var obsOK bool
	if r.watch != nil {
		obs, obsOK = r.watch.Observed()
	}
	next := now.Add(verifyRelistPeriod())
	keys, err := r.store.List(ctx, verifyScopePrefix)
	r.mu.Lock()
	r.nextRelist = next
	if err != nil {
		r.mu.Unlock()
		log.Printf("console: restore tests: relisting %s: %v; next try at %s", verifyScopePrefix, err, next.UTC().Format(time.RFC3339))
		return
	}
	refs := verifyRefsOf(keys)
	listed := make(map[string]bool, len(refs))
	for _, ref := range refs {
		listed[ref] = true
		delete(r.absentAt, verifyScopePrefix+ref)
	}
	for ref := range r.boxes {
		if !listed[ref] {
			r.dropLocked(ref)
		}
	}
	if obsOK {
		for scope, gen := range obs {
			if ref, ok := verifyRefOfScope(scope); ok && !listed[ref] {
				r.absentAt[scope] = gen
			}
		}
	}
	r.mu.Unlock()

	r.refreshRoster(ctx)
	r.mu.Lock()
	r.settleLocked(now) // gone-ness from the fresh roster before deciding reads
	r.mu.Unlock()
	for _, ref := range refs {
		r.mu.RLock()
		goneGen, isGone := r.gone[ref]
		r.mu.RUnlock()
		if isGone && (!obsOK || obs[verifyScopePrefix+ref] == goneGen) {
			continue
		}
		r.readRef(ctx, ref, now)
	}
	r.mu.Lock()
	for host, byBox := range r.seen {
		for ref, v := range byBox {
			if now.Sub(v.VerifiedAt) > verifySeenMaxAge {
				delete(byBox, ref)
			}
		}
		if len(byBox) == 0 {
			delete(r.seen, host)
		}
	}
	r.settleLocked(now)
	r.mu.Unlock()
}

// refreshRoster reads every box's status object's modified time with one
// ListMod. A store without ListMod, or a failed one, keeps the roster it had:
// a box whose status cannot be read falls back to its record's CheckedAt.
func (r *verifyReader) refreshRoster(ctx context.Context) {
	ml, ok := r.store.(release.ModLister)
	if !ok {
		return
	}
	mods, err := ml.ListMod(ctx, verifyRosterPrefix)
	if err != nil {
		log.Printf("console: restore tests: listing %s: %v; box last-seen times keep the last listing", verifyRosterPrefix, err)
		return
	}
	roster := make(map[string]time.Time, len(mods))
	for _, km := range mods {
		ref, ok := strings.CutSuffix(strings.TrimPrefix(km.Key, verifyRosterPrefix), ".json")
		if ok && boxself.ValidRef(ref) {
			roster[ref] = km.Mod
		}
	}
	r.mu.Lock()
	r.roster = roster
	r.mu.Unlock()
}

// readRef reads ref's record once, conditionally on the ETag held, and
// marks the gate. Absent: the record and its remembered verdicts leave, and
// the scope is read again only when its generation moves. Failed: the
// record keeps what it had, and the next attempt waits 6 hours or for the
// relist (R1-2). The caller settles the index.
func (r *verifyReader) readRef(ctx context.Context, ref string, now time.Time) {
	scope := verifyScopePrefix + ref
	gen, _ := r.gate.Due(scope, now) // captured before the read
	r.mu.RLock()
	var etag string
	if b := r.boxes[ref]; b != nil {
		etag = b.ETag
	}
	r.mu.RUnlock()

	body, newETag, changed, err := r.fetch(ctx, verifyScopePrefix+ref+".json", etag)

	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case errors.Is(err, os.ErrNotExist):
		r.dropLocked(ref)
		r.absentAt[scope] = gen
		r.gate.Mark(scope, gen, now, true)
		return
	case err != nil:
		b := r.boxLocked(ref)
		b.Err = err.Error()
		until := now.Add(verifyReadMaxAge)
		if !r.nextRelist.IsZero() && r.nextRelist.Before(until) {
			until = r.nextRelist
		}
		r.nextTry[scope] = until
		// gens keeps the generation of the last read that answered, so
		// a gone box whose moved scope failed to read stays moved and is
		// retried after the backoff.
		r.gate.Mark(scope, gen, now, false)
		log.Printf("console: restore tests: reading %s: %v; next try at %s", scope+".json", err, until.UTC().Format(time.RFC3339))
		return
	}
	r.gens[ref] = gen
	delete(r.nextTry, scope)
	delete(r.absentAt, scope)
	r.gate.Mark(scope, gen, now, true)
	b := r.boxLocked(ref)
	b.ReadAt = now
	if !changed {
		// The body held is still the bucket's: a good record clears an
		// earlier read error; a skipped one keeps its reason.
		if b.Rec != nil {
			b.Err = ""
		}
		return
	}
	b.ETag = newETag
	rec, why := parseVerifyRecord(ref, body)
	if why != "" {
		b.Rec, b.Err = nil, why
		if key := ref + "\x00" + newETag; !r.badLogged[key] {
			r.badLogged[key] = true
			log.Printf("console: restore tests: skipping %s (etag %s): %s", scope+".json", newETag, why)
		}
		return
	}
	b.Rec, b.Err = rec, ""
	for host, v := range rec.Hosts {
		if v.Result != dbverify.ResultPassed && v.Result != dbverify.ResultFailed {
			continue
		}
		byBox := r.seen[host]
		if byBox == nil {
			byBox = map[string]dbverify.Verdict{}
			r.seen[host] = byBox
		}
		cur, had := byBox[ref]
		if !had || v.VerifiedAt.After(cur.VerifiedAt) || (v.VerifiedAt.Equal(cur.VerifiedAt) && v.Result == dbverify.ResultFailed) {
			byBox[ref] = v
		}
	}
}

// fetch is one conditional GET, or a plain one from a store without the
// conditional read.
func (r *verifyReader) fetch(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	if g, ok := r.store.(release.ConditionalGetter); ok {
		body, newETag, changed, err := g.GetIfChanged(ctx, key, etag)
		if !errors.Is(err, errors.ErrUnsupported) {
			return body, newETag, changed, err
		}
	}
	body, newETag, err := r.store.Get(ctx, key)
	if err != nil {
		return nil, "", false, err
	}
	if etag != "" && newETag == etag {
		return nil, etag, false, nil
	}
	return body, newETag, true, nil
}

// parseVerifyRecord returns ref's record, or why it is skipped: over 4 MiB,
// not JSON, not version 2, or another box's record under ref's key.
func parseVerifyRecord(ref string, body []byte) (*dbverify.Record, string) {
	if len(body) > verifyRecordMax {
		return nil, fmt.Sprintf("record is %d bytes, over the %d-byte limit", len(body), verifyRecordMax)
	}
	var rec dbverify.Record
	if err := json.Unmarshal(body, &rec); err != nil {
		return nil, "record does not parse: " + err.Error()
	}
	if rec.V != 2 {
		return nil, fmt.Sprintf("record version %d, want 2", rec.V)
	}
	if rec.Box != ref {
		return nil, fmt.Sprintf("record names box %q under %q's key", rec.Box, ref)
	}
	return &rec, ""
}

func (r *verifyReader) boxLocked(ref string) *verifyBox {
	b := r.boxes[ref]
	if b == nil {
		b = &verifyBox{Ref: ref}
		r.boxes[ref] = b
	}
	return b
}

// dropLocked forgets a record that is no longer in the bucket, and every
// verdict remembered from it.
func (r *verifyReader) dropLocked(ref string) {
	delete(r.boxes, ref)
	delete(r.gens, ref)
	delete(r.gone, ref)
	delete(r.nextTry, verifyScopePrefix+ref)
	for host, byBox := range r.seen {
		delete(byBox, ref)
		if len(byBox) == 0 {
			delete(r.seen, host)
		}
	}
}

// settleLocked recomputes every box's last-seen time and gone-ness (B-5)
// and rebuilds the host index. A box is gone once it has read and was last
// seen over 7 days ago; it is remembered with the generation of its last
// read. A box never read is never gone: its CheckedAt is unknown.
func (r *verifyReader) settleLocked(now time.Time) {
	for ref, b := range r.boxes {
		seen := r.roster[ref]
		if b.Rec != nil && b.Rec.CheckedAt.After(seen) {
			seen = b.Rec.CheckedAt
		}
		b.LastSeen = seen
		if b.ETag != "" && !seen.IsZero() && now.Sub(seen) > verifyRosterGone {
			r.gone[ref] = r.gens[ref]
		} else {
			delete(r.gone, ref)
		}
	}
	idx := map[string][]boxVerdict{}
	for ref, b := range r.boxes {
		if _, g := r.gone[ref]; g || b.Rec == nil {
			continue
		}
		for host, v := range b.Rec.Hosts {
			idx[host] = append(idx[host], boxVerdict{Box: ref, LastSeen: b.LastSeen, V: v})
		}
	}
	for host, byBox := range r.seen {
		for ref, v := range byBox {
			b := r.boxes[ref]
			if b == nil {
				continue
			}
			if _, g := r.gone[ref]; g {
				continue
			}
			if b.Rec != nil {
				if cur, ok := b.Rec.Hosts[host]; ok && sameVerdict(cur, v) {
					continue
				}
			}
			idx[host] = append(idx[host], boxVerdict{Box: ref, LastSeen: b.LastSeen, V: v})
		}
	}
	for _, bvs := range idx {
		sort.Slice(bvs, func(i, j int) bool {
			if bvs[i].Box != bvs[j].Box {
				return bvs[i].Box < bvs[j].Box
			}
			return bvs[i].V.VerifiedAt.Before(bvs[j].V.VerifiedAt)
		})
	}
	r.verdictsByHost = idx
}

// sameVerdict reports whether a remembered verdict adds nothing beside a
// box's current one: every field a surface shows or the acceptance rule
// checks is the same. Anything else stays a separate candidate, so a
// replacement the rule refuses never hides a remembered one it accepts.
// Bookkeeping (attempt stamps, streaks, detail text) is not compared.
// The plain outcome is compared by its contents (samePlain), since
// /fleet/backups counts it. TestSameVerdictComparesAcceptanceFields
// classifies every field.
func sameVerdict(a, b dbverify.Verdict) bool {
	return a.Result == b.Result && a.Reason == b.Reason && a.Identity == b.Identity &&
		a.Prefix == b.Prefix && a.BracketOpenedAt.Equal(b.BracketOpenedAt) &&
		a.VerifiedAt.Equal(b.VerifiedAt) && a.WrittenAt.Equal(b.WrittenAt) &&
		samePlain(a.Plain, b.Plain)
}

// samePlain reports whether two plain outcomes say the same, whatever
// their pointers: both none, or every field equal (times by instant).
func samePlain(a, b *dbverify.PlainOutcome) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.LastOKAt.Equal(b.LastOKAt) && a.LastOKKey == b.LastOKKey && a.LastOKTimeKnown == b.LastOKTimeKnown &&
		a.LastAttemptAt.Equal(b.LastAttemptAt) && a.LastAttempt == b.LastAttempt && a.FailedDays == b.FailedDays &&
		a.Prefix == b.Prefix && a.BracketOpenedAt.Equal(b.BracketOpenedAt)
}

// verifyRefsOf is the box refs of listed keys: control/verify/<ref>.json
// with a ref boxself.ValidRef accepts, sorted. Anything else is not a box's
// record and is never read.
func verifyRefsOf(keys []string) []string {
	var out []string
	for _, key := range keys {
		rest, ok := strings.CutPrefix(key, verifyScopePrefix)
		if !ok {
			continue
		}
		ref, ok := strings.CutSuffix(rest, ".json")
		if ok && boxself.ValidRef(ref) {
			out = append(out, ref)
		}
	}
	sort.Strings(out)
	return out
}

// verifyRefOfScope is the ref of a control/verify/<ref> change scope.
func verifyRefOfScope(scope string) (string, bool) {
	ref, ok := strings.CutPrefix(scope, verifyScopePrefix)
	if !ok || !boxself.ValidRef(ref) {
		return "", false
	}
	return ref, true
}

// StartVerifyReader builds the restore-test reader, publishes it in
// s.verify before returning (R2-3), and starts its once-a-minute tick until
// ctx ends. Not on a console without a deployment store, nor on a
// host-claim console. watch is the record view's change watch, nil when the
// index is not armed (start and relists only). Call it once, before the
// server listens; a second call is a no-op. The returned channel closes
// when the tick has stopped (at once when none was started), so the
// console's stop can wait for it.
func (s *Server) StartVerifyReader(ctx context.Context, watch *release.ChangeWatch) <-chan struct{} {
	done := make(chan struct{})
	if s.cfg.Releases == nil || s.cfg.HostClaim {
		close(done)
		return done
	}
	r := newVerifyReader(s.cfg.Releases, watch, time.Now)
	if !s.verify.CompareAndSwap(nil, r) {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		for {
			tctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
			r.tick(tctx, r.now())
			cancel()
			select {
			case <-ctx.Done():
				return
			case <-time.After(verifyTick):
			}
		}
	}()
	return done
}
