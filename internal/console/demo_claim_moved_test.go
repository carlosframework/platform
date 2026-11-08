package console

import (
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/interactive"
	"golang.org/x/net/websocket"
)

func TestDemoMovedPublication(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	s.demoClaimBoundary = func(at string) error {
		if at == "commit" {
			return errors.New("pause")
		}
		return nil
	}
	_ = s.advanceDemoClaim(t.Context(), op.ID)
	if err := s.publishDemoMoved(t.Context()); err != nil {
		t.Fatal(err)
	}
	wire, _, err := s.cfg.Releases.Get(t.Context(), democlaim.MovedKey)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := democlaim.VerifyMoved(s.cfg.ReleasePub, wire)
	if err != nil || len(rows) != 0 {
		t.Fatal("published closed target", rows, err)
	}
	s.demoClaimBoundary = nil
	claimAdvance(t, s, op)
	wire, _, err = s.cfg.Releases.Get(t.Context(), democlaim.MovedKey)
	if err != nil {
		t.Fatal(err)
	}
	rows, err = democlaim.VerifyMoved(s.cfg.ReleasePub, wire)
	if err != nil || len(rows) != 1 || rows[0].TargetHost != op.Target.Host || rows[0].ExpiresAt != op.SourceExpiresAt {
		t.Fatal(rows, err)
	}
	for _, target := range []string{"https://evil.example", "other.bab.apps.example.com"} {
		if _, err = s.store.db.Exec(`UPDATE demo_moved_notices SET target_host=? WHERE demo_id=?`, target, op.DemoID); err != nil {
			t.Fatal(err)
		}
		wire, err = s.demoMovedSnapshot(t.Context())
		if err != nil {
			t.Fatal("bad row failed the snapshot", err)
		}
		rows, err = democlaim.VerifyMoved(s.cfg.ReleasePub, wire)
		if err != nil || len(rows) != 0 {
			t.Fatal("published destination not derived from committed app", target, rows, err)
		}
	}
	if _, err = s.store.db.Exec(`UPDATE demo_moved_notices SET target_host=? WHERE demo_id=?`, op.Target.Host, op.DemoID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.db.Exec(`UPDATE demo_apps SET purged_at=1 WHERE demo_id=?`, op.DemoID); err != nil {
		t.Fatal(err)
	}
	if err = s.publishDemoMoved(t.Context()); err != nil {
		t.Fatal("purged notice", err)
	}
	if err = s.pruneDemoClaims(t.Context(), time.Unix(op.SourceExpiresAt, 0)); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = s.store.db.QueryRow(`SELECT count(*) FROM demo_moved_notices`).Scan(&n); err != nil || n != 0 {
		t.Fatal("expired rows retained", n, err)
	}
}
func TestDemoMovedCapacity(t *testing.T) {
	s, _, _ := claimTransferFixture(t)
	tx, err := s.store.demoTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// A malformed destination or a snapshot exceeding its byte budget refuses
	// before the commit transaction consumes any capability.
	candidate := democlaim.Moved{DemoID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "shop.demos.example.com", TargetHost: "https://evil.example", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if err = reserveDemoMovedCapacity(t.Context(), tx, &candidate, time.Now()); err == nil {
		t.Fatal("user URL accepted")
	}
}
func TestDemoMovedCapability(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	if err := s.demoClaimMovedReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.demoJobs.peers["box"].ready.MovedCapability = ""
	if err := s.demoClaimCapabilitiesReady(t.Context(), op); err == nil {
		t.Fatal("source lacks moved reader")
	}
}

func TestDemoMovedCapacityBeforeCommit(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	claimPlace(t, s, op)
	// Fill the byte budget with distinct valid notices. The entry cap alone
	// would admit this snapshot, so the test also checks base64 wire overhead.
	tx, err := s.store.demoTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(t.Context(), `INSERT INTO demo_moved_notices(demo_id,host,target_host,expires_at) VALUES(?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5000 {
		var id [16]byte
		binary.BigEndian.PutUint64(id[:8], uint64(i+1))
		host := fmt.Sprintf("shop-%d.demos.example.com", i)
		target := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + ".apps.example.com"
		if _, err = stmt.ExecContext(t.Context(), base64.RawURLEncoding.EncodeToString(id[:]), host, target, op.SourceExpiresAt); err != nil {
			t.Fatal(err)
		}
	}
	stmt.Close()
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.store.demoClaimOp(t.Context(), op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.commitDemoClaim(t.Context(), fresh); !errors.Is(err, democlaim.ErrMoved) {
		t.Fatalf("overflow committed: %v", err)
	}
	var n int
	if err = s.store.db.QueryRow(`SELECT count(*) FROM demo_claim_commits WHERE operation_id=?`, op.ID).Scan(&n); err != nil || n != 0 {
		t.Fatal("commit partially written", n, err)
	}
	var token sql.NullString
	if err = s.store.db.QueryRow(`SELECT claim_token_hash FROM demo_apps WHERE demo_id=?`, op.DemoID).Scan(&token); err != nil || !token.Valid {
		t.Fatal("consumed token on overflow", err)
	}
}

func TestDemoMovedProgressResetsRetry(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	s.demoClaimBoundary = func(at string) error {
		if at == "commit" {
			return errors.New("pause")
		}
		return nil
	}
	_ = s.advanceDemoClaim(t.Context(), op.ID)
	if _, err := s.store.db.Exec(`UPDATE demo_claim_progress SET retry_delay=?,retry_at=0 WHERE operation_id=?`, int64(5*time.Minute), op.ID); err != nil {
		t.Fatal(err)
	}
	s.demoClaimBoundary = func(at string) error {
		if at == "moved" {
			return errors.New("pause after open")
		}
		return nil
	}
	_ = s.ReconcileDemoClaims(t.Context(), false)
	var delay int64
	if err := s.store.db.QueryRow(`SELECT retry_delay FROM demo_claim_progress WHERE operation_id=?`, op.ID).Scan(&delay); err != nil {
		t.Fatal(err)
	}
	if delay != int64(2*time.Second) {
		t.Fatalf("progress delay %v", time.Duration(delay))
	}
}

func TestDemoMovedHoldCheckpointWake(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	claimAdvance(t, s, op)
	p := s.demoJobs.peers["box"]
	select {
	case <-p.wake:
	default:
	}
	// Simulate a lost SQL reply after the hold write. An unchanged object still
	// wakes pickup after hold_ready is repaired.
	if _, err := s.store.db.Exec(`UPDATE demo_claim_progress SET hold_ready=0 WHERE operation_id=?`, op.ID); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.store.demoClaimOp(t.Context(), op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ensureDemoClaimHold(t.Context(), fresh, false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.wake:
	default:
		t.Fatal("repaired checkpoint did not wake source")
	}
	if _, err = s.demoClaimPickup(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
		t.Fatal("woken pickup not ready", err)
	}
}

func TestDemoMovedRetirementAckWakes(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	s.demoClaimBoundary = func(at string) error {
		if at == "retire" {
			return errors.New("pause")
		}
		return nil
	}
	_ = s.advanceDemoClaim(t.Context(), op.ID)
	if _, err := s.store.db.Exec(`UPDATE demo_claim_progress SET retry_at=?,retry_delay=? WHERE operation_id=?`, time.Now().Add(5*time.Minute).UnixNano(), int64(5*time.Minute), op.ID); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.demoRetirement(t.Context(), op.DemoID)
	if err != nil {
		t.Fatal(err)
	}
	// Retirement first waits for the serving fence. This fixture explicitly
	// records delivery so only the acknowledged receipt can release the retry.
	if _, err = s.store.db.Exec(`UPDATE demo_retirements SET delivered=1 WHERE demo_id=?`, op.DemoID); err != nil {
		t.Fatal(err)
	}
	d, err := s.store.demoByID(t.Context(), op.DemoID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ackDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, receipt.Wire); err != nil {
		t.Fatal(err)
	}
	p, err := s.claimProgress(t.Context(), op.ID)
	if err != nil || p.RetryAt != 0 {
		t.Fatal("ack did not wake", p.RetryAt, err)
	}
}

func TestDemoMovedSnapshotCache(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	claimAdvance(t, s, op)
	first, err := s.demoMovedSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		next, err := s.demoMovedSnapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if &first[0] != &next[0] {
			t.Fatal("unchanged snapshot signed again instead of reusing cached bytes")
		}
	}
	if _, err = s.store.db.Exec(`UPDATE demo_moved_notices SET expires_at=1`); err != nil {
		t.Fatal(err)
	}
	next, err := s.demoMovedSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := democlaim.VerifyMoved(s.cfg.ReleasePub, next)
	if err != nil || len(rows) != 0 {
		t.Fatal("expiry did not invalidate cache", err)
	}
}

func TestDemoMovedPendingIsolationAndHeartbeat(t *testing.T) {
	for _, fault := range []bool{false, true} {
		t.Run(fmt.Sprint(fault), func(t *testing.T) {
			s, op, _ := claimTransferFixture(t)
			claimAdvance(t, s, op)
			if fault {
				if _, err := s.store.db.Exec(`ALTER TABLE demo_moved_notices RENAME TO unavailable_notices`); err != nil {
					t.Fatal(err)
				}
			}
			template := s.demoJobs.peers["box"]
			result := make(chan error, 1)
			server := httptest.NewServer(interactive.NewServer(func(ws *websocket.Conn) {
				defer ws.Close()
				p := *template
				p.ws = ws
				s.demoJobs.mu.Lock()
				s.demoJobs.peers["box"] = &p
				s.demoJobs.mu.Unlock()
				for range 6 {
					p.ready.ServingProbe++
					if err := s.sendDemoPending(t.Context(), &p, true); err != nil {
						result <- err
						return
					}
				}
				result <- nil
			}))
			defer server.Close()
			for connection := 0; connection < 2; connection++ {
				target, _ := interactive.WebSocketURL(server.URL)
				ws, err := interactive.DialFrame(t.Context(), target, server.URL, nil, democlaim.MaxMovedWire*2)
				if err != nil {
					t.Fatal(err)
				}
				defer ws.Close()
				_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
				moved, serving, claims := 0, 0, 0
				for {
					var msg demobuild.StreamMessage
					if websocket.JSON.Receive(ws, &msg) != nil {
						break
					}
					if len(msg.Moved) > 0 {
						moved++
					}
					if msg.Serving != nil {
						serving++
					}
					if len(msg.Claim) > 0 {
						claims++
					}
				}
				if err = <-result; err != nil {
					t.Fatalf("moved fault stopped stream: %v", err)
				}
				want := 1
				if fault {
					want = 0
				}
				if moved != want || serving != 6 || claims != 6 {
					t.Fatalf("moved=%d serving=%d claims=%d", moved, serving, claims)
				}
				ws.Close()
			}
		})
	}
}

func TestDemoMovedDomainBeforeReservation(t *testing.T) {
	for _, fault := range []string{"demo-domain", "apps-domain"} {
		t.Run(fault, func(t *testing.T) {
			s, _, token := claimTestServer(t)
			f, _ := claimProved(t, s, token, "shop@example.com")
			acct := claimAccount(t, s, 501, f.Person, RoleOwner)
			if fault == "demo-domain" {
				s.cfg.Demo.Domain = "other.example.com"
			} else {
				s.cfg.AppsDomain = "bad_domain.example.com"
			}
			_, err := s.reserveDemoClaim(t.Context(), f, acct, regionReq{})
			if !errors.Is(err, democlaim.ErrMoved) {
				t.Fatalf("reservation did not refuse moved domain: %v", err)
			}
			var n int
			if err = s.store.db.QueryRow(`SELECT count(*) FROM demo_claim_ops`).Scan(&n); err != nil || n != 0 {
				t.Fatal("reserved before domain check", n, err)
			}
			apps, err := s.store.AppsIn(acct.ID)
			if err != nil || len(apps) != 0 {
				t.Fatal("destination created before domain check", apps, err)
			}
		})
	}
}

func TestDemoMovedSnapshotSkipsBadRow(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	claimAdvance(t, s, op)
	// A second committed operation has a corrupt notice; the first stays publishable.
	_, err := s.store.db.Exec(`INSERT INTO demo_claim_ops SELECT 'other-op','',?,source_lifetime,source_box,person,version,artifact_sha256,phase,generation,account_id,target_sqid,app,host,target_lifetime,region,seed_id,deadline,source_expires_at,'','','',0 FROM demo_claim_ops WHERE id=?`, "AAAAAAAAAAAAAAAAAAAAAA", op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.db.Exec(`INSERT INTO demo_claim_commits VALUES('other-op',?,?)`, "AAAAAAAAAAAAAAAAAAAAAA", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.db.Exec(`INSERT INTO demo_moved_notices VALUES(?,?,?,?)`, "AAAAAAAAAAAAAAAAAAAAAA", "other."+s.cfg.Demo.Domain, "https://evil.example", op.SourceExpiresAt); err != nil {
		t.Fatal(err)
	}
	wire, err := s.demoMovedSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := democlaim.VerifyMoved(s.cfg.ReleasePub, wire)
	if err != nil || len(rows) != 1 || rows[0].DemoID != op.DemoID {
		t.Fatalf("bad row suppressed healthy notice: %+v %v", rows, err)
	}
}
