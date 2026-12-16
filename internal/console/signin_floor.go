package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The sign-in gate's floor (spec §8, §4 items 8 and 12, §6.3's cap): what
// set reads about the deployment before it may commit a gate, and the
// channel judge that keeps every system channel at the floor while any gate
// is protected. The lock that spans set's reads through its commit, and the
// two publication interleavings, are set's (Task 13); the judge's half of
// that lock, signinFloorMu (s.signin.floorMu), is taken here.
//
// Every time here is the lifetimes clock (lifetimesNow), pre-flight F1.

// The floor's refusals.
const (
	signinFloorChannelMsg   = "this deployment's %s channel is on %s, below %s. sign-in gates wait until every channel is on %s or later"      // copy: set.floor.channel
	signinFloorBoxMsg       = "box %s runs %s, below %s. every box must run %s or later before a sign-in gate can go on"                       // copy: set.floor.box
	signinFloorNoRelease    = "no release"                                                                                                     // copy: set.floor.box ({release} when none parses)
	signinFloorAmbiguousMsg = "box %s has two reports, so its release is ambiguous. a sign-in gate cannot go on until it has one"              // copy: set.floor.ambiguous
	signinFloorFinishingMsg = "box %s is still finishing an update; try again when it has"                                                     // copy: set.floor.finishing
	signinFloorUnreadMsg    = "the boxes' reports could not all be read. try again in a minute"                                                // copy: set.floor.unread
	signinFloorNoEdgesMsg   = "box %s reports in but has no edges file, so where it serves is unknown. try again in a minute"                  // copy: set.floor.no_edges_file
	signinCapMsg            = "box %s would serve sign-in apps for more than 32 accounts, the most one box can keep up to date within seconds" // copy: set.cap
	signinNoServingBoxMsg   = "no box serves the app's placement (%s), so there is nothing to gate"                                            // copy: set.no_serving_box
	signinJudgeMsg          = "%s cannot move to %s: sign-in gates need %s or later. clear every sign-in gate first"                           // copy: NEW
)

// signinFloorChannelsUnreadMsg is the 503 for a channel listing or pointer
// set could not read: FPR-C07's existing text, which no sign-in string
// covers. copy: NEW (reuses FPR-C07).
const signinFloorChannelsUnreadMsg = consoleFleetCreateUnreadable

// signinCapAccounts is v1's most sign-in accounts per box (spec §6.3, R11.2).
const signinCapAccounts = 32

// errSigninFloorPromotion is a channel publication the sign-in floor's judge
// refused.
var errSigninFloorPromotion = errors.New("sign-in gate floor")

type signinFloorError struct{ msg string }

func (e signinFloorError) Error() string { return e.msg }
func (e signinFloorError) Unwrap() error { return errSigninFloorPromotion }

// signinFloorView is what set's floor reads saw, for the record whose ETag
// it names: every platform box (each judged at the floor), the boxes that
// serve the record (R12.1), and, for every box that may serve it, how many
// accounts' sign-in apps it would then serve (the cap set, §6.3).
type signinFloorView struct {
	ETag    string
	Boxes   []string
	Serving []string
	Cap     map[string]int
}

// signinFloorReads is set's floor (§4 items 8 and 12, §8) for rec, the app's
// one record, read at etag: every router channel pointer at the floor, every
// platform box fresh, unambiguous and at the floor with no rollback below
// it, a nonempty serving set, and no box of the cap set over 32 accounts.
// Unreadable evidence is a 503; everything else it refuses is a 409 naming
// the channel or box. Every call goes through signinReads, so each has
// signinCallWithin of its own inside whatever is left of ctx. The caller holds
// signinFloorMu.
func (s *Server) signinFloorReads(ctx context.Context, rec provision.Record, etag string) (signinFloorView, *signinRefusal) {
	if ref := s.signinChannelFloor(ctx); ref != nil {
		return signinFloorView{}, ref
	}
	files, ref := s.signinBoxFloor(ctx)
	if ref != nil {
		return signinFloorView{}, ref
	}
	view := signinFloorView{ETag: etag, Cap: map[string]int{}}
	for _, f := range files {
		view.Boxes = append(view.Boxes, f.Box)
		if serves, _ := signinServes(f, rec); serves {
			view.Serving = append(view.Serving, f.Box)
		}
	}
	if len(view.Serving) == 0 {
		return signinFloorView{}, &signinRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(signinNoServingBoxMsg, rec.Region)}
	}
	if ref := s.signinCap(ctx, files, rec, view.Cap); ref != nil {
		return signinFloorView{}, ref
	}
	return view, nil
}

// signinChannelFloor is §8 (a): one listing of the router's system pointers
// and one GET per channel pointer, as fleetCreateFloorRefusal reads them
// (release identities skipped, canary/<branch> channels included). A
// pointer below SigninGateFloor, or one that does not parse, refuses
// whatever override it was published with; an absent pointer passes; a
// listing or a read that fails is a 503.
func (s *Server) signinChannelFloor(ctx context.Context) *signinRefusal {
	prefix, _ := strings.CutSuffix(release.SystemPointerKey(release.SystemComponentRouter, ""), ".json")
	st := s.signinReads()
	keys, err := st.List(ctx, prefix)
	if err != nil {
		log.Printf("console: sign-in floor: list %s: %v", prefix, err)
		return &signinRefusal{Status: http.StatusServiceUnavailable, Msg: signinFloorChannelsUnreadMsg}
	}
	var channels []string
	for _, key := range keys {
		if ch, ok := systemChannelOf(prefix, key); ok {
			channels = append(channels, ch)
		}
	}
	sort.Strings(channels)
	floor := release.SigninGateFloor
	for _, ch := range channels {
		p, _, err := release.GetSystemPointer(ctx, st, s.cfg.ReleasePub, release.SystemComponentRouter, ch)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			log.Printf("console: sign-in floor: system pointer %s: %v", ch, err)
			return &signinRefusal{Status: http.StatusServiceUnavailable, Msg: signinFloorChannelsUnreadMsg}
		}
		if !atReleaseFloor(p.Current.Version, floor) {
			return &signinRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(signinFloorChannelMsg, ch, p.Current.Version, floor, floor)}
		}
	}
	return nil
}

// signinRollbackAtFloor: no automatic rollback can put the box below
// SigninGateFloor, because its carlos.prev is absent ("none") or at the
// floor, or its last system apply has finished. RollbackAtReplicaFloor's
// and fleetSizesRollbackAtFloor's predicate, mirrored exactly (§8 rev 8).
// An unknown prev ("") with no apply_finished is neither.
func signinRollbackAtFloor(m *status.BoxMetrics) bool {
	return m != nil && (m.PrevRelease == "none" || atReleaseFloor(m.PrevRelease, release.SigninGateFloor) || m.ApplyFinished)
}

// signinBoxAtFloor is one box report's whole floor judgment, the
// fleetSizesBoxAtFloor shape: its release at SigninGateFloor (a missing or
// unparseable one is below) and no rollback below it. No metrics is not.
func signinBoxAtFloor(m *status.BoxMetrics) bool {
	return m != nil && atReleaseFloor(m.Release, release.SigninGateFloor) && signinRollbackAtFloor(m)
}

// signinBoxFloor is §8 (b), over every platform box, lifetimesBoxFloor's
// rules on the lifetimes clock: one read of the edges files and one of the
// status reports; each edges file's box must have exactly one report, fresh
// and not future-dated (lifetimesBoxReportFresh), with signinBoxAtFloor.
// Incomplete evidence, and a fresh report with no edges file, are 503s. It
// answers the files, sorted by box.
func (s *Server) signinBoxFloor(ctx context.Context) ([]edgesfile.PlacementView, *signinRefusal) {
	now := lifetimesNow()
	st := s.signinReads()
	snap, err := readEdgesSnapshot(ctx, st)
	if err != nil || !snap.Complete {
		log.Printf("console: sign-in floor: the edges files are not complete evidence (error %v)", err)
		return nil, &signinRefusal{Status: http.StatusServiceUnavailable, Msg: signinFloorUnreadMsg}
	}
	reports, complete, err := status.LoadBoxesComplete(ctx, st)
	if err != nil || !complete {
		log.Printf("console: sign-in floor: the status reports are not complete evidence (complete %v, error %v)", complete, err)
		return nil, &signinRefusal{Status: http.StatusServiceUnavailable, Msg: signinFloorUnreadMsg}
	}
	files := snap.Files
	sort.Slice(files, func(i, j int) bool { return files[i].Box < files[j].Box })
	filed := make(map[string]bool, len(files))
	for _, f := range files {
		filed[f.Box] = true
	}
	byLabel := map[string][]status.Box{}
	for _, b := range reports {
		byLabel[b.Label] = append(byLabel[b.Label], b)
	}
	labels := make([]string, 0, len(byLabel))
	for label := range byLabel {
		labels = append(labels, label)
	}
	sort.Strings(labels)
	for _, label := range labels {
		if filed[label] {
			continue
		}
		for _, b := range byLabel[label] {
			if lifetimesBoxReportFresh(b.GeneratedAt, now) {
				log.Printf("console: sign-in floor: box %q reports in but has no edges file", label)
				return nil, &signinRefusal{Status: http.StatusServiceUnavailable, Msg: fmt.Sprintf(signinFloorNoEdgesMsg, label)}
			}
		}
	}
	floor := release.SigninGateFloor
	for _, f := range files {
		rs := byLabel[f.Box]
		switch {
		case len(rs) > 1:
			log.Printf("console: sign-in floor: box %q has more than one status report with its label", f.Box)
			return nil, &signinRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(signinFloorAmbiguousMsg, f.Box)}
		case len(rs) == 0 || !lifetimesBoxReportFresh(rs[0].GeneratedAt, now):
			return nil, &signinRefusal{Status: http.StatusConflict, Msg: msgLifetimesBoxSilent(f.Box)} // copy: set.floor.silent
		}
		m := rs[0].Metrics
		if signinBoxAtFloor(m) {
			continue
		}
		if m == nil || !atReleaseFloor(m.Release, floor) {
			running := signinFloorNoRelease
			if m != nil {
				if _, ok := release.ParseReleaseVersion(m.Release); ok {
					running = m.Release
				}
			}
			return nil, &signinRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(signinFloorBoxMsg, f.Box, running, floor, floor)}
		}
		return nil, &signinRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(signinFloorFinishingMsg, f.Box)}
	}
	return files, nil
}

// signinServes asks the reconciler's own question, provision.BoxServesRecord
// over f's placement (f.Placement, never the cloud Region) and served pools
// (§8 rev 8, "Two sets, one predicate"). serves: both are known, the box
// admits rec, and it declared accepts_inbound true. may: the same with each
// unknown taken in rec's favour (unknown pools as rec's pool, a null
// placement as rec's own), whatever accepts_inbound says. A box whose
// served_pools is known empty serves no pool and is in neither set; it is
// never handed to BoxScope as an empty list, which reads as the shared pool.
func signinServes(f edgesfile.PlacementView, rec provision.Record) (serves, may bool) {
	placement, placed := f.PlacementKnown()
	pools, pooled := f.ServedPools.Pools()
	if pooled && len(pools) == 0 {
		return false, false
	}
	if !placed {
		placement = rec.Region
	}
	if !pooled {
		pools = []string{rec.Pool}
	}
	may = provision.BoxServesRecord(provision.BoxScope{Region: placement, Pools: pools}, rec)
	serves = may && placed && pooled && f.AcceptsInbound != nil && *f.AcceptsInbound
	return serves, may
}

// signinCap is §6.3's cap over the cap set: for every box that may serve
// rec, the distinct accounts among rec's and every protected row's whose
// record that box may serve, written into counts; more than
// signinCapAccounts on any box is a 409 naming the first such box. Each
// protected row's record is one judged read, at most two GETs (its host is
// the one its row holds), signinCapReads at a time; a
// record that is gone, or that its lifetime no longer vouches for, is served
// nowhere, and one that cannot be read, or rows that cannot be listed, are a
// 503.
func (s *Server) signinCap(ctx context.Context, files []edgesfile.PlacementView, rec provision.Record, counts map[string]int) *signinRefusal {
	rows, err := s.store.signinGates(ctx, signinProtectedSQL)
	if err != nil {
		log.Printf("console: sign-in floor: list the protected gates: %v", err)
		return &signinRefusal{Status: http.StatusServiceUnavailable, Msg: signinDoorUnreadMsg}
	}
	rows = slices.DeleteFunc(rows, func(row signinGate) bool {
		return accountSqid(row.AccountID) == rec.Account && row.App == rec.App
	})
	others, err := s.signinCapRecords(ctx, rows)
	if err != nil {
		log.Printf("console: sign-in floor: %v", err)
		return &signinRefusal{Status: http.StatusServiceUnavailable, Msg: signinDoorUnreadMsg}
	}
	for _, f := range files {
		if _, may := signinServes(f, rec); !may {
			continue
		}
		accounts := map[string]bool{rec.Account: true}
		for _, o := range others {
			if _, may := signinServes(f, o); may {
				accounts[o.Account] = true
			}
		}
		counts[f.Box] = len(accounts)
		if len(accounts) > signinCapAccounts {
			return &signinRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(signinCapMsg, f.Box)}
		}
	}
	return nil
}

// signinCapReads is how many of the cap's record reads run at a time. One
// after another, 31 records at two slow GETs each, or more for a record whose
// slot makes the judge read again, would use up set's whole deadline
// (signinSetWithin). Each GET has the wrapper's own limit.
const signinCapReads = 8

// signinCapRecords reads the one record of each app of rows, leaving out
// those that are gone. The first read that fails stops the rest, and so does
// ctx ending, which is an error here however many reads it skipped. No read
// outlives the call.
func (s *Server) signinCapRecords(ctx context.Context, rows []signinGate) ([]provision.Record, error) {
	rctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	read := make([]*provision.Record, len(rows))
	st := s.signinReads()
	forEachLimit(len(rows), signinCapReads, func(i int) {
		if rctx.Err() != nil {
			return
		}
		sqid, app := accountSqid(rows[i].AccountID), rows[i].App
		host := rows[i].Host
		rec, _, err := readRecordIn(rctx, st, sqid, app, host)
		switch {
		case err == nil:
			read[i] = rec
		case !errors.Is(err, os.ErrNotExist):
			stop(fmt.Errorf("read %s/%s's record %s: %w", sqid, app, host, err))
		}
	})
	if rctx.Err() != nil {
		return nil, context.Cause(rctx)
	}
	var recs []provision.Record
	for _, rec := range read {
		if rec != nil {
			recs = append(recs, *rec)
		}
	}
	return recs, nil
}

// signinChannelJudge is the floor's other half (§8, "Channel judge"):
// moving channel to target below SigninGateFloor, or to a version that does
// not parse, is refused while any signin_gates row is protected, with no
// override. The caller holds signinFloorMu. A Server with no database (a
// test's struct literal) holds no gate.
func (s *Server) signinChannelJudge(ctx context.Context, channel, target string) error {
	if atReleaseFloor(target, release.SigninGateFloor) || s.store == nil {
		return nil
	}
	protected, err := s.store.signinAnyProtected(ctx)
	if err != nil {
		return fmt.Errorf("sign-in gate floor: cannot read the sign-in gates: %w", err)
	}
	if protected {
		return signinFloorError{msg: fmt.Sprintf(signinJudgeMsg, channel, target, release.SigninGateFloor)}
	}
	return nil
}

// signinApp is one signin_gates row's app.
type signinApp struct {
	AccountID int64
	App       string
}

// signinAnyProtected reports whether any signin_gates row is protected.
func (s *Store) signinAnyProtected(ctx context.Context) (bool, error) {
	var p bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM signin_gates WHERE `+signinProtectedSQL+`)`).Scan(&p)
	return p, err
}
