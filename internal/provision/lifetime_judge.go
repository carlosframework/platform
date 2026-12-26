package provision

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"sort"
	"sync"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// Observation is one judged read of a host's record and incarnation slot.
// Present says whether a record body exists; Raw and ETag are the exact body
// and version a caller may act on; Slot and SlotETag are the slot read after
// it. Verdict is the lifetime answer and Err explains a corrupt or unreadable
// one.
type Observation struct {
	Present  bool
	Rec      *Record
	Raw      []byte
	ETag     string
	Slot     *HostIncarnation
	SlotETag string
	Verdict  LifetimeVerdict
	Err      error
}

// LifetimeJudge reads a record and its host incarnation slot and says whether
// the slot still vouches for the record. A nil *LifetimeJudge is the
// claims-on deployment: it reads no slot and judges every record valid.
type LifetimeJudge struct{}

// ErrLifetimeUnreadable marks a lifetime that could not be judged because the
// observation never settled: the slot kept changing under the reads.
var ErrLifetimeUnreadable = errors.New("provision: lifetime could not be judged")

// NewLifetimeJudge returns a judge for a claims-off deployment.
func NewLifetimeJudge() *LifetimeJudge { return &LifetimeJudge{} }

// Observe reads the record before the slot so a retired lifetime cannot
// authorize work with bytes read after its replacement.
func (j *LifetimeJudge) Observe(ctx context.Context, s release.Store, acct, app, host string) Observation {
	_, raw, etag, err := GetRecordRaw(ctx, s, acct, app, host)
	return j.ObserveWith(ctx, s, acct, app, host, raw, etag, err)
}

// ObserveWith consumes a prefetched record as round one. Each retry replaces
// the whole observation, including the bytes and ETags a caller may act on.
func (j *LifetimeJudge) ObserveWith(ctx context.Context, s release.Store, acct, app, host string, raw []byte, etag string, readErr error) Observation {
	var obs Observation
	var previousSlotETag string
	for round := 0; round < 3; round++ {
		if round > 0 {
			_, raw, etag, readErr = GetRecordRaw(ctx, s, acct, app, host)
		}
		obs = Observation{Verdict: LifetimeValid}
		switch {
		case errors.Is(readErr, os.ErrNotExist):
		case readErr != nil && !errors.Is(readErr, ErrRecordCorrupt):
			obs.Verdict, obs.Err = LifetimeUnreadable, readErr
			return obs
		default:
			obs.Present, obs.Raw, obs.ETag = true, raw, etag
			obs.Rec, obs.Err = decodeRecordAt(raw, acct, app, host)
			if obs.Err != nil {
				obs.Verdict = LifetimeCorrupt
			}
		}
		if j == nil {
			return obs
		}
		slot, slotETag, err := ReadHostIncarnation(ctx, s, host)
		obs.Slot, obs.SlotETag = slot, slotETag
		if err != nil {
			obs.Verdict, obs.Err = LifetimeUnreadable, err
			return obs
		}
		if obs.Rec != nil && (obs.Rec.Incarnation > math.MaxInt64 || obs.Rec.MoveSeq > math.MaxInt64) {
			obs.Verdict, obs.Err = LifetimeUnreadable, fmt.Errorf("%s: %w", host, ErrLifetimeExhausted)
			return obs
		}
		if obs.Verdict == LifetimeCorrupt {
			return obs
		}
		if !obs.Present && slot == nil {
			return obs
		}
		if !obs.Present {
			obs.Verdict = LifetimeStale
			return obs
		}
		obs.Verdict = LifetimeOf(obs.Rec, obs.ETag, slot)
		if obs.Verdict == LifetimeValid {
			return obs
		}
		if round > 0 && slotETag == previousSlotETag {
			return obs
		}
		previousSlotETag = slotETag
	}
	obs.Verdict, obs.Err = LifetimeUnreadable, fmt.Errorf("%s: %w", host, ErrLifetimeUnreadable)
	return obs
}

// ObserveInstance is the judge as a domains.InstanceObserver, for the
// catch-all label counts: a record the slot vouches for is live; absent,
// stale or a tombstone is gone; corrupt or unreadable is unknown.
func (j *LifetimeJudge) ObserveInstance(ctx context.Context, s release.Store, acct, app, host string) domains.InstanceVerdict {
	obs := j.Observe(ctx, s, acct, app, host)
	switch {
	case obs.Verdict == LifetimeUnreadable || obs.Verdict == LifetimeCorrupt:
		return domains.InstanceUnknown
	case !obs.Present || obs.Verdict != LifetimeValid || obs.Rec == nil || obs.Rec.Retired:
		return domains.InstanceGone
	}
	return domains.InstanceLive
}

// InstanceObserver is j as a domains.InstanceObserver: nil for a nil judge,
// never a non-nil interface holding a nil judge.
func InstanceObserver(j *LifetimeJudge) domains.InstanceObserver {
	if j == nil {
		return nil
	}
	return j
}

// observationRecord returns the record an observation vouches for, or the
// error a reader should report: the observation's own error for a corrupt or
// unreadable one, os.ErrNotExist for an absent, stale or retired one.
func observationRecord(obs Observation) (*Record, string, error) {
	if obs.Verdict == LifetimeUnreadable || obs.Verdict == LifetimeCorrupt {
		return nil, "", obs.Err
	}
	if !obs.Present || obs.Verdict == LifetimeStale || obs.Rec.Retired {
		return nil, "", os.ErrNotExist
	}
	return obs.Rec, obs.ETag, nil
}

// ReadRecordJudged is GetRecordETag under a judge: a record the slot no longer
// vouches for reads as os.ErrNotExist. A nil judge is GetRecordETag.
func ReadRecordJudged(ctx context.Context, s release.Store, j *LifetimeJudge, acct, app, host string) (*Record, string, error) {
	if j == nil {
		return GetRecordETag(ctx, s, acct, app, host)
	}
	return observationRecord(j.Observe(ctx, s, acct, app, host))
}

// ListRecordsJudged is ListRecords under a judge: stale records are dropped
// silently. A nil judge is ListRecords.
func ListRecordsJudged(ctx context.Context, s release.Store, j *LifetimeJudge, acct, app string, max int) (recs []Record, truncated bool, err error) {
	recs, truncated, _, err = ListRecordsCompleteJudged(ctx, s, j, acct, app, max)
	return recs, truncated, err
}

// ListRecordsCompleteJudged is ListRecordsComplete under a judge: stale
// records are dropped silently and unreadable observations are reported in
// skipped. A nil judge is ListRecordsComplete.
func ListRecordsCompleteJudged(ctx context.Context, s release.Store, j *LifetimeJudge, acct, app string, max int) (recs []Record, truncated bool, skipped []string, err error) {
	if j == nil {
		return ListRecordsComplete(ctx, s, acct, app, max)
	}
	if max < 0 {
		max = 0
	}
	prefix := RecordsPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, false, nil, err
	}
	hosts := recordHosts(keys, prefix)
	sort.Strings(hosts)
	if len(hosts) > max {
		truncated = true
		hosts = hosts[:max]
	}
	for _, host := range hosts {
		obs := j.Observe(ctx, s, acct, app, host)
		if obs.Present && obs.Verdict == LifetimeStale {
			continue
		}
		rec, _, err := observationRecord(obs)
		if err != nil {
			skipped = append(skipped, host)
			continue
		}
		recs = append(recs, *rec)
	}
	return recs, truncated, skipped, nil
}

// RecordEvidenceJudged is the judged sibling of ListRecordsComplete for a
// caller deciding whether an app still lives from its instance records
// (self-serve moves plan 1, Task 4): the records the slot vouches for, and
// unknown when any key could not be judged. Three values per key: a valid
// record is evidence; a stale body, a tombstone or a key gone since the
// listing contributes nothing; an unreadable or corrupt observation, or more
// keys than max, makes the whole answer unknown. A failed listing is an
// error. j must not be nil.
func RecordEvidenceJudged(ctx context.Context, s release.Store, j *LifetimeJudge, acct, app string, max int) (recs []Record, unknown bool, err error) {
	if j == nil {
		return nil, false, errors.New("provision: record evidence needs a lifetime judge")
	}
	if max < 0 {
		max = 0
	}
	prefix := RecordsPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, false, err
	}
	hosts := recordHosts(keys, prefix)
	sort.Strings(hosts)
	if len(hosts) > max {
		unknown = true
		hosts = hosts[:max]
	}
	for _, host := range hosts {
		obs := j.Observe(ctx, s, acct, app, host)
		switch {
		case obs.Verdict == LifetimeUnreadable || obs.Verdict == LifetimeCorrupt:
			unknown = true
		case !obs.Present || obs.Verdict == LifetimeStale || obs.Rec == nil || obs.Rec.Retired:
		default:
			recs = append(recs, *obs.Rec)
		}
	}
	return recs, unknown, nil
}

// ListRecordHosts lists the hosts that have an instance record key under
// acct/app, sorted. It reads no body. IsInstanceRecordKeyOf is its key test.
func ListRecordHosts(ctx context.Context, s release.Store, acct, app string) ([]string, error) {
	prefix := RecordsPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	hosts := recordHosts(keys, prefix)
	sort.Strings(hosts)
	return hosts, nil
}

// IsInstanceRecordKeyOf reports whether key is an instance record key of
// acct/app: <RecordsPrefix>/<host>.json, nothing nested.
func IsInstanceRecordKeyOf(key, acct, app string) bool {
	return len(recordHosts([]string{key}, RecordsPrefix(acct, app))) == 1
}

// ListRecordsStrictJudged is ListRecordsStrict under a judge: stale records
// are dropped silently, a corrupt body is reported in unreadable, and an
// unreadable observation fails the listing. A nil judge is ListRecordsStrict.
func ListRecordsStrictJudged(ctx context.Context, s release.Store, j *LifetimeJudge, acct, app string, max int) (recs []Record, unreadable map[string]bool, err error) {
	if j == nil {
		return ListRecordsStrict(ctx, s, acct, app, max)
	}
	if max < 0 {
		max = 0
	}
	prefix := RecordsPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, nil, fmt.Errorf("provision: list records of %s/%s: %w", acct, app, err)
	}
	hosts := recordHosts(keys, prefix)
	if len(hosts) > max {
		return nil, nil, ErrRecordsTruncated
	}
	sort.Strings(hosts)
	unreadable = map[string]bool{}
	for _, host := range hosts {
		obs := j.Observe(ctx, s, acct, app, host)
		if obs.Verdict == LifetimeCorrupt {
			unreadable[host] = true
			continue
		}
		if !obs.Present || obs.Verdict == LifetimeUnreadable {
			_, _, err := observationRecord(obs)
			return nil, nil, fmt.Errorf("provision: read record %s: %w", RecordKey(acct, app, host), err)
		}
		if obs.Verdict == LifetimeStale {
			continue
		}
		recs = append(recs, *obs.Rec)
	}
	return recs, unreadable, nil
}

// ListAllRecordsStrictJudged is ListAllRecordsStrict under a judge. A nil
// judge is ListAllRecordsStrict. It is ListAllRecordsSelected with no
// selector.
func ListAllRecordsStrictJudged(ctx context.Context, s release.Store, j *LifetimeJudge) (recs []Record, unreadable map[string]bool, err error) {
	recs, _, unreadable, _, err = ListAllRecordsSelected(ctx, s, j, true, nil, nil)
	return recs, unreadable, err
}

// ListAllRecordsStrictJudgedShared is ListAllRecordsStrictJudged listing
// through w (WalkShare): the account set and the apps/ listing come from w
// when it holds them, and a clean listing read here is kept in it. Every
// record and slot is still read here. A nil w is ListAllRecordsStrictJudged.
func ListAllRecordsStrictJudgedShared(ctx context.Context, s release.Store, j *LifetimeJudge, w *WalkShare) (recs []Record, unreadable map[string]bool, err error) {
	recs, _, unreadable, _, err = ListAllRecordsSelected(ctx, s, j, true, w, nil)
	return recs, unreadable, err
}

// ListAllRecordsTolerantJudged is ListAllRecordsTolerant under a judge: stale
// records are dropped silently, a corrupt body leaves complete true, and an
// unreadable observation makes it false. A nil judge is
// ListAllRecordsTolerant.
func ListAllRecordsTolerantJudged(ctx context.Context, s release.Store, j *LifetimeJudge) (recs []Record, complete bool, err error) {
	recs, complete, _, _, err = ListAllRecordsSelected(ctx, s, j, false, nil, nil)
	return recs, complete, err
}

// readAllRecordsJudged is the judged sibling of readAllRecords. A corrupt body
// goes in unreadable and leaves complete true, as it does there; complete is
// false only for an unreadable observation or a partial listing. It lists
// through w (nil: lists itself).
//
// A nil sel is the walk as it always was: a chunk at a time, j.Observe reads
// each key's record then its slot, and the chunk is judged before the next
// is read, so a strict walk failing in a chunk reads nothing past it (the
// §3.3 readers' GETs, unchanged). A non-nil sel reads every listed body
// first, a chunk at a time, then selectForWalk picks the keys to judge, and
// the judge's ObserveWith runs on each selected key's prefetched body, a
// chunk at a time, in key order: the record GET before its slot GET, and no
// slot GET for a skipped key. The log lines and errors are the same either
// way. cov is returned with a strict walk's error on a judged key too (the
// selection was made); an error before the selection returns an empty
// Coverage.
func readAllRecordsJudged(ctx context.Context, s release.Store, j *LifetimeJudge, strict bool, w *WalkShare, sel Selector) (recs []Record, complete bool, unreadable map[string]bool, cov Coverage, err error) {
	complete = true
	unreadable = map[string]bool{}
	known, failedAccts, err := w.accounts(ctx, s)
	if err != nil {
		return nil, false, nil, Coverage{}, err
	}
	if readFailed := len(failedAccts) > 0; readFailed {
		if strict {
			return nil, false, nil, Coverage{}, errors.New("provision: an account manifest could not be read cleanly — refusing to report a partial record set")
		}
		log.Printf("provision: an account manifest could not be read cleanly: that account's records are skipped")
		complete = false
	}
	keys, partial, err := w.subtree(ctx, s, known, "instances/")
	if err != nil {
		return nil, false, nil, Coverage{}, fmt.Errorf("provision: list apps: %w", err)
	}
	if partial {
		if strict {
			return nil, false, nil, Coverage{}, errors.New("provision: an app's records could not be listed — refusing to report a partial record set")
		}
		log.Printf("provision: an app's records could not be listed: they are skipped")
		complete = false
	}
	var recordKeys []string
	for _, key := range keys {
		if _, _, _, ok := ParseRecordKey(key, known); ok {
			recordKeys = append(recordKeys, key)
		}
	}
	// tally folds one judged chunk into recs, complete and unreadable, in key
	// order; a strict walk's first unreadable observation is its error.
	tally := func(part []string, observations map[string]Observation) error {
		for _, key := range part {
			_, _, host, _ := ParseRecordKey(key, known)
			obs := observations[key]
			if obs.Verdict == LifetimeCorrupt {
				log.Printf("provision: skipping record %s: malformed: %v", key, obs.Err)
				unreadable[host] = true
				continue
			}
			if !obs.Present || obs.Verdict == LifetimeUnreadable {
				_, _, err := observationRecord(obs)
				if strict {
					return fmt.Errorf("provision: read record %s: %w", key, err)
				}
				log.Printf("provision: skipping record %s: unreadable: %v", key, err)
				complete = false
				cov.Unread++
				continue
			}
			if obs.Verdict == LifetimeStale {
				continue
			}
			recs = append(recs, *obs.Rec)
		}
		return nil
	}
	if sel == nil {
		// Every key is judged (selectJudged with a nil sel, without the
		// prefetch): read and judge a chunk, then the next.
		cov = newCoverage(len(recordKeys))
		cov.Judged = len(recordKeys)
		for _, part := range chunks(recordKeys) {
			observations := make(map[string]Observation, len(part))
			var mu sync.Mutex
			forEach(part, func(key string) {
				acct, app, host, _ := ParseRecordKey(key, known)
				obs := j.Observe(ctx, s, acct, app, host)
				mu.Lock()
				observations[key] = obs
				mu.Unlock()
			})
			if err := tally(part, observations); err != nil {
				return nil, false, nil, cov, err
			}
		}
		return recs, complete, unreadable, cov, nil
	}
	listed := make([]ListedRecord, 0, len(recordKeys))
	byKey := make(map[string]ListedRecord, len(recordKeys))
	for _, part := range chunks(recordKeys) {
		// Not getEach: that reads nothing under a context already done, and
		// the per-key Observe the nil-sel walk makes always asks the store,
		// so a store that ignores the context (DirStore) must answer alike.
		bodies := make(map[string]fetched, len(part))
		var mu sync.Mutex
		forEach(part, func(key string) {
			body, etag, err := s.Get(ctx, key)
			mu.Lock()
			bodies[key] = fetched{body: body, etag: etag, err: err}
			mu.Unlock()
		})
		for _, key := range part {
			acct, app, host, _ := ParseRecordKey(key, known)
			b := bodies[key]
			lr := ListedRecord{Key: key, Account: acct, App: app, Host: host, Raw: b.body, ETag: b.etag, ReadErr: b.err}
			if b.err == nil {
				lr.Rec, _ = decodeRecordAt(b.body, acct, app, host)
			}
			listed = append(listed, lr)
			byKey[key] = lr
		}
	}
	var judge map[string]bool
	judge, cov = selectForWalk(listed, sel, strict)
	var judgedKeys []string
	for _, key := range recordKeys {
		if judge[key] {
			judgedKeys = append(judgedKeys, key)
		}
	}
	for _, part := range chunks(judgedKeys) {
		observations := make(map[string]Observation, len(part))
		var mu sync.Mutex
		forEach(part, func(key string) {
			lr := byKey[key]
			obs := j.ObserveWith(ctx, s, lr.Account, lr.App, lr.Host, lr.Raw, lr.ETag, lr.ReadErr)
			mu.Lock()
			observations[key] = obs
			mu.Unlock()
		})
		if err := tally(part, observations); err != nil {
			return nil, false, nil, cov, err
		}
	}
	return recs, complete, unreadable, cov, nil
}
