// The operator view's data (member backups slice 2b, Task 6; spec §4):
// per region, the restore tests of every replicated instance, the boxes
// to look at, the instances by class and the rows the platform cannot
// fill yet. Built only from what the console already holds or budgets
// (§9): the instance records (the record view's walk), the restore-test
// reader's copy of every box's record, and one bounded read of the boxes'
// status objects. Nothing polls: a build runs when someone asks, at most
// once every five minutes.

package console

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/plaincopy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

const (
	// fleetBackupsPassedWithin is the "passed in 7 days" tile's window.
	fleetBackupsPassedWithin = 7 * 24 * time.Hour
	// fleetBackupsQuietAfter is how old a box's record may be before a
	// box with sleeping instances is one to look at (B-8).
	fleetBackupsQuietAfter = 36 * time.Hour
	// fleetBackupsBoxWindow keeps status objects written within the
	// roster's window (B-5): a box not seen for 7 days has left.
	fleetBackupsBoxWindow = verifyRosterGone
	// fleetBackupsMaxBoxes caps the status objects one build reads, the
	// newest first.
	fleetBackupsMaxBoxes = 200
	// fleetBackupsMaxBoxBody caps one status object's body.
	fleetBackupsMaxBoxBody = 1 << 20
	// fleetBackupsDeadline bounds one build: the record walk and the
	// status reads.
	fleetBackupsDeadline = 30 * time.Second
	// fleetBackupsOffsiteNoRecord is the off-account row's value while
	// control/offsite.json has no writer (B-9).
	fleetBackupsOffsiteNoRecord = "no_record"
	// fleetBackupsCopiedWithin is the daily copies' "copied in the last 2
	// days" window (plain-backup spec §4.8).
	fleetBackupsCopiedWithin = 48 * time.Hour
)

// fleetBackupsView is /fleet/backups and its JSON. Loaded is false until
// the restore-test reader has listed the records: then no test count, box
// or refusal is given, only the classes. Complete is false when part of
// what it reads could not be read: a record walk that skipped some, a
// status object that did not read, or a box's record that is unreadable.
// A built view is shared by every caller for five minutes and must not be
// modified. NoRecords is true when the reader has loaded and found no
// box's record at all: no box has published a restore test yet.
type fleetBackupsView struct {
	GeneratedAt time.Time `json:"generated_at"`
	Loaded      bool      `json:"loaded"`
	Complete    bool      `json:"complete"`
	NoRecords   bool      `json:"no_records"`
	// Console is the console's own database copy, set as the view is
	// answered (consoleBackupView), never cached with the rest.
	Console *fleetBackupsConsole `json:"console_database,omitempty"`
	Regions []fleetBackupsRegion `json:"regions"`
}

// fleetBackupsRegion is one region, keyed in the records' vocabulary: the
// home is "" (R3-1). Label is the region's name as every other label
// gives it. Offsite is "no_record" (B-9). There is no not-reached figure
// (B-7). Each box to look at appears once: in QuietBoxes (with Unreadable
// set when its record or status object did not read), or else, when it
// is only unreadable, in UnreadableBoxes.
type fleetBackupsRegion struct {
	Region          string              `json:"region"`
	Label           string              `json:"label"`
	Classes         fleetBackupsClasses `json:"classes"`
	Tests           fleetBackupsTests   `json:"tests"`
	QuietBoxes      []fleetBackupsBox   `json:"quiet_boxes"`
	UnreadableBoxes []string            `json:"unreadable_boxes"`
	PrefixRefused   int                 `json:"prefix_refused"`
	Offsite         string              `json:"offsite"`
	Daily           *fleetBackupsDaily  `json:"daily,omitempty"`
}

// fleetBackupsDaily counts the region's replicated instances by their
// daily plain copy (plain-backup spec §4.8), as acceptedPlain picks it
// apart from the restore test's acceptance (a later failed or unverified
// restore keeps the outcome), one count per host: Copied when the last
// attempt copied (ok, or already there) and the copy is from the last 2
// days, else Reasons by the attempt's reason code (plaincopy.Reason). A
// last attempt that copied longer ago is in neither: no row says that,
// and plain_behind's alert does. No plain outcome, or one acceptedPlain
// refuses (another incarnation, a gone box, another prefix, an attempt
// from before the instance's current copy began), is not counted. Nil
// until the region has an outcome to count, so a fleet with no plain
// outcome has no key.
type fleetBackupsDaily struct {
	Copied  int            `json:"copied"`
	Reasons map[string]int `json:"reasons"`
}

// fleetBackupsClasses counts the region's instances by replicaIntrinsic's
// class, with the reason for the two that are not replicated.
type fleetBackupsClasses struct {
	Replicated int            `json:"replicated"`
	NoCopy     map[string]int `json:"no_copy"`
	NotShown   map[string]int `json:"not_shown"`
}

// fleetBackupsTests is over replicated instances only, each instance's
// test as acceptedTest picks it, so the owner and the operator views never
// disagree (R2-4): passed within 7 days, failed (at any age), never tested
// (no accepted test), and the oldest accepted test's time.
type fleetBackupsTests struct {
	PassedWeek  int        `json:"passed_week"`
	Failed      int        `json:"failed"`
	NeverTested int        `json:"never_tested"`
	OldestAt    *time.Time `json:"oldest_at,omitempty"`
}

// fleetBackupsBox is a box to look at (B-8): it has sleeping instances and
// its record is missing (LastRecord nil) or older than 36 hours.
// StatusStale says the box has stopped publishing its status too.
// Unreadable says its record (the last good copy is what LastRecord
// dates) did not read on the reader's last try, so the row carries both
// problems.
type fleetBackupsBox struct {
	Box         string     `json:"box"`
	Name        string     `json:"name"`
	LastRecord  *time.Time `json:"last_record"`
	StatusStale bool       `json:"status_stale"`
	Unreadable  bool       `json:"unreadable"`
}

// loadBoxInventory is the view's own box inventory (R1-3): status.LoadBoxes
// drops objects older than a day, which would hide a box dark for 37
// hours. One ListMod of status/boxes/, the keys modified within 7 days,
// newest first, at most fleetBackupsMaxBoxes; each body at most 1 MiB,
// parsed as a status.Box whose Label is the key's ref (the reader's roster
// joins on the key too). A body that does not read, is too big or does
// not parse is skipped and its ref returned in unreadable, so the view
// can name the box; either, or more keys than the cap, makes complete
// false. A store with no ListMod is listed with List and every key is
// kept. err is the listing failing.
func loadBoxInventory(ctx context.Context, s release.Store, now time.Time) (boxes []status.Box, unreadable []string, complete bool, err error) {
	var keys []string
	if ml, ok := s.(release.ModLister); ok {
		mods, err := ml.ListMod(ctx, verifyRosterPrefix)
		if err != nil {
			return nil, nil, false, err
		}
		cut := now.Add(-fleetBackupsBoxWindow)
		kept := mods[:0:0]
		for _, m := range mods {
			if !m.Mod.Before(cut) {
				kept = append(kept, m)
			}
		}
		sort.SliceStable(kept, func(i, j int) bool {
			if !kept[i].Mod.Equal(kept[j].Mod) {
				return kept[i].Mod.After(kept[j].Mod)
			}
			return kept[i].Key < kept[j].Key
		})
		for _, m := range kept {
			keys = append(keys, m.Key)
		}
	} else {
		if keys, err = s.List(ctx, verifyRosterPrefix); err != nil {
			return nil, nil, false, err
		}
		sort.Strings(keys)
	}
	complete = true
	var refs []string
	var refKeys []string
	for _, key := range keys {
		ref, ok := strings.CutSuffix(strings.TrimPrefix(key, verifyRosterPrefix), ".json")
		if ok && boxself.ValidRef(ref) {
			refs, refKeys = append(refs, ref), append(refKeys, key)
		}
	}
	if len(refKeys) > fleetBackupsMaxBoxes {
		log.Printf("console: fleet backups: %d status objects within 7 days, reading the newest %d", len(refKeys), fleetBackupsMaxBoxes)
		refs, refKeys = refs[:fleetBackupsMaxBoxes], refKeys[:fleetBackupsMaxBoxes]
		complete = false
	}
	for i, key := range refKeys {
		body, _, err := s.Get(ctx, key)
		switch {
		case err != nil:
			log.Printf("console: fleet backups: skipping %s: %v", key, err)
			unreadable, complete = append(unreadable, refs[i]), false
			continue
		case len(body) > fleetBackupsMaxBoxBody:
			log.Printf("console: fleet backups: skipping %s: %d bytes, over %d", key, len(body), fleetBackupsMaxBoxBody)
			unreadable, complete = append(unreadable, refs[i]), false
			continue
		}
		var b status.Box
		if err := json.Unmarshal(body, &b); err != nil {
			log.Printf("console: fleet backups: skipping %s: %v", key, err)
			unreadable, complete = append(unreadable, refs[i]), false
			continue
		}
		b.Label = refs[i]
		boxes = append(boxes, b)
	}
	return boxes, unreadable, complete, nil
}

// fleetBackups is the operator view, built at most once every five
// minutes, with one build in flight that every concurrent caller waits on.
// A failed build is not kept. The view is shared: callers must not modify
// it.
func (s *Server) fleetBackups(ctx context.Context, now time.Time) (fleetBackupsView, error) {
	return s.backupsFleet.load(ctx, now, func(ctx context.Context) (fleetBackupsView, error) {
		return s.buildFleetBackups(ctx, now)
	})
}

// buildFleetBackups is one build. Instances are grouped by rec.Region as
// it is (the home is ""); boxes by their status's region read through
// homeRegionIn, as the team floor reads it, so a home box naming the home
// lands beside the home's instances (R3-1). A box with no status object
// (a fleet box, whose status lives elsewhere) goes under the region its
// record's verdicts name, and under this console's own region when it has
// none to read.
func (s *Server) buildFleetBackups(ctx context.Context, now time.Time) (fleetBackupsView, error) {
	if s.cfg.Releases == nil {
		return fleetBackupsView{}, errors.New("no deployment store")
	}
	r := s.verify.Load()
	v := fleetBackupsView{GeneratedAt: now, Loaded: r != nil && r.Loaded(), Complete: true, Regions: []fleetBackupsRegion{}}
	v.NoRecords = v.Loaded && len(r.Boxes()) == 0

	src, _ := s.recordWalkStore(ctx, s.cfg.Releases)
	// A record that read but would not decode, or named another host, is
	// out of the counts and the denominator: the view is incomplete.
	recs, complete, unreadable, err := provision.ListAllRecordsTolerantUnreadable(ctx, src)
	if err != nil {
		return fleetBackupsView{}, err
	}
	if !complete || len(unreadable) > 0 {
		v.Complete = false
	}

	regions := map[string]*fleetBackupsRegion{}
	region := func(code string) *fleetBackupsRegion {
		if g := regions[code]; g != nil {
			return g
		}
		g := &fleetBackupsRegion{
			Region:          code,
			Label:           regionlabel.ForCode(code, s.regionHome(), s.regionNames()).Text,
			Classes:         fleetBackupsClasses{NoCopy: map[string]int{}, NotShown: map[string]int{}},
			QuietBoxes:      []fleetBackupsBox{},
			UnreadableBoxes: []string{},
			Offsite:         fleetBackupsOffsiteNoRecord,
		}
		regions[code] = g
		return g
	}

	for _, rec := range recs {
		if rec.Retired {
			continue
		}
		g := region(rec.Region)
		class, reason := replicaIntrinsic(rec)
		switch class {
		case backupNoCopy:
			g.Classes.NoCopy[reason]++
			continue
		case backupNotShown:
			g.Classes.NotShown[reason]++
			continue
		}
		g.Classes.Replicated++
		if !v.Loaded {
			continue
		}
		g.countDaily(s.acceptedPlain(rec, now), now)
		tv, ok, prefixRefused := s.acceptedTest(rec, now)
		if prefixRefused {
			g.PrefixRefused++
		}
		if !ok {
			g.Tests.NeverTested++
			continue
		}
		switch {
		case tv.Result == dbverify.ResultFailed:
			g.Tests.Failed++
		case now.Sub(tv.VerifiedAt) <= fleetBackupsPassedWithin:
			g.Tests.PassedWeek++
		}
		if g.Tests.OldestAt == nil || tv.VerifiedAt.Before(*g.Tests.OldestAt) {
			at := tv.VerifiedAt
			g.Tests.OldestAt = &at
		}
	}

	if v.Loaded {
		if !s.fleetBackupsBoxes(ctx, r, now, region) {
			v.Complete = false
		}
	}

	for _, g := range regions {
		sort.Slice(g.QuietBoxes, func(i, j int) bool { return g.QuietBoxes[i].Box < g.QuietBoxes[j].Box })
		sort.Strings(g.UnreadableBoxes)
		v.Regions = append(v.Regions, *g)
	}
	// The home first, then by code.
	sort.Slice(v.Regions, func(i, j int) bool { return v.Regions[i].Region < v.Regions[j].Region })
	return v, nil
}

// countDaily counts one instance's daily plain copy (fleetBackupsDaily):
// p is its outcome as acceptedPlain picks it, nil for none.
func (g *fleetBackupsRegion) countDaily(p *dbverify.PlainOutcome, now time.Time) {
	if p == nil {
		return
	}
	if g.Daily == nil {
		g.Daily = &fleetBackupsDaily{Reasons: map[string]int{}}
	}
	switch plaincopy.Reason(p.LastAttempt) {
	case plaincopy.OK, plaincopy.Exists:
		if !p.LastOKAt.IsZero() && now.Sub(p.LastOKAt) <= fleetBackupsCopiedWithin {
			g.Daily.Copied++
		}
	default:
		g.Daily.Reasons[p.LastAttempt]++
	}
}

// fleetBackupsBoxes adds the box diagnostics (B-8) to the regions: boxes
// with sleeping instances whose record is missing or over 36 hours old,
// and unreadable boxes: a record with Err set (whether or not the reader
// keeps an earlier good copy) or a status object that did not read. A box
// both quiet and unreadable is one QuietBoxes row with Unreadable set;
// one only unreadable is named in UnreadableBoxes, under its status's
// region, else the region its kept record's verdicts name, else this
// console's own. The reader's records are for diagnostics only; tests are
// picked through acceptedTest (R2-4). It reports whether everything read:
// false for an incomplete box inventory or any unreadable box.
func (s *Server) fleetBackupsBoxes(ctx context.Context, r *verifyReader, now time.Time, region func(string) *fleetBackupsRegion) bool {
	ok := true
	records := map[string]verifyBox{}
	unreadable := map[string]bool{}
	for _, b := range r.Boxes() {
		records[b.Ref] = b
		if b.Err != "" && (b.LastSeen.IsZero() || now.Sub(b.LastSeen) <= verifyRosterGone) {
			// A box past the roster (B-5) has left: its record no longer
			// counts.
			unreadable[b.Ref] = true
		}
	}
	boxes, statusUnread, complete, err := loadBoxInventory(ctx, s.cfg.Releases, now)
	if err != nil {
		log.Printf("console: fleet backups: listing %s: %v", verifyRosterPrefix, err)
		ok = false
	}
	if !complete {
		ok = false
	}
	for _, ref := range statusUnread {
		unreadable[ref] = true
	}
	placed := map[string]bool{}
	statusRegion := map[string]string{}
	for _, b := range boxes {
		code := s.homeRegionIn(b.Region)
		statusRegion[b.Label] = code
		if b.Routes.Hibernating <= 0 {
			continue
		}
		rec, held := records[b.Label]
		if held && rec.Err != "" && rec.Rec == nil {
			continue // its record exists but never read: unreadable only
		}
		qb := fleetBackupsBox{Box: b.Label, Name: b.Name, StatusStale: status.BoxStale(b, now, status.SnapshotPeriod), Unreadable: unreadable[b.Label]}
		if held && rec.Rec != nil {
			at := rec.Rec.CheckedAt
			if now.Sub(at) <= fleetBackupsQuietAfter {
				continue
			}
			qb.LastRecord = &at
		}
		g := region(code)
		g.QuietBoxes = append(g.QuietBoxes, qb)
		placed[b.Label] = true
	}
	for ref := range unreadable {
		ok = false
		if placed[ref] {
			continue
		}
		code, known := statusRegion[ref]
		if !known {
			code = verdictsRegion(records[ref].Rec, s.cfg.Region)
		}
		g := region(code)
		g.UnreadableBoxes = append(g.UnreadableBoxes, ref)
	}
	return ok
}

// verdictsRegion is the region rec's verdicts name most (the lowest code
// on a tie), or fallback when rec is nil or names none.
func verdictsRegion(rec *dbverify.Record, fallback string) string {
	if rec == nil || len(rec.Hosts) == 0 {
		return fallback
	}
	n := map[string]int{}
	for _, v := range rec.Hosts {
		n[v.Identity.Region]++
	}
	best, bestN := "", -1
	for code, c := range n {
		if c > bestN || (c == bestN && code < best) {
			best, bestN = code, c
		}
	}
	return best
}

// fleetBackupsMemo holds the last built view for backupsMemoTTL and the
// one build in flight (backupsMemo's shape, with a single key).
type fleetBackupsMemo struct {
	mu       sync.Mutex
	at       time.Time
	v        *fleetBackupsView
	inflight *fleetBackupsCall
}

type fleetBackupsCall struct {
	done    chan struct{}
	v       fleetBackupsView
	err     error
	waiters int // callers waiting on this build, besides the one running it
}

// load is the view: held when built within five minutes of now, else the
// build in flight's, else build's, which this caller runs under its own
// deadline and not the caller's cancellation, so a caller going away does
// not fail it for the ones waiting. A waiter whose own context ends gives
// up with its context's error.
func (c *fleetBackupsMemo) load(ctx context.Context, now time.Time, build func(context.Context) (fleetBackupsView, error)) (fleetBackupsView, error) {
	c.mu.Lock()
	if c.v != nil && now.Sub(c.at) < backupsMemoTTL && !now.Before(c.at) {
		v := *c.v
		c.mu.Unlock()
		return v, nil
	}
	if call := c.inflight; call != nil {
		call.waiters++
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.v, call.err
		case <-ctx.Done():
			return fleetBackupsView{}, ctx.Err()
		}
	}
	call := &fleetBackupsCall{done: make(chan struct{})}
	c.inflight = call
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.inflight = nil
		if call.err == nil {
			v := call.v
			c.v, c.at = &v, now
		}
		c.mu.Unlock()
		close(call.done)
	}()
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fleetBackupsDeadline)
	defer cancel()
	call.v, call.err = build(bctx)
	return call.v, call.err
}

// waiting is how many callers wait on the build in flight (tests).
func (c *fleetBackupsMemo) waiting() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inflight != nil {
		return c.inflight.waiters
	}
	return 0
}
