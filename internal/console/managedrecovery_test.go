package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func managedHeld(t *testing.T, s *Server) int {
	t.Helper()
	var held int
	if err := s.store.db.QueryRow(`SELECT count(*) FROM managed_boxes WHERE state!='terminated'`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

// TestManagedRejectedAfterAmbiguity: once a launch may have been dispatched,
// a later rejection or token conflict proves nothing about the reservation.
// Quota stays held through restarts, and the original instance is recovered
// by identity rather than replaced.
func TestManagedRejectedAfterAmbiguity(t *testing.T) {
	for _, kind := range []string{"rejected", "conflict", "legacy"} {
		t.Run(kind, func(t *testing.T) {
			s, p, b, now := managedWorkerFixture(t)
			if kind == "legacy" {
				// A launching envelope written before this release, by a
				// binary that dispatched and then lost the response.
				b = workerAdvance(t, s, b, func(b *managedBox) {
					b.State = "launching"
					b.LaunchStartedAt = now
					b.EnrolExpires = now.Add(30 * time.Minute)
					b.Boot = managedExpectedBoot(s, "v0.34.0", managedTestSeed)
				})
				if _, err := s.store.db.Exec(`UPDATE managed_boxes SET launch=CAST(json_remove(launch,'$.readiness_checked_at') AS BLOB)`); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(workerBox(t, s).storedLaunch, "readiness_checked_at") {
					t.Fatal("legacy envelope still names the new field")
				}
				spec, err := s.managedLaunchRequest(workerBox(t, s))
				if err != nil {
					t.Fatal(err)
				}
				if _, err = p.Launch(context.Background(), spec); err != nil {
					t.Fatal(err)
				}
			} else {
				p.LoseLaunchResponse = true
				b = workerStep(t, s, now)
				p.LoseLaunchResponse = false
			}
			original, err := p.Find(context.Background(), b.Region, b.Launch.Identity)
			if err != nil || len(original) != 1 || b.CloudID != "" {
				t.Fatal("fixture", original, err, b.CloudID)
			}
			launches := 0
			lagging := true
			spy := &managedComputeScript{Fake: p}
			spy.find = func(ctx context.Context, region string, id compute.Identity) ([]compute.Instance, error) {
				if lagging {
					return nil, nil
				}
				return p.Find(ctx, region, id)
			}
			spy.launch = func(context.Context, compute.LaunchSpec) (compute.Instance, error) {
				launches++
				if kind == "conflict" {
					return compute.Instance{}, fmt.Errorf("%w: client token reused", compute.ErrLaunchConflict)
				}
				return compute.Instance{}, fmt.Errorf("%w: capacity", compute.ErrLaunchRejected)
			}
			s = restartManagedWorker(t, s)
			s.cfg.ManagedCompute = spy
			b = workerStep(t, s, now.Add(10*time.Second))
			if launches != 1 || b.State == "terminated" || managedHeld(t, s) != 1 {
				t.Fatalf("rejection after ambiguity released quota: %+v", b)
			}
			for i := 0; i < 3; i++ {
				s = restartManagedWorker(t, s)
				s.cfg.ManagedCompute = spy
				at := now.Add(time.Duration(i+1) * 2 * time.Hour)
				b = workerStep(t, s, at)
				if b.State == "terminated" || managedHeld(t, s) != 1 || b.CloudID != "" {
					t.Fatalf("restart %d released uncertain cleanup: %+v", i, b)
				}
			}
			lagging = false
			b = workerStep(t, s, now.Add(10*time.Hour))
			if b.CloudID != original[0].CloudID || launches != 1 || p.Calls()["Launch"] != 1 {
				t.Fatalf("original instance not recovered: %+v %v", b, p.Calls())
			}
			if b.State != "terminating" || b.TerminateAttemptCloudID != original[0].CloudID || p.Calls()["Terminate"] != 1 {
				t.Fatalf("recovered instance not cleaned up: %+v", b)
			}
			if managedHeld(t, s) != 1 {
				t.Fatal("quota released before confirmed termination")
			}
		})
	}
}

// TestManagedFreshRejectedLaunch: only the live reserved-to-launching step
// may treat a definitive rejection as proof that nothing was launched.
func TestManagedFreshRejectedLaunch(t *testing.T) {
	t.Run("first", func(t *testing.T) {
		s, p, _, now := managedWorkerFixture(t)
		p.FailLaunch = fmt.Errorf("%w: capacity", compute.ErrLaunchRejected)
		b := workerStep(t, s, now)
		if b.State != "terminated" || b.LastError != "managed_launch_rejected" || b.LaunchStartedAt.IsZero() || managedHeld(t, s) != 0 {
			t.Fatalf("definitive first rejection: %+v", b)
		}
	})
	t.Run("first-conflict", func(t *testing.T) {
		s, p, _, now := managedWorkerFixture(t)
		s.cfg.ManagedCompute = &managedComputeScript{Fake: p, launch: func(context.Context, compute.LaunchSpec) (compute.Instance, error) {
			return compute.Instance{}, compute.ErrLaunchConflict
		}}
		b := workerStep(t, s, now)
		if b.State == "terminated" || managedHeld(t, s) != 1 {
			t.Fatalf("conflict released quota: %+v", b)
		}
	})
	t.Run("crash-after-commit", func(t *testing.T) {
		s, p, b, now := managedWorkerFixture(t)
		// The launching commit is durable; the process died before or during
		// the network call, so a later rejection proves nothing.
		workerAdvance(t, s, b, func(b *managedBox) {
			b.State = "launching"
			b.LaunchStartedAt = now
			b.EnrolExpires = now.Add(30 * time.Minute)
			b.Boot = managedExpectedBoot(s, "v0.34.0", managedTestSeed)
		})
		s = restartManagedWorker(t, s)
		p.FailLaunch = compute.ErrLaunchRejected
		b = workerStep(t, s, now.Add(time.Second))
		if p.Calls()["Find"] != 1 || p.Calls()["Launch"] != 1 {
			t.Fatal("recovery did not look before relaunching", p.Calls())
		}
		if b.State == "terminated" || managedHeld(t, s) != 1 {
			t.Fatalf("recovery rejection released quota: %+v", b)
		}
	})
}

type managedGate struct{ entered, release chan struct{} }

func newManagedGate() *managedGate {
	return &managedGate{entered: make(chan struct{}, 1), release: make(chan struct{})}
}
func (g *managedGate) wait(ctx context.Context) error {
	g.entered <- struct{}{}
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestManagedProviderOutsideFleetLock: slow compute calls run without the
// fleet lock and without an SQL transaction. A same-fleet member operation
// proceeds meanwhile, cancellation ends the pass, and a result that arrives
// after the box moved on is discarded.
func TestManagedProviderOutsideFleetLock(t *testing.T) {
	for _, call := range []string{"find", "launch", "lookup", "terminate"} {
		for _, mode := range []string{"stale", "cancel"} {
			t.Run(call+"/"+mode, func(t *testing.T) {
				s, p, b, now := managedWorkerFixture(t)
				s.cfg.TunnelHost = "tunnel.example.com"
				gate := newManagedGate()
				spy := &managedComputeScript{Fake: p}
				at := now
				switch call {
				case "find":
					p.LoseLaunchResponse = true
					b = workerStep(t, s, now)
					p.LoseLaunchResponse = false
					spy.find = func(ctx context.Context, region string, id compute.Identity) ([]compute.Instance, error) {
						if err := gate.wait(ctx); err != nil {
							return nil, err
						}
						return p.Find(ctx, region, id)
					}
					at = now.Add(10 * time.Second)
				case "launch":
					spy.launch = func(ctx context.Context, spec compute.LaunchSpec) (compute.Instance, error) {
						if got := workerBox(t, s); got.State != "launching" || got.LaunchStartedAt.IsZero() {
							t.Errorf("launch before durable intent: %+v", got)
						}
						if err := gate.wait(ctx); err != nil {
							return compute.Instance{}, err
						}
						return p.Launch(ctx, spec)
					}
				case "lookup", "terminate":
					b = workerStep(t, s, now)
					b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "failed"; b.TokenRevoked = true })
					if call == "lookup" {
						b = workerAdvance(t, s, b, func(b *managedBox) {
							b.State = "terminating"
							b.TerminateAttemptedAt = now
							b.TerminateAttemptCloudID = b.CloudID
						})
						spy.find = func(context.Context, string, compute.Identity) ([]compute.Instance, error) { return nil, nil }
						spy.lookup = func(ctx context.Context, region, id string) (compute.Instance, error) {
							if err := gate.wait(ctx); err != nil {
								return compute.Instance{}, err
							}
							return compute.Instance{}, os.ErrNotExist
						}
					} else {
						spy.terminate = func(ctx context.Context, region, id string, want compute.Identity) error {
							if got := workerBox(t, s); got.State != "terminating" || got.TerminateAttemptCloudID != id {
								t.Errorf("terminate before durable intent: %+v", got)
							}
							if err := gate.wait(ctx); err != nil {
								return err
							}
							return p.Terminate(ctx, region, id, want)
						}
					}
					at = now.Add(time.Second)
				}
				s.cfg.ManagedCompute = spy
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := make(chan error, 1)
				start := workerBox(t, s)
				go func() {
					if mode == "cancel" {
						done <- s.RunManagedFleetsPass(ctx, at)
					} else {
						done <- s.stepManagedBox(ctx, start, at)
					}
				}()
				select {
				case <-gate.entered:
				case <-time.After(5 * time.Second):
					t.Fatal("provider call not reached")
				}
				held := workerBox(t, s)
				member := make(chan error, 1)
				go func() { _, err := s.drainBox(context.Background(), b.Fleet, b.Label); member <- err }()
				select {
				case err := <-member:
					if !errors.Is(err, errManagedJoiningDrain) {
						t.Fatal("member operation", err)
					}
				case <-time.After(5 * time.Second):
					close(gate.release)
					t.Fatal("member operation waited on a provider call")
				}
				if mode == "cancel" {
					cancel()
					select {
					case err := <-done:
						if err == nil {
							t.Fatal("cancelled pass reported success")
						}
					case <-time.After(5 * time.Second):
						t.Fatal("cancellation did not end the pass")
					}
					if got := workerBox(t, s); got.storedLaunch != held.storedLaunch {
						t.Fatalf("cancelled call applied a result: %+v", got)
					}
					return
				}
				switch call {
				case "find", "launch":
					key, _, err := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
					if err != nil {
						t.Fatal(err)
					}
					token, _ := deriveManagedEnrolToken(key, held.ClientToken)
					if _, err = s.enrolManagedBox(context.Background(), managedEnrolRequest{Token: token, DataDirEmpty: true}, held.LaunchStartedAt.Add(time.Second)); err != nil {
						t.Fatal("enrolment during provider call", err)
					}
				default:
					workerAdvance(t, s, held, func(b *managedBox) { b.RecoveryReason = "managed_find_failed" })
				}
				s.managedWorker.mu.Lock()
				generation := s.managedWorker.generation
				s.managedWorker.mu.Unlock()
				close(gate.release)
				if err := <-done; err != nil {
					t.Fatal("stale result was not discarded quietly", err)
				}
				got := workerBox(t, s)
				switch call {
				case "find", "launch":
					if got.State != "enrolled" || got.CloudID != "" {
						t.Fatalf("stale provider result overwrote enrolment: %+v", got)
					}
				case "lookup":
					if got.TerminationConfirmed || got.State == "terminated" {
						t.Fatalf("stale absence confirmed termination: %+v", got)
					}
				case "terminate":
					if !got.TerminateSentAt.IsZero() {
						t.Fatalf("stale acceptance recorded: %+v", got)
					}
				}
				s.managedWorker.mu.Lock()
				woke := s.managedWorker.generation > generation
				s.managedWorker.mu.Unlock()
				if !woke {
					t.Fatal("lost CAS did not wake another pass")
				}
			})
		}
	}
}

// TestManagedDeadlineBeforeBackoff: an hourly retry never postpones the
// launch-to-readiness deadline, and never renews it.
func TestManagedDeadlineBeforeBackoff(t *testing.T) {
	for _, state := range []string{"launching", "booting", "enrolled"} {
		t.Run(state, func(t *testing.T) {
			s, p, _, now := managedWorkerFixture(t)
			b := workerStep(t, s, now)
			b = workerAdvance(t, s, b, func(b *managedBox) {
				b.State = state
				b.RecoveryReason = "managed_identity_mismatch"
				b.NextCleanupAt = now.Add(time.Hour)
			})
			deadline := b.LaunchStartedAt.Add(20 * time.Minute)
			// Settle the operation so only the box decides the next wake.
			if _, err := s.store.db.Exec(`UPDATE managed_ops SET state='done'`); err != nil {
				t.Fatal(err)
			}
			if err := s.RunManagedFleetsPass(context.Background(), now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			s.managedWorker.mu.Lock()
			next := s.managedWorker.next
			s.managedWorker.mu.Unlock()
			if next.After(deadline) {
				t.Fatalf("worker sleeps past the deadline: %v > %v", next, deadline)
			}
			b = workerStep(t, s, deadline)
			if b.State != "failed" || b.LastError != "managed_readiness_timeout" || !b.NextCleanupAt.IsZero() || !b.LaunchStartedAt.Add(20*time.Minute).Equal(deadline) {
				t.Fatalf("deadline waited for the hourly retry: %+v", b)
			}
			b = workerStep(t, s, deadline)
			if b.State != "terminating" || p.Calls()["Terminate"] != 1 {
				t.Fatalf("cleanup not started: %+v %v", b, p.Calls())
			}
		})
	}
	for _, state := range []string{"publishing", "ready"} {
		t.Run(state, func(t *testing.T) {
			s, p, _, now := managedWorkerFixture(t)
			b := workerStep(t, s, now)
			workerAdvance(t, s, b, func(b *managedBox) {
				b.State = state
				b.ReadyAt = now.Add(time.Minute)
				if state == "publishing" {
					b.LastError, b.RecoveryReason = "uncertain", "uncertain"
					b.NextCleanupAt = now.Add(80 * time.Minute)
				} else {
					b.DrainClearCompleted = true
				}
			})
			b = workerStep(t, s, now.Add(21*time.Minute))
			if b.State != state || p.Calls()["Terminate"] != 0 || b.TokenRevoked {
				t.Fatalf("%s entered deadline cleanup: %+v", state, b)
			}
		})
	}
}

// restartManagedAPI restarts the store like restartManagedWorker and keeps
// the in-memory configuration an API caller needs.
func restartManagedAPI(t *testing.T, s *Server) *Server {
	t.Helper()
	next := restartManagedWorker(t, s)
	next.cli = s.cli
	next.managedExtra = s.managedExtra
	next.managed.watch = s.managed.watch
	next.managed.snapshot = s.managed.snapshot
	next.managed.read = true
	return next
}
func managedDeliveredSet(t *testing.T, s *Server) []string {
	t.Helper()
	rows, err := s.store.db.Query(`SELECT key_id FROM managed_fleet_delivered_keys ORDER BY key_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}
func managedCount(t *testing.T, s *Server, q string) int {
	t.Helper()
	var n int
	if err := s.store.db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestManagedDeliveredKeySet: every key ever delivered stays protected. A
// second seal loss while an older delivered key is live stops for an
// operator: no reap, no mint, no launch, until IAM no longer holds it.
func TestManagedDeliveredKeySet(t *testing.T) {
	t.Run("double-loss", func(t *testing.T) {
		// Enrolment runs on the wall clock, so every pass does too.
		s, p, _ := managedE2E(t, 1)
		clock := func() time.Time { return time.Now().UTC() }
		spy := &managedStorageSpy{Fake: s.cfg.ManagedStorage.(*fleetstore.Fake)}
		s.cfg.ManagedStorage = spy
		e2ePass(t, s, clock())
		k1 := e2eEnrol(t, s, e2eBoxes(t, s)[0]).Credentials.ID
		e2eReady(t, s, clock())
		add := func(id string) *httptest.ResponseRecorder {
			return managedAPICall(s, "add", "abc", "production", fmt.Sprintf(`{"boxes":1,"request_id":%q}`, strings.Repeat(id, 22)))
		}
		loseSeal := func() {
			if _, err := s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_sealed=X'00'`); err != nil {
				t.Fatal(err)
			}
		}
		loseSeal()
		managedAPIReply(t, add("b"))
		e2ePass(t, s, clock())
		var k2 string
		for _, b := range e2eBoxes(t, s) {
			if b.State != "ready" {
				k2 = e2eEnrol(t, s, b).Credentials.ID
			}
		}
		if k2 == "" || k2 == k1 || !spy.KeyLive("production", k1) {
			t.Fatal("first loss did not keep the delivered key", k1, k2)
		}
		e2eReady(t, s, clock())
		loseSeal()
		s = restartManagedAPI(t, s)
		s.cfg.ManagedStorage = spy
		want := []string{k1, k2}
		slices.Sort(want)
		if got := managedDeliveredSet(t, s); !slices.Equal(got, want) {
			t.Fatal("restart lost delivered keys", got)
		}
		launches := p.Calls()["Launch"]
		rotations := spy.rotations
		managedAPIReply(t, add("c"))
		e2ePass(t, s, clock())
		if spy.rotations != rotations+1 || !spy.KeyLive("production", k1) || !spy.KeyLive("production", k2) || p.Calls()["Launch"] != launches {
			t.Fatal("refused rotation reaped, minted or launched", spy.rotations, p.Calls())
		}
		shown := managedAPICall(s, "show", "abc", "production", "")
		// The CLI decodes this wire shape (TestFleetsShowCredentialState).
		if !strings.Contains(shown.Body.String(), `,"credential_state":"needs-operator","credential_reason":"delivered_key_other_than_keep_still_live"}`) {
			t.Fatalf("show wire: %s", shown.Body)
		}
		out := managedAPIReply(t, shown)
		if out.CredentialState != "needs-operator" || out.CredentialReason != "delivered_key_other_than_keep_still_live" {
			t.Fatalf("show: %+v", out)
		}
		if out.Operation == nil || out.Operation.State != "failed" || out.Operation.Error != "delivered_key_other_than_keep_still_live" {
			t.Fatalf("refused operation: %+v", out.Operation)
		}
		if managedHeld(t, s) != 2 {
			t.Fatal("refused operation kept its reservation")
		}
		// The protected set may hold keys IAM no longer has; the live one
		// can be anywhere in it.
		for _, id := range []string{"gone-1", "gone-2", "gone-3"} {
			if _, err := s.store.db.Exec(`INSERT INTO managed_fleet_delivered_keys(fleet,account,key_id) VALUES('production','abc',?)`, id); err != nil {
				t.Fatal(err)
			}
		}
		ops, boxes := managedCount(t, s, `SELECT count(*) FROM managed_ops`), managedCount(t, s, `SELECT count(*) FROM managed_boxes`)
		for _, id := range []string{"d", "e"} {
			rotations = spy.rotations
			w := add(id)
			if w.Code != 409 || !strings.Contains(w.Body.String(), "needs-operator") || !strings.Contains(w.Body.String(), "IAM") {
				t.Fatalf("add while a delivered key is live: %d %s", w.Code, w.Body)
			}
			last := spy.delivered[len(spy.delivered)-1]
			slices.Sort(last)
			if spy.rotations != rotations+1 || !slices.Equal(last, managedDeliveredSet(t, s)) || spy.keeps[len(spy.keeps)-1] != k2 {
				t.Fatal("explicit add did not recheck the full delivered set", spy.keeps, spy.delivered)
			}
		}
		if managedCount(t, s, `SELECT count(*) FROM managed_ops`) != ops || managedCount(t, s, `SELECT count(*) FROM managed_boxes`) != boxes || p.Calls()["Launch"] != launches {
			t.Fatal("refused add reserved or launched")
		}
		rotations = spy.rotations
		for i := 0; i < 3; i++ {
			s.wakeManagedFleets()
			e2ePass(t, s, clock())
			managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		}
		if spy.rotations != rotations {
			t.Fatal("needs-operator polled the provider")
		}
		spy.DeleteKey("production", k1)
		w := add("f")
		if w.Code != 202 {
			t.Fatalf("add after operator deletion: %d %s", w.Code, w.Body)
		}
		out = managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		if out.CredentialState != "" || out.CredentialReason != "" || out.Operation.State != "open" {
			t.Fatalf("needs-operator not cleared: %+v", out)
		}
		e2ePass(t, s, clock())
		if p.Calls()["Launch"] != launches+1 {
			t.Fatal("cleared fleet did not launch", p.Calls())
		}
	})
	t.Run("enrolment", func(t *testing.T) {
		s, b, token, _ := enrolFixture(t)
		if _, err := s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_state='needs-operator',credential_reason='delivered_key_other_than_keep_still_live'`); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			w := enrolHTTP(s, enrolBody(token))
			if w.Code != 503 || w.Header().Get("Retry-After") != "5" || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "secret") {
				t.Fatalf("needs-operator enrolment: %d %v %s", w.Code, w.Header(), w.Body)
			}
		}
		if got := workerBox(t, s); !got.EnrolUsedAt.IsZero() || got.State != b.State || len(managedDeliveredSet(t, s)) != 0 {
			t.Fatal("needs-operator refusal consumed the token or delivered a key")
		}
		if _, err := s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_state='',credential_reason=''`); err != nil {
			t.Fatal(err)
		}
		if w := enrolHTTP(s, enrolBody(token)); w.Code != 200 {
			t.Fatalf("resolved enrolment: %d %s", w.Code, w.Body)
		}
	})
	t.Run("delivery-write-fails", func(t *testing.T) {
		s, _, token, _ := enrolFixture(t)
		if _, err := s.store.db.Exec(`CREATE TRIGGER refuse_delivery BEFORE INSERT ON managed_fleet_delivered_keys BEGIN SELECT RAISE(ABORT,'interrupted'); END`); err != nil {
			t.Fatal(err)
		}
		w := enrolHTTP(s, enrolBody(token))
		if w.Code != 403 || strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "credentials") {
			t.Fatalf("unrecorded delivery: %d %s", w.Code, w.Body)
		}
		var delivered string
		if err := s.store.db.QueryRow(`SELECT delivered_key_id FROM managed_fleet_storage`).Scan(&delivered); err != nil || delivered != "" {
			t.Fatal("keep selector advanced without the set", delivered, err)
		}
	})
	t.Run("lost-response", func(t *testing.T) {
		s, _, token, _ := enrolFixture(t)
		r := httptest.NewRequest("POST", "/api/fleet/enrol", strings.NewReader(enrolBody(token)))
		r.RemoteAddr = "192.0.2.1:1234"
		s.handleManagedEnrol(&enrolLostWriter{header: map[string][]string{}}, r)
		var id string
		if err := s.store.db.QueryRow(`SELECT credential_id FROM managed_fleet_storage`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if got := managedDeliveredSet(t, s); !slices.Equal(got, []string{id}) {
			t.Fatal("lost response forgot the delivered key", got)
		}
	})
	t.Run("legacy", func(t *testing.T) {
		st, path := managedDB(t)
		if _, err := st.db.Exec(`INSERT INTO managed_fleet_storage(fleet,account,bucket,region,prepared,delivered_key_id) VALUES('production','abc','bucket','eu-west-1',1,'legacy-key'),('other','abc','bucket-2','eu-west-1',1,'')`); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		s := &Server{store: db}
		if got := managedDeliveredSet(t, s); !slices.Equal(got, []string{"legacy-key"}) {
			t.Fatal("legacy delivered key not migrated", got)
		}
		raw, _ := json.Marshal(fleetShowReply{Name: "production", Managed: true})
		if strings.Contains(string(raw), "credential_") {
			t.Fatal("empty credential state changed the show reply", string(raw))
		}
	})
}

type managedRotationSpy struct {
	*managedStorageSpy
	failRotate bool
}

func (p *managedRotationSpy) RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (fleetstore.Credentials, error) {
	if p.failRotate {
		p.rotations++
		return fleetstore.Credentials{}, errors.New("provider unavailable")
	}
	return p.managedStorageSpy.RotateFleetCredentials(ctx, fleet, keep, delivered)
}

// TestManagedCredentialFailureHoldsLaunch: an add to a prepared fleet gets
// storage at reservation, but while its credential preparation fails no
// reservation dispatches. Recovery then launches it.
func TestManagedCredentialFailureHoldsLaunch(t *testing.T) {
	s, p, _ := managedE2E(t, 1)
	clock := func() time.Time { return time.Now().UTC() }
	spy := &managedRotationSpy{managedStorageSpy: &managedStorageSpy{Fake: s.cfg.ManagedStorage.(*fleetstore.Fake)}}
	s.cfg.ManagedStorage = spy
	e2ePass(t, s, clock())
	e2eEnrol(t, s, e2eBoxes(t, s)[0])
	e2eReady(t, s, clock())
	if _, err := s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_sealed=X'00'`); err != nil {
		t.Fatal(err)
	}
	spy.failRotate = true
	managedAPIReply(t, managedAPICall(s, "add", "abc", "production", fmt.Sprintf(`{"boxes":1,"request_id":%q}`, strings.Repeat("b", 22))))
	launches := p.Calls()["Launch"]
	for i := 0; i < 3; i++ {
		s.wakeManagedFleets()
		e2ePass(t, s, clock())
	}
	if p.Calls()["Launch"] != launches || spy.rotations < 3 {
		t.Fatalf("launched without usable credentials: %v rotations=%d", p.Calls(), spy.rotations)
	}
	for _, b := range e2eBoxes(t, s) {
		if b.Label == "box-2" && (b.State != "reserved" || !b.LaunchStartedAt.IsZero()) {
			t.Fatalf("reservation dispatched: %+v", b)
		}
	}
	spy.failRotate = false
	s.wakeManagedFleets()
	e2ePass(t, s, clock())
	if p.Calls()["Launch"] != launches+1 {
		t.Fatal("recovered credentials did not launch", p.Calls())
	}
}

// managedWokenPass runs one worker pass as a wakeup would, whatever the
// worker's own schedule says.
func managedWokenPass(t *testing.T, s *Server, at time.Time) {
	t.Helper()
	s.wakeManagedFleets()
	e2ePass(t, s, at)
}

// managedAliasRow adds a request ID for an operation the way a matching join
// does, by copying the original alias row.
func managedAliasRow(t *testing.T, s *Server, original, id string) {
	t.Helper()
	if _, err := s.store.db.Exec(`INSERT INTO managed_request_aliases(account,request_id,op_id,payload) SELECT account,?,op_id,payload FROM managed_request_aliases WHERE request_id=?`, id, original); err != nil {
		t.Fatal(err)
	}
}

// TestManaged2B1RecoveryMatrix: the slice's recovery rules through a real
// console database that is closed and reopened mid-flight, observed through
// the existing API show. Providers and the store are the in-process fakes.
func TestManaged2B1RecoveryMatrix(t *testing.T) {
	t.Run("ambiguous-launch", func(t *testing.T) {
		s, p, now := managedE2E(t, 3)
		p.LoseLaunchResponse = true
		e2ePass(t, s, now)
		p.LoseLaunchResponse = false
		for _, b := range e2eBoxes(t, s) {
			if b.State != "launching" || b.CloudID != "" {
				t.Fatalf("fixture: %+v", b)
			}
		}
		s = restartManagedAPI(t, s)
		// The member's retry after the restart replays the operation: no
		// second batch, no new reservation.
		retry := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 3)))
		if managedCount(t, s, `SELECT count(*) FROM managed_ops`) != 1 || managedCount(t, s, `SELECT count(*) FROM managed_boxes`) != 3 || managedHeld(t, s) != 3 {
			t.Fatal("retry after restart bought another batch")
		}
		managedWokenPass(t, s, now.Add(10*time.Second))
		for _, b := range e2eBoxes(t, s) {
			if b.CloudID == "" {
				t.Fatalf("not recovered by identity: %+v", b)
			}
		}
		if p.Calls()["Launch"] != 3 || p.Calls()["Find"] != 3 {
			t.Fatal("relaunched instead of recovering", p.Calls())
		}
		s = restartManagedAPI(t, s)
		for _, b := range e2eBoxes(t, s) {
			e2eEnrol(t, s, b)
		}
		e2eReady(t, s, now.Add(time.Minute))
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		if out.Operation == nil || out.Operation.ID != retry.Operation.ID || out.Operation.State != "done" || out.Operation.Outcome != "success" || len(out.Boxes) != 3 {
			t.Fatalf("show: %+v", out.Operation)
		}
		for _, b := range out.Boxes {
			if b.State != "ready" {
				t.Fatalf("show box: %+v", b)
			}
		}
		if live, err := p.ListDeployment(context.Background(), "eu-west-1", s.cfg.ManagedDeployment); err != nil || len(live) != 3 || p.Calls()["Launch"] != 3 {
			t.Fatal("duplicate instances", live, err)
		}
	})

	t.Run("ambiguous-termination", func(t *testing.T) {
		s, p, now := managedE2E(t, 1)
		e2ePass(t, s, now)
		cloudID := e2eBoxes(t, s)[0].CloudID
		lost := true
		s.cfg.ManagedCompute = &managedComputeScript{Fake: p, terminate: func(ctx context.Context, region, id string, want compute.Identity) error {
			if err := p.Terminate(ctx, region, id, want); err != nil {
				return err
			}
			// EC2 accepted it; the instance takes a while to go.
			p.SetState(id, compute.StateShuttingDown)
			if lost {
				return errors.New("terminate response lost")
			}
			return nil
		}}
		// The box never enrols: its readiness deadline sends it to cleanup.
		at := now.Add(21 * time.Minute)
		for i := 0; i < 4 && p.Calls()["Terminate"] == 0; i++ {
			managedWokenPass(t, s, at)
		}
		b := e2eBoxes(t, s)[0]
		if p.Calls()["Terminate"] != 1 || b.State != "terminating" || !b.TerminateSentAt.IsZero() || managedHeld(t, s) != 1 {
			t.Fatalf("lost terminate reply: %+v %v", b, p.Calls())
		}
		lost = false
		for i := 1; i <= 3; i++ {
			s = restartManagedAPI(t, s)
			managedWokenPass(t, s, at.Add(time.Duration(i)*2*time.Hour))
			if b = e2eBoxes(t, s)[0]; b.State == "terminated" || managedHeld(t, s) != 1 {
				t.Fatalf("restart %d released quota while the instance remains: %+v", i, b)
			}
		}
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		if out.Operation == nil || out.Operation.Outcome != "failed" || len(out.Boxes) != 1 || out.Boxes[0].State == "ready" {
			t.Fatalf("show while terminating: %+v %+v", out.Operation, out.Boxes)
		}
		p.SetState(cloudID, compute.StateTerminated)
		s = restartManagedAPI(t, s)
		managedWokenPass(t, s, at.Add(10*time.Hour))
		if b = e2eBoxes(t, s)[0]; b.State != "terminated" || managedHeld(t, s) != 0 || p.Calls()["Launch"] != 1 {
			t.Fatalf("confirmed termination: %+v %v", b, p.Calls())
		}
	})

	t.Run("ambiguous-publication", func(t *testing.T) {
		s, _, now := managedE2E(t, 1)
		e2ePass(t, s, now)
		b := e2eBoxes(t, s)[0]
		e2eEnrol(t, s, b)
		st := countReadiness(s)
		// The create-only PUT lands, its reply is lost and the ready-object
		// GETs fail until the restart: the worker cannot tell.
		st.losePut = true
		st.onPut = func() { st.failGet = true }
		at := now.Add(time.Minute)
		readyBeat(t, s, b, status.Box{Label: b.Label, GeneratedAt: at, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}})
		managedWokenPass(t, s, at)
		managedWokenPass(t, s, at.Add(10*time.Second))
		if b = e2eBoxes(t, s)[0]; b.State != "publishing" || st.puts != 1 {
			t.Fatalf("fixture: %+v puts=%d", b, st.puts)
		}
		st.losePut, st.failGet, st.onPut = false, false, nil
		s = restartManagedAPI(t, s)
		st.gets, st.puts, st.lists = map[string]int{}, 0, 0
		// Ten minutes on the persisted checks are stale; the matching object
		// still wins, with no readiness reads and no second PUT.
		managedWokenPass(t, s, at.Add(10*time.Minute))
		b = e2eBoxes(t, s)[0]
		beat := "fleets/" + b.Fleet + "/status/boxes/" + b.Label + ".json"
		if b.State != "ready" || st.puts != 0 || st.lists != 0 || st.gets[beat] != 0 ||
			st.gets[release.SystemPointerKey("router", "stable")] != 0 || st.gets[release.FleetOwnerKey(b.Account, b.Fleet)] != 0 {
			t.Fatalf("matching publication after restart: %+v puts=%d gets=%v", b, st.puts, st.gets)
		}
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		if out.Operation.State != "done" || out.Operation.Outcome != "success" || out.Boxes[0].State != "ready" {
			t.Fatalf("show: %+v %+v", out.Operation, out.Boxes)
		}
	})

	t.Run("cap-replay", func(t *testing.T) {
		s := managedAPIFixture(t)
		first := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 2)))
		original := strings.Repeat("a", 22)
		for i := 1; i < managedAliasLimit; i++ {
			managedAliasRow(t, s, original, preflightID("join", i))
		}
		body := func(id string) string {
			return fmt.Sprintf(`{"name":"production","managed":true,"region":"eu-west-1","size":"large","boxes":2,"request_id":%q}`, id)
		}
		ops, boxes := managedCount(t, s, `SELECT count(*) FROM managed_ops`), managedCount(t, s, `SELECT count(*) FROM managed_boxes`)
		for round := 0; round < 2; round++ {
			w := managedAPICall(s, "create", "abc", "", body(preflightID("new", round)))
			if w.Code != 429 || !strings.Contains(w.Body.String(), msgManagedAliasLimit) || strings.Contains(w.Body.String(), first.Operation.ID) {
				t.Fatalf("round %d: new ID at the cap: %d %s", round, w.Code, w.Body)
			}
			for _, id := range []string{original, preflightID("join", 1), preflightID("join", managedAliasLimit-1)} {
				if got := managedAPIReply(t, managedAPICall(s, "create", "abc", "", body(id))); got.Operation.ID != first.Operation.ID {
					t.Fatalf("round %d: replay %s answered %+v", round, id, got.Operation)
				}
			}
			if managedCount(t, s, `SELECT count(*) FROM managed_ops`) != ops || managedCount(t, s, `SELECT count(*) FROM managed_boxes`) != boxes ||
				managedCount(t, s, `SELECT count(*) FROM managed_request_aliases`) != managedAliasLimit {
				t.Fatalf("round %d: the cap or a replay wrote rows", round)
			}
			s = restartManagedAPI(t, s)
		}
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		if out.Operation == nil || out.Operation.ID != first.Operation.ID || len(out.Boxes) != 2 {
			t.Fatalf("show: %+v", out)
		}
	})

	t.Run("prepared-error", func(t *testing.T) {
		s := managedAPIFixture(t)
		setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
		spy := &managedStorageSpy{Fake: fleetstore.NewFake(), fail: true}
		s.cfg.ManagedStorage = spy
		p := s.cfg.ManagedCompute.(*compute.Fake)
		managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 1)))
		now := time.Now().UTC()
		s.wakeManagedFleets()
		_ = s.RunManagedFleetsPass(context.Background(), now)
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		if out.Operation.State != "open" || out.Operation.Error != errManagedPreparation.Error() || p.Calls()["Launch"] != 0 {
			t.Fatalf("failed preparation: %+v %v", out.Operation, p.Calls())
		}
		s = restartManagedAPI(t, s)
		spy.fail = false
		managedWokenPass(t, s, now.Add(10*time.Second))
		for i := 0; i < 2; i++ {
			out = managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
			if out.Operation.State != "open" || out.Operation.Error != "" || p.Calls()["Launch"] != 1 {
				t.Fatalf("prepared error not cleared (reopen %d): %+v %v", i, out.Operation, p.Calls())
			}
			s = restartManagedAPI(t, s)
		}
	})
}
