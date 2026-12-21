package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"

	"golang.org/x/crypto/bcrypt"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// Instance restore (#658, spec docs/superpowers/specs/2026-11-07-instance-
// restore-658-design.md §3-§4; plan "The admission table"). One function,
// restoreProof, decides every restore: the create door's early call, the
// mark step's deciding call and C2 all ask it, and nothing else does.

// The approved strings (docs/superpowers/notes/instance-restore-658-copy.json).
func msgRestoreUnchecked(host string) string { // R1
	return "Could not check whether " + host + " can be restored. Try again."
}

func msgRestoreUnavailable(host string) string { // R2
	return host + " can't be restored on this platform yet. Ask an operator."
}

func msgRestoreEarlierApp(host, app string) string { // R4
	return host + " belonged to an earlier app named " + app + ", so it can't be restored into this one."
}

func msgRestoreRegion(host, region string) string { // R5
	return host + " can only be restored from the console in " + region + "."
}

func msgRestoreStaging(host string) string { // R6
	return host + " has a move's copy waiting, so it can't be restored. Ask an operator."
}

func msgRestoreNotPlain(host string) string { // R7
	return host + " can't be restored: restore works for plain instances only."
}

func msgRestoreTooOld(host string) string { // R8
	return host + " was created or deleted before restore was available, so it can't be restored."
}

// msgRestoreHint is C2: S1's text for an ordinary create when a restore of
// the same request would pass both stages.
func msgRestoreHint(host string) string { // C2
	return host + " held this app's data before. To bring it back, create it with --restore."
}

// msgInstanceExists is the create door's own answer to a record that
// already stands under its key.
func msgInstanceExists(host string) string {
	return "instance " + host + " already exists"
}

// restoreAsk is one restore as the proof needs it. Account is the account's
// sqid (the identifier the mark, slot, allocations and retirements hold;
// Task 1 note §3) and AccountID its numeric id, the key of its apps row.
// Lifetime is the app's current apps.lifetime, as the door read it
// (AppLife(AccountID, App)). Region is the request's, normalized with
// homeRegionIn, so naming the home region is "", and RegionSpecified says
// whether the request named one at all: "" with it set is the home region
// named, not a region left out. Kind, Role and Addrs are
// the request's; Placement is appPlacement's answer and Pool the manifest's
// pool. Shape is nil at the door's early call and the record actually being
// written at the deciding call.
type restoreAsk struct {
	Account, App, Lifetime, Host, Region string
	RegionSpecified                      bool
	AccountID                            int64
	Kind, Role, Placement, Pool          string
	Addrs                                []string
	Shape                                *provision.Record
	From, Import                         bool
}

// restoreVerdict is the proof's answer.
//
//   - Owner false: the mark or the slot does not name the account and app,
//     and the door answers S1 (Refusal carries it), unless Refusal is R1 (a
//     source could not be read). Another owner never sees anything else.
//   - Duplicate: the owner's valid record stands under the key; Refusal is
//     the create's ordinary "instance <host> already exists" (409).
//   - Otherwise Refusal nil is eligible: Region is the record region to
//     write (the stored body's, "" for home), RetirementOp the retirement
//     restored, and Body the record as it was retired. Any other Refusal is
//     the owner's detailed answer: R1, R2 or R4 to R8.
type restoreVerdict struct {
	Owner, Duplicate bool
	Refusal          *doorRefusal
	Region           string
	RetirementOp     string
	Body             *provision.Record
}

// restoreProof answers ask by the admission table, the first row that
// applies, in this order:
//
//  1. a source it reads cannot be read (a corrupt record or kept body, or
//     a kept gate no box would serve, among them): R1 (503)
//  2. the mark or the slot does not name the account and app: S1
//  3. an allocation, retirement or migration of the host is pending: R1
//  4. a valid record of this account and app stands under the key: duplicate
//  5. the history mode is not active, lifetimes are off, or claims are on: R2
//  6. the slot is not retired: R8
//  7. a lineage row of this account and app is bound to another lifetime: R4
//  8. no origin, a row with neither flag, the lowest row not the origin, a
//     row naming anyone else, or no row at the slot's incarnation: R8
//  9. the newest retirement is not the slot's incarnation, names someone
//     else, or is not a committed, restorable normal retirement: R8
//  10. the stored body, the request or the built record is not plain: R7
//  11. the stored body is not in this console's region, or the request
//     names another region (the home region named counts): R5
//  12. any object under moves/<host>/: R6
//  13. otherwise eligible.
//
// Sources are read in row order, and row 1 fires at the read that fails:
// the mark and the slot before row 2 decides, the pending count for row 3,
// the record for row 4, the mode for row 5, the lineage for rows 7-8, the
// newest retirement for row 9, and the staging list for row 12. So nothing
// past ownership is read for another owner (spec §3 item 1), and an
// unreadable source is never a pass.
//
// It takes no lock: the early call holds none, and the deciding call runs
// under the app lock and the hostname exclusion the create core already
// holds (lifetimes_create.go). It never calls hostSettling or withAppHost,
// which are not reentrant; PendingForHost is the same count without them.
func (s *Server) restoreProof(ctx context.Context, ask restoreAsk) restoreVerdict {
	host := ask.Host
	tag := ask.Account + "/" + ask.App + "/" + host
	unchecked := func(owner bool, what string, err error) restoreVerdict {
		log.Printf("console: restore %s: %s: %v (refused, try again)", tag, what, err)
		return restoreVerdict{Owner: owner, Refusal: &doorRefusal{Status: http.StatusServiceUnavailable, Msg: msgRestoreUnchecked(host)}}
	}
	refuse := func(msg, why string) restoreVerdict {
		log.Printf("console: restore %s: refused: %s", tag, why)
		return restoreVerdict{Owner: true, Refusal: &doorRefusal{Status: http.StatusConflict, Msg: msg}}
	}
	tooOld := func(why string) restoreVerdict { return refuse(msgRestoreTooOld(host), why) }

	// Stage 1, ownership (rows 1-2): the mark and the slot, both read
	// before either decides.
	if s.cfg.Releases == nil {
		return unchecked(false, "read the mark", errors.New("no control store on this console"))
	}
	mark, err := readHostMark(ctx, s, host)
	if err != nil {
		return unchecked(false, "read the mark", err)
	}
	slot, _, err := provision.ReadHostIncarnation(ctx, s.cfg.Releases, host)
	if err != nil {
		return unchecked(false, "read the slot", err)
	}
	if ask.Account == "" || ask.App == "" || mark == nil || mark.Host != host ||
		mark.Account != ask.Account || mark.App != ask.App || !slotOwnedBy(slot, ask.Account, ask.App) {
		return restoreVerdict{Refusal: &doorRefusal{Status: http.StatusConflict, Msg: msgHostUsed(host)}}
	}

	// Row 3: anything pending for the host is settling; try again.
	n, err := s.store.PendingForHost(host, "")
	if err != nil {
		return unchecked(true, "count pending operations", err)
	}
	if n > 0 {
		return unchecked(true, "pending operations", fmt.Errorf("%d pending", n))
	}

	// Row 4: the owner's own record stands, as a retry after success finds.
	obs := s.judge.Observe(ctx, s.cfg.Releases, ask.Account, ask.App, host)
	// A corrupt body (one that does not decode, or names another key) is
	// a record that cannot be read: row 1, never "absent".
	if obs.Verdict == provision.LifetimeUnreadable || obs.Verdict == provision.LifetimeCorrupt {
		return unchecked(true, "read the record", obs.Err)
	}
	if validRecord(obs) {
		return restoreVerdict{Owner: true, Duplicate: true,
			Refusal: &doorRefusal{Status: http.StatusConflict, Msg: msgInstanceExists(host)}}
	}

	// Stage 2, eligibility. Row 5: the platform.
	mode, err := s.hostsMode(ctx)
	if err != nil {
		return unchecked(true, "read the history mode", err)
	}
	if mode != provision.HostsModeActive || !s.lifetimesOn() || s.cfg.HostClaim {
		return refuse(msgRestoreUnavailable(host), fmt.Sprintf("mode %q, lifetimes on %v, claims %v", mode, s.lifetimesOn(), s.cfg.HostClaim))
	}

	// Row 6: the slot.
	if slot.State != provision.SlotRetired {
		return tooOld("the slot is " + slot.State)
	}

	// Rows 7-8: the lineage, from its origin.
	rows, err := s.store.HostLineage(host)
	if err != nil {
		return unchecked(true, "read the lineage", err)
	}
	for _, a := range rows {
		if a.Account == ask.Account && a.App == ask.App && a.AppLifetime != ask.Lifetime {
			return refuse(msgRestoreEarlierApp(host, ask.App), "allocation "+a.OpID+" is of another app lifetime")
		}
	}
	if why := lineageGap(rows, ask, slot.Incarnation); why != "" {
		return tooOld(why)
	}

	// Row 9: the newest retirement, and the body it kept.
	e, err := s.store.NewestRetirement(host)
	if err != nil {
		return unchecked(true, "read the newest retirement", err)
	}
	body, why, err := retiredBody(e, ask, slot.Incarnation)
	if err != nil {
		return unchecked(true, "decode the retired body", err)
	}
	if why != "" {
		return tooOld(why)
	}
	// The gate is the one part of the body a restore carries across, so one
	// no box would serve is a body that cannot be read (row 1).
	if err := usableGate(body.Gate); err != nil {
		return unchecked(true, "read the retired body's gate", err)
	}

	// Row 10: plain, old and new.
	if !restorePlain(body) || !ask.plainRequest() || (ask.Shape != nil && !restorePlain(*ask.Shape)) {
		return refuse(msgRestoreNotPlain(host), "not a plain instance")
	}

	// Row 11: this console's own region.
	if body.Region != s.cfg.Region || ((ask.RegionSpecified || ask.Region != "") && ask.Region != s.cfg.Region) ||
		(ask.Shape != nil && ask.Shape.Region != body.Region) {
		return refuse(msgRestoreRegion(host, s.restoreRegionName(body.Region)),
			fmt.Sprintf("stored region %q, requested %q (named %v), console %q", body.Region, ask.Region, ask.RegionSpecified, s.cfg.Region))
	}

	// Row 12: a move's staged copy.
	staged, err := s.hostHasStaging(ctx, host)
	if err != nil {
		return unchecked(true, "list the staging prefix", err)
	}
	if staged {
		return refuse(msgRestoreStaging(host), "a move's staging is under moves/"+host+"/")
	}

	return restoreVerdict{Owner: true, Region: body.Region, RetirementOp: e.OpID, Body: &body}
}

// usableGate is ValidateShape's rule for a record's gate: none, or a bcrypt
// hash. The error says nothing of the value: bcrypt's own quotes part of it.
func usableGate(hash string) error {
	if hash == "" {
		return nil
	}
	if _, err := bcrypt.Cost([]byte(hash)); err != nil {
		return errors.New("the gate is not a bcrypt hash")
	}
	return nil
}

// readHostMark is host's mark body, nil when there is none. A body that
// does not decode is an error: an unreadable mark is never "absent".
func readHostMark(ctx context.Context, s *Server, host string) (*provision.HostUse, error) {
	key := provision.HostsUsedKey(host)
	if key == "" {
		return nil, fmt.Errorf("%q is not a hostname", host)
	}
	raw, _, err := s.cfg.Releases.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var u provision.HostUse
	if err := json.Unmarshal(raw, &u); err != nil {
		return nil, fmt.Errorf("decode %s: %w", key, err)
	}
	return &u, nil
}

// lineageGap is row 8 (spec §4 stage 2 item 3): among the host's non-void
// allocations, the lowest carries restore_origin and nothing else, every
// other carries restore_of and no origin, every one names the account, app
// and lifetime, and one has the slot's incarnation. It answers why not, ""
// when the lineage holds.
func lineageGap(rows []Allocation, ask restoreAsk, incarnation uint64) string {
	if len(rows) == 0 {
		return "no allocation"
	}
	if ask.Lifetime == "" {
		return "no app lifetime to compare"
	}
	atSlot := false
	for i, a := range rows {
		switch {
		case a.Account != ask.Account || a.App != ask.App:
			return "allocation " + a.OpID + " names another account or app"
		case a.AppLifetime != ask.Lifetime:
			return "allocation " + a.OpID + " is of another app lifetime"
		case i == 0 && (!a.RestoreOrigin || a.RestoreOf != ""):
			return "the lowest allocation " + a.OpID + " is not the origin"
		case i > 0 && (a.RestoreOrigin || a.RestoreOf == ""):
			return "allocation " + a.OpID + " is neither the origin nor a restore"
		}
		if a.Incarnation == incarnation {
			atSlot = true
		}
	}
	if !atSlot {
		return fmt.Sprintf("no allocation at the slot's incarnation %d", incarnation)
	}
	return ""
}

// retiredBody is row 9 (spec §4 stage 2 item 4; controller's ruling 1): the
// newest retirement is a committed, restorable normal retirement of this
// account and app at the slot's incarnation, and the body it kept is this
// host's record of the same. It answers the body, or why not (R8). A kept
// body that does not decode is an error instead: a source that cannot be
// read (row 1), not missing evidence.
func retiredBody(e *RetirementEvidence, ask restoreAsk, incarnation uint64) (provision.Record, string, error) {
	switch {
	case e == nil:
		return provision.Record{}, "no retirement", nil
	case e.Kind != retireNormal || e.State != lifetimeCommitted || !e.Restorable:
		return provision.Record{}, fmt.Sprintf("the newest retirement %s is %s %s, restorable %v", e.OpID, e.Kind, e.State, e.Restorable), nil
	case e.Incarnation != incarnation:
		return provision.Record{}, fmt.Sprintf("the newest retirement %s is of incarnation %d, the slot's is %d", e.OpID, e.Incarnation, incarnation), nil
	case e.Account != ask.Account || e.App != ask.App:
		return provision.Record{}, "the newest retirement " + e.OpID + " names another account or app", nil
	case len(e.RecordBody) == 0:
		return provision.Record{}, "the newest retirement " + e.OpID + " kept no body", nil
	}
	body, err := provision.DecodeRecord(e.RecordBody)
	if err != nil {
		return provision.Record{}, "", fmt.Errorf("the newest retirement %s: %w", e.OpID, err)
	}
	if body.Host != ask.Host || body.Account != ask.Account || body.App != ask.App || body.Retired || body.Incarnation != e.Incarnation {
		return provision.Record{}, "the newest retirement " + e.OpID + " kept a body of another record", nil
	}
	return body, "", nil
}

// restorePlain reports whether rec is a plain instance (spec §4 stage 2 item
// 5): kind instance with derived paths, and no HA, runtime, pool, fleet
// placement, fleet box, replica role, assignment or replica state, seed,
// demo, demo claim or sign-in gate.
func restorePlain(rec provision.Record) bool {
	if rec.KindOrDefault() != "instance" || !rec.DerivesPaths() {
		return false
	}
	if _, fleet := registry.FleetPlacement(rec.Region); fleet {
		return false
	}
	return !rec.HA && rec.Runtime == "" && rec.Pool == "" && rec.FleetBox == "" && rec.Role == "" &&
		rec.ReplicaAssignment == nil && rec.Coordinator == nil && rec.ReplicaDeploy == nil &&
		rec.Seed == nil && rec.Demo == nil && rec.DemoClaim == nil && rec.SignIn == nil
}

// plainRequest is row 10's request half, known before the region block:
// kind instance, no addrs, no role, no from or import, no app placement and
// no manifest pool.
func (a restoreAsk) plainRequest() bool {
	return (a.Kind == "" || a.Kind == "instance") && len(a.Addrs) == 0 && a.Role == "" &&
		!a.From && !a.Import && a.Placement == "" && a.Pool == ""
}

// restoreRegionName is R5's <region>: the region as a person would type it,
// the home region's name for "" (homeRegionOut), or the console's own label
// for the home when no home is named.
func (s *Server) restoreRegionName(region string) string {
	if name := s.homeRegionOut(region); name != "" {
		return name
	}
	return s.offlinePlace(region)
}
