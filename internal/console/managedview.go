package console

import (
	"context"
	"database/sql"
	"log"
	"net/http"
)

type managedCheck struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

type fleetShowBox struct {
	Label     string                  `json:"label"`
	State     string                  `json:"state"`
	Version   string                  `json:"version"`
	LastError string                  `json:"last_error"`
	Checks    map[string]managedCheck `json:"checks"`
}

type fleetShowPlan struct {
	Region       string `json:"region"`
	Size         string `json:"size"`
	InstanceType string `json:"instance_type,omitempty"`
	Boxes        int    `json:"boxes"`
}

type fleetShowOperation struct {
	Plan      *fleetShowPlan `json:"plan,omitempty"`
	ID        string         `json:"id"`
	Kind      string         `json:"kind"`
	State     string         `json:"state"`
	Outcome   string         `json:"outcome"`
	Error     string         `json:"error"`
	Requested int            `json:"requested"`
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
	for _, b := range boxes {
		out.Boxes = append(out.Boxes, fleetShowBox{Label: b.Label, State: b.Status, Version: versions[b.Label], Checks: map[string]managedCheck{}})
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
	for _, b := range boxes {
		if b.OpID == op.ID {
			out.Plan.InstanceType = b.Launch.InstanceType
			if b.LastError != "" || b.State == "failed" || b.State == "terminating" || b.State == "terminated" {
				failed = true
			}
		}
	}
	if op.State != "open" {
		out.Outcome = "success"
		if failed {
			out.Outcome = "failed"
		}
	}
	return out
}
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
		checks := b.Checks
		if checks == nil {
			checks = map[string]managedCheck{}
		}
		out.Boxes = append(out.Boxes, fleetShowBox{Label: b.Label, State: state, Version: b.ObservedVersion, LastError: b.LastError, Checks: checks})
	}
	return out, nil
}
