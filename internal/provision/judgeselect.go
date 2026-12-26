package provision

import (
	"context"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/release"
)

// Judged selection (S3 polling part 4, spec §3.1): a reader that acts on
// only some records reads every body, decides from bodies, keys and local
// state which keys to judge, and reads the incarnation slot of those only.
// A Coverage says what was skipped; a filtered pass certifies nothing about
// the whole set (Coverage.Certifies), which is the one place that rule is
// implemented.

// ListedRecord is one listed record key with its prefetched body. Rec is the
// body decoded at its path (decodeRecordAt), nil when the body did not read
// (ReadErr) or did not decode or disagreed with its path.
type ListedRecord struct {
	Key, Account, App, Host string
	Raw                     []byte
	ETag                    string
	ReadErr                 error
	Rec                     *Record
}

// Selector returns the keys to judge, decided from the whole listing (set
// rules such as "a host named by two keys" or "every key of a selected app"
// need it). It must not read the store. A nil Selector judges every key.
// Whatever it returns, a key whose Rec is nil is judged as today.
type Selector func(listed []ListedRecord) map[string]bool

// Coverage is what a judged walk judged. Skipped holds the keys it did not
// judge; SkippedHosts the hosts none of whose listed keys it judged.
type Coverage struct {
	Listed, Judged int
	Skipped        map[string]bool
	SkippedHosts   map[string]bool
	// Unread counts the listed records a tolerant walk left out because the
	// store did not return them; one that came back and did not parse is in
	// the walk's unreadable instead.
	Unread int

	forcedFiltered bool // ForceFilteredForTest was on when it was made
}

// Filtered reports whether any listed key went unjudged.
func (c Coverage) Filtered() bool { return c.Judged < c.Listed || c.forcedFiltered }

// Certifies reports whether a walk that says complete may stand for the
// whole record set: only a complete walk that judged every key. It is the
// only way any reader turns a judged walk into a whole-set answer.
func (c Coverage) Certifies(complete bool) bool { return complete && !c.Filtered() }

// Skip records key (at host) as not judged. The maps must be non-nil (a
// Coverage from newCoverage); the caller removes from SkippedHosts any host
// one of whose keys was judged, as selectJudged does.
func (c Coverage) Skip(key, host string) {
	c.Skipped[key] = true
	c.SkippedHosts[host] = true
}

func newCoverage(listed int) Coverage {
	return Coverage{Listed: listed, Skipped: map[string]bool{}, SkippedHosts: map[string]bool{}, forcedFiltered: forceFilteredForTest.Load()}
}

var judgeAllForTest, forceFilteredForTest atomic.Bool

// ForceJudgeAllForTest makes every selection judge every key, the "filter
// off" run of a differential test, and returns the restore. Readers whose
// saving is not a Selector consult JudgeAllForced. A TEST SEAM.
func ForceJudgeAllForTest(on bool) (restore func()) {
	old := judgeAllForTest.Swap(on)
	return func() { judgeAllForTest.Store(old) }
}

// JudgeAllForced reports whether ForceJudgeAllForTest is on.
func JudgeAllForced() bool { return judgeAllForTest.Load() }

// ForceFilteredForTest makes every Coverage made while it is on report
// Filtered (so Certifies is false), while still judging what the selector
// chose, and returns the restore. It is for the whole-set gate tests. A TEST
// SEAM.
func ForceFilteredForTest(on bool) (restore func()) {
	old := forceFilteredForTest.Swap(on)
	return func() { forceFilteredForTest.Store(old) }
}

// selectJudged applies sel to listed and adds every key whose body did not
// read or decode; with ForceJudgeAllForTest on (or a nil sel) it judges every
// key. It returns the keys to judge and the Coverage.
func selectJudged(listed []ListedRecord, sel Selector) (judge map[string]bool, cov Coverage) {
	cov = newCoverage(len(listed))
	judge = make(map[string]bool, len(listed))
	all := sel == nil || judgeAllForTest.Load()
	var chosen map[string]bool
	if !all {
		chosen = sel(listed)
	}
	judgedHosts := map[string]bool{}
	for _, lr := range listed {
		if all || chosen[lr.Key] || lr.Rec == nil {
			judge[lr.Key] = true
			judgedHosts[lr.Host] = true
		}
	}
	for _, lr := range listed {
		if !judge[lr.Key] {
			cov.Skip(lr.Key, lr.Host)
		}
	}
	for h := range judgedHosts {
		delete(cov.SkippedHosts, h)
	}
	cov.Judged = len(judge)
	return judge, cov
}

// selectForWalk is selectJudged for a record walk. A strict walk with a
// selector judges every key once any listed body did not read or decode
// (plan R3-1): today's strict walk stops at its first failure in key order,
// so judging only some keys could log a corrupt body, or fail on one, that
// today's walk never reached. This is the one place that rule lives.
func selectForWalk(listed []ListedRecord, sel Selector, strict bool) (map[string]bool, Coverage) {
	if strict && sel != nil {
		for _, lr := range listed {
			if lr.Rec == nil {
				sel = nil
				break
			}
		}
	}
	return selectJudged(listed, sel)
}

// ListAllRecordsSelected is the judged record walk with a selector:
// readAllRecordsJudged with every body prefetched (a chunk at a time) and
// the judge's ObserveWith run on the prefetched body for the selected keys
// only, record before slot. complete, unreadable and a strict walk's error
// are over the judged keys; a skipped key contributes nothing. A nil sel
// prefetches nothing: it reads and judges a chunk at a time, exactly as
// ListAllRecordsStrictJudged and ListAllRecordsTolerantJudged always have,
// with the same GETs, a strict walk stopping at its first failing chunk
// (TestListAllRecordsSelectedNilSelectorStopsAtFailingChunk). A nil judge
// reads no slot and is readAllRecords; its Coverage has Unread alone (nothing
// judged, nothing skipped). w is the WalkShare to list through (nil: list
// here).
func ListAllRecordsSelected(ctx context.Context, s release.Store, j *LifetimeJudge, strict bool, w *WalkShare, sel Selector) (recs []Record, complete bool, unreadable map[string]bool, cov Coverage, err error) {
	if j == nil {
		cov = newCoverage(0)
		recs, complete, unreadable, cov.Unread, err = readAllRecords(ctx, s, strict, w)
		if err != nil {
			return nil, false, nil, Coverage{}, err
		}
		return recs, complete, unreadable, cov, nil
	}
	return readAllRecordsJudged(ctx, s, j, strict, w, sel)
}
