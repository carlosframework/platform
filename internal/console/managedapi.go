package console

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

type managedAPIRequest struct {
	Name      string `json:"name"`
	Managed   bool   `json:"managed"`
	Region    string `json:"region"`
	Size      string `json:"size"`
	Boxes     int    `json:"boxes"`
	RequestID string `json:"request_id"`
}

func (s *Server) handleAPIFleetNew(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiAccount(w, r); !ok {
		return
	}
	var raw json.RawMessage
	if !readManagedJSON(w, r, &raw) {
		return
	}
	var kind struct {
		Managed bool `json:"managed"`
	}
	if json.Unmarshal(raw, &kind) != nil {
		jsonError(w, 400, "invalid fleet request")
		return
	} // COPY
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if kind.Managed {
		s.handleAPIManagedFleetCreate(w, r)
	} else {
		s.handleAPIBYOFleetNew(w, r)
	}
}

// COPY: request errors and operation progress in this file await controller review.
func readManagedJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	return readManagedJSONLimit(w, r, out, 16<<10)
}

func readManagedJSONLimit(w http.ResponseWriter, r *http.Request, out any, limit int64) bool {
	ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if strings.TrimSpace(strings.ToLower(ct)) != "application/json" {
		jsonError(w, 415, "send a JSON request")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		jsonError(w, 400, "invalid managed fleet request")
		return false
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		jsonError(w, 400, "send one managed fleet request")
		return false
	}
	return true
}
func (s *Server) managedAPIError(w http.ResponseWriter, err error) {
	var refusal *managedStoreError
	if errors.As(err, &refusal) {
		writeJSON(w, refusal.Status, struct {
			Error     string `json:"error"`
			Operation string `json:"operation,omitempty"`
			Code      string `json:"code,omitempty"`
		}{refusal.Reason, refusal.OpID, refusal.Code})
		return
	}
	log.Printf("console: managed fleet: %v", err)
	jsonError(w, 503, "managed fleet operation is unavailable")
}
func (s *Server) managedAPIEntitlement(w http.ResponseWriter, acct *Account) bool {
	if err := s.checkFleets(acct); err != nil {
		if isPlanCap(err) {
			writeJSON(w, 409, map[string]any{"error": err.Error(), "code": "cap"})
		} else {
			jsonError(w, 502, planCheckFailedCopy)
		}
		return false
	}
	return true
}

// Check before rate limits, operation joins and growth prompts. The
// reservation checks again under the fleet lock. If settings are unavailable,
// frozen replays still work, but new reservations and previews fail closed.
func (s *Server) managedAPIAccount(w http.ResponseWriter, r *http.Request, acct *Account) bool {
	if snap, err := s.managedSnapshot(r.Context()); err == nil && !snap.allowsAccount(acct.Sqid) {
		jsonError(w, http.StatusForbidden, managedAccountDenied)
		return false
	}
	return true
}

func (s *Server) handleAPIManagedFleetCreate(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.apiAccount(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, 409, errManagedHostClaim.Error())
		return
	}
	var in managedAPIRequest
	if !readManagedJSON(w, r, &in) {
		return
	}
	if !in.Managed {
		jsonError(w, 400, "set managed to true")
		return
	}
	req := managedRequest{RequestID: in.RequestID, Account: acct.Sqid, Fleet: strings.TrimSpace(in.Name), Kind: "create", Region: in.Region, Size: in.Size, Boxes: in.Boxes, CreatedBy: addr}
	if !validManagedRequest(req) {
		s.managedAPIError(w, managedRefusal(400, "invalid managed fleet request", ""))
		return
	}
	if !s.managedAPIAccount(w, r, acct) {
		return
	}
	if op, _, found, err := s.store.lookupManagedRequest(r.Context(), req); found || err != nil {
		if err != nil {
			s.managedAPIError(w, err)
		} else {
			s.managedAPIReserved(w, r, op)
		}
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowCreate(p, time.Now()) {
		jsonError(w, 429, "fleet creation limit reached for today")
		return
	}
	if !s.managedAPIEntitlement(w, acct) {
		return
	}
	op, _, _, err := s.reserveManagedFleet(r.Context(), req)
	if err != nil {
		s.managedAPIError(w, err)
		return
	}
	s.managedAPIReserved(w, r, op)
}
func (s *Server) handleAPIManagedFleetAdd(w http.ResponseWriter, r *http.Request) {
	addr, acct, fleet, reg, ok := s.apiFleet(w, r)
	if !ok {
		return
	}
	if !fleet.Managed {
		jsonError(w, 409, "this fleet is not managed")
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, 409, errManagedHostClaim.Error())
		return
	}
	var in struct {
		Boxes     int             `json:"boxes"`
		RequestID string          `json:"request_id"`
		Accept    acceptedUnsaved `json:"accept_no_saved_copy"`
	}
	if !readManagedJSONLimit(w, r, &in, acceptBodyLimit) {
		return
	}
	req := managedRequest{RequestID: in.RequestID, Account: acct.Sqid, Fleet: fleet.Name, Kind: "add", Boxes: in.Boxes, CreatedBy: addr}
	if err := s.managedAddShape(r.Context(), &req); err != nil {
		s.managedAPIError(w, err)
		return
	}
	if !validManagedRequest(req) {
		s.managedAPIError(w, managedRefusal(400, "invalid managed fleet request", ""))
		return
	}
	if !s.managedAPIAccount(w, r, acct) {
		return
	}
	if op, _, found, err := s.store.lookupManagedRequest(r.Context(), req); found || err != nil {
		if err != nil {
			s.managedAPIError(w, err)
		} else {
			s.managedAPIReserved(w, r, op)
		}
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, 429, "too many requests. try again shortly")
		return
	}
	if !s.managedAPIEntitlement(w, acct) {
		return
	}
	// #1008: growth past one active box must not cut off an unlabelled
	// instance running a stateless build. Judged before the reservation,
	// so nothing is provisioned on a refusal.
	if ref := s.fleetGrowthBy(r.Context(), reg, acct, fleet.Name, "", req.Boxes); ref != nil {
		writeDoorRefusalJSON(w, r, ref)
		return
	}
	op, _, _, err := s.reserveManagedFleetChecked(r.Context(), req, func() error {
		return s.growthSavedCopyGate(r.Context(), reg, fleet.Name, "", req.Boxes, in.Accept)
	})
	if writeNoSavedCopy(w, err) {
		return
	}
	if errors.Is(err, errSavedCopiesUnread) {
		jsonError(w, http.StatusServiceUnavailable, msgSavedCopiesUnread)
		return
	}
	if err != nil {
		s.managedAPIError(w, err)
		return
	}
	s.managedAPIReserved(w, r, op)
}
func (s *Server) managedAddShape(ctx context.Context, req *managedRequest) error {
	ops, boxes, err := s.store.ManagedFleet(ctx, req.Account, req.Fleet)
	if err != nil {
		return err
	}
	for _, op := range ops {
		if op.Kind == "create" {
			req.Region, req.Size = op.Region, op.Size
			return nil
		}
	}
	for _, b := range boxes {
		req.Region, req.Size = b.Region, b.Size
		return nil
	}
	return managedRefusal(409, "managed fleet has no creation plan", "")
}
func (s *Server) managedAPIReserved(w http.ResponseWriter, r *http.Request, op managedOp) {
	out, err := s.managedFleetView(r.Context(), op.Account, op.Fleet, &op)
	if err != nil {
		s.managedAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, out)
}

func (s *Server) handleAPIManagedFleetPlan(w http.ResponseWriter, r *http.Request) {
	_, acct, ok := s.apiAccount(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, 409, errManagedHostClaim.Error())
		return
	}
	if !s.managedAPIAccount(w, r, acct) || !s.managedAPIEntitlement(w, acct) {
		return
	}
	var in struct {
		Name      string `json:"name"`
		Kind      string `json:"kind"`
		Region    string `json:"region"`
		Size      string `json:"size"`
		Boxes     int    `json:"boxes"`
		RequestID string `json:"request_id"`
	}
	if !readManagedJSON(w, r, &in) {
		return
	}
	req := managedRequest{Account: acct.Sqid, Fleet: strings.TrimSpace(in.Name), Kind: in.Kind, Region: in.Region, Size: in.Size, Boxes: in.Boxes, RequestID: in.RequestID}
	if !registry.ValidTunnelName(req.Fleet) || req.Boxes <= 0 || (req.Kind != "create" && req.Kind != "add") || (req.RequestID != "" && !managedRequestID.MatchString(req.RequestID)) {
		jsonError(w, 400, "invalid managed fleet request")
		return
	}
	if req.Kind == "add" {
		r.SetPathValue("fleet", req.Fleet)
		f, _, ok := s.apiFleetOf(w, r, acct)
		if !ok {
			return
		}
		if !f.Managed {
			jsonError(w, 409, "this fleet is not managed")
			return
		}
		if in.Region != "" || in.Size != "" {
			jsonError(w, 400, "new boxes must use the fleet's original region and size")
			return
		}
		if err := s.managedAddShape(r.Context(), &req); err != nil {
			s.managedAPIError(w, err)
			return
		}
	}
	if plan, found, err := s.managedPreviewExisting(r.Context(), req); err != nil {
		s.managedAPIError(w, err)
		return
	} else if found {
		writeJSON(w, 200, plan)
		return
	}
	if s.cfg.ManagedCompute == nil || s.cfg.ManagedStorage == nil {
		jsonError(w, 503, "managed providers are unavailable")
		return
	}
	snap, err := s.managedSnapshot(r.Context())
	if err != nil {
		s.managedAPIError(w, err)
		return
	}
	if !snap.allowsAccount(req.Account) {
		jsonError(w, http.StatusForbidden, managedAccountDenied)
		return
	}
	resolved, err := resolveManagedConfig(snap, req.Region, req.Size, 1)
	if err != nil {
		jsonError(w, 409, err.Error())
		return
	}
	places, release, err := s.holdBoxPlaces(r.Context(), acct, time.Now())
	if err != nil {
		s.managedAPIError(w, err)
		return
	}
	defer release()
	if err := places.refuse(r.Context(), s.store.db, req.Account, req.Size, req.Boxes); err != nil {
		s.managedAPIError(w, err)
		return
	}
	out := fleetShowPlan{Region: req.Region, Size: req.Size, InstanceType: resolved.Launch.InstanceType, Boxes: req.Boxes}
	if out.Places, err = s.showPlaces(r.Context(), req.Account, req.Size); err != nil {
		s.managedAPIError(w, err)
		return
	}
	writeJSON(w, 200, out)
}

// Preview does not insert a request alias. Only the mutating POST joins an operation.
func (s *Server) managedPreviewExisting(ctx context.Context, req managedRequest) (*fleetShowPlan, bool, error) {
	var op managedOp
	var id string
	var payload []byte
	err := s.store.db.QueryRowContext(ctx, `SELECT op_id,payload FROM managed_request_aliases WHERE account=? AND request_id=?`, req.Account, req.RequestID).Scan(&id, &payload)
	if err == nil {
		if !bytes.Equal(payload, managedPayload(req)) {
			return nil, false, managedRefusal(409, "this request ID was already used with different parameters", "")
		}
		op, err = scanManagedOp(s.store.db.QueryRowContext(ctx, `SELECT `+managedOpCols+` FROM managed_ops WHERE id=? AND account=?`, id, req.Account))
	} else if err == sql.ErrNoRows {
		op, err = scanManagedOp(s.store.db.QueryRowContext(ctx, `SELECT `+managedOpCols+` FROM managed_ops WHERE fleet=? AND account=? AND state='open'`, req.Fleet, req.Account))
		if err == sql.ErrNoRows {
			return nil, false, nil
		}
		if err == nil && !managedMatches(op, req) {
			return nil, false, managedRefusal(409, "another operation is in progress for this fleet. wait for it to finish", op.ID)
		}
	}
	if err != nil {
		return nil, false, err
	}
	boxes, err := managedLoadBoxes(ctx, s.store.db, `WHERE op_id=? AND account=?`, op.ID, req.Account)
	if err != nil {
		return nil, false, err
	}
	return managedOperationView(op, boxes).Plan, true, nil
}
