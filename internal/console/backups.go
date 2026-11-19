// What the console knows about an instance's copy (member backups spec
// 2026-11-11 §1): one classifier, shared with `carlos db pull`'s gate, and
// one bounded, memoised read of the copy's position and history.

package console

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/backupswords"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbreads"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
)

// backupClass is what the backups door says about an instance's copy.
type backupClass string

const (
	// backupReplicated: the platform keeps a copy and this console reads it.
	backupReplicated backupClass = backupswords.ClassReplicated
	// backupNoCopy: the platform keeps no copy of this database at all.
	backupNoCopy backupClass = backupswords.ClassNoCopy
	// backupNotShown: a copy may exist, but this console does not show it.
	backupNotShown backupClass = backupswords.ClassNotShown
)

// The reasons a backupsView gives, and its files values: API values
// rather than copy, defined once in backupswords, whose Show turns them
// into the page's and the CLI's words.
const (
	backupReasonNotInstance = backupswords.ReasonNotInstance
	backupReasonOwnAddress  = backupswords.ReasonOwnAddress
	backupReasonNoSleep     = backupswords.ReasonNoSleep
	backupReasonDemo        = backupswords.ReasonDemo
	backupReasonPooled      = backupswords.ReasonPooled
	backupReasonFleet       = backupswords.ReasonFleet
	backupReasonOtherRegion = backupswords.ReasonOtherRegion
	backupReasonNothing     = backupswords.ReasonNothing
	backupReasonTooLarge    = backupswords.ReasonTooLarge
	backupReasonUnavailable = backupswords.ReasonUnavailable

	backupFilesNotCopied = backupswords.FilesNotCopied
	backupFilesNotShown  = backupswords.FilesNotShown
)

// The read's bounds (spec §1, R1-13): files listed across every level,
// the deadline on one read, and how long a read is kept per host.
const (
	backupsMaxFiles = 20000
	backupsDeadline = 10 * time.Second
	backupsMemoTTL  = 5 * time.Minute
	backupsMemoMax  = 1024
)

// replicaIntrinsic is what kind of instance rec is, as far as its copy
// goes, from the record alone: the facts that are true whichever console
// asks. It is the one rule the backups door, resolveReplica and
// dbClassRefusal share (P-6), so they never disagree about an instance.
// The order is fixed: dbreads.ClassRefusal (its reason named from the
// fields it reads, in its order: Kind, Addr or Addrs, HibernateOrDefault;
// a Unit alone is no refusal), then a demo, then replicaPlacement's pool
// and fleet.
func replicaIntrinsic(rec provision.Record) (backupClass, string) {
	if dbreads.ClassRefusal(rec) != "" {
		switch {
		case rec.Kind != "" && rec.Kind != "instance":
			return backupNoCopy, backupReasonNotInstance
		case rec.Addr != "" || len(rec.Addrs) > 0:
			return backupNoCopy, backupReasonOwnAddress
		default:
			return backupNoCopy, backupReasonNoSleep
		}
	}
	if rec.Demo != nil {
		return backupNoCopy, backupReasonDemo
	}
	return replicaPlacement(rec)
}

// replicaPlacement is replicaIntrinsic's placement half: a pooled record's
// data is on the pool box, a fleet-placed one's on the customer's box,
// whatever this console's region. resolveReplica refuses on exactly these,
// whatever the record's class, as it always has.
func replicaPlacement(rec provision.Record) (backupClass, string) {
	if rec.Pool != "" {
		return backupNotShown, backupReasonPooled
	}
	if _, fleet := registry.FleetPlacement(rec.Region); fleet {
		return backupNotShown, backupReasonFleet
	}
	return backupReplicated, ""
}

// classifyBackups is replicaIntrinsic, then the region: the backups door
// reads only copies kept in this console's region, and says not_shown for
// the rest. Region is kept out of replicaIntrinsic because it is not a
// fact about the instance: db pull forwards another region's instance
// (spec §1, R2-2), and that path is untouched.
func classifyBackups(rec provision.Record, consoleRegion string) (backupClass, string) {
	if class, reason := replicaIntrinsic(rec); class != backupReplicated {
		return class, reason
	}
	if rec.Region != consoleRegion {
		return backupNotShown, backupReasonOtherRegion
	}
	return backupReplicated, ""
}

// backupsView is the backups door's answer for one instance (spec §1).
// Files is derived from HABorn: copies of files on disk are not made for
// an instance that is not born HA, and not shown for one that is.
// LastTest is the instance's last accepted restore test (slice 2b), nil
// when there is none; it is never part of the memoised read.
type backupsView struct {
	Class       backupClass      `json:"class"`
	Reason      string           `json:"reason,omitempty"`
	Region      string           `json:"region,omitempty"`
	CopiedTo    *backupsPosition `json:"copied_to,omitempty"`
	HistoryFrom *time.Time       `json:"history_from,omitempty"`
	Files       string           `json:"files"`
	LastTest    *backupsTest     `json:"last_test,omitempty"`
	HABorn      bool             `json:"-"`
}

// backupsTest is the door's last_test (spec §1, B-3, B-4): the accepted
// verdict's result (passed or failed, never unverified), when the test
// reached it (VerifiedAt), the newest change in the copy it restored
// (WrittenAt, when the restore read one), and, on a failure only, whether
// the verify_failed alert reaches an operator (verifyAlertsReach).
type backupsTest struct {
	Result           string     `json:"result"`
	At               time.Time  `json:"at"`
	CopyWrittenAt    *time.Time `json:"copy_written_at,omitempty"`
	OperatorsAlerted bool       `json:"operators_alerted,omitempty"`
}

// backupsPosition is the newest transaction a restore of the copy reaches
// and the time it was written: the last change saved, not a check time.
type backupsPosition struct {
	Transaction uint64    `json:"transaction"`
	WrittenAt   time.Time `json:"written_at"`
}

// backupsFor is what the console knows about rec's copy. A record the
// classifier does not admit is answered from the record alone, and the
// bucket is never touched. An admitted one is read through s.backups: one
// PositionAndHistory over at most backupsMaxFiles files within
// backupsDeadline, one read in flight per host, and a position or a
// too-large answer kept for backupsMemoTTL (readBackups says which).
//
// LastTest is filled after the memo, on the caller's copy, for every
// record replicaIntrinsic calls replicated, in any region: the memo keeps
// only the position, so a test the reader reads shows on the next call.
func (s *Server) backupsFor(ctx context.Context, rec provision.Record) backupsView {
	var v backupsView
	class, reason := classifyBackups(rec, s.cfg.Region)
	switch {
	case class != backupReplicated:
		v = backupsView{Class: class, Reason: reason}
		if reason == backupReasonOtherRegion {
			v.Region = regionlabel.ForCode(rec.Region, s.regionHome(), s.regionNames()).Text
		}
	default:
		v = s.backups.load(ctx, rec.Host, func(ctx context.Context) (backupsView, bool) {
			return s.readBackups(ctx, rec)
		})
	}
	v.HABorn = rec.HA
	v.Files = backupFilesNotCopied
	if v.HABorn {
		v.Files = backupFilesNotShown
	}
	if intrinsic, _ := replicaIntrinsic(rec); intrinsic == backupReplicated {
		v.LastTest = s.lastTest(rec, time.Now())
	}
	return v
}

// lastTest is rec's last accepted restore test as the door says it, nil
// when acceptedTest gives none.
func (s *Server) lastTest(rec provision.Record, now time.Time) *backupsTest {
	tv, ok, _ := s.acceptedTest(rec, now)
	if !ok {
		return nil
	}
	lt := &backupsTest{Result: tv.Result, At: tv.VerifiedAt}
	if !tv.WrittenAt.IsZero() {
		w := tv.WrittenAt
		lt.CopyWrittenAt = &w
	}
	if tv.Result == dbverify.ResultFailed {
		lt.OperatorsAlerted = s.verifyAlertsReach()
	}
	return lt
}

// verifyAlertsReachTTL is how long verifyAlertsReach's answer is kept.
const verifyAlertsReachTTL = time.Minute

// verifyAlertsReachCache is verifyAlertsReach's last answer and when it
// was worked out.
type verifyAlertsReachCache struct {
	mu sync.Mutex
	at time.Time
	ok bool
}

// verifyAlertsReach reports whether a failed restore test's verify_failed
// alert would reach an operator (B-4, R1-5, R2-2), so the page and the CLI
// may say "We've been alerted." True only when the alert engine runs on
// this console (not a host-claim console, with a deployment store), the
// rule is on in the fleet scope, and a connector the rule reaches is a
// confirmed email connector, not suspended, needing re-entry or
// unsubscribed, with a sender to send it (keymail or the mailer, the two
// paths deliver uses). Slack and webhook connectors never count: their
// targets are sealed, and proving one opens would mean decrypting it.
// Nothing is probed and no target is read (alertTarget marks connectors).
// Any store error is false. Local to this feature, not a shared
// eligibility check; kept for verifyAlertsReachTTL.
func (s *Server) verifyAlertsReach() bool {
	now := time.Now()
	c := &s.verifyReach
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && now.Sub(c.at) < verifyAlertsReachTTL && !now.Before(c.at) {
		return c.ok
	}
	c.ok, c.at = s.verifyAlertsReachNow(), now
	return c.ok
}

func (s *Server) verifyAlertsReachNow() bool {
	if s.cfg.HostClaim || s.cfg.Releases == nil || s.store == nil {
		return false
	}
	if s.sendFederated == nil && s.consoleMail == nil {
		return false
	}
	settings, err := s.store.AlertRuleSettings(alertScopeFleet)
	if err != nil {
		log.Printf("console: restore tests: alert rules: %v", err)
		return false
	}
	st, set := settings["verify_failed"]
	if set && !st.Enabled {
		return false
	}
	conns, err := s.store.AlertConnectors(alertScopeFleet)
	if err != nil {
		log.Printf("console: restore tests: alert connectors: %v", err)
		return false
	}
	byID := make(map[int64]alertConnector, len(conns))
	for _, c := range conns {
		byID[c.ID] = c
	}
	for _, id := range alertRuleConnectors(st, conns) {
		c := byID[id]
		if c.Kind == alertConnectorEmail && c.Confirmed && !c.Suspended && !c.NeedsReentry && !c.Unsubscribed {
			return true
		}
	}
	return false
}

// readBackups is one read of rec's copy. keep is true only for an answer
// that is a fact about the copy for the next five minutes: a position read,
// or a copy too large to plan. Nothing replicated yet (a new instance's
// first copy is a minute away) and a failed read are asked again by the
// next caller.
func (s *Server) readBackups(ctx context.Context, rec provision.Record) (v backupsView, keep bool) {
	notShown := func(reason string) backupsView { return backupsView{Class: backupNotShown, Reason: reason} }
	// With host claims on, db pull reads the claim holder's copy, not the
	// hibernate prefix, so reading the prefix here could show the wrong
	// copy. Claims are shelved; answer unavailable rather than resolve one.
	if s.cfg.HostClaim || s.cfg.HibernateBucket == "" || s.dbReplica == nil {
		return notShown(backupReasonUnavailable), false
	}
	prefix, err := s.resolveReplica(rec, rec.Host)
	if err != nil {
		log.Printf("console: backups %s: resolve: %v", rec.Host, err)
		return notShown(backupReasonUnavailable), false
	}
	res, err := s.dbReplica(ctx, prefix, "", time.Time{})
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		// The deadline is the read's whole budget, setup included.
		return notShown(backupReasonTooLarge), true
	case err != nil:
		log.Printf("console: backups %s: replica client: %v", rec.Host, err)
		return notShown(backupReasonUnavailable), false
	}
	plan, from, known, err := dbdoor.PositionAndHistory(ctx, res.Client, backupsMaxFiles)
	switch {
	case errors.Is(err, dbdoor.ErrNothingReplicated):
		return notShown(backupReasonNothing), false
	case errors.Is(err, dbdoor.ErrTooManyFiles), errors.Is(err, context.DeadlineExceeded):
		return notShown(backupReasonTooLarge), true
	case err != nil:
		log.Printf("console: backups %s: read the copy: %v", rec.Host, err)
		return notShown(backupReasonUnavailable), false
	}
	v = backupsView{Class: backupReplicated, CopiedTo: &backupsPosition{Transaction: plan.TXID, WrittenAt: plan.At}}
	if known {
		v.HistoryFrom = &from
	}
	return v, true
}

// backupsMemo holds each host's read for backupsMemoTTL, and the one read
// in flight per host, which every concurrent caller for that host waits on
// rather than starting its own (analyticsMemo's shape). A held view is
// shared and must not be changed; backupsFor copies it by value.
type backupsMemo struct {
	mu       sync.Mutex
	m        map[string]backupsMemoEntry
	inflight map[string]*backupsMemoCall
	// deadline bounds one read (zero: backupsDeadline) and now is the
	// clock (nil: time.Now); both are test seams.
	deadline time.Duration
	now      func() time.Time
}

type backupsMemoEntry struct {
	at time.Time
	v  backupsView
}

type backupsMemoCall struct {
	done    chan struct{}
	v       backupsView
	waiters int // callers waiting on this read, besides the one running it
}

func (c *backupsMemo) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// load is host's view: from the memo when held, else from the read in
// flight for host, else from read, which this caller runs. The read runs
// under its own deadline and not under the caller's cancellation, so a
// caller that goes away does not fail the read for the callers waiting on
// it; the deadline still bounds it. A waiter whose own context ends gives
// up with unavailable.
func (c *backupsMemo) load(ctx context.Context, host string, read func(context.Context) (backupsView, bool)) backupsView {
	now := c.clock()
	c.mu.Lock()
	if e, ok := c.m[host]; ok && now.Sub(e.at) < backupsMemoTTL && !now.Before(e.at) {
		c.mu.Unlock()
		return e.v
	}
	if call, ok := c.inflight[host]; ok {
		call.waiters++
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.v
		case <-ctx.Done():
			return backupsView{Class: backupNotShown, Reason: backupReasonUnavailable}
		}
	}
	if c.inflight == nil {
		c.inflight = map[string]*backupsMemoCall{}
	}
	call := &backupsMemoCall{done: make(chan struct{})}
	c.inflight[host] = call
	deadline := c.deadline
	if deadline <= 0 {
		deadline = backupsDeadline
	}
	c.mu.Unlock()
	keep := false
	defer func() {
		c.mu.Lock()
		delete(c.inflight, host)
		if keep {
			c.putLocked(host, call.v, now)
		}
		c.mu.Unlock()
		close(call.done)
	}()
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deadline)
	defer cancel()
	call.v, keep = read(rctx)
	return call.v
}

// putLocked keeps host's view, read at now. Expired entries go first; past
// backupsMemoMax the oldest goes. c.mu is held.
func (c *backupsMemo) putLocked(host string, v backupsView, now time.Time) {
	if c.m == nil {
		c.m = map[string]backupsMemoEntry{}
	}
	for k, e := range c.m {
		if now.Sub(e.at) >= backupsMemoTTL {
			delete(c.m, k)
		}
	}
	for len(c.m) >= backupsMemoMax {
		oldest := ""
		for k, e := range c.m {
			if oldest == "" || e.at.Before(c.m[oldest].at) {
				oldest = k
			}
		}
		delete(c.m, oldest)
	}
	c.m[host] = backupsMemoEntry{at: now, v: v}
}

// waiting is how many callers wait on host's read in flight (tests).
func (c *backupsMemo) waiting(host string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if call, ok := c.inflight[host]; ok {
		return call.waiters
	}
	return 0
}
