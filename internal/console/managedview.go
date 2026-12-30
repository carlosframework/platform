package console

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/managedboot"
)

type managedCheck struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

type fleetShowBox struct {
	// Maintenance is where the box's maintenance stands (#1900), absent
	// for a box not in maintenance. Bring-your-own fleets only.
	Maintenance *maintenanceProgress    `json:"maintenance,omitempty"`
	Label       string                  `json:"label"`
	State       string                  `json:"state"`
	Version     string                  `json:"version"`
	LastError   string                  `json:"last_error"`
	Checks      map[string]managedCheck `json:"checks"`
	// Boot explains how far a box that missed its readiness deadline got,
	// from the last breadcrumb its console output carried. Managed only.
	Boot string `json:"boot,omitempty"`
	// Note says why, in member copy, when the box has a reason to give
	// (managedBoxNote). Managed only.
	Note string `json:"note,omitempty"`
	// Removal is where a removal of the box stands: active while it runs,
	// stopped when it stopped without terminating anything, done once the
	// box is terminated. Absent for a box nobody removed. Managed only.
	Removal string `json:"removal,omitempty"`
}

type fleetShowPlan struct {
	Region       string `json:"region"`
	Size         string `json:"size"`
	InstanceType string `json:"instance_type,omitempty"`
	Boxes        int    `json:"boxes"`
	// Places is only there where a box needs one.
	Places *fleetShowPlaces `json:"places,omitempty"`
}

type fleetShowOperation struct {
	Plan      *fleetShowPlan `json:"plan,omitempty"`
	ID        string         `json:"id"`
	Kind      string         `json:"kind"`
	State     string         `json:"state"`
	Outcome   string         `json:"outcome"`
	Error     string         `json:"error"`
	Requested int            `json:"requested"`
	// Summary is the member sentence for a closed operation that left
	// boxes behind (managedOperationSummary); the CLI prints it in place
	// of Error.
	Summary string `json:"summary,omitempty"`
}

type fleetShowReply struct {
	Name      string              `json:"name"`
	Managed   bool                `json:"managed"`
	Boxes     []fleetShowBox      `json:"boxes"`
	Operation *fleetShowOperation `json:"operation,omitempty"`
	// The fleet credential's state from SQL, such as needs-operator. Never a
	// key or secret; show makes no provider call.
	CredentialState  string `json:"credential_state,omitempty"`
	CredentialReason string `json:"credential_reason,omitempty"`
	// Note is the fleet's own sentence: a managed fleet with no live box
	// (none, or every one terminated) says how to add one (C33).
	Note string `json:"note,omitempty"`
	// Places is the account's, of this fleet's size, where a box needs one.
	Places *fleetShowPlaces `json:"places,omitempty"`
}

func (s *Server) handleAPIFleetShow(w http.ResponseWriter, r *http.Request) {
	_, _, fleet, reg, ok := s.apiFleet(w, r)
	if !ok {
		return
	}
	if fleet.Managed {
		out, err := s.managedFleetView(r.Context(), fleet.Account, fleet.Name, nil)
		if err != nil {
			s.managedAPIError(w, err)
			return
		}
		settled := out.Operation == nil || out.Operation.State != "open"
		for _, b := range out.Boxes {
			if b.State == "publishing" {
				settled = false
			}
		}
		if settled && len(out.Boxes) > 0 && s.cfg.Releases != nil {
			beats, _, err := s.loadBoxes(r.Context(), s.cfg.Releases, "fleets/"+fleet.Name+"/")
			if err != nil {
				log.Printf("console: settled managed fleet heartbeat: %v", err)
			}
			versions := map[string]string{}
			for _, b := range beats {
				if b.Metrics != nil {
					versions[b.Label] = b.Metrics.Release
				}
			}
			for i := range out.Boxes {
				if version := versions[out.Boxes[i].Label]; version != "" {
					out.Boxes[i].Version = version
				}
			}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	boxes, err := reg.ListFleetBoxes(fleet.Name)
	if err != nil {
		log.Printf("console: fleet show %s: %v", fleet.Name, err)
		jsonError(w, http.StatusInternalServerError, "could not read fleet boxes") // COPY
		return
	}
	out := fleetShowReply{Name: fleet.Name, Boxes: make([]fleetShowBox, 0, len(boxes))}
	versions := make(map[string]string)
	if len(boxes) > 0 && s.cfg.Releases != nil {
		beats, _, err := s.loadBoxes(r.Context(), s.cfg.Releases, "fleets/"+fleet.Name+"/")
		if err != nil {
			log.Printf("console: fleet show %s: heartbeat: %v", fleet.Name, err)
		}
		for _, b := range beats {
			if b.Metrics != nil {
				versions[b.Label] = b.Metrics.Release
			}
		}
	}
	// A box in maintenance carries what is left on it (#1900). A view that
	// cannot be read costs the counts, not the page.
	mLabel, progress, err := s.fleetMaintenanceView(r.Context(), fleet.Name)
	if err != nil {
		log.Printf("console: fleet show %s: maintenance: %v", fleet.Name, err)
	}
	for _, b := range boxes {
		box := fleetShowBox{Label: b.Label, State: b.Status, Version: versions[b.Label], Checks: map[string]managedCheck{}}
		if b.Status == "active" && b.Label == mLabel {
			if progress == nil {
				progress = &maintenanceProgress{State: "unknown"}
			}
			box.Maintenance = progress
		}
		out.Boxes = append(out.Boxes, box)
	}
	writeJSON(w, http.StatusOK, out)
}

func managedChecksEqual(a, b map[string]managedCheck) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if other, ok := b[k]; !ok || other != v {
			return false
		}
	}
	return true
}

func managedOperationView(op managedOp, boxes []managedBox) *fleetShowOperation {
	out := &fleetShowOperation{ID: op.ID, Kind: op.Kind, State: op.State, Error: op.Error, Requested: op.Requested, Plan: &fleetShowPlan{Region: op.Region, Size: op.Size, Boxes: op.Requested}}
	failed := op.State == "failed" || op.Error != ""
	// A removed box is no provisioning failure: a member's removal, as
	// FinishManagedOp counts it. An operation whose every box was removed
	// closed as removed.
	mine, removed := 0, 0
	for _, b := range boxes {
		if b.OpID == op.ID {
			out.Plan.InstanceType = b.Launch.InstanceType
			mine++
			if b.Removal != nil {
				removed++
				continue
			}
			if b.LastError != "" || b.State == "failed" || b.State == "terminating" || b.State == "terminated" {
				failed = true
			}
		}
	}
	if op.State != "open" {
		out.Outcome = "success"
		// Every box removed comes first, even over an operation that
		// closed failed (an uncertain publication that recovered, then was
		// removed); the operation's state and error still set the CLI's
		// exit status.
		switch {
		case mine > 0 && removed == mine:
			out.Outcome = "removed"
		case failed:
			out.Outcome = "failed"
		}
	}
	out.Summary = managedOperationSummary(op, boxes)
	return out
}

// managedOperationSummary is show's sentence for an operation that closed
// with boxes that never became ready: which ones, and what to run. Boxes a
// member removed since count as neither, as FinishManagedOp counts them.
// The operation's error says only that it closed with failures: whether
// any box is ready comes from the boxes now, since a box whose publication
// was uncertain at the close can become ready later. While one still is
// uncertain, the close's answer stands.
func managedOperationSummary(op managedOp, boxes []managedBox) string {
	if op.State == "open" || op.Error != "managed_partial_failure" && op.Error != "managed_provisioning_failed" {
		return ""
	}
	ready, uncertain := 0, false
	var failed []string
	for _, b := range boxes {
		switch {
		case b.OpID != op.ID || b.Removal != nil:
		case b.State == "ready":
			ready++
		default:
			failed = append(failed, b.Label)
			uncertain = uncertain || b.State == "publishing"
		}
	}
	if len(failed) == 0 {
		return ""
	}
	noneReady := ready == 0
	if uncertain {
		noneReady = op.Error == "managed_provisioning_failed"
	}
	if noneReady {
		return fmt.Sprintf(managedSummaryNoneReady, strings.Join(failed, ", "))
	}
	return fmt.Sprintf(managedSummaryPartial, ready, ready+len(failed), strings.Join(failed, ", "), len(failed), op.Fleet)
}

// managedBoxNote is show's sentence for why a box is where it is; "" when
// it has nothing to say. A loss stamp comes first unless an active removal
// is taking the box out on its own (a confirmed loss always comes first,
// over a member's or fleet's removal it resumed); then a removal's phase.
func managedBoxNote(b managedBox) string {
	if l := b.Lost; l != nil && (!l.ConfirmedAt.IsZero() || b.Removal == nil || b.Removal.Stopped != "") {
		return managedLostNote(b)
	}
	if b.Removal != nil {
		return managedRemovalNote(b)
	}
	switch b.LaunchReason {
	case "":
		return ""
	case compute.LaunchReasonCapacity:
		return fmt.Sprintf(managedNoteCapacity, b.Region)
	case compute.LaunchReasonInstanceLimit:
		return fmt.Sprintf(managedNoteInstanceLimit, b.Region)
	case compute.LaunchReasonSettings:
		return fmt.Sprintf(managedNoteSettings, b.Region)
	}
	return fmt.Sprintf(managedNoteLaunchOther, b.Region)
}

// managedRemovalNote is show's sentence for a removal: why it stopped, or
// which phase it is in. Records still name the box until the first hold
// is sent (the worker sends one only once none does), so a removal with
// no hold sent is moving the box's instances and one with a hold sent is
// waiting for them to stop.
func managedRemovalNote(b managedBox) string {
	r := b.Removal
	if b.State == "terminated" {
		// Only positive proof that no launch was ever dispatched (as for a
		// released reservation) says no machine existed.
		if b.LaunchStartedAt.IsZero() && b.CloudID == "" {
			return managedNoteRemovedUnlaunched
		}
		return managedNoteRemoved
	}
	switch r.Stopped {
	case "":
	case managedStopInstancesRunning:
		return fmt.Sprintf(managedNoteStoppedRunning, b.Fleet, b.Label)
	case managedStopNoReport:
		return fmt.Sprintf(managedNoteStoppedNoReport, b.Fleet, b.Label)
	case managedStopInventoryIncomplete:
		return fmt.Sprintf(managedNoteStoppedInventory, b.Fleet, b.Label)
	case managedStopSavesOpen:
		return fmt.Sprintf(managedNoteStoppedSavesOpen, firstHosts(slices.Sorted(maps.Keys(b.Removal.LastReport.OpenSaves))), b.Fleet, b.Label)
	case managedStopAppsPlaced:
		return fmt.Sprintf(managedNoteStoppedAppsPlaced, b.Fleet, b.Fleet)
	case managedStopHoldUnconfirmed:
		return fmt.Sprintf(managedNoteStoppedHold, b.Fleet, b.Label)
	default:
		return ""
	}
	if b.State != "ready" {
		return managedNoteTerminating
	}
	// Only this run's evidence counts (a re-run keeps the earlier run's
	// hold times): a hold sent since it began, or a report it read, which
	// the worker reads only once no record names the box.
	if (r.HoldSentAt.IsZero() || r.HoldSentAt.Before(r.RequestedAt)) && r.LastReport == nil {
		return managedNoteMoving
	}
	return fmt.Sprintf(managedNoteWaiting, r.WaitUntil.UTC().Format("15:04"))
}

// managedRemovalShow is show's removal field for b: "" when nobody
// removed it. A removal whose cleanup, or whose lost box's record moves,
// is past the short schedule (now hourly) is "confirming", not "active":
// show stops following it, so a step that retries for hours never holds a
// follow open.
func managedRemovalShow(b managedBox) string {
	switch {
	case b.Removal == nil:
		return ""
	case b.State == "terminated":
		return "done"
	case b.Removal.Stopped != "":
		return "stopped"
	case b.Removal.ConfirmChecks > len(managedConfirmSteps), b.Removal.MoveChecks > len(managedConfirmSteps):
		// A confirmed lost box whose records wait for a box retries hourly
		// too (managed fleets 2c-lite Task 7).
		return "confirming"
	}
	return "active"
}

// Approved copy (2c-lite C18-C26, C22b, C63).
const (
	managedStateRemoving         = "removing"
	managedNoteMoving            = "moving its instances to the fleet's other boxes"
	managedNoteWaiting           = "waiting for its instances to stop, until %s UTC"
	managedNoteTerminating       = "terminating its machine"
	managedNoteRemoved           = "removed. its machine is terminated and the box is detached"
	managedNoteRemovedUnlaunched = "removed before its machine launched. the box is detached"
	managedNoteStoppedRunning    = "removal stopped. instances still ran on it after 15 minutes, so its machine was not terminated. the box takes no new instances. try again with carlos fleets boxes remove %s %s"
	managedNoteStoppedNoReport   = "removal stopped. the box did not report for 15 minutes, so its machine was not terminated. the box takes no new instances. try again with carlos fleets boxes remove %s %s"
	managedNoteStoppedInventory  = "removal stopped. the console could not read the fleet's instances, so the machine was not terminated. try again with carlos fleets boxes remove %s %s"
	managedNoteStoppedAppsPlaced = "removal stopped. an app was placed on %s while it was being removed, so no machine was terminated. move the app with carlos apps place, then run carlos fleets remove %s again"
	managedNoteStoppedHold       = "removal stopped. the box did not confirm within 15 minutes that it takes no new instances, so its machine was not terminated. try again with carlos fleets boxes remove %s %s"
	managedNoteStoppedSavesOpen  = "removal stopped. the last changes of these instances may not be saved, so the machine was not terminated: %s. run carlos fleets boxes remove %s %s to check again and choose"
)

// Approved copy (2c-lite C40-C45).
const (
	managedSummaryPartial    = "%d of %d boxes are ready. failed: %s. add the missing boxes with carlos fleets boxes add --boxes %d %s"
	managedSummaryNoneReady  = "no box is ready now. failed: %s. each box's reason is below"
	managedNoteCapacity      = "AWS has no capacity for this size in %s right now. try again later or choose another size"
	managedNoteInstanceLimit = "the AWS account reached its instance limit in %s. ask your operator to raise it"
	managedNoteSettings      = "AWS refused the operator's settings for %s. ask your operator to check the managed fleet settings"
	managedNoteLaunchOther   = "AWS refused the launch in %s. ask your operator to check it"
)

func (s *Server) managedFleetView(ctx context.Context, account, name string, selected *managedOp) (fleetShowReply, error) {
	ops, boxes, err := s.store.ManagedFleet(ctx, account, name)
	out := fleetShowReply{Name: name, Managed: true, Boxes: []fleetShowBox{}}
	if err != nil {
		return out, err
	}
	err = s.store.db.QueryRowContext(ctx, `SELECT credential_state,credential_reason FROM managed_fleet_storage WHERE fleet=? AND account=?`, name, account).Scan(&out.CredentialState, &out.CredentialReason)
	if err != nil && err != sql.ErrNoRows {
		return out, err
	}
	if selected == nil {
		for i := range ops {
			if selected == nil || selected.State != "open" || ops[i].State == "open" {
				selected = &ops[i]
			}
		}
	}
	if selected != nil {
		out.Operation = managedOperationView(*selected, boxes)
	}
	for _, b := range boxes {
		state := b.State
		if state == "enrolled" {
			state = "joining"
		}
		lastError := b.LastError
		if b.Removal != nil {
			// A removal is the member's request, not an error: its reason
			// (managed_removed) stays internal, and the state and note say
			// where it stands.
			lastError = ""
			if b.State != "terminated" {
				state = managedStateRemoving
			}
		}
		checks := b.Checks
		if checks == nil {
			checks = map[string]managedCheck{}
		}
		out.Boxes = append(out.Boxes, fleetShowBox{Label: b.Label, State: state, Version: b.ObservedVersion, LastError: lastError, Checks: checks, Boot: managedBootShow(b), Note: managedBoxNote(b), Removal: managedRemovalShow(b)})
	}
	if !slices.ContainsFunc(boxes, func(b managedBox) bool { return b.State != "terminated" }) {
		out.Note = fmt.Sprintf(managedNoteNoBoxes, name)
	}
	// Every operation and box of a fleet has the one size.
	size := ""
	if len(ops) > 0 {
		size = ops[0].Size
	} else if len(boxes) > 0 {
		size = boxes[0].Size
	}
	if size != "" {
		if out.Places, err = s.showPlaces(ctx, account, size); err != nil {
			return out, err
		}
	}
	return out, nil
}

// managedNoteNoBoxes is approved copy (2c-lite C33).
const managedNoteNoBoxes = "no boxes. add one with carlos fleets boxes add --boxes 1 %s"

// managedBootShow is show's sentence for b's last boot breadcrumb, once the
// one console-output read has happened; "" before that.
func managedBootShow(b managedBox) string {
	if !b.BootDiagnosed {
		return ""
	}
	if !b.BootRead {
		return managedBootUnread
	}
	last := b.BootBreadcrumbs
	if i := strings.LastIndexByte(last, '\n'); i >= 0 {
		last = last[i+1:]
	}
	if text, ok := managedBootText[last]; ok {
		return text
	}
	return managedBootNoProgress
}

// COPY: boot progress sentences await controller copy review.
const managedBootNoProgress = "the box left no boot progress on its console" // COPY

// managedBootUnread: the one read failed, or the console stopped before it
// finished; nothing is claimed about the box's console.
const managedBootUnread = "the console could not read the box's boot progress" // COPY

var managedBootText = map[string]string{
	managedboot.CodeSeedVerified:    "the box verified its first binary but did not start enrolling",           // COPY
	managedboot.CodeEnrolPending:    "the box was still waiting to enrol with the console",                     // COPY
	managedboot.CodeEnrolFailed:     "the box could not enrol with the console",                                // COPY
	managedboot.CodeStableVerified:  "the box installed the current release but did not start joining",         // COPY
	managedboot.CodeJoining:         "the box started joining its fleet but did not pass its readiness checks", // COPY
	managedboot.CodeBootstrapFailed: "the box's boot setup failed before it could join its fleet",              // COPY
}
