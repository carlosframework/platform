package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	Label     string                     `json:"label"`
	State     string                     `json:"state"`
	Version   string                     `json:"version"`
	LastError string                     `json:"last_error"`
	Checks    map[string]apiManagedCheck `json:"checks"`
	// Boot is the console's sentence for how far a box that missed its
	// readiness deadline got. Absent otherwise.
	Boot string `json:"boot,omitempty"`
}

type apiFleetShowPlan struct {
	Region       string `json:"region"`
	Size         string `json:"size"`
	InstanceType string `json:"instance_type,omitempty"`
	Boxes        int    `json:"boxes"`
}
type apiFleetShowOperation struct {
	Plan      *apiFleetShowPlan `json:"plan,omitempty"`
	ID        string            `json:"id"`
	Kind      string            `json:"kind"`
	State     string            `json:"state"`
	Outcome   string            `json:"outcome"`
	Error     string            `json:"error"`
	Requested int               `json:"requested"`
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
		code, body, e := s.postJSON(ctx, fleetPath(a, path), in)
		if e == nil && code != http.StatusAccepted {
			return out, apiErrorFromBody(code, body)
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
func (s *apiSession) followManagedFleet(ctx context.Context, a apiAcct, name string, w io.Writer) error {
	return s.followManagedFleetFrom(ctx, a, name, w, nil)
}
func (s *apiSession) followManagedFleetFrom(ctx context.Context, a apiAcct, name string, w io.Writer, initial *apiFleetShowReply) (err error) {
	defer func() {
		if ctx.Err() != nil {
			managedFollowInterrupted(w, name)
		}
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
		if out.Operation == nil || out.Operation.State != "open" {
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
		if ctx.Err() != nil {
			managedFollowInterrupted(w, name)
		}
		return err
	}
	if *out.Operation.Plan != plan {
		fmt.Fprintln(w, "Accepted plan:")
		printManagedPlan(w, out.Operation.Plan)
	}
	return s.followManagedFleetFrom(ctx, a, name, w, &out)
}
