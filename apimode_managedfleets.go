package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

type apiManagedCheck struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

type apiFleetShowBox struct {
	// Maintenance is where the box's maintenance stands (#1900), absent
	// for a box not in maintenance.
	Maintenance *apiFleetMaintenance       `json:"maintenance,omitempty"`
	Label       string                     `json:"label"`
	State       string                     `json:"state"`
	Version     string                     `json:"version"`
	LastError   string                     `json:"last_error"`
	Checks      map[string]apiManagedCheck `json:"checks"`
	// Boot is the console's sentence for how far a box that missed its
	// readiness deadline got. Absent otherwise.
	Boot string `json:"boot,omitempty"`
	// Note is the console's sentence for why the box is where it is, such
	// as why its launch was rejected. Absent otherwise.
	Note string `json:"note,omitempty"`
	// Removal is active while a removal of the box runs, confirming once
	// its cleanup checks hourly, stopped when it stopped without
	// terminating anything, done once the box is terminated. Absent for a
	// box nobody removed. Show follows only active ones.
	Removal string `json:"removal,omitempty"`
}

type apiFleetShowPlan struct {
	Region       string `json:"region"`
	Size         string `json:"size"`
	InstanceType string `json:"instance_type,omitempty"`
	Boxes        int    `json:"boxes"`
	// Places is only there where boxes are paid for.
	Places *apiFleetShowPlaces `json:"places,omitempty"`
}

// apiFleetShowPlaces is how many boxes of a size the account pays for and
// how many of those it uses.
type apiFleetShowPlaces struct {
	Size string `json:"size"`
	Paid int    `json:"paid"`
	Used int    `json:"used"`
}
type apiFleetShowOperation struct {
	Plan      *apiFleetShowPlan `json:"plan,omitempty"`
	ID        string            `json:"id"`
	Kind      string            `json:"kind"`
	State     string            `json:"state"`
	Outcome   string            `json:"outcome"`
	Error     string            `json:"error"`
	Requested int               `json:"requested"`
	// Summary is the console's sentence for a closed operation that left
	// boxes behind; shown in place of Error.
	Summary string `json:"summary,omitempty"`
}

type apiFleetShowReply struct {
	Name      string                 `json:"name"`
	Managed   bool                   `json:"managed"`
	Boxes     []apiFleetShowBox      `json:"boxes"`
	Operation *apiFleetShowOperation `json:"operation,omitempty"`
	// The fleet credential's state, such as needs-operator: codes only,
	// never a key or secret. Absent on a fleet that needs nothing.
	CredentialState  string `json:"credential_state,omitempty"`
	CredentialReason string `json:"credential_reason,omitempty"`
	// Places is the account's, of this fleet's size, where boxes are paid for.
	Places *apiFleetShowPlaces `json:"places,omitempty"`
	// Note is the fleet's own sentence, such as how to add a box to a
	// managed fleet with none live. Absent otherwise.
	Note string `json:"note,omitempty"`
}

func (s *apiSession) showFleet(ctx context.Context, a apiAcct, name string) (apiFleetShowReply, error) {
	code, body, err := s.getJSON(ctx, fleetPath(a, "/"+url.PathEscape(name)))
	if err != nil {
		return apiFleetShowReply{}, err
	}
	if code != http.StatusOK {
		return apiFleetShowReply{}, apiErrorFromBody(code, body)
	}
	var out apiFleetShowReply
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf("fleets show: unreadable response: %w", err)
	} // COPY
	if out.Name != name || out.Boxes == nil {
		return apiFleetShowReply{}, fmt.Errorf("fleets show: incomplete response")
	} // COPY
	return out, nil
}

// COPY: errors and progress await controller copy review.
func (s *apiSession) createManagedFleet(ctx context.Context, a apiAcct, name, region, size, requestID string, boxes int) (apiFleetShowReply, error) {
	return s.postManagedFleet(ctx, a, name, "/new", map[string]any{"name": name, "managed": true, "region": region, "size": size, "boxes": boxes, "request_id": requestID})
}
func (s *apiSession) addManagedFleetBoxes(ctx context.Context, a apiAcct, name, requestID string, boxes int) (apiFleetShowReply, error) {
	return s.postManagedFleet(ctx, a, name, "/"+url.PathEscape(name)+"/managed-boxes", map[string]any{"boxes": boxes, "request_id": requestID})
}
func (s *apiSession) postManagedFleet(ctx context.Context, a apiAcct, name, path string, in any) (out apiFleetShowReply, err error) {
	for attempt := 0; attempt < 3; attempt++ {
		code, body, e := s.postAsking(ctx, fleetPath(a, path), in, askGrowth)
		if e == nil && code != http.StatusAccepted {
			return out, apiErrorFromBody(code, body)
		}
		if e != nil && code == http.StatusConflict {
			return out, e // postAsking's: not accepted
		}
		if e == nil {
			e = json.Unmarshal(body, &out)
			if e == nil && out.Name == name && out.Managed && out.Boxes != nil && out.Operation != nil && out.Operation.ID != "" && out.Operation.Plan != nil {
				return out, nil
			}
			if e == nil {
				e = fmt.Errorf("managed fleet: incomplete operation response")
			}
		}
		err = e
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if attempt < 2 {
			if e = waitManagedPoll(ctx); e != nil {
				return out, e
			}
		}
	}
	return out, err
}

// errBoxRemoveUnreadable is an answer the CLI cannot read: C16, since a
// re-run is safe and answers what happened.
var errBoxRemoveUnreadable = errors.New("could not start the removal. try again")

// removeManagedBox asks the console to remove one managed box: the
// remove door's outcome (started, already_removing or already_removed),
// or the console's refusal as an error.
func (s *apiSession) removeManagedBox(ctx context.Context, a apiAcct, fleet, label string) (string, error) {
	code, body, err := s.postAsking(ctx, fleetPath(a, "/"+url.PathEscape(fleet)+"/boxes/"+url.PathEscape(label)+"/remove"), struct{}{}, askDestroy)
	if err != nil {
		return "", err
	}
	if code != http.StatusOK {
		return "", apiErrorFromBody(code, body)
	}
	var out struct {
		Outcome string `json:"outcome"`
	}
	if err = json.Unmarshal(body, &out); err != nil || out.Outcome == "" {
		return "", errBoxRemoveUnreadable
	}
	return out.Outcome, nil
}

// removeManagedFleet asks the console to remove every box of a managed
// fleet: how many boxes are being removed, or the console's refusal as an
// error.
func (s *apiSession) removeManagedFleet(ctx context.Context, a apiAcct, fleet string) (int, error) {
	code, body, err := s.postJSON(ctx, fleetPath(a, "/"+url.PathEscape(fleet)+"/remove"), struct{}{})
	if err != nil {
		return 0, err
	}
	if code != http.StatusOK {
		return 0, apiErrorFromBody(code, body)
	}
	var out struct {
		Started *int `json:"started"`
	}
	if err = json.Unmarshal(body, &out); err != nil || out.Started == nil || *out.Started < 0 {
		return 0, errBoxRemoveUnreadable
	}
	return *out.Started, nil
}
func waitManagedPoll(ctx context.Context) error {
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func managedFollowInterrupted(w io.Writer, name string) {
	fmt.Fprintf(w, "following stopped. the operation continues. run carlos fleets show %s to follow it again\n", name)
}

// msgRemovalFollowInterrupted is C62: follow interrupted while only a
// removal was being followed.
const msgRemovalFollowInterrupted = "following stopped. the removal continues. run carlos fleets show %s to follow it again"

// managedRemovalActive reports whether any box of out is being removed.
func managedRemovalActive(out apiFleetShowReply) bool {
	for _, b := range out.Boxes {
		if b.Removal == "active" {
			return true
		}
	}
	return false
}
func (s *apiSession) followManagedFleet(ctx context.Context, a apiAcct, name string, w io.Writer) error {
	return s.followManagedFleetFrom(ctx, a, name, w, nil, true)
}

// followManagedFleetFrom prints the fleet each time it changes while its
// operation is open or, with removals (carlos fleets show), any box's
// removal is active, and stops once neither is true. create and boxes add
// follow only their own operation. Only the operation decides the exit
// status: a stopped removal has printed its note and is no failure.
func (s *apiSession) followManagedFleetFrom(ctx context.Context, a apiAcct, name string, w io.Writer, initial *apiFleetShowReply, removals bool) (err error) {
	onlyRemovals := false
	defer func() {
		if ctx.Err() == nil {
			return
		}
		if onlyRemovals {
			fmt.Fprintf(w, msgRemovalFollowInterrupted+"\n", name)
			return
		}
		managedFollowInterrupted(w, name)
	}()
	var previous []byte
	for {
		var out apiFleetShowReply
		if initial != nil {
			out = *initial
			initial = nil
		} else {
			out, err = s.showFleet(ctx, a, name)
			if err != nil {
				return err
			}
		}
		encoded, _ := json.Marshal(out)
		if !bytes.Equal(previous, encoded) {
			printFleetShow(w, out)
			previous = encoded
		}
		opOpen := out.Operation != nil && out.Operation.State == "open"
		onlyRemovals = !opOpen
		if !opOpen && !(removals && managedRemovalActive(out)) {
			if out.Operation != nil && (out.Operation.State == "failed" || out.Operation.Outcome == "failed" || out.Operation.Error != "") {
				return fmt.Errorf("managed fleet operation %s finished with failures", out.Operation.ID)
			}
			return nil
		}
		if err = waitManagedPoll(ctx); err != nil {
			return err
		}
	}
}
func printManagedPlan(w io.Writer, p *apiFleetShowPlan) {
	if p == nil {
		return
	}
	typ := p.InstanceType
	if typ == "" {
		typ = "pending allocation"
	}
	fmt.Fprintf(w, "Plan: %d boxes, region %s, size %s, instance type %s\n", p.Boxes, p.Region, p.Size, typ)
	printManagedPlaces(w, p.Places)
}

// Approved with the Billing page's Boxes section (2026-12-28).
const msgFleetPlaces = "Paid for: %d %s, %d in use"

func printManagedPlaces(w io.Writer, p *apiFleetShowPlaces) {
	if p == nil {
		return
	}
	boxes := p.Size + " boxes"
	if p.Paid == 1 {
		boxes = p.Size + " box"
	}
	fmt.Fprintf(w, msgFleetPlaces+"\n", p.Paid, boxes, p.Used)
}
func (s *apiSession) runManagedFleet(ctx context.Context, a apiAcct, name, kind, region, size, requestID string, boxes int, w io.Writer) error {
	req := map[string]any{"name": name, "kind": kind, "boxes": boxes, "request_id": requestID}
	if kind == "create" {
		req["region"], req["size"] = region, size
	}
	code, body, err := s.postJSON(ctx, fleetPath(a, "/managed-plan"), req)
	if err != nil {
		return err
	}
	if code != 200 {
		return apiErrorFromBody(code, body)
	}
	var plan apiFleetShowPlan
	if err = json.Unmarshal(body, &plan); err != nil {
		return err
	}
	if plan.Region == "" || plan.Size == "" || plan.Boxes != boxes {
		return fmt.Errorf("managed fleet: incomplete plan response")
	}
	printManagedPlan(w, &plan)
	var out apiFleetShowReply
	if kind == "create" {
		out, err = s.createManagedFleet(ctx, a, name, region, size, requestID, boxes)
	} else {
		out, err = s.addManagedFleetBoxes(ctx, a, name, requestID, boxes)
	}
	if err != nil {
		if ctx.Err() != nil && !errors.Is(err, errUnsavedDeclined) {
			managedFollowInterrupted(w, name)
		}
		return err
	}
	plan.Places = nil // the preview's alone
	if *out.Operation.Plan != plan {
		fmt.Fprintln(w, "Accepted plan:")
		printManagedPlan(w, out.Operation.Plan)
	}
	return s.followManagedFleetFrom(ctx, a, name, w, &out, false)
}
