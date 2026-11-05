package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"golang.org/x/net/websocket"
)

func (s *Store) migrateDemoServing() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS demo_serving (
 id INTEGER PRIMARY KEY CHECK(id=1),enabled INTEGER NOT NULL DEFAULT 0 CHECK(enabled IN(0,1)),
 revision INTEGER NOT NULL DEFAULT 1 CHECK(revision>0),changed_at INTEGER NOT NULL,changed_by TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS demo_caps (
 demo_id TEXT PRIMARY KEY,lifetime TEXT NOT NULL,
 request_cap INTEGER NOT NULL CHECK(request_cap BETWEEN 1 AND 1000000),
 byte_cap INTEGER NOT NULL CHECK(byte_cap BETWEEN 1 AND 10000000000),
 initialized INTEGER NOT NULL DEFAULT 0 CHECK(initialized IN(0,1)));
 INSERT INTO demo_serving(id,enabled,revision,changed_at,changed_by) VALUES(1,0,1,?,'') ON CONFLICT(id) DO NOTHING;`, time.Now().UnixNano())
	if err != nil {
		return err
	}
	var n int
	if err = s.db.QueryRow(`SELECT count(*) FROM pragma_table_info('demo_retirements') WHERE name='fenced_at'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		_, err = s.db.Exec(`ALTER TABLE demo_retirements ADD COLUMN fenced_at INTEGER NOT NULL DEFAULT 0`)
	}

	return err
}

type demoQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func demoServingEnabled(ctx context.Context, q demoQuery) bool {
	var enabled bool
	return q.QueryRowContext(ctx, `SELECT enabled FROM demo_serving WHERE id=1`).Scan(&enabled) == nil && enabled
}
func (s *Server) demoServingOn(ctx context.Context) bool {
	return s.cfg.Demo.Enabled && s.cfg.Demo.EdgeProtections && !s.cfg.HostClaim && demoServingEnabled(ctx, s.store.db)
}

type demoServingSetting struct {
	Enabled             bool
	Revision, ChangedAt int64
}

func (s *Server) demoServingSetting(ctx context.Context) (demoServingSetting, error) {
	var c demoServingSetting
	err := s.store.db.QueryRowContext(ctx, `SELECT enabled,revision,changed_at FROM demo_serving WHERE id=1`).Scan(&c.Enabled, &c.Revision, &c.ChangedAt)
	return c, err
}

func (s *Server) setDemoServing(ctx context.Context, enabled bool, actor string, now time.Time) error {
	s.demoControlMu.Lock()
	defer s.demoControlMu.Unlock()
	if s.cfg.HostClaim || enabled && (!s.cfg.Demo.Enabled || !s.cfg.Demo.EdgeProtections) {
		return demo.ErrConfig
	}
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := max(now.UnixNano(), time.Now().UnixNano())
	res, err := tx.ExecContext(ctx, `UPDATE demo_serving SET enabled=?,revision=revision+1,changed_at=?,changed_by=? WHERE id=1 AND enabled!=?`, enabled, at, actor, enabled)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		s.recordDemoStopFence(at)
	}
	s.demoJobs.mu.Lock()
	for _, p := range s.demoJobs.peers {
		select {
		case p.wake <- struct{}{}:
		default:
		}
	}
	s.demoJobs.mu.Unlock()
	return nil
}

// The SQL writer lock serializes snapshots with assignment and retirement.
// The control mutex also serializes issuance with publication and operator off.
func (s *Server) sendDemoServing(ctx context.Context, p *demoPeer) (bool, error) {
	s.demoControlMu.RLock()
	defer s.demoControlMu.RUnlock()
	s.demoJobs.mu.Lock()
	current := s.demoJobs.peers[p.box()] == p
	probe := p.ready.ServingProbe
	last := p.serving
	s.demoJobs.mu.Unlock()
	if !current || probe == 0 {
		return false, nil
	}
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var c demo.ServingControl
	if err = tx.QueryRowContext(ctx, `SELECT enabled,revision FROM demo_serving WHERE id=1`).Scan(&c.Enabled, &c.Revision); err != nil {
		return false, err
	}
	c.Enabled = c.Enabled && s.cfg.Demo.Enabled && s.cfg.Demo.EdgeProtections && !s.cfg.HostClaim
	now := time.Now()
	c.ValidUntil = now.Add(30 * time.Second).Unix()
	c.Probe = probe
	if last != nil && last.Probe == probe && last.Revision == c.Revision {
		return true, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT d.demo_id,c.lifetime,d.host,c.request_cap,c.byte_cap,a.expires_at,c.initialized
 FROM demo_apps d JOIN apps a ON a.account_id=d.account_id AND a.app=d.app AND a.demo_id=d.demo_id
 JOIN demo_caps c ON c.demo_id=d.demo_id AND c.lifetime=a.lifetime
 WHERE d.fleet=? AND d.assigned_box=? AND d.state='anonymous' AND d.purged_at=0 AND a.deleted_at=0 AND a.restoring=0 AND a.expires_at>? ORDER BY d.demo_id`, s.cfg.Demo.Fleet, p.box(), now.Unix())
	if err != nil {
		return false, err
	}
	for rows.Next() {
		var d demo.ServingDemo
		var initialized bool
		if err = rows.Scan(&d.Identity.ID, &d.Identity.Lifetime, &d.Identity.Host, &d.Caps.Requests, &d.Caps.BodyBytes, &d.ExpiresAt, &initialized); err != nil {
			break
		}
		d.Initialize = !initialized
		c.Demos = append(c.Demos, d)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	// Keep each issued revision until its next heartbeat acknowledgement. Only
	// this peer object can acknowledge it, including after a connection replace.
	s.demoJobs.mu.Lock()
	if s.demoJobs.peers[p.box()] != p {
		s.demoJobs.mu.Unlock()
		return false, errDemoJob
	}
	p.serving = &c
	p.issued = append(p.issued, c)
	if len(p.issued) > 4 {
		p.issued = p.issued[len(p.issued)-4:]
	}
	s.demoJobs.mu.Unlock()
	_ = p.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return true, websocket.JSON.Send(p.ws, demobuild.StreamMessage{Serving: &c})
}

func (s *Server) ackDemoServing(ctx context.Context, p *demoPeer, ack int64) error {
	if ack == 0 {
		return nil
	}
	s.demoJobs.mu.Lock()
	if s.demoJobs.peers[p.box()] != p {
		s.demoJobs.mu.Unlock()
		return demo.ErrPolicy
	}
	var issued *demo.ServingControl
	for i := len(p.issued) - 1; i >= 0; i-- {
		if p.issued[i].Revision == ack {
			c := p.issued[i]
			issued = &c
			break
		}
	}
	s.demoJobs.mu.Unlock()
	if issued == nil {
		return demo.ErrPolicy
	}
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, d := range issued.Demos {
		if !d.Initialize {
			continue
		}
		if _, err = tx.ExecContext(ctx, `UPDATE demo_caps SET initialized=1 WHERE demo_id=? AND lifetime=? AND EXISTS(SELECT 1 FROM demo_apps WHERE demo_id=? AND fleet=? AND assigned_box=?)`, d.Identity.ID, d.Identity.Lifetime, d.Identity.ID, s.cfg.Demo.Fleet, p.box()); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.demoJobs.mu.Lock()
	defer s.demoJobs.mu.Unlock()
	if s.demoJobs.peers[p.box()] != p {
		return demo.ErrPolicy
	}
	p.servingAck = max(p.servingAck, ack)
	return nil
}

// Keep elapsed-stop proofs on the monotonic clock. After a console restart,
// an unacknowledged fence gets a fresh conservative window on first observation.
// A wall-clock jump or a persisted timestamp alone cannot prove a resident stop.
func (s *Server) recordDemoStopFence(at int64) {
	s.demoStopMu.Lock()
	defer s.demoStopMu.Unlock()
	if s.demoStopDeadlines == nil {
		s.demoStopDeadlines = make(map[int64]time.Time)
	}
	s.demoStopDeadlines[at] = time.Now().Add(35 * time.Second)
}
func (s *Server) demoStopConfirmed(box string, revision int64, at time.Time, now time.Time, initialized bool) bool {
	if box == "" {
		return true
	}
	s.demoJobs.mu.Lock()
	p := s.demoJobs.peers[box]
	// initialized is durable evidence of a protected assignment acknowledgement.
	// A current peer must establish that evidence again for its own session.
	protected := initialized
	if p != nil {
		protected = p.ready.ServingProbe != 0 && p.servingAck > 0 && s.demoPeerOK(p)
	}
	confirmed := protected && p != nil && p.servingAck >= revision
	s.demoJobs.mu.Unlock()
	if confirmed {
		return true
	}
	if !protected {
		return false
	}
	s.demoStopMu.Lock()
	defer s.demoStopMu.Unlock()
	if s.demoStopDeadlines == nil {
		s.demoStopDeadlines = make(map[int64]time.Time)
	}
	deadline, ok := s.demoStopDeadlines[at.UnixNano()]
	if !ok {
		deadline = time.Now().Add(35 * time.Second)
		s.demoStopDeadlines[at.UnixNano()] = deadline
	}
	return !now.Before(deadline)
}

type demoOperatorDemo struct {
	Host             string           `json:"host"`
	State            string           `json:"state"`
	Caps             demo.TrafficCaps `json:"caps"`
	ServingDesired   bool             `json:"servingDesired"`
	ServingConfirmed bool             `json:"servingConfirmed"`
	Cleanup          string           `json:"cleanup"`
}
type demoOperatorStatus struct {
	ServingDesired   bool               `json:"servingDesired"`
	ServingConfirmed bool               `json:"servingConfirmed"`
	Caps             demo.TrafficCaps   `json:"caps"`
	Demos            []demoOperatorDemo `json:"demos"`
}

func (s *Server) demoOperatorView(ctx context.Context, now time.Time) (demoOperatorStatus, error) {
	s.demoControlMu.RLock()
	defer s.demoControlMu.RUnlock()
	var out demoOperatorStatus
	setting, err := s.demoServingSetting(ctx)
	if err != nil {
		return out, err
	}
	out.ServingDesired = setting.Enabled
	out.ServingConfirmed = true
	out.Caps = demo.TrafficCaps{Requests: s.cfg.Demo.RequestCap, BodyBytes: s.cfg.Demo.BandwidthCapBytes}
	rows, err := s.store.db.QueryContext(ctx, `SELECT demo_id FROM demo_apps ORDER BY created_at,demo_id`)
	if err != nil {
		return out, err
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
		return out, err
	}
	for _, id := range ids {
		d, err := s.store.demoByID(ctx, id)
		if err != nil {
			return out, err
		}
		v := demoOperatorDemo{Host: d.Host, State: d.State, Cleanup: "pending"}
		var initialized bool
		err = s.store.db.QueryRowContext(ctx, `SELECT request_cap,byte_cap,initialized FROM demo_caps WHERE demo_id=?`, id).Scan(&v.Caps.Requests, &v.Caps.BodyBytes, &initialized)
		legacy := errors.Is(err, sql.ErrNoRows)
		if err != nil && !legacy {
			return out, err
		}
		life, err := s.store.AppLife(d.AccountID, d.App)
		if err != nil {
			return out, err
		}
		live := demoLifeValid(d, life, now) && !legacy
		v.ServingDesired = setting.Enabled && live
		if d.State == "retired" {
			v.Cleanup = "complete"
			v.ServingConfirmed = true
		} else if d.State == "retiring" {
			v.Cleanup = "pending"
			r, err := s.demoRetirement(ctx, id)
			if err != nil {
				return out, err
			}
			receipt, err := demobuild.VerifyRetirement(s.cfg.ReleasePub, r.Wire)
			if err != nil {
				return out, err
			}
			at := time.Unix(0, r.FencedAt)
			if r.FencedAt == 0 {
				at = time.Unix(receipt.Tombstone+1, 0)
			}
			v.ServingConfirmed = r.Acknowledged || !legacy && s.demoStopConfirmed(d.AssignedBox, setting.Revision, at, now, initialized)
		} else if !setting.Enabled {
			v.ServingConfirmed = !legacy && s.demoStopConfirmed(d.AssignedBox, setting.Revision, time.Unix(0, setting.ChangedAt), now, initialized)
		} else if !live {
			// Legacy rows have no protected authority. They still require takedown
			// during activation; do not claim an old binary has stopped.
			v.ServingConfirmed = d.AssignedBox == "" || !legacy && life != nil && now.Unix() >= life.ExpiresAt+35 && s.demoStopConfirmed(d.AssignedBox, setting.Revision, time.Unix(life.ExpiresAt, 0), now, initialized)
		} else {
			s.demoJobs.mu.Lock()
			p := s.demoJobs.peers[d.AssignedBox]
			v.ServingConfirmed = p != nil && s.demoPeerOK(p) && p.servingAck >= setting.Revision && p.serving != nil && p.serving.Enabled && p.serving.ValidUntil > now.Unix()
			if v.ServingConfirmed {
				assigned := false
				for _, entry := range p.serving.Demos {
					if entry.Identity.ID == d.ID && entry.Identity.Lifetime == life.Lifetime && entry.Identity.Host == d.Host && entry.ExpiresAt == life.ExpiresAt {
						assigned = true
						break
					}
				}
				v.ServingConfirmed = assigned
			}
			s.demoJobs.mu.Unlock()
		}
		if !v.ServingConfirmed {
			out.ServingConfirmed = false
		}
		out.Demos = append(out.Demos, v)
	}
	return out, nil
}

func demoExactHost(host string) bool {
	return host != "" && host == strings.ToLower(host) && demo.ValidDomain(host)
}
func demoOperatorJSON(w http.ResponseWriter, status int, out any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}
