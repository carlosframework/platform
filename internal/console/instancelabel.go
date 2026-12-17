package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/version"
)

// The owner's label door (fleet record labels spec §4 and §5, #1008 option
// B): POST /api/cli/apps/{account}/{app}/instances/{host}/label, body
// {"box", "dry_run"}, behind `carlos instances label`. It is the only way an
// unlabelled fleet record gets its first label: the relabel worker writes
// none (D2), and create labels only new records.
//
// Normally the box's binding (written for this fleet and host after the
// record's CreatedAt) and the hub's forward-row stamp must name the same
// box. With no binding, a stateless release can also be tied to the only
// box allowed to coordinate it (#1784). The evidence is not proof (spec
// §2). R1 and R2 make a wrong label a safe move, which is why every active
// box and the console must be at release.FleetRecordLabelFloor (R4).
//
// Every answer past the gate has one shape, instanceLabelAnswer, with a 200:
// applied is true only after the record write committed. why_not is a code
// the CLI renders in its own copy (spec §9). Without a box, or with
// dry_run, nothing is written.
//
// What is not atomic (spec §5): the registry mark and the record write are
// two writes, made safe by the fresh registry read and the fleet's lock
// under one console process; a mark outlives a failed record write; a
// failed serial bump is only logged.

// labelBinding is the binding the door read, as the answer shows it.
// AfterCreate is whether it was written at or after the record's creation
// (in milliseconds), the only binding that counts as evidence.
type labelBinding struct {
	Box         string `json:"box"`
	BoundAt     int64  `json:"bound_at"`
	AfterCreate bool   `json:"after_create"`
}

// instanceLabelAnswer is every answer of the door past its gate. Label is
// the record's box label ("" when unlabelled; after a write, the label
// written; after a competing write, the label that won). Binding is nil when
// there is none for this fleet and host. ServingBox is set only when Agree.
// Box is the named box, or with none named the box the door would
// accept. Eligible is true exactly when WhyNot is "".
type instanceLabelAnswer struct {
	Host       string        `json:"host"`
	Fleet      string        `json:"fleet"`
	Label      string        `json:"label"`
	Binding    *labelBinding `json:"binding"`
	HubBox     string        `json:"hub_box"`
	Agree      bool          `json:"agree"`
	ServingBox string        `json:"serving_box"`
	Box        string        `json:"box"`
	Eligible   bool          `json:"eligible"`
	WhyNot     string        `json:"why_not"`
	Applied    bool          `json:"applied"`
	// CoordinatorBox is set only on coordinated: the box the record's live
	// coordinator names.
	CoordinatorBox string `json:"coordinator_box,omitempty"`
	// FloorBox, FloorRelease and Floor are set only on floor: the first
	// box below release.FleetRecordLabelFloor ("console" when it is this
	// console), the release it reported ("unknown" if none), and the floor.
	FloorBox     string `json:"floor_box,omitempty"`
	FloorRelease string `json:"floor_release,omitempty"`
	Floor        string `json:"floor,omitempty"`
	// NoSavedCopy names the instance when it is eligible and has no known
	// saved copy of its database (savedCopyGate, #1969): tied, it would not
	// start again. SilentBoxes are the fleet's boxes that cannot say. A tie
	// answers the same as a 409 until the request accepts it.
	NoSavedCopy []unsavedInstance `json:"no_saved_copy,omitempty"`
	SilentBoxes []string          `json:"silent_boxes,omitempty"`
}

// The door's why_not codes, each one copy key in the CLI (plan T5/T7).
const (
	labelWhyNotFleet = "not_fleet"
	labelWhyLabelled = "labelled"
	// labelWhyLabelledFirst is the writer's ErrFleetBoxNotFirst: a
	// competing label won the write (C34), and Label names it. labelled
	// stays the early answer for a record tied before it was read (M2
	// review P3-4).
	labelWhyLabelledFirst = "labelled_first"
	labelWhyAssigned      = "assigned"
	labelWhyMove          = "move"
	labelWhyImport        = "import"
	labelWhyCoordinated   = "coordinated"
	labelWhyNotActive     = "not_active"
	labelWhyDraining      = "draining"
	labelWhyStale         = "stale"
	labelWhyRuntime       = "runtime"
	labelWhyFloor         = "floor"
	labelWhyNotServing    = "not_serving"
	labelWhyDisagree      = "disagree"
	labelWhyNoEvidence    = "no_evidence"
	labelWhyUnmovable     = "unmovable:" // + static, addr, always_on, unit, ha or demo
	labelWhySidecars      = "sidecars"
	labelWhyIncomplete    = "incomplete"
	labelWhyChanged       = "changed"
	labelWhyMarkFailed    = "mark_failed"
)

// labelOwnerPurpose completes apiOwnerAccountFor's 403: "only an account
// owner can tie an instance to a box".
const labelOwnerPurpose = "tie an instance to a box" // approved copy (C18), Luna review by Paul's delegation 2026-11-14

// claimInstanceLabelUnsupportedMsg is the door's answer on a host-claim
// console, where the relabel worker is off and no claim operation gates
// the record write.
const claimInstanceLabelUnsupportedMsg = "tying instances to boxes is not available on this console" // approved copy (C33), Luna review by Paul's delegation 2026-11-14

// msgLabelReadFailed is the door's answer when it cannot read the app, the
// record or the fleet before it has an answer to give. It is a 503: nothing
// was attempted, so the CLI prints it (C37) rather than C38 (M2 review
// P3-1); 502 is kept for a record write whose outcome is unknown.
const msgLabelReadFailed = "could not read the instance or its fleet, so it was not tied. try again" // approved copy (C37), Luna review by Paul's delegation 2026-11-14

// msgLabelUnknown is the door's answer when the record write failed in a
// way that does not say whether it landed: a deadline, or a store error
// with no outcome. It is C38 on one line; the CLI prints its own C38 with
// the command on a line of its own.
func msgLabelUnknown(app, host string) string {
	return fmt.Sprintf("the result is unknown: it may or may not be tied. to see which, run carlos instances label --app %s %s", app, host) // approved copy (C38), Luna review by Paul's delegation 2026-11-14
}

// labelDoorTimeout bounds one request: the fleet view reads each heartbeat
// prefix of the deployment.
const labelDoorTimeout = 30 * time.Second

// handleAPIInstanceLabel is the door. The order is spec §5's: the owner
// gate, the app, a judged record read and the fleet's owner, then, under
// the fleet's lock, the view, the evidence, the record's eligibility and
// the write.
func (s *Server) handleAPIInstanceLabel(w http.ResponseWriter, r *http.Request) {
	p, acct, ok := s.apiOwnerAccountFor(w, r, labelOwnerPurpose)
	if !ok {
		return
	}
	app := r.PathValue("app")
	found, err := s.store.HasAppIn(acct.ID, app)
	if err != nil {
		log.Printf("console: api instance label %s/%s: has-app: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusServiceUnavailable, msgLabelReadFailed)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	if s.refuseLinkedJSON(w, r, acct, app) {
		return
	}
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. wait a minute and try again")
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimInstanceLabelUnsupportedMsg)
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, mainGateCopy().noBucket)
		return
	}
	host := r.PathValue("host")
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Box    string          `json:"box"`
		DryRun bool            `json:"dry_run"`
		Accept acceptedUnsaved `json:"accept_no_saved_copy"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), labelDoorTimeout)
	defer cancel()

	rec, _, err := s.readRecord(ctx, acct.Sqid, app, host)
	switch {
	case errors.Is(err, os.ErrNotExist):
		http.NotFound(w, r) // unknown and retired are one answer
		return
	case err != nil:
		log.Printf("console: api instance label %s/%s/%s: read: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusServiceUnavailable, msgLabelReadFailed)
		return
	case rec.Retired:
		http.NotFound(w, r)
		return
	}
	if s.labelAfterRead != nil {
		s.labelAfterRead(host)
	}
	ans := instanceLabelAnswer{Host: host, Label: rec.FleetBox, Box: req.Box}
	fleet, onFleet := registry.FleetPlacement(rec.Region)
	if !onFleet {
		ans.WhyNot = labelWhyNotFleet
		writeJSON(w, http.StatusOK, ans)
		return
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		log.Printf("console: api instance label %s/%s/%s: registry: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusServiceUnavailable, msgLabelReadFailed)
		return
	}
	f, err := reg.GetFleet(fleet)
	if err != nil {
		log.Printf("console: api instance label %s/%s/%s: fleet %s: %v", acct.Sqid, app, host, fleet, err)
		jsonError(w, http.StatusServiceUnavailable, msgLabelReadFailed)
		return
	}
	if f == nil || f.Account != acct.Sqid {
		// The owner gate checks the account, not the record: a record placed
		// on a fleet another account owns is the same 404 as no record.
		http.NotFound(w, r)
		return
	}
	ans.Fleet = fleet
	if why := firstLabelRecordRefusal(*rec); why != "" {
		ans.WhyNot = why
		writeJSON(w, http.StatusOK, ans)
		return
	}

	unlock := s.lockFleet(fleet)
	defer unlock()
	write := req.Box != "" && !req.DryRun
	s.judgeLabel(ctx, reg, *rec, fleet, &ans)
	ans.Eligible = ans.WhyNot == ""
	if ans.Eligible {
		err := s.savedCopyGate(ctx, fleet, "", []tiedMove{{*rec, ans.Box}}, req.Accept, time.Now())
		if write && answerSavedCopyGate(w, err, msgLabelReadFailed) {
			return
		}
		var named *noSavedCopyError
		if errors.As(err, &named) {
			ans.NoSavedCopy, ans.SilentBoxes = named.Instances, named.Boxes
		} else if err != nil {
			log.Printf("console: api instance label %s/%s/%s: saved copy: %v", acct.Sqid, app, host, err)
			jsonError(w, http.StatusServiceUnavailable, msgLabelReadFailed)
			return
		}
	}
	if !ans.Eligible || !write {
		writeJSON(w, http.StatusOK, ans)
		return
	}

	if s.labelBeforeMark != nil {
		s.labelBeforeMark(host)
	}
	// The mark first, so a box that holds a labelled record is always marked
	// (MarkFleetBoxLabelled refuses a detached box). It outlives a failed
	// record write (spec §5).
	if err := reg.MarkFleetBoxLabelled(fleet, ans.Box, time.Now().UnixNano()); err != nil {
		log.Printf("console: api instance label %s/%s/%s: mark %s/%s labelled: %v", acct.Sqid, app, host, fleet, ans.Box, err)
		refuseLabel(&ans, labelWhyMarkFailed)
		writeJSON(w, http.StatusOK, ans)
		return
	}
	want := provision.FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}
	out, err := provision.SetRecordFirstFleetBox(ctx, s.cfg.Releases, acct.Sqid, app, host, want, ans.Box, time.Now())
	switch {
	case errors.Is(err, provision.ErrFleetBoxNotFirst):
		refuseLabel(&ans, labelWhyLabelledFirst) // C34: another change tied it first
		if out != nil {
			ans.Label = out.FleetBox
		}
	case errors.Is(err, provision.ErrFleetBoxAssigned):
		refuseLabel(&ans, labelWhyAssigned)
	case errors.Is(err, provision.ErrFleetBoxMoveInFlight):
		refuseLabel(&ans, labelWhyMove)
	// ErrFleetBoxImportInFlight wraps a *SeedMoveError: told apart by
	// errors.Is on the sentinel.
	case errors.Is(err, provision.ErrFleetBoxImportInFlight):
		refuseLabel(&ans, labelWhyImport)
	case errors.Is(err, provision.ErrFleetBoxCoordinated):
		refuseLabel(&ans, labelWhyCoordinated)
		// C24 names the box; the writer's error carries the one it read.
		var ce *provision.FleetBoxCoordinatedError
		if errors.As(err, &ce) {
			ans.CoordinatorBox = ce.Box
		}
	// A record a migration has marked refuses before any Put, a definite
	// non-write (M2 review P3-2). Any other CAS conflict that outlasts
	// updateRecord's retry falls to the unknown outcome below: a retried
	// Put can land and then lose to itself (M2 re-review A).
	case errors.Is(err, provision.ErrFleetBoxMoved), errors.Is(err, os.ErrNotExist),
		errors.Is(err, provision.ErrRecordMigrating):
		refuseLabel(&ans, labelWhyChanged)
	case err != nil:
		log.Printf("console: api instance label %s/%s/%s: write: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, msgLabelUnknown(app, host))
		return
	default:
		ans.Applied, ans.Label = true, ans.Box
		s.auditActivity(acct, app, auditActor(p, acct), Activity{Action: "instance-label", TargetType: "instance", Target: host,
			Detail: "tied " + host + " to " + fleet + "/" + ans.Box + " (cli)"})
		// A box-consumed write: the other boxes stop carrying the record
		// once they converge on it.
		s.bumpSerial(ctx)
	}
	writeJSON(w, http.StatusOK, ans)
}

// refuseLabel sets why on a, which is then not eligible.
func refuseLabel(a *instanceLabelAnswer, why string) {
	a.WhyNot, a.Eligible = why, false
}

// firstLabelRecordRefusal is the record's own refusal, from the judged
// read, before the fleet is read: a record a first label is never written
// to. SetRecordFirstFleetBox asks the same of the record it writes; these
// are early answers, not the gate.
func firstLabelRecordRefusal(rec provision.Record) string {
	switch {
	case rec.FleetBox != "":
		return labelWhyLabelled
	case rec.ReplicaAssignment != nil:
		return labelWhyAssigned
	case rec.Move != nil:
		return labelWhyMove
	case rec.Seed.MoveBlock() != "":
		return labelWhyImport
	case !fleetLabelsRecord(rec):
		return labelWhyUnmovable + "static"
	}
	return ""
}

// judgeLabel fills a's evidence and its first refusal, if any, for rec on
// fleet. The caller holds the fleet's lock. In order: the complete view
// (R4), the fleet's sidecars, the box (the named one, or the serving one),
// the floors, the evidence (§4), the record's verified eligibility (R3) and
// its coordinator. Anything that cannot be read is incomplete.
func (s *Server) judgeLabel(ctx context.Context, reg consoleRegistry, rec provision.Record, fleet string, a *instanceLabelAnswer) {
	now := time.Now()
	v, verr := s.loadFleetViewRequiredAt(ctx, fleet, now, true)
	if verr != nil {
		log.Printf("console: api instance label %s: fleet %s view: %v", rec.Host, fleet, verr)
	}
	b, bok, berr := s.readFleetBinding(ctx, fleet, rec.Host)
	if berr != nil {
		log.Printf("console: api instance label %s: binding: %v", rec.Host, berr)
	}
	// The binding counts only if it is this fleet's, for this host, naming
	// a box, and written at or after the record's creation (a binding left
	// by an earlier record at the same host names a box that served other
	// data).
	if bok && b.Fleet == fleet && b.Host == rec.Host && registry.ValidTunnelName(b.Box) {
		a.Binding = &labelBinding{Box: b.Box, BoundAt: b.BoundAt, AfterCreate: b.BoundAt >= rec.CreatedAt.UnixMilli()}
	}
	// The hub row is the registry's forward row for the host on this fleet;
	// none, or one that is not this fleet's forward row, has no box.
	rt, herr := reg.Get(rec.Host)
	if herr != nil {
		log.Printf("console: api instance label %s: hub row: %v", rec.Host, herr)
	}
	if rt != nil && rt.IsForward() && rt.Region == registry.PlacementTarget(fleet) {
		a.HubBox = rt.FleetBox
	}
	evidence := a.Binding != nil && a.Binding.AfterCreate && a.HubBox != ""
	if evidence && a.Binding.Box == a.HubBox {
		a.Agree, a.ServingBox = true, a.HubBox
	}
	if a.Box == "" {
		a.Box = a.ServingBox
	}

	switch {
	case verr != nil || berr != nil || herr != nil || !v.Complete:
		a.WhyNot = labelWhyIncomplete
		return
	case v.HasSidecars:
		a.WhyNot = labelWhySidecars
		return
	}

	// Offer a destination without claiming that the instance has run.
	sole := !bok && len(v.Boxes) == 1 && s.soleStatelessTarget(ctx, rec, rt, v.Boxes[0].Label)
	if sole && a.Box == "" {
		a.Box = v.Boxes[0].Label
	}
	switch {
	case a.Box == "" && !evidence:
		a.WhyNot = labelWhyNoEvidence
		return
	case a.Box == "":
		a.WhyNot = labelWhyDisagree
		return
	}

	// The named box, read fresh from the registry under the lock, then as
	// the view's heartbeats see it.
	row, err := findFleetBox(reg, fleet, a.Box)
	if err != nil {
		log.Printf("console: api instance label %s: box %s/%s: %v", rec.Host, fleet, a.Box, err)
		a.WhyNot = labelWhyIncomplete
		return
	}
	if row == nil || row.Status != "active" {
		a.WhyNot = labelWhyNotActive
		return
	}
	if row.DrainingSince != 0 {
		a.WhyNot = labelWhyDraining
		return
	}
	var box *fleetBoxView
	for i := range v.Boxes {
		if v.Boxes[i].Label == a.Box {
			box = &v.Boxes[i]
		}
	}
	rootfs := rec.Runtime == provision.RuntimeRootfsV1
	switch {
	case box == nil:
		a.WhyNot = labelWhyNotActive
		return
	case box.Draining:
		a.WhyNot = labelWhyDraining
		return
	case !box.Fresh:
		a.WhyNot = labelWhyStale
		return
	case !box.AtLabelFloor || !s.fleetAtRecordFloor(v):
		a.WhyNot = labelWhyFloor
		a.FloorBox, a.FloorRelease = s.labelFloorBox(ctx, v, *box)
		a.Floor = release.FleetRecordLabelFloor
		return
	case !box.destinationFor(rootfs):
		a.WhyNot = labelWhyRuntime // a rootfs record on a box not rootfs-ready at the rootfs floor
		return
	}

	switch {
	case sole: // box is the sole active member of the complete view above
		if box.LastSeen.Unix() < row.AddedAt || box.LastSeen.After(now.Add(status.SnapshotPeriod)) {
			a.WhyNot = labelWhyStale
			return
		}
		// Check ownership and managed status under the fleet lock too.
		f, err := reg.GetFleet(fleet)
		if err != nil || f == nil || f.Account != rec.Account {
			a.WhyNot = labelWhyIncomplete
			return
		}
		if f.Managed {
			boxes, err := managedLoadBoxes(ctx, s.store.db, `WHERE fleet=? AND label=?`, fleet, a.Box)
			if err != nil || len(boxes) != 1 || !managedSuspectable(boxes[0]) {
				a.WhyNot = labelWhyIncomplete
				return
			}
		}
	case !evidence:
		a.WhyNot = labelWhyNoEvidence
		return
	case !a.Agree:
		a.WhyNot = labelWhyDisagree
		return
	case a.Box != a.ServingBox:
		a.WhyNot = labelWhyNotServing
		return
	}

	ok, stateless, err := s.movableVerified(ctx, rec)
	switch {
	case err != nil:
		log.Printf("console: api instance label %s: its manifest cannot be verified: %v", rec.Host, err)
		a.WhyNot = labelWhyIncomplete
		return
	case !ok:
		a.WhyNot = labelWhyUnmovable + unmovableReason(rec)
		return
	case (stateless || sole) && !atStatelessRuntimeFloor(box.Release):
		a.WhyNot = labelWhyRuntime
		return
	}
	if c := rec.Coordinator; c != nil && c.Box != a.Box && (c.ExpiresAt.IsZero() || now.Before(c.ExpiresAt)) {
		a.WhyNot = labelWhyCoordinated
		a.CoordinatorBox = c.Box
	}
}

// soleStatelessTarget is only for a complete one-active-box view and an
// absent binding. For an untied record without an assignment this is the
// only box replicaFleetRecord lets coordinate, even before the first wake.
// The fresh heartbeat is the evidence, never a possibly released lease.
// Refuse conflicting reports and verify the selected build even for rootfs
// and hibernating instances, where movableVerified need not read it.
func (s *Server) soleStatelessTarget(ctx context.Context, rec provision.Record, rt *registry.Route, box string) bool {
	if rt != nil && (!rt.IsForward() || rt.Region != rec.Region || (rt.FleetBox != "" && rt.FleetBox != box)) {
		return false
	}
	if rec.Coordinator != nil && rec.Coordinator.Box != box {
		return false
	}
	m, err := s.replicaSelected(ctx, rec)
	return err == nil && m != nil && m.Stateless
}

// labelFloorBox names what failed the floor check for the answer, in the
// check's order: the named box, this console, the first active box of the
// fleet below the record label floor, then the first box of the deployment
// below the box label floor (DeploymentCurrent). A release never reported
// is "unknown". "" only if none of them is below (the view changed).
func (s *Server) labelFloorBox(ctx context.Context, v fleetView, box fleetBoxView) (name, rel string) {
	reported := func(r string) string {
		if r == "" {
			return "unknown"
		}
		return r
	}
	if !box.AtLabelFloor || !atRecordLabelFloor(box.Release) {
		return box.Label, reported(box.Release)
	}
	build := s.consoleBuild
	if build == "" {
		build = version.Build
	}
	if !atRecordLabelFloor(build) {
		return "console", reported(build)
	}
	for _, b := range v.Boxes {
		if !atRecordLabelFloor(b.Release) {
			return b.Label, reported(b.Release)
		}
	}
	deploy, _, err := s.loadDeploymentBoxesComplete(ctx)
	if err != nil {
		log.Printf("console: api instance label: floor box: deployment heartbeats: %v", err)
	}
	for _, b := range deploy {
		if !boxAtLabelFloor(b) {
			r := ""
			if b.Metrics != nil {
				r = b.Metrics.Release
			}
			return b.Label, reported(r)
		}
	}
	return "", ""
}

// unmovableReason is why movableVerified refused rec, in movable's order:
// a demo, an address the platform does not manage, an HA record, a system
// unit, and otherwise an always-on binary whose selected release is not
// stateless.
func unmovableReason(rec provision.Record) string {
	switch {
	case rec.Demo != nil:
		return "demo"
	case rec.Addr != "" || len(rec.Addrs) > 0:
		return "addr"
	case rec.HA:
		return "ha"
	case rec.Unit != "":
		return "unit"
	}
	return "always_on"
}

// atRecordLabelFloor reports whether a platform release parses at or above
// release.FleetRecordLabelFloor. Missing or unparseable is false.
func atRecordLabelFloor(rel string) bool {
	v, ok := release.ParseReleaseVersion(rel)
	floor, _ := release.ParseReleaseVersion(release.FleetRecordLabelFloor)
	return ok && v.Compare(floor) >= 0
}

// fleetAtRecordFloor is R4: the deployment is at the label floor
// (DeploymentCurrent, which also needs every active box of the fleet to
// have reported), and every active box of the fleet and this console are at
// the record label floor.
func (s *Server) fleetAtRecordFloor(v fleetView) bool {
	build := s.consoleBuild
	if build == "" {
		build = version.Build
	}
	if !v.DeploymentCurrent || !atRecordLabelFloor(build) {
		return false
	}
	for _, b := range v.Boxes {
		if !atRecordLabelFloor(b.Release) {
			return false
		}
	}
	return true
}
