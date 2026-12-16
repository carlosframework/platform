package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func demoSettlementFixture(t *testing.T, update bool) (*Server, DemoRow, demobuild.Job) {
	t.Helper()
	s, d, j, out := demoPublishFixture(t)
	if update {
		demoAcceptReadiness(s, demoVersion(j))
		if err := s.publishReadyDemos(t.Context()); err != nil {
			t.Fatal(err)
		}
		current, err := s.store.demoByID(t.Context(), d.ID)
		if err != nil {
			t.Fatal(err)
		}
		j, err = s.enqueueDemo(t.Context(), current, demoJobSource())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.pickupDemo(t.Context(), j.ID, j.Attempt, j.Fleet, j.Box); err != nil {
			t.Fatal(err)
		}
		row, err := s.readDemoJob(t.Context(), j.ID)
		if err != nil {
			t.Fatal(err)
		}
		j = row.Job
		out.JobID, out.Attempt, out.BinaryPath = j.ID, j.Attempt, ""
		if err := s.storeDemoResult(t.Context(), j, out, []byte("demo executable bytes")); err != nil {
			t.Fatal(err)
		}
		if err := s.store.db.QueryRow(`SELECT spool_path FROM demo_jobs WHERE id=?`, j.ID).Scan(&out.BinaryPath); err != nil {
			t.Fatal(err)
		}
		d, err = s.store.demoByID(t.Context(), d.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
	return s, d, j
}

func demoSettlementStatus(t *testing.T, s *Server, j demobuild.Job) map[string]any {
	t.Helper()
	r := httptest.NewRequest("GET", "/api/demo/jobs/"+j.ID, nil)
	r.SetPathValue("jobID", j.ID)
	w := httptest.NewRecorder()
	s.handleDemoStatus(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDemoPublishSettlement(t *testing.T) {
	for _, update := range []bool{false, true} {
		for _, cause := range []string{"deadline", "refusal", "missing-spool"} {
			t.Run(map[bool]string{false: "first", true: "update"}[update]+"/"+cause, func(t *testing.T) {
				s, d, j := demoSettlementFixture(t, update)
				recBefore, _, err := s.cfg.Releases.Get(t.Context(), provision.RecordKey(j.Account, j.App, j.Host))
				if err != nil {
					t.Fatal(err)
				}
				demoAcceptReadiness(s, "v0.0.0-demo.1")
				switch cause {
				case "deadline":
					_, err = s.store.db.Exec(`UPDATE demo_jobs SET starting_until=? WHERE id=?`, time.Now().Add(-time.Second).UnixNano(), j.ID)
				case "refusal":
					err = s.finishDemoPublish(t.Context(), j, false)
				case "missing-spool":
					var path string
					if err := s.store.db.QueryRow(`SELECT spool_path FROM demo_jobs WHERE id=?`, j.ID).Scan(&path); err != nil {
						t.Fatal(err)
					}
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					s = reopenDemoJobs(t, s)
					demoAcceptReadiness(s, "v0.0.0-demo.1")
					err = s.ReconcileDemoJobs(t.Context(), true)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := s.publishReadyDemos(t.Context()); err != nil {
					t.Fatal(err)
				}
				ptr, err := release.Channel(t.Context(), s.cfg.Releases, s.cfg.ReleasePub, j.Account, j.App, "edge")
				if err != nil || ptr.Version != "v0.0.0-demo.1" {
					t.Fatalf("failed publication channel: %+v %v", ptr, err)
				}
				status := demoSettlementStatus(t, s, j)
				if status["state"] != "failed" || status["url"] != nil || strings.Contains(status["message"].(string), "previous version is still running") != update {
					t.Fatalf("status: %v", status)
				}
				current, err := s.store.demoByID(t.Context(), d.ID)
				if err != nil || current.ActiveJobID != "" {
					t.Fatalf("slot not released: %+v %v", current, err)
				}
				recAfter, _, err := s.cfg.Releases.Get(t.Context(), provision.RecordKey(j.Account, j.App, j.Host))
				if err != nil || string(recBefore) != string(recAfter) {
					t.Fatalf("settlement changed record: %v", err)
				}
				if _, err := s.enqueueDemo(t.Context(), current, demoJobSource()); err != nil {
					t.Fatalf("next update refused: %v", err)
				}
			})
		}
	}
}

type demoRollbackFaultStore struct {
	release.Store
	key        string
	after, hit bool
}

func (s *demoRollbackFaultStore) Put(ctx context.Context, key string, b []byte, etag string) (string, error) {
	if key != s.key || s.hit {
		return s.Store.Put(ctx, key, b, etag)
	}
	s.hit = true
	if s.after {
		if _, err := s.Store.Put(ctx, key, b, etag); err != nil {
			return "", err
		}
	}
	return "", errors.New("rollback store unavailable")
}

func TestDemoPublishSettlementRestart(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(map[bool]string{false: "before-write", true: "lost-ack"}[after], func(t *testing.T) {
			s, _, j := demoSettlementFixture(t, true)
			base := s.cfg.Releases
			fs := &demoRollbackFaultStore{Store: base, key: release.ChannelKey(j.Account, j.App, "edge"), after: after}
			s.cfg.Releases = fs
			if _, err := s.store.db.Exec(`UPDATE demo_jobs SET starting_until=? WHERE id=?`, time.Now().Add(-time.Second).UnixNano(), j.ID); err != nil {
				t.Fatal(err)
			}
			_ = s.publishReadyDemos(t.Context())
			row, err := s.readDemoJob(t.Context(), j.ID)
			if !fs.hit || err != nil || row.State != "ready" {
				t.Fatalf("lost settlement: hit=%v state=%s err=%v", fs.hit, row.State, err)
			}
			s.cfg.Releases = base
			s = reopenDemoJobs(t, s)
			if err := s.ReconcileDemoJobs(t.Context(), true); err != nil {
				t.Fatal(err)
			}
			// A reverted pointer alone does not prove adoption has restored the process.
			demoAcceptReadiness(s, demoVersion(j))
			if err := s.publishReadyDemos(t.Context()); err != nil {
				t.Fatal(err)
			}
			status := demoSettlementStatus(t, s, j)
			if status["state"] != "starting" || status["message"] != demoCopy["DEMO-BUILD-FINISHING"] || status["version"] != nil || status["url"] != nil || strings.Contains(status["message"].(string), "previous version is still running") {
				t.Fatalf("premature restoration claim: %v", status)
			}
			s = reopenDemoJobs(t, s)
			demoAcceptReadiness(s, "v0.0.0-demo.1")
			if err := s.publishReadyDemos(t.Context()); err != nil {
				t.Fatal(err)
			}
			status = demoSettlementStatus(t, s, j)
			if status["state"] != "failed" || !strings.Contains(status["message"].(string), "previous version is still running") {
				t.Fatalf("settled status: %v", status)
			}
			ptr, err := release.Channel(t.Context(), base, s.cfg.ReleasePub, j.Account, j.App, "edge")
			if err != nil || ptr.Version != "v0.0.0-demo.1" {
				t.Fatalf("rollback toggled on replay: %+v %v", ptr, err)
			}
		})
	}
}

func TestDemoPublishSettlementStatusFenced(t *testing.T) {
	for _, change := range []string{"generation", "expiry"} {
		t.Run(change, func(t *testing.T) {
			s, d, j := demoSettlementFixture(t, true)
			demoAcceptReadiness(s, "v0.0.0-demo.1")
			if err := s.finishDemoPublish(t.Context(), j, false); err != nil {
				t.Fatal(err)
			}
			if change == "generation" {
				current, err := s.store.demoByID(t.Context(), d.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.enqueueDemo(t.Context(), current, demoJobSource()); err != nil {
					t.Fatal(err)
				}
			} else if _, err := s.store.db.Exec(`UPDATE apps SET expires_at=1 WHERE demo_id=?`, d.ID); err != nil {
				t.Fatal(err)
			}
			status := demoSettlementStatus(t, s, j)
			if strings.Contains(status["message"].(string), "previous version is still running") {
				t.Fatalf("stale restoration claim: %v", status)
			}
		})
	}
}

func TestDemoPublishSettlementReadinessDeadline(t *testing.T) {
	s, _, j := demoSettlementFixture(t, true)
	s.demoTransport = demoReadyTransport(func(r *http.Request) (*http.Response, error) {
		// The readiness GET consumes the remainder of the starting window.
		if _, err := s.store.db.Exec(`UPDATE demo_jobs SET starting_until=? WHERE id=?`, time.Now().Add(-time.Second).UnixNano(), j.ID); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 503, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
	})
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The deadline read before the probe is not reset. The next pass settles.
	demoAcceptReadiness(s, "v0.0.0-demo.1")
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	status := demoSettlementStatus(t, s, j)
	if status["state"] != "failed" || !strings.Contains(status["message"].(string), "previous version is still running") {
		t.Fatalf("readiness failure: %v", status)
	}
}

func TestDemoPublishSettlementLostPromotionProgress(t *testing.T) {
	s, _, j := demoSettlementFixture(t, true)
	// Promotion landed, but its SQL progress acknowledgment did not.
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET publish_stage='shipped', starting_until=? WHERE id=?`, time.Now().Add(-time.Second).UnixNano(), j.ID); err != nil {
		t.Fatal(err)
	}
	s = reopenDemoJobs(t, s)
	demoAcceptReadiness(s, "v0.0.0-demo.1")
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	ptr, err := release.Channel(t.Context(), s.cfg.Releases, s.cfg.ReleasePub, j.Account, j.App, "edge")
	if err != nil || ptr.Version != "v0.0.0-demo.1" {
		t.Fatalf("lost promotion acknowledgment escaped settlement: %+v %v", ptr, err)
	}
}

func TestDemoPublishRecordMarkedUnderAccountLock(t *testing.T) {
	for _, lifetimes := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "lifetimes"}[lifetimes], func(t *testing.T) {
			for _, failMark := range []bool{false, true} {
				t.Run(map[bool]string{false: "success", true: "mark-failure"}[failMark], func(t *testing.T) {
					s, d, j, out := demoPublishFixture(t)
					if lifetimes {
						s.judge = provision.NewLifetimeJudge()
						s.cutover = newCutoverGate(time.Now)
						s.cutover.state = cutoverOn
					}
					base := s.cfg.Releases
					hit := false
					s.cfg.Releases = demoBoundaryStore{Store: base, after: func(key string) {
						if key != provision.RecordKey(j.Account, j.App, j.Host) {
							return
						}
						hit = true
						used, err := provision.HostIsUsed(t.Context(), base, j.Host)
						if err != nil || !used {
							t.Fatalf("record persisted before mark: %v", err)
						}
						s.acctLocks.mu.Lock()
						entry := s.acctLocks.m[j.Account]
						s.acctLocks.mu.Unlock()
						if entry == nil {
							t.Fatal("record persisted without account lock")
						}
						if entry.mu.TryLock() {
							entry.mu.Unlock()
							t.Fatal("account lock released before record write")
						}
					}}
					if failMark {
						s.cfg.Releases = &demoCountingStore{Store: s.cfg.Releases, failKey: provision.HostsUsedKey(j.Host)}
					}
					err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out)
					if failMark {
						if err == nil || hit {
							t.Fatalf("mark failure did not stop create: hit=%v err=%v", hit, err)
						}
					} else if err != nil || !hit {
						t.Fatalf("create not exercised: hit=%v err=%v", hit, err)
					}
				})
			}
		})
	}
}

type demoChannelChangeStore struct {
	release.Store
	key    string
	reads  int
	change func()
}

func (s *demoChannelChangeStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		s.reads++
		if s.reads == 2 {
			s.change()
		}
	}
	return s.Store.Get(ctx, key)
}

func TestDemoPublishSettlementRefusesChangedHead(t *testing.T) {
	s, _, j := demoSettlementFixture(t, true)
	base := s.cfg.Releases
	m, err := release.GetManifest(t.Context(), base, j.Account, j.App, demoVersion(j))
	if err != nil {
		t.Fatal(err)
	}
	m.Version = "v0.0.0-demo.3"
	if err := release.Ship(t.Context(), base, j.Account, *m, map[string][]byte{"linux-arm64": []byte("demo executable bytes")}); err != nil {
		t.Fatal(err)
	}
	fs := &demoChannelChangeStore{Store: base, key: release.ChannelKey(j.Account, j.App, "edge"), change: func() {
		// Another writer changes the head but leaves the same rollback target.
		if err := release.RootSigner(s.cfg.Key).RollbackAuthorized(t.Context(), base, j.Account, j.App, "edge", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := release.RootSigner(s.cfg.Key).PromoteOnLadder(t.Context(), base, j.Account, j.App, "edge", m.Version, release.PromoteOptions{}); err != nil {
			t.Fatal(err)
		}
	}}
	s.cfg.Releases = fs
	demoAcceptReadiness(s, "v0.0.0-demo.1")
	err = s.finishDemoPublish(t.Context(), j, false)
	ptr, readErr := release.Channel(t.Context(), base, s.cfg.ReleasePub, j.Account, j.App, "edge")
	if err == nil || readErr != nil || ptr.Version != m.Version {
		t.Fatalf("changed head overwritten: %+v settlement=%v read=%v", ptr, err, readErr)
	}
}

func TestDemoPublishSettlementReadinessDoesNotPollStore(t *testing.T) {
	s, _, j := demoSettlementFixture(t, true)
	counted := &demoCountingStore{Store: s.cfg.Releases}
	s.cfg.Releases = counted
	s.demoJobs.peers[j.Box].reconcile = false
	demoAcceptReadiness(s, demoVersion(j)) // adoption has not restored the prior version yet
	if err := s.finishDemoPublish(t.Context(), j, false); err != nil {
		t.Fatal(err)
	}
	if !s.demoJobs.peers[j.Box].reconcile {
		t.Fatal("rollback did not notify the assigned box")
	}
	s.demoJobs.peers[j.Box].reconcile = false
	before := counted.gets.Load()
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := counted.gets.Load(); got != before {
		t.Fatalf("readiness tick polled store: gets %d -> %d", before, got)
	}
	if s.demoJobs.peers[j.Box].reconcile {
		t.Fatal("readiness tick requested another box reconciliation")
	}
}
