package console

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/interactive"
	"golang.org/x/net/websocket"
)

const demoBuildStreamPath = "/api/box/demo-builds"

type demoPeer struct {
	movedWire   []byte
	movedError  string
	serving     *demo.ServingControl
	issued      []demo.ServingControl
	servingAck  int64
	name, token string
	ready       demobuild.WorkerReady
	seen        time.Time
	wake        chan struct{}
	ws          *websocket.Conn
	reconcile   bool
}

func (p *demoPeer) box() string { _, box, _ := strings.Cut(p.name, "/"); return box }
func (s *Server) demoPeerOK(p *demoPeer) bool {
	if !s.cfg.Demo.BoxMode() || s.cfg.HostClaim || time.Since(p.seen) > 30*time.Second {
		return false
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil || !fleetIdentityOK(reg, p.name, p.token, s.cfg.Demo.Fleet, s.cfg.Demo.Account) {
		return false
	}
	return true
}
func (s *Server) demoEligiblePeers() []demoPeer {
	s.demoJobs.mu.Lock()
	defer s.demoJobs.mu.Unlock()
	var out []demoPeer
	for _, p := range s.demoJobs.peers {
		if !s.demoPeerOK(p) || (!p.ready.Valid() || p.ready.ServingProbe == 0) {
			continue
		}
		reg, err := openRegistry(s.cfg.Registry)
		if err != nil {
			continue
		}
		box, err := findFleetBox(reg, s.cfg.Demo.Fleet, p.box())
		if err != nil || box == nil || box.DrainingSince != 0 {
			continue
		}
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].box() < out[j].box() })
	return out
}
func (s *Server) wakeDemoBox(box string) {
	s.demoJobs.mu.Lock()
	defer s.demoJobs.mu.Unlock()
	if p := s.demoJobs.peers[box]; p != nil {
		select {
		case p.wake <- struct{}{}:
		default:
		}
	}
}
func (s *Server) closeDemoPeers() {
	s.demoJobs.mu.Lock()
	defer s.demoJobs.mu.Unlock()
	for box, p := range s.demoJobs.peers {
		if p.ws != nil {
			p.ws.Close()
		}
		delete(s.demoJobs.peers, box)
	}
}
func (s *Server) revalidateDemoPeers() {
	s.demoJobs.mu.Lock()
	defer s.demoJobs.mu.Unlock()
	for box, p := range s.demoJobs.peers {
		if !s.demoPeerOK(p) {
			if p.ws != nil {
				p.ws.Close()
			}
			delete(s.demoJobs.peers, box)
		}
	}
}
func (s *Server) demoBoxAuth(r *http.Request) (name, token string, ok bool) {
	if !s.cfg.Demo.BoxMode() || s.cfg.HostClaim {
		return "", "", false
	}
	if len(r.Header.Values("Authorization")) != 1 || len(r.Header.Values("Carlos-Tunnel-Name")) != 1 {
		return "", "", false
	}
	name = r.Header.Get("Carlos-Tunnel-Name")
	token, ok = strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	reg, err := openRegistry(s.cfg.Registry)
	return name, token, ok && err == nil && fleetIdentityOK(reg, name, token, s.cfg.Demo.Fleet, s.cfg.Demo.Account)
}
func (s *Server) handleDemoBuildStream(w http.ResponseWriter, r *http.Request) {
	name, token, ok := s.demoBoxAuth(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	interactive.NewServer(func(ws *websocket.Conn) {
		defer ws.Close()
		ws.MaxPayloadBytes = demobuild.MaxJobWire * 2
		_ = ws.SetDeadline(time.Now().Add(10 * time.Second))
		var raw []byte
		if websocket.Message.Receive(ws, &raw) != nil {
			return
		}
		var ready demobuild.WorkerReady
		if demobuild.DecodeMessage(raw, &ready) != nil || (!ready.Valid() && !ready.EmptyBuild()) {
			return
		}
		if ready.ServingAck != 0 {
			return
		}
		p := &demoPeer{name: name, token: token, ready: ready, seen: time.Now(), wake: make(chan struct{}, 1), ws: ws}
		s.demoJobs.mu.Lock()
		if !s.demoPeerOK(p) {
			s.demoJobs.mu.Unlock()
			return
		}
		if s.demoJobs.peers == nil {
			s.demoJobs.peers = map[string]*demoPeer{}
		}
		if old := s.demoJobs.peers[p.box()]; old != nil && old.ws != nil {
			old.ws.Close()
		}
		s.demoJobs.peers[p.box()] = p
		s.demoJobs.mu.Unlock()
		defer func() {
			s.demoJobs.mu.Lock()
			if s.demoJobs.peers[p.box()] == p {
				delete(s.demoJobs.peers, p.box())
			}
			s.demoJobs.mu.Unlock()
		}()
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		received := make(chan struct{})
		go func() {
			defer close(received)
			defer cancel()
			defer ws.Close()
			for {
				_ = ws.SetReadDeadline(time.Now().Add(30 * time.Second))
				var b []byte
				if websocket.Message.Receive(ws, &b) != nil {
					return
				}
				var next demobuild.WorkerReady
				if demobuild.DecodeMessage(b, &next) != nil || (!next.Valid() && !next.EmptyBuild()) {
					return
				}
				if err := s.ackDemoServing(ctx, p, next.ServingAck); err != nil {
					return
				}
				s.demoJobs.mu.Lock()
				p.seen = time.Now()
				p.ready = next
				valid := s.demoPeerOK(p)
				s.demoJobs.mu.Unlock()
				if !valid {
					return
				}
				s.wakeDemoBox(p.box())
			}
		}()
		defer func() { ws.Close(); <-received }()
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		replayRetirements := true
		// SQL replay is bounded by the global queue and does not read the bucket.
		for {
			if err := s.sendDemoPending(ctx, p, replayRetirements); err != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
				replayRetirements = true
			case <-ticker.C:
				replayRetirements = false
			}
		}
	}).ServeHTTP(w, r)
}

// demoBeforeDispatch, when a test sets it, runs before each queued job is
// dispatched: the window in which serving can be turned off between
// sendDemoPending's check and withDemoLocked's.
var demoBeforeDispatch atomic.Pointer[func(jobID string)]

func (s *Server) sendDemoPending(ctx context.Context, p *demoPeer, replayRetirements bool) error {
	s.demoJobs.mu.Lock()
	ok := s.demoPeerOK(p)
	hint := p.reconcile
	ready := p.ready
	movedWire, movedError := p.movedWire, p.movedError
	p.reconcile = false
	s.demoJobs.mu.Unlock()
	if !ok {
		return errDemoJob
	}
	send := func(m demobuild.StreamMessage) error {
		_ = p.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return websocket.JSON.Send(p.ws, m)
	}
	if replayRetirements && ready.MovedCapability == democlaim.MovedCapability {
		wire, err := s.demoMovedSnapshot(ctx)
		if err != nil {
			if message := err.Error(); message != movedError {
				log.Printf("console: demo moved snapshot: %s", message)
				s.demoJobs.mu.Lock()
				p.movedError = message
				s.demoJobs.mu.Unlock()
			}
		} else {
			s.demoJobs.mu.Lock()
			p.movedError = ""
			s.demoJobs.mu.Unlock()
			if !bytes.Equal(movedWire, wire) {
				if err = send(demobuild.StreamMessage{Moved: wire}); err != nil {
					return err
				}
				s.demoJobs.mu.Lock()
				p.movedWire = wire
				s.demoJobs.mu.Unlock()
			}
		}
	}
	controlled, err := s.sendDemoServing(ctx, p)
	if err != nil {
		return err
	}
	if replayRetirements {
		retirements, err := s.pendingDemoRetirements(ctx, p.name)
		if err != nil {
			return err
		}
		for _, wire := range retirements {
			if err := send(demobuild.StreamMessage{Retirement: wire}); err != nil {
				return err
			}
		}
	}
	if replayRetirements && ready.ClaimCapability == democlaim.Capability {
		claims, err := s.pendingDemoClaims(ctx, p.box())
		if err != nil {
			return err
		}
		for _, wire := range claims {
			if err = send(demobuild.StreamMessage{Claim: wire}); err != nil {
				return err
			}
		}
	}
	if err := send(demobuild.StreamMessage{Reconcile: hint}); err != nil {
		return err
	}
	if !controlled || !s.demoServingOn(ctx) || !ready.Valid() {
		return nil
	}
	rows, err := s.store.db.QueryContext(ctx, `SELECT j.id FROM demo_jobs j WHERE j.box=? AND j.state='queued' AND NOT EXISTS (SELECT 1 FROM demo_job_outbox o WHERE o.job_id=j.id) ORDER BY j.deadline LIMIT ?`, p.box(), demobuild.QueueLimit)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range ids {
		r, err := s.readDemoJob(ctx, id)
		if err != nil {
			return err
		}
		if r.Job.BundleSHA256 != ready.BundleSHA256 || !time.Now().Before(r.Job.Deadline) {
			continue
		}
		if hook := demoBeforeDispatch.Load(); hook != nil {
			(*hook)(r.Job.ID)
		}
		err = s.withDemoLocked(ctx, r.Job.DemoID, func(d DemoRow, life AppLife) error {
			if !demoJobMatches(d, life, r.Job) {
				return errDemoJob
			}
			return send(demobuild.StreamMessage{Job: r.Wire})
		})
		// Serving turned off after the check above leaves the job queued,
		// as one queued with serving already off: the wake setDemoServing
		// sends delivers "off" on this stream, and the job fails at its
		// deadline. Returning would close the stream instead.
		if err != nil && !errors.Is(err, ErrDemoToken) && !errors.Is(err, errDemoJob) && !errors.Is(err, demo.ErrTrafficUnavailable) {
			return err
		}
	}
	return nil
}
func (s *Server) authenticatedDemoJob(r *http.Request) (demoJobRow, bool) {
	name, _, ok := s.demoBoxAuth(r)
	if !ok {
		return demoJobRow{}, false
	}
	id := r.PathValue("jobID")
	if !demobuild.ValidJobID(id) {
		return demoJobRow{}, false
	}
	row, err := s.readDemoJob(r.Context(), id)
	return row, err == nil && name == row.Job.Fleet+"/"+row.Job.Box
}
func (s *Server) handleDemoPickup(w http.ResponseWriter, r *http.Request) {
	row, ok := s.authenticatedDemoJob(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1025))
	var in struct {
		Attempt uint32 `json:"attempt"`
	}
	if err != nil || len(raw) > 1024 || demobuild.DecodeMessage(raw, &in) != nil {
		http.NotFound(w, r)
		return
	}
	wire, err := s.pickupDemo(r.Context(), row.Job.ID, in.Attempt, row.Job.Fleet, row.Job.Box)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(wire)
}
func (s *Server) handleDemoResult(w http.ResponseWriter, r *http.Request) {
	row, ok := s.authenticatedDemoJob(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	// A caller cannot hold the upload open beyond its fixed result grace.
	deadline := time.Unix(0, row.ResultBy)
	if deadline.After(time.Now().Add(demobuild.ResultGrace)) {
		deadline = time.Now().Add(demobuild.ResultGrace)
	}
	if !time.Now().Before(deadline) {
		http.NotFound(w, r)
		return
	}
	if err := http.NewResponseController(w).SetReadDeadline(deadline); err != nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, demobuild.BinaryMaxBytes+128*1024)
	defer r.Body.Close()
	mr, err := r.MultipartReader()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	part, err := mr.NextPart()
	if err != nil || part.FormName() != "metadata" {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(part, 64*1024+1))
	var result demobuild.Result
	if err != nil || demobuild.DecodeMessage(raw, &result) != nil {
		http.NotFound(w, r)
		return
	}
	part, err = mr.NextPart()
	if err != nil || part.FormName() != "binary" {
		http.NotFound(w, r)
		return
	}
	spool, err := s.newDemoSpool()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer os.Remove(spool.Name())
	defer spool.Close()
	n, err := io.Copy(spool, io.LimitReader(part, demobuild.BinaryMaxBytes+1))
	if err != nil || n > demobuild.BinaryMaxBytes {
		http.NotFound(w, r)
		return
	}
	if _, err = mr.NextPart(); err != io.EOF {
		http.NotFound(w, r)
		return
	}
	if err = spool.Close(); err != nil {
		http.NotFound(w, r)
		return
	}
	result.BinaryPath = spool.Name()
	if _, _, ok = s.demoBoxAuth(r); !ok {
		http.NotFound(w, r)
		return
	}
	if err = s.acceptDemoResult(r.Context(), row.Job, result); err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// Box claim requests use the existing fleet identity and the operation's
// immutable assigned box. Request bodies never name a source path or host.
func (s *Server) authenticatedDemoClaim(w http.ResponseWriter, r *http.Request) (claimOp, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if s.cfg.HostClaim || s.store.claimGated() {
		jsonError(w, 503, demoClaimUnavailable)
		return claimOp{}, false
	}
	name, _, ok := s.demoBoxAuth(r)
	id := r.PathValue("operationID")
	if !ok || !demobuild.ValidJobID(id) {
		http.NotFound(w, r)
		return claimOp{}, false
	}
	op, err := s.store.demoClaimOp(r.Context(), id)
	if err != nil || name != s.cfg.Demo.Fleet+"/"+op.SourceBox {
		http.NotFound(w, r)
		return claimOp{}, false
	}
	return op, true
}
func (s *Server) demoClaimPickup(ctx context.Context, id, action string, generation uint64) (democlaim.PickupResponse, error) {
	op, err := s.store.demoClaimOp(ctx, id)
	if err != nil {
		return democlaim.PickupResponse{}, err
	}
	p, err := s.claimProgress(ctx, id)
	if err != nil {
		return democlaim.PickupResponse{}, err
	}
	valid := action == "freeze" && op.Phase == "freezing" && p.HoldReady || action == "export" && (op.Phase == "copying" || op.Phase == "verifying") && p.HoldAck || action == "abort" && op.Phase == "aborting" && p.Cleanup
	if !valid || generation != uint64(op.Generation) || p.Action != action {
		return democlaim.PickupResponse{}, ErrDemoToken
	}
	work, err := democlaim.VerifyWork(s.cfg.ReleasePub, p.Wire, time.Now())
	if err != nil {
		return democlaim.PickupResponse{}, err
	}
	d, err := s.store.demoByID(ctx, op.DemoID)
	if err != nil {
		return democlaim.PickupResponse{}, err
	}
	life, err := s.store.AppLife(d.AccountID, d.App)
	if err != nil {
		return democlaim.PickupResponse{}, err
	}
	if !demoClaimSourceMatches(op, d, life) || work.ID != id || work.Action != action || work.Generation != generation {
		return democlaim.PickupResponse{}, ErrDemoToken
	}
	if action != "abort" && !time.Now().Before(op.Deadline) {
		return democlaim.PickupResponse{}, ErrDemoToken
	}
	return democlaim.PickupResponse{Work: p.Wire, RollbackProven: action == "abort" && p.Cleanup}, nil
}
func (s *Server) handleDemoClaimPickup(w http.ResponseWriter, r *http.Request) {
	op, ok := s.authenticatedDemoClaim(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1025))
	var in democlaim.PickupRequest
	if err != nil || len(raw) > 1024 || demobuild.DecodeMessage(raw, &in) != nil {
		jsonError(w, 409, demoClaimUnavailable)
		return
	}
	defer s.acctLocks.lock("demo-claim:" + op.ID)()
	out, err := s.demoClaimPickup(r.Context(), op.ID, in.Action, in.Generation)
	if err != nil {
		jsonError(w, 409, demoClaimUnavailable)
		return
	}
	demoClaimReply(w, 200, out)
}
func (s *Server) ackDemoClaim(ctx context.Context, id, action string, generation uint64) error {
	defer s.acctLocks.lock("demo-claim:" + id)()
	if _, err := s.demoClaimPickup(ctx, id, action, generation); err != nil {
		return err
	}
	switch action {
	case "freeze":
		_, err := s.store.db.ExecContext(ctx, `UPDATE demo_claim_progress SET hold_ack=1,retry_at=0,retry_delay=0 WHERE operation_id=? AND hold_ack=0`, id)
		if err != nil {
			return err
		}
	case "export": // Successful snapshot receipt already advanced the operation.
	case "abort":
		_, err := s.store.db.ExecContext(ctx, `UPDATE demo_claim_progress SET abort_ack=1,retry_at=0,retry_delay=0 WHERE operation_id=? AND cleanup=1 AND abort_ack=0`, id)
		if err != nil {
			return err
		}
	default:
		return ErrDemoToken
	}
	s.signalDemoJobs()
	return nil
}
func (s *Server) handleDemoClaimAck(w http.ResponseWriter, r *http.Request) {
	op, ok := s.authenticatedDemoClaim(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1025))
	var in democlaim.AckRequest
	if err != nil || len(raw) > 1024 || demobuild.DecodeMessage(raw, &in) != nil || s.ackDemoClaim(r.Context(), op.ID, in.Action, in.Generation) != nil {
		jsonError(w, 409, demoClaimUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (s *Server) handleDemoClaimSnapshot(w http.ResponseWriter, r *http.Request) {
	op, ok := s.authenticatedDemoClaim(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	sha := r.Header.Get(democlaim.SnapshotSHA256Header)
	size, err := strconv.ParseInt(r.Header.Get(democlaim.SnapshotBytesHeader), 10, 64)
	if err != nil || size <= 0 || size > democlaim.MaxSnapshotBytes || r.ContentLength != size || r.Header.Get("Content-Type") != "application/vnd.sqlite3" || len(r.Header.Values(democlaim.SnapshotSHA256Header)) != 1 || len(r.Header.Values(democlaim.SnapshotBytesHeader)) != 1 {
		jsonError(w, 409, demoClaimUnavailable)
		return
	}
	deadline := time.Now().Add(democlaim.SnapshotWindow)
	if op.Deadline.Before(deadline) {
		deadline = op.Deadline
	}
	if err = http.NewResponseController(w).SetReadDeadline(deadline); err != nil {
		jsonError(w, 503, demoClaimUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, democlaim.MaxSnapshotBytes)
	if err = s.acceptDemoClaimSnapshot(r.Context(), op.ID, r.Body, sha, size); err != nil {
		jsonError(w, 409, demoClaimUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) pendingDemoClaims(ctx context.Context, box string) ([][]byte, error) {
	rows, err := s.store.db.QueryContext(ctx, `SELECT o.id FROM demo_claim_ops o JOIN demo_claim_progress p ON p.operation_id=o.id WHERE o.source_box=? AND (o.phase='freezing' AND p.hold_ready=1 AND p.hold_ack=0 OR o.phase='copying' OR o.phase='aborting' AND p.cleanup=1 AND p.abort_ack=0) ORDER BY o.id LIMIT ?`, box, demobuild.QueueLimit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return nil, err
	}
	var out [][]byte
	for _, id := range ids {
		op, err := s.store.demoClaimOp(ctx, id)
		if err != nil {
			return nil, err
		}
		p, err := s.claimProgress(ctx, id)
		if err != nil {
			return nil, err
		}
		response, err := s.demoClaimPickup(ctx, id, p.Action, uint64(op.Generation))
		if err == nil {
			out = append(out, response.Work)
		}
	}
	return out, nil
}
