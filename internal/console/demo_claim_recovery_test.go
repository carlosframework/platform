package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDemoClaimCommitRecovery(t *testing.T) {
	for _, boundary := range []string{"commit", "open", "moved", "retire", "done"} {
		t.Run(boundary, func(t *testing.T) {
			s, op, data := claimTransferFixture(t)
			claimToVerify(t, s, op, data)
			claimPlace(t, s, op)
			fired := false
			s.demoClaimBoundary = func(at string) error {
				if at == boundary && !fired {
					fired = true
					return errors.New("injected crash")
				}
				return nil
			}
			_ = s.advanceDemoClaim(t.Context(), op.ID)
			if !fired {
				t.Fatalf("missing boundary %s", boundary)
			}
			s.demoClaimBoundary = nil
			s.demoClaimTestEnabled = false // Admission off must not undo a durable commit.
			claimAdvance(t, s, op)
			got, err := s.store.demoClaimOp(t.Context(), op.ID)
			if err != nil || got.Phase != "done" {
				t.Fatalf("recovery %s %v", got.Phase, err)
			}
			if err := s.abortDemoClaim(t.Context(), op.ID, "test"); err == nil {
				t.Fatal("post-commit rollback")
			}
			var n int
			if err := s.store.db.QueryRow(`SELECT count(*) FROM apps WHERE demo_claim_op=? OR (account_id=? AND app=?)`, op.ID, op.Target.AccountID, op.Target.App).Scan(&n); err != nil || n != 1 {
				t.Fatalf("destinations %d %v", n, err)
			}
		})
	}
}

// A fresh Server and reopened SQLite file must continue each durable phase.
// Workers and object stores here are local fixtures; no real box is contacted.
func TestDemoClaimCommitRecoveryBeforeCommit(t *testing.T) {
	for _, boundary := range []string{"pipeline", "seed-record", "artifact", "freezing", "hold", "copying", "snapshot-metadata", "snapshot-object", "snapshot", "before-commit"} {
		t.Run(boundary, func(t *testing.T) {
			s, op, data := claimTransferFixture(t)
			fired := false
			s.demoClaimBoundary = func(at string) error {
				if at == boundary && !fired {
					fired = true
					return errors.New("injected crash")
				}
				return nil
			}
			drive := func() error {
				current, err := s.store.demoClaimOp(t.Context(), op.ID)
				if err != nil {
					return err
				}
				switch current.Phase {
				case "freezing":
					p, err := s.claimProgress(t.Context(), op.ID)
					if err != nil {
						return err
					}
					if p.HoldReady && !p.HoldAck {
						if err = s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
							return err
						}
					}
				case "copying":
					if err = claimSnapshot(t, s, op, data); err != nil {
						return err
					}
				case "verifying":
					claimPlace(t, s, op)
				}
				return s.advanceDemoClaim(t.Context(), op.ID)
			}
			for i := 0; i < 8 && !fired; i++ {
				_ = drive()
			}
			if !fired {
				t.Fatal("missing boundary", boundary)
			}
			var committed int
			if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_claim_commits WHERE operation_id=?`, op.ID).Scan(&committed); err != nil || committed != 0 {
				t.Fatal("precommit crash consumed source", err)
			}
			old := s
			s = reopenDemoJobs(t, old)
			s.demoClaimTestEnabled = true
			s.demoTransport = old.demoTransport
			s.seedScratch = old.seedScratch
			s.dbReplica = old.dbReplica
			for i := 0; i < 8; i++ {
				if err := drive(); err != nil {
					t.Fatal(err)
				}
				got, _ := s.store.demoClaimOp(t.Context(), op.ID)
				if got.Phase == "done" {
					return
				}
			}
			t.Fatal("recovery did not finish")
		})
	}
}

func TestDemoClaimCommitRecoveryFlowRetention(t *testing.T) {
	var flow string
	s, op, data := claimTransferFixture(t, &flow)
	claimToVerify(t, s, op, data)
	claimPlace(t, s, op)
	claimAdvance(t, s, op)
	st := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = st
	for range 3 {
		r := httptest.NewRequest("GET", "/api/demo/claims/status", nil)
		r.Header.Set("Authorization", "Bearer "+flow)
		w := httptest.NewRecorder()
		s.handleDemoClaimStatus(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"claimed"`) || !strings.Contains(w.Body.String(), `"next":"cli_login"`) {
			t.Fatalf("lost reply result: %d %s", w.Code, w.Body)
		}
	}
	if st.gets.Load() != 0 || st.puts.Load() != 0 {
		t.Fatal("status contacted store")
	}
	if err := s.pruneDemoClaims(t.Context(), time.Unix(op.SourceExpiresAt, 0).Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	fresh, _ := s.store.demoClaimOp(t.Context(), op.ID)
	if fresh.FlowHash != "" {
		t.Fatal("flow capability retained")
	}
	if _, err := s.store.demoClaimStatusFlow(t.Context(), flow, time.Now()); err == nil {
		t.Fatal("erased flow still usable")
	}
}

func claimLocalLeaseServer(t *testing.T, s *Server) {
	t.Helper()
	bucket := leasetest.NewVersionedBucket()
	bucket.AddBucket(s.cfg.HibernateBucket)
	h, _ := leasetest.NewS3Server(bucket)
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("CARLOS_S3_ENDPOINT", server.URL)
	s.cfg.HibernateRegion = "test-region"
}
func TestDemoClaimCommitRecoveryAbort(t *testing.T) {
	for _, mode := range []string{"normal", "expired", "operator"} {
		t.Run(mode, func(t *testing.T) {
			s, op, data := claimTransferFixture(t)
			claimToVerify(t, s, op, data)
			claimLocalLeaseServer(t, s)
			if mode == "operator" {
				d, _ := s.store.demoByID(t.Context(), op.DemoID)
				if err := s.retireDemoLocked(t.Context(), testSigninHold(s), d, time.Now(), "operator"); !errors.Is(err, ErrDemoBusy) {
					t.Fatalf("operator bypass: %v", err)
				}
			} else if err := s.abortDemoClaim(t.Context(), op.ID, "test"); err != nil {
				t.Fatal(err)
			}
			rec, err := provision.GetRecord(t.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Seed.State != seeds.StateAborted && mode != "operator" {
				t.Fatal("destination not closed")
			}
			d, _ := s.store.demoByID(t.Context(), op.DemoID)
			source, err := provision.GetRecord(t.Context(), s.cfg.Releases, d.AccountSqid, d.App, d.Host)
			if err != nil || source.DemoClaim == nil {
				t.Fatal("source released before proof", err)
			}
			if mode == "operator" {
				if err = s.abortDemoClaim(t.Context(), op.ID, "retry"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = provision.SetRecordSeed(t.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host, provision.SeedRolledBack(op.Target.SeedID)); err != nil {
				t.Fatal(err)
			}
			if mode == "expired" {
				// Move the entire bound lifetime together, so this is expiry rather
				// than a mismatched-lifetime rejection.
				expiry := time.Now().Add(-time.Second).Unix()
				if _, err = s.store.db.Exec(`UPDATE apps SET expires_at=? WHERE demo_id=?`, expiry, op.DemoID); err != nil {
					t.Fatal(err)
				}
				if _, err = s.store.db.Exec(`UPDATE demo_claim_ops SET source_expires_at=? WHERE id=?`, expiry, op.ID); err != nil {
					t.Fatal(err)
				}
			}
			claimAdvance(t, s, op)
			current, _ := s.store.demoClaimOp(t.Context(), op.ID)
			if mode == "normal" {
				if current.Phase != "aborting" {
					t.Fatal("finished before source release ack")
				}
				source, err = provision.GetRecord(t.Context(), s.cfg.Releases, d.AccountSqid, d.App, d.Host)
				if err != nil || source.DemoClaim != nil {
					t.Fatal("durable hold not cleared after cleanup", err)
				}
				if err = s.ackDemoClaim(t.Context(), op.ID, "abort", uint64(op.Generation)); err != nil {
					t.Fatal(err)
				}
				claimAdvance(t, s, op)
			} else {
				got, _ := s.store.demoByID(t.Context(), op.DemoID)
				if got.State != "retiring" {
					t.Fatal("expired/operator source resumed")
				}
			}
			current, _ = s.store.demoClaimOp(t.Context(), op.ID)
			if current.Phase != "aborted" {
				t.Fatal("abort incomplete", current.Phase)
			}
			target, _ := s.store.AppLife(op.Target.AccountID, op.Target.App)
			if target != nil {
				t.Fatal("reservation not released")
			}
		})
	}
}

func TestDemoClaimCommitRecoverySQLRollback(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	claimPlace(t, s, op)
	if _, err := s.store.db.Exec(`CREATE TRIGGER reject_claim_outbox BEFORE INSERT ON demo_claim_outbox BEGIN SELECT RAISE(ABORT,'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.advanceDemoClaim(t.Context(), op.ID); err == nil {
		t.Fatal("missing transaction failure")
	}
	var token sql.NullString
	var n int
	if err := s.store.db.QueryRow(`SELECT claim_token_hash FROM demo_apps WHERE demo_id=?`, op.DemoID).Scan(&token); err != nil || !token.Valid {
		t.Fatal("transaction spent token", err)
	}
	if err := s.store.db.QueryRow(`SELECT count(*) FROM demo_claim_commits`).Scan(&n); err != nil || n != 0 {
		t.Fatal("partial commitment", err)
	}
	rec, err := provision.GetRecord(t.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Target.Host)
	if err != nil || rec.Seed.State != seeds.StatePlaced {
		t.Fatal("opened before transaction", err)
	}
	if _, err = s.store.db.Exec(`DROP TRIGGER reject_claim_outbox`); err != nil {
		t.Fatal(err)
	}
	claimAdvance(t, s, op)
}

func TestDemoClaimCommitRecoveryIdentity(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	claimPlace(t, s, op)
	if _, err := s.store.db.Exec(`DELETE FROM memberships WHERE account_id=? AND address=?`, op.Target.AccountID, op.Person); err != nil {
		t.Fatal(err)
	}
	if err := s.advanceDemoClaim(t.Context(), op.ID); err == nil {
		t.Fatal("removed member committed")
	}
	current, _ := s.store.demoClaimOp(t.Context(), op.ID)
	if current.Phase != "verifying" {
		t.Fatal("removed member changed phase")
	}
}

type claimUploadStore struct {
	release.Store
	puts int
	lose bool
}

func (s *claimUploadStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return release.OpenObjectStreaming(ctx, s.Store, key)
}
func (s *claimUploadStore) PutFrom(ctx context.Context, key string, r io.ReadSeeker, n int64, tag string) (string, error) {
	s.puts++
	out, err := release.PutObjectFrom(ctx, s.Store, key, r, n, tag)
	if err == nil && s.lose {
		s.lose = false
		return "", errors.New("lost upload reply")
	}
	return out, err
}
func TestDemoClaimRequestCostLostSnapshot(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimAdvance(t, s, op)
	if err := s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
		t.Fatal(err)
	}
	claimAdvance(t, s, op)
	store := &claimUploadStore{Store: s.cfg.SeedData, lose: true}
	s.cfg.SeedData = store
	s.demoClaimBoundary = func(at string) error {
		if at == "snapshot-object" {
			return errors.New("lost SQL response")
		}
		return nil
	}
	if err := claimSnapshot(t, s, op, data); err == nil {
		t.Fatal("missing crash")
	}
	s.demoClaimBoundary = nil
	// Recover the stored snapshot without asking the source to export again.
	claimAdvance(t, s, op)
	got, _ := s.store.demoClaimOp(t.Context(), op.ID)
	if got.Phase != "verifying" {
		t.Fatal("stored snapshot did not recover")
	}
	if store.puts != 1 {
		t.Fatalf("snapshot PUTs: %d", store.puts)
	}
	work, err := s.pendingDemoClaims(t.Context(), op.SourceBox)
	if err != nil || len(work) != 0 {
		t.Fatal("export replayed", err)
	}
}

type claimObjectFault struct {
	at, count    int
	after, fired bool
	keys         []string
}
type claimObjectFaultStore struct {
	release.Store
	fault *claimObjectFault
}

func (s *claimObjectFaultStore) ListPage(ctx context.Context, prefix, after string, n int) ([]string, error) {
	return s.Store.(release.PageLister).ListPage(ctx, prefix, after, n)
}

func (s *claimObjectFaultStore) mutation(key string, write func() (string, error)) (string, error) {
	f := s.fault
	f.count++
	f.keys = append(f.keys, key)
	fail := f.count == f.at && !f.fired
	if fail && !f.after {
		f.fired = true
		return "", errors.New("object boundary before write")
	}
	tag, err := write()
	if fail && err == nil {
		f.fired = true
		return "", errors.New("object boundary after write")
	}
	return tag, err
}
func (s *claimObjectFaultStore) Put(ctx context.Context, key string, b []byte, tag string) (string, error) {
	return s.mutation(key, func() (string, error) { return s.Store.Put(ctx, key, b, tag) })
}
func (s *claimObjectFaultStore) PutFrom(ctx context.Context, key string, r io.ReadSeeker, n int64, tag string) (string, error) {
	return s.mutation(key, func() (string, error) { return release.PutObjectFrom(ctx, s.Store, key, r, n, tag) })
}
func (s *claimObjectFaultStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return release.OpenObjectStreaming(ctx, s.Store, key)
}
func (s *claimObjectFaultStore) Delete(ctx context.Context, key string) error {
	_, err := s.mutation(key, func() (string, error) { return "", s.Store.Delete(ctx, key) })
	return err
}

func driveClaimObjects(t *testing.T, s *Server, op claimOp, data []byte) {
	t.Helper()
	var last error
	for range 24 {
		current, err := s.store.demoClaimOp(t.Context(), op.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Phase == "done" {
			return
		}
		switch current.Phase {
		case "freezing":
			p, err := s.claimProgress(t.Context(), op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if p.HoldReady && !p.HoldAck {
				last = s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation))
				if last != nil {
					continue
				}
			}
		case "copying":
			last = claimSnapshot(t, s, op, data)
			if last != nil {
				continue
			}
		}
		last = s.advanceDemoClaim(t.Context(), op.ID)
	}
	current, _ := s.store.demoClaimOp(t.Context(), op.ID)
	t.Fatalf("object recovery stayed %s: %v", current.Phase, last)
}
func TestDemoClaimCommitRecoveryObjectBoundaries(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	baseline := &claimObjectFault{}
	s.cfg.Releases = &claimObjectFaultStore{s.cfg.Releases, baseline}
	s.cfg.SeedData = &claimObjectFaultStore{s.cfg.SeedData, baseline}
	driveClaimObjects(t, s, op, data)
	t.Logf("injecting before and after each of %d object mutation boundaries", baseline.count)
	for i := 1; i <= baseline.count; i++ {
		for _, after := range []bool{false, true} {
			t.Run(fmt.Sprintf("%02d/after=%v", i, after), func(t *testing.T) {
				s, op, data := claimTransferFixture(t)
				fault := &claimObjectFault{at: i, after: after}
				s.cfg.Releases = &claimObjectFaultStore{s.cfg.Releases, fault}
				s.cfg.SeedData = &claimObjectFaultStore{s.cfg.SeedData, fault}
				driveClaimObjects(t, s, op, data)
				if !fault.fired {
					t.Fatal("fault boundary was not reached")
				}
				var n int
				if err := s.store.db.QueryRow(`SELECT count(*) FROM apps WHERE account_id=? AND app=?`, op.Target.AccountID, op.Target.App).Scan(&n); err != nil || n != 1 {
					t.Fatal("destination duplicated", err)
				}
				if err := s.abortDemoClaim(t.Context(), op.ID, "late"); err == nil {
					t.Fatal("committed claim rolled back")
				}
			})
		}
	}
}
