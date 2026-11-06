package console

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/release"
)

// Count all store operations, including failures before the underlying fake.
type claimWaitStore struct {
	*demoDisabledStore
	failGet string
}

func (s *claimWaitStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.failGet {
		s.gets.Add(1)
		return nil, "", errors.New("injected unavailable object")
	}
	return s.demoDisabledStore.Get(ctx, key)
}

func (s *claimWaitStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	s.gets.Add(1)
	return release.OpenObjectStreaming(ctx, s.Store, key)
}

func (s *claimWaitStore) PutFrom(ctx context.Context, key string, body io.ReadSeeker, size int64, tag string) (string, error) {
	s.puts.Add(1)
	return release.PutObjectFrom(ctx, s.Store, key, body, size, tag)
}

func TestDemoClaimRequestCostEveryWait(t *testing.T) {
	for _, state := range []string{
		"reserved", "freezing/hold", "freezing/ack", "copying/snapshot", "copying/storedSnapshot",
		"verifying/placement", "committed/open", "committed/moved", "committed/retire",
		"aborting/cleanup", "aborting/abort_ack", "done", "aborted",
	} {
		t.Run(state, func(t *testing.T) {
			s, op, data := claimTransferFixture(t)
			quiet := false
			failGet := ""
			switch state {
			case "reserved":
				s.demoClaimBoundary = func(at string) error {
					if at == "pipeline" {
						return errors.New("pipeline reply lost")
					}
					return nil
				}
			case "freezing/hold", "freezing/ack":
				claimAdvance(t, s, op)
				if state == "freezing/hold" {
					claimBackoffSQL(t, s, `UPDATE demo_claim_progress SET hold_ready=0 WHERE operation_id=?`, op.ID)
					d, err := s.store.demoByID(t.Context(), op.DemoID)
					if err != nil {
						t.Fatal(err)
					}
					failGet = "apps/" + d.AccountSqid + "/" + d.App + "/instances/" + d.Host + ".json"
				} else {
					quiet = true
				}
			case "copying/snapshot", "copying/storedSnapshot":
				claimAdvance(t, s, op)
				if err := s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
					t.Fatal(err)
				}
				claimAdvance(t, s, op)
				if state == "copying/storedSnapshot" {
					claimBackoffSQL(t, s, `UPDATE demo_claim_progress SET snapshot_sha=?,snapshot_bytes=4096 WHERE operation_id=?`, strings.Repeat("a", 64), op.ID)
				} else {
					quiet = true
				}
			case "verifying/placement":
				claimToVerify(t, s, op, data)
				s.demoTransport = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("placement pending") })
			case "committed/open", "committed/moved", "committed/retire", "done":
				claimToVerify(t, s, op, data)
				boundary := "commit"
				if state == "committed/moved" {
					boundary = "open"
				}
				if state == "committed/retire" {
					boundary = "moved"
				}
				if state != "done" {
					s.demoClaimBoundary = func(at string) error {
						if at == boundary {
							return errors.New("pause before wait")
						}
						return nil
					}
				}
				_ = s.advanceDemoClaim(t.Context(), op.ID)
				s.demoClaimBoundary = nil
				if boundary == "open" || boundary == "moved" {
					claimBackoffSQL(t, s, `DELETE FROM demo_claim_outbox WHERE operation_id=? AND step=?`, op.ID, boundary)
				}
				switch state {
				case "committed/open":
					s.demoTransport = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("destination offline") })
				case "committed/moved":
					failGet = democlaim.MovedKey
				case "committed/retire":
					d, err := s.store.demoByID(t.Context(), op.DemoID)
					if err != nil {
						t.Fatal(err)
					}
					failGet = release.AppTombstoneKey(d.AccountSqid, d.App)
				case "done":
					quiet = true
				}
			case "aborting/cleanup":
				claimToVerify(t, s, op, data)
				if err := s.abortDemoClaim(t.Context(), op.ID, "test"); err != nil {
					t.Fatal(err)
				}
			case "aborting/abort_ack", "aborted":
				// This wait needs no object cleanup. Keep the fixture entirely local.
				claimAdvance(t, s, op)
				claimBackoffSQL(t, s, `UPDATE demo_claim_ops SET phase='aborting' WHERE id=?`, op.ID)
				claimBackoffSQL(t, s, `UPDATE demo_claim_progress SET cleanup=1,hold_cleared=1,reason='test' WHERE operation_id=?`, op.ID)
				fresh, err := s.store.demoClaimOp(t.Context(), op.ID)
				if err != nil {
					t.Fatal(err)
				}
				if err = s.setDemoClaimWork(t.Context(), fresh, "abort", democlaim.AbortDeliveryWindow); err != nil {
					t.Fatal(err)
				}
				if state == "aborted" {
					claimBackoffSQL(t, s, `UPDATE demo_claim_ops SET phase='aborted' WHERE id=?`, op.ID)
				}
				quiet = true
			}

			// Keep safety deadlines beyond the simulated backoff horizon. The
			// separate deadline test checks that those deadlines can interrupt it.
			now := time.Now()
			claimBackoffSQL(t, s, `UPDATE demo_claim_ops SET deadline=? WHERE id=?`, now.Add(2*time.Hour).Unix(), op.ID)
			claimBackoffSQL(t, s, `UPDATE demo_claim_progress SET phase_until=?,retry_at=0,retry_delay=0 WHERE operation_id=?`, now.Add(time.Hour).UnixNano(), op.ID)
			counted := &claimWaitStore{demoDisabledStore: &demoDisabledStore{demoCountingStore: &demoCountingStore{Store: s.cfg.Releases}}, failGet: failGet}
			seed := &claimWaitStore{demoDisabledStore: &demoDisabledStore{demoCountingStore: &demoCountingStore{Store: s.cfg.SeedData}}}
			s.cfg.Releases, s.cfg.SeedData = counted, seed
			requests := func() int32 {
				return counted.requests() + counted.deletes.Load() + seed.requests() + seed.deletes.Load()
			}
			peer := s.demoJobs.peers["box"]
			drain := func() {
				peer.reconcile = false
				select {
				case <-peer.wake:
				default:
				}
			}
			drain()
			for attempt := 0; attempt < 10; attempt++ {
				beforeRequests := requests()
				_ = s.reconcileDemoClaims(t.Context(), now)
				if quiet && (requests() != beforeRequests || peer.reconcile || len(peer.wake) != 0) {
					t.Fatal("worker or terminal wait polled or notified")
				}
				current, err := s.store.demoClaimOp(t.Context(), op.ID)
				if err != nil {
					t.Fatal(err)
				}
				if current.Phase == "done" || current.Phase == "aborted" {
					if !quiet {
						t.Fatal("wait unexpectedly completed")
					}
					now = now.Add(5 * time.Minute)
					continue
				}
				var retryAt, delay int64
				if err = s.store.db.QueryRow(`SELECT retry_at,retry_delay FROM demo_claim_progress WHERE operation_id=?`, op.ID).Scan(&retryAt, &delay); err != nil {
					t.Fatal(err)
				}
				want := min(2*time.Second*time.Duration(1<<attempt), 5*time.Minute)
				if time.Duration(delay) != want || time.Unix(0, retryAt).Sub(now) < want || time.Unix(0, retryAt).Sub(now) > want+time.Second {
					t.Fatalf("attempt %d: delay=%v due=%v want=%v", attempt, time.Duration(delay), time.Unix(0, retryAt).Sub(now), want)
				}
				if !quiet && requests() == beforeRequests {
					t.Fatal("due pass did not exercise store wait")
				}
				drain()
				afterRequests := requests()
				for _, tick := range []time.Time{now, now.Add(want / 2), time.Unix(0, retryAt-1)} {
					if err = s.reconcileDemoClaims(t.Context(), tick); err != nil {
						t.Fatal(err)
					}
					if requests() != afterRequests || peer.reconcile || len(peer.wake) != 0 {
						t.Fatal("tick bypassed persisted backoff")
					}
				}
				// Restart recovery must obey the same persisted clock.
				if err = s.ReconcileDemoClaims(t.Context(), true); err != nil {
					t.Fatal(err)
				}
				if requests() != afterRequests || peer.reconcile || len(peer.wake) != 0 {
					t.Fatal("restart bypassed persisted backoff")
				}
				now = time.Unix(0, retryAt)
			}
		})
	}
}

func claimBackoffSQL(t *testing.T, s *Server, query string, args ...any) {
	t.Helper()
	if _, err := s.store.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestDemoClaimBackoffSignals(t *testing.T) {
	for _, signal := range []string{"freeze_ack", "abort_ack", "snapshot", "target_change"} {
		t.Run(signal, func(t *testing.T) {
			s, op, data := claimTransferFixture(t)
			claimAdvance(t, s, op)
			if signal == "snapshot" {
				if err := s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
					t.Fatal(err)
				}
				claimAdvance(t, s, op)
			}
			if signal == "abort_ack" {
				claimBackoffSQL(t, s, `UPDATE demo_claim_ops SET phase='aborting' WHERE id=?`, op.ID)
				claimBackoffSQL(t, s, `UPDATE demo_claim_progress SET cleanup=1,hold_cleared=1,reason='test' WHERE operation_id=?`, op.ID)
				fresh, err := s.store.demoClaimOp(t.Context(), op.ID)
				if err != nil {
					t.Fatal(err)
				}
				if err = s.setDemoClaimWork(t.Context(), fresh, "abort", democlaim.AbortDeliveryWindow); err != nil {
					t.Fatal(err)
				}
			}
			claimBackoffSQL(t, s, `UPDATE demo_claim_progress SET retry_at=?,retry_delay=? WHERE operation_id=?`, time.Now().Add(5*time.Minute).UnixNano(), int64(5*time.Minute), op.ID)
			switch signal {
			case "freeze_ack", "abort_ack":
				action := strings.TrimSuffix(signal, "_ack")
				if err := s.ackDemoClaim(t.Context(), op.ID, action, uint64(op.Generation)); err != nil {
					t.Fatal(err)
				}
			case "snapshot":
				if err := claimSnapshot(t, s, op, data); err != nil {
					t.Fatal(err)
				}
			case "target_change":
				s.cfg.Demo.Enabled = false
				watch := release.NewChangeWatch(s.cfg.Releases)
				scopeKey := "apps/" + op.Target.Sqid + "/" + op.Target.App + "/instances/" + op.Target.Host + ".json"
				if err := release.BumpChangeIndex(t.Context(), s.cfg.Releases, scopeKey); err != nil {
					t.Fatal(err)
				}
				if _, err := watch.Poll(t.Context()); err != nil {
					t.Fatal(err)
				}
				unlock := s.acctLocks.lock("demo-claim:" + op.ID)
				err := s.ObserveDemoJobs(t.Context(), watch)
				unlock()
				if !errors.Is(err, ErrDemoBusy) {
					t.Fatalf("busy generation consumed: %v", err)
				}
				if err := s.ObserveDemoJobs(t.Context(), watch); err != nil {
					t.Fatal(err)
				}
				// An unchanged observed generation must not reset a later wait.
				defer func() {
					claimBackoffSQL(t, s, `UPDATE demo_claim_progress SET retry_at=123,retry_delay=456 WHERE operation_id=?`, op.ID)
					// A new observer after restart sees the same generation.
					s.demoJobs.observed = nil
					if err := s.ObserveDemoJobs(t.Context(), watch); err != nil {
						t.Fatal(err)
					}
					var at, delay int64
					if err := s.store.db.QueryRow(`SELECT retry_at,retry_delay FROM demo_claim_progress WHERE operation_id=?`, op.ID).Scan(&at, &delay); err != nil {
						t.Fatal(err)
					}
					if at != 123 || delay != 456 {
						t.Fatal("unchanged target reset backoff")
					}
				}()
			}
			var at, delay int64
			if err := s.store.db.QueryRow(`SELECT retry_at,retry_delay FROM demo_claim_progress WHERE operation_id=?`, op.ID).Scan(&at, &delay); err != nil {
				t.Fatal(err)
			}
			if at != 0 || delay != 0 {
				t.Fatalf("signal retained backoff: at=%d delay=%d", at, delay)
			}
			if err := s.backoffDemoClaim(t.Context(), op.ID, false, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := s.store.db.QueryRow(`SELECT retry_delay FROM demo_claim_progress WHERE operation_id=?`, op.ID).Scan(&delay); err != nil {
				t.Fatal(err)
			}
			if delay != int64(2*time.Second) {
				t.Fatal("signal did not reset to base")
			}
			if signal == "freeze_ack" || signal == "abort_ack" {
				if err := s.ackDemoClaim(t.Context(), op.ID, strings.TrimSuffix(signal, "_ack"), uint64(op.Generation)); err != nil {
					t.Fatal(err)
				}
				if err := s.store.db.QueryRow(`SELECT retry_delay FROM demo_claim_progress WHERE operation_id=?`, op.ID).Scan(&delay); err != nil {
					t.Fatal(err)
				}
				if delay != int64(2*time.Second) {
					t.Fatal("duplicate ack reset backoff")
				}
			}
		})
	}
}

func TestDemoClaimBackoffDeadline(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	now := time.Now()
	deadline := now.Add(time.Second).UnixNano()
	claimBackoffSQL(t, s, `UPDATE demo_claim_progress SET retry_delay=?,phase_until=? WHERE operation_id=?`, int64(5*time.Minute), deadline, op.ID)
	if err := s.backoffDemoClaim(t.Context(), op.ID, false, now); err != nil {
		t.Fatal(err)
	}
	p, err := s.claimProgress(t.Context(), op.ID)
	if err != nil || p.RetryAt != deadline {
		t.Fatalf("deadline missed: %d %v", p.RetryAt, err)
	}
	// Expired deadlines may cause one abort attempt, then errors in that
	// attempt must obey the same backoff as any other stalled phase.
	claimBackoffSQL(t, s, `UPDATE demo_claim_ops SET deadline=1 WHERE id=?`, op.ID)
	claimBackoffSQL(t, s, `UPDATE demo_claim_progress SET phase_until=1 WHERE operation_id=?`, op.ID)
	if err := s.backoffDemoClaim(t.Context(), op.ID, false, now); err != nil {
		t.Fatal(err)
	}
	counted := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = counted
	if err := s.ReconcileDemoClaims(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if counted.requests() != 0 {
		t.Fatal("overdue deadline bypassed retry budget")
	}
	if err := s.backoffDemoClaim(t.Context(), op.ID, true, now); err != nil {
		t.Fatal(err)
	}
	p, err = s.claimProgress(t.Context(), op.ID)
	if err != nil || p.RetryAt != now.Add(2*time.Second).UnixNano() {
		t.Fatalf("progress did not reset to base: %d %v", p.RetryAt, err)
	}
}
