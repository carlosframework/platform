package console

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

const replicaReleaseChanged = "this instance changed before the operation finished. the app keeps serving"
const replicaCoordinatorChanged = "this instance changed before the coordination update finished. try again"

// replicaFleetRecord authenticates before exposing any record information. The
// same check runs again under the app lock immediately before the typed writer.
func (s *Server) replicaFleetRecord(r *http.Request) (*provision.Record, string, []provision.SoleFleetBox, bool) {
	account, app, host := r.PathValue("account"), r.PathValue("app"), r.PathValue("host")
	if !release.ValidAccount(account) || !release.ValidApp(app) || !provision.ValidHostShape(host) {
		return nil, "", nil, false
	}
	name := r.Header.Get("Carlos-Tunnel-Name")
	fleet, box, ok := strings.Cut(name, "/")
	if !ok {
		return nil, "", nil, false
	}
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil || !bearer || !fleetIdentityOK(reg, name, token, fleet, account) {
		return nil, "", nil, false
	}
	rec, _, err := s.readRecord(r.Context(), account, app, host)
	if err != nil || rec == nil || rec.Retired || rec.Region != "fleet/"+fleet {
		return nil, "", nil, false
	}
	var proof []provision.SoleFleetBox
	if a := rec.ReplicaAssignment; a != nil {
		if !a.Contains(box) && !slices.Contains(a.Retiring, box) && !(rec.Coordinator != nil && rec.Coordinator.Box == box) {
			return nil, "", nil, false
		}
	} else if rec.FleetBox == "" {
		sole, ok := soleActiveFleetBox(reg, fleet)
		if !ok || sole.Box != box {
			return nil, "", nil, false
		}
		proof = []provision.SoleFleetBox{sole}
	} else if rec.FleetBox != box {
		return nil, "", nil, false
	}
	return rec, box, proof, true
}

func soleActiveFleetBox(reg consoleRegistry, fleet string) (provision.SoleFleetBox, bool) {
	boxes, err := reg.ListFleetBoxes(fleet)
	if err != nil {
		return provision.SoleFleetBox{}, false
	}
	sole := provision.SoleFleetBox{Fleet: fleet}
	for _, box := range boxes {
		if box.Status != "active" {
			continue
		}
		if sole.Box != "" {
			return provision.SoleFleetBox{}, false
		}
		sole.Box = box.Label
	}
	return sole, sole.Box != ""
}

func replicaPayload(r *http.Request, dst any) bool {
	d := json.NewDecoder(io.LimitReader(r.Body, 8193))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil {
		return false
	}
	return d.Decode(new(any)) == io.EOF
}

func (s *Server) handleReplicaCoordinator(w http.ResponseWriter, r *http.Request) {
	rec, box, _, ok := s.replicaFleetRecord(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Incarnation string `json:"incarnation"`
		Revision    uint64 `json:"revision,omitempty"`
		replicas.CoordinatorChange
	}
	if !replicaPayload(r, &req) || req.Box != "" && req.Box != box {
		http.NotFound(w, r)
		return
	}
	req.Box = box
	id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: req.Incarnation}
	var result *provision.Record
	unauthorized := false
	err := s.withRecordLock(id.Account, id.App, func() error {
		current, _, proof, ok := s.replicaFleetRecord(r)
		if !ok {
			unauthorized = true
			return replicas.ErrFenced
		}
		if req.Op == "retired" {
			a := current.ReplicaAssignment
			if a == nil || !slices.Contains(a.Retiring, box) || a.Revision != req.Revision {
				return replicas.ErrFenced
			}
			var err error
			result, err = provision.RecordReplicaRetired(r.Context(), s.cfg.Releases, id, req.Revision, box)
			return err
		}
		var err error
		result, err = provision.SetRecordCoordinator(r.Context(), s.cfg.Releases, id, req.CoordinatorChange, time.Now(), proof...)
		return err
	})
	if unauthorized {
		http.NotFound(w, r)
		return
	}
	var held *replicas.CoordinatorHeldError
	if errors.As(err, &held) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(struct {
			RetryAt time.Time `json:"retry_at"`
		}{held.RetryAt})
		return
	}
	if err != nil {
		status := http.StatusServiceUnavailable
		var held *replicas.CoordinatorHeldError
		if errors.Is(err, replicas.ErrFenced) || errors.Is(err, replicas.ErrInvalid) || errors.As(err, &held) {
			status = http.StatusConflict
		}
		jsonError(w, status, replicaCoordinatorChanged)
		return
	}
	if req.Op != "renew" {
		s.bumpSerial(r.Context())
	}
	if req.Op == "retired" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result.ReplicaAssignment)
		return
	}
	remaining := time.Until(result.Coordinator.ExpiresAt).Milliseconds()
	if remaining < 0 {
		remaining = 0
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(replicas.CoordinatorReply{Lease: *result.Coordinator, RemainingMS: remaining})
}

func (s *Server) handleReplicaRelease(w http.ResponseWriter, r *http.Request) {
	rec, box, _, ok := s.replicaFleetRecord(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Incarnation string `json:"incarnation"`
		replicas.ReleaseChange
	}
	if !replicaPayload(r, &req) {
		http.NotFound(w, r)
		return
	}
	id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: req.Incarnation}
	var result *provision.Record
	unauthorized := false
	changed := false
	err := s.withRecordLock(id.Account, id.App, func() error {
		current, _, proof, ok := s.replicaFleetRecord(r)
		if !ok {
			unauthorized = true
			return replicas.ErrFenced
		}
		if current.Coordinator == nil || current.Coordinator.Box != box || current.Coordinator.Term != req.Term {
			return replicas.ErrFenced
		}
		next := replicas.Deploy{ID: req.ID, Incarnation: req.Incarnation, Term: req.Term, Target: req.Target, Phase: req.Op}
		if next.Phase == "begin" {
			next.Phase = "pending"
		}
		if current.ReplicaDeploy != nil && current.ReplicaDeploy.ID == req.ID {
			next.Previous = current.ReplicaDeploy.Previous
		}
		var err error
		result, err = provision.SetRecordReplicaRelease(r.Context(), s.cfg.Releases, id, req.Revision, next, proof...)
		if err == nil {
			changed = result.RecordSeq != current.RecordSeq
		}
		return err
	})
	if unauthorized {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		status := http.StatusServiceUnavailable
		var held *replicas.CoordinatorHeldError
		if errors.Is(err, replicas.ErrFenced) || errors.Is(err, replicas.ErrInvalid) || errors.As(err, &held) {
			status = http.StatusConflict
		}
		jsonError(w, status, replicaReleaseChanged)
		return
	}
	if changed {
		s.bumpSerial(r.Context())
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result.ReplicaDeploy)
}
