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
				go func() { _, err := s.drainBox(context.Background(), b.Fleet, b.Label, nil); member <- err }()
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

// cutCompute cuts a removal's cleanup at a stage by cancelling the pass:
// "find" inside Find, "before-terminate" instead of sending Terminate,
// "after-terminate" once it was sent. Every Terminate asked for is noted,
// sent or not. stuck makes an accepted Terminate leave the machine running
// (a delayed provider observation) that many times; ambiguous makes it
// answer with an error after it was accepted.
type cutCompute struct {
	*compute.Fake
	stage     string
	cancel    func()
	asked     []string
	stuck     int
	ambiguous bool
	failFind  int
}

func (c *cutCompute) Find(ctx context.Context, region string, id compute.Identity) ([]compute.Instance, error) {
	if c.stage == "find" && c.cancel != nil {
		c.cancel()
		return nil, ctx.Err()
	}
	if c.failFind > 0 {
		c.failFind--
		return nil, errors.New("throttled")
	}
	return c.Fake.Find(ctx, region, id)
}
func (c *cutCompute) Terminate(ctx context.Context, region, id string, want compute.Identity) error {
	c.asked = append(c.asked, id)
	if c.stage == "before-terminate" && c.cancel != nil {
		c.cancel()
		return ctx.Err()
	}
	err := c.Fake.Terminate(ctx, region, id, want)
	if c.stuck > 0 {
		c.stuck--
		c.Fake.SetState(id, compute.StateRunning)
	}
	if c.stage == "after-terminate" && c.cancel != nil {
		c.cancel()
	}
	if err == nil && c.ambiguous {
		return errors.New("request timed out")
	}
	return err
}

// TestManagedRemovalRestart: a fresh Server on the same database after each
// step of a removal resumes it. Within the confirm schedule's first 18
// minutes after the recorded attempt at most one Terminate is asked for
// (sent or cut), every one names the persisted cloud ID, and nothing is
// launched. A machine that never got the request (cut before sending, or
// accepted but still reported running) gets one more at the hourly-phase
// check.
func TestManagedRemovalRestart(t *testing.T) {
	for _, stage := range []string{"stamped", "mid-wait", "terminating", "find", "before-terminate", "after-terminate", "accepted-still-running", "ambiguous"} {
		t.Run(stage, func(t *testing.T) {
			g := newRemovalRig(t)
			cc := &cutCompute{Fake: g.p}
			g.s.cfg.ManagedCompute = cc
			launches := g.p.Calls()["Launch"]
			restart := func() {
				g.s = restartManagedWorker(t, g.s)
				g.s.managedHold = g.hold
			}
			at := g.t0
			if stage != "stamped" {
				g.step(at) // hold committed, no report yet
				at = at.Add(time.Minute)
			}
			if stage != "stamped" && stage != "mid-wait" {
				g.beat(g.hid(), 0, 0, 0, 0)
				if b := g.step(at); b.State != "terminating" {
					t.Fatal(b.State)
				}
			}
			switch stage {
			case "find", "before-terminate", "after-terminate":
				ctx, cancel := context.WithCancel(context.Background())
				cc.stage, cc.cancel = stage, cancel
				_ = g.s.stepManagedBox(ctx, g.box(), at)
				cancel()
				cc.stage, cc.cancel = "", nil
			case "accepted-still-running", "ambiguous":
				cc.stuck, cc.ambiguous = 1, stage == "ambiguous"
				g.step(at)
				cc.ambiguous = false
			}
			restart()
			g.beat(g.hid(), 0, 0, 0, 0)
			var b managedBox
			for i := 0; i < 150 && b.State != "terminated"; i++ {
				at = at.Add(time.Minute)
				b = g.step(at)
				restart()
				if attempt := g.box().TerminateAttemptedAt; !attempt.IsZero() && at.Before(attempt.Add(18*time.Minute)) && len(cc.asked) > 1 {
					t.Fatalf("%d Terminates asked within 18 minutes of the attempt", len(cc.asked))
				}
			}
			if b.State != "terminated" {
				t.Fatalf("not resumed: %s %+v asked %v next %v attempt %v reason %s", b.State, *b.Removal, cc.asked, b.NextCleanupAt, b.TerminateAttemptedAt, b.RecoveryReason)
			}
			want := 1
			if stage == "before-terminate" || stage == "accepted-still-running" || stage == "ambiguous" {
				want = 2
			}
			if len(cc.asked) != want || g.p.Calls()["Launch"] != launches {
				t.Fatal("calls", cc.asked, g.p.Calls())
			}
			for _, id := range cc.asked {
				if id != b.CloudID {
					t.Fatal("terminate on another cloud ID", cc.asked)
				}
			}
		})
	}
}

// TestManagedRemovalTerminateConfirmOnly: after an accepted (or ambiguous)
// Terminate whose machine keeps reporting running, restarts on every pass
// send nothing more until the check 18 minutes after the attempt, then at
// most one per hourly check; the attempt time is never overwritten.
func TestManagedRemovalTerminateConfirmOnly(t *testing.T) {
	for _, ambiguous := range []bool{false, true} {
		g := managedDrainedRig(t)
		cc := &cutCompute{Fake: g.p, stuck: 1000, ambiguous: ambiguous}
		g.s.cfg.ManagedCompute = cc
		T := g.t0
		g.step(T)
		attempt := g.box().TerminateAttemptedAt
		if len(cc.asked) != 1 || !attempt.Equal(T) {
			t.Fatal(cc.asked, attempt)
		}
		count := func(until time.Time, from time.Time) {
			for at := from; at.Before(until); at = at.Add(10 * time.Second) {
				g.s = restartManagedWorker(t, g.s)
				g.s.managedHold = g.hold
				_ = g.s.stepManagedBox(context.Background(), g.box(), at)
			}
		}
		count(T.Add(18*time.Minute), T.Add(10*time.Second))
		if len(cc.asked) != 1 {
			t.Fatalf("ambiguous %v: %d Terminates before the hourly phase", ambiguous, len(cc.asked))
		}
		count(T.Add(78*time.Minute), T.Add(18*time.Minute))
		if len(cc.asked) != 2 {
			t.Fatalf("ambiguous %v: %d Terminates by the first hourly check", ambiguous, len(cc.asked))
		}
		count(T.Add(78*time.Minute+10*time.Second), T.Add(78*time.Minute))
		if b := g.box(); len(cc.asked) != 3 || !b.TerminateAttemptedAt.Equal(attempt) || b.State != "terminating" {
			t.Fatalf("ambiguous %v: %d Terminates, attempt %v", ambiguous, len(cc.asked), b.TerminateAttemptedAt)
		}
	}
}

// TestManagedRemovalScheduleAdvance: one schedule advance per pass. An
// ambiguous Terminate keeps the attempt CAS's +1 minute; pre-terminate
// retries do not spend the confirm schedule.
func TestManagedRemovalScheduleAdvance(t *testing.T) {
	g := managedDrainedRig(t)
	cc := &cutCompute{Fake: g.p, stuck: 1, ambiguous: true}
	g.s.cfg.ManagedCompute = cc
	b := g.step(g.t0)
	if b.Removal.ConfirmChecks != 1 || !b.NextCleanupAt.Equal(g.t0.Add(time.Minute)) || b.RecoveryReason != "managed_terminate_uncertain" {
		t.Fatalf("ambiguous: checks %d next %v reason %q", b.Removal.ConfirmChecks, b.NextCleanupAt.Sub(g.t0), b.RecoveryReason)
	}
	b = g.step(g.t0.Add(time.Minute))
	if b.RecoveryReason != "" || len(cc.asked) != 1 || !b.NextCleanupAt.Equal(g.t0.Add(3*time.Minute)) {
		t.Fatalf("confirmation: reason %q, %d asked, next %v", b.RecoveryReason, len(cc.asked), b.NextCleanupAt.Sub(g.t0))
	}

	g = managedDrainedRig(t)
	cc = &cutCompute{Fake: g.p, failFind: 4}
	g.s.cfg.ManagedCompute = cc
	at := g.t0
	for i := 0; i < 4; i++ {
		b = g.step(at)
		at = b.NextCleanupAt
	}
	if b.Removal.ConfirmChecks != 4 || len(cc.asked) != 0 {
		t.Fatal("retries", b.Removal.ConfirmChecks, cc.asked)
	}
	cc.stuck = 1
	b = g.step(at)
	if len(cc.asked) != 1 || b.Removal.ConfirmChecks != 1 || !b.NextCleanupAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("after retries: %d asked, checks %d, next %v", len(cc.asked), b.Removal.ConfirmChecks, b.NextCleanupAt.Sub(at))
	}
}

// TestManagedRemovalExpiredRestart: a console that comes back after the
// wait has passed stops the run, whatever report is now available, with
// no hold sent, no heartbeat read and nothing terminated.
func TestManagedRemovalExpiredRestart(t *testing.T) {
	for _, committed := range []bool{true, false} {
		g := newRemovalRig(t)
		if committed {
			g.step(g.t0) // committed by the reply, no report
		}
		g.s = restartManagedWorker(t, g.s)
		g.s.managedHold = g.hold
		g.beat(g.hid(), 0, 0, 0, 0)
		sends, beats := g.hold.sends(), g.beats()
		managedWokenPass(t, g.s, g.t0.Add(20*time.Minute))
		b := g.box()
		want := managedStopNoReport
		if !committed {
			want = managedStopHoldUnconfirmed
		}
		if b.State != "ready" || b.Removal.Stopped != want || !b.Removal.DrainedAt.IsZero() || g.hold.sends() != sends || g.beats() != beats {
			t.Fatalf("committed %v: %s %+v, sends %d, beats %d", committed, b.State, b.Removal, g.hold.sends()-sends, g.beats()-beats)
		}
		for i := 0; i < 10; i++ {
			managedWokenPass(t, g.s, g.t0.Add(21*time.Minute+time.Duration(i)*time.Minute))
		}
		g.wantKept()
	}
}

// TestManagedRemovalOwnsDrain: a removal begun before the enrolment drain
// was cleared adopts that drain and owns it: stopped at the cap, the box
// is still draining, the worker no longer loads it, and a re-run resumes.
func TestManagedRemovalOwnsDrain(t *testing.T) {
	g := newReadyRig(t)
	b := workerAdvance(t, g.s, g.box(), func(b *managedBox) { b.DrainClearCompleted = false })
	g.drain = b.EnrolDrainStart
	if got, err := g.reg.SetFleetBoxDraining(b.Fleet, b.Label, g.drain); err != nil || got != g.drain {
		t.Fatal(got, err)
	}
	g.begin(g.t0)
	if b = g.box(); !b.DrainClearCompleted || b.Removal.DrainStart != b.EnrolDrainStart {
		t.Fatalf("begin: %+v", b)
	}
	g.hold.reply = holdNever
	for i := 0; i <= 15*6; i++ {
		managedWokenPass(t, g.s, g.t0.Add(time.Duration(i)*10*time.Second))
	}
	if b = g.box(); b.Removal.Stopped != managedStopHoldUnconfirmed || g.row().DrainingSince != g.drain {
		t.Fatalf("stopped: %+v, row %+v", b.Removal, g.row())
	}
	if _, work, err := g.s.store.ManagedWork(context.Background()); err != nil || len(work) != 0 {
		t.Fatal("stopped removal still worker work", len(work), err)
	}
	for i := 0; i < 5; i++ {
		managedWokenPass(t, g.s, g.t0.Add(16*time.Minute+time.Duration(i)*time.Minute))
	}
	if g.row().DrainingSince != g.drain {
		t.Fatal("the removal's drain was cleared")
	}
	g.begin(g.t0.Add(30 * time.Minute))
	if b = g.box(); b.Removal.Stopped != "" {
		t.Fatal("re-run did not resume", b.Removal)
	}
}
