package console

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/interactive"
	"golang.org/x/net/websocket"
)

const demoBuildStreamPath = "/api/box/demo-builds"

type demoPeer struct {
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
func (s *Server) sendDemoPending(ctx context.Context, p *demoPeer, replayRetirements bool) error {
	s.demoJobs.mu.Lock()
	ok := s.demoPeerOK(p)
	hint := p.reconcile
	ready := p.ready
	p.reconcile = false
	s.demoJobs.mu.Unlock()
	if !ok {
		return errDemoJob
	}
	send := func(m demobuild.StreamMessage) error {
		_ = p.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return websocket.JSON.Send(p.ws, m)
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
		err = s.withDemoLocked(ctx, r.Job.DemoID, func(d DemoRow, life AppLife) error {
			if !demoJobMatches(d, life, r.Job) {
				return errDemoJob
			}
			return send(demobuild.StreamMessage{Job: r.Wire})
		})
		if err != nil && !errors.Is(err, ErrDemoToken) && !errors.Is(err, errDemoJob) {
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
