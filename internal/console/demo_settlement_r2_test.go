package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/release"
)

func demoNextPublication(t *testing.T, s *Server, id string, previous demobuild.Job) (DemoRow, demobuild.Job) {
	t.Helper()
	d, err := s.store.demoByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	j, err := s.enqueueDemo(t.Context(), d, demoJobSource())
	if err != nil {
		t.Fatal(err)
	}
	return demoStartPublication(t, s, j, previous)
}

func demoStartPublication(t *testing.T, s *Server, j, previous demobuild.Job) (DemoRow, demobuild.Job) {
	t.Helper()
	old, err := s.readDemoJob(t.Context(), previous.ID)
	if err != nil {
		t.Fatal(err)
	}
	var out demobuild.Result
	if err := json.Unmarshal(old.Result, &out); err != nil {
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
	d, err := s.store.demoByID(t.Context(), j.DemoID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err != nil {
		t.Fatal(err)
	}
	return d, j
}

func demoAssertPlainFailure(t *testing.T, s *Server, j demobuild.Job) {
	t.Helper()
	status := demoSettlementStatus(t, s, j)
	if status["state"] != "failed" || status["url"] != nil || status["message"] != demoCopy["DEMO-BUILD-FAILED"] || status["version"] != nil {
		t.Errorf("not a plain failure: %v", status)
	}
	d, err := s.store.demoByID(t.Context(), j.DemoID)
	if err != nil || d.ActiveJobID != "" {
		t.Fatalf("slot held: %+v %v", d, err)
	}
	row, err := s.readDemoJob(t.Context(), j.ID)
	if err != nil || row.State != "failed" {
		t.Fatalf("job not failed: %+v %v", row, err)
	}
}

func TestDemoPublishSettlementNeverReady(t *testing.T) {
	s, d, j := demoSettlementFixture(t, false)
	demoAcceptReadiness(s, "not-ready")
	if err := s.finishDemoPublish(t.Context(), j, false); err != nil {
		t.Fatal(err)
	}
	_, next := demoNextPublication(t, s, d.ID, j)
	if err := s.finishDemoPublish(t.Context(), next, false); err != nil {
		t.Fatal(err)
	}
	demoAssertPlainFailure(t, s, next)
	ptr, err := release.Channel(t.Context(), s.cfg.Releases, s.cfg.ReleasePub, next.Account, next.App, "edge")
	if err != nil || ptr.Version != demoVersion(next) {
		t.Fatalf("rolled back to unready generation: %+v %v", ptr, err)
	}
	current, err := s.store.demoByID(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	third, err := s.enqueueDemo(t.Context(), current, demoJobSource())
	if err != nil || third.Generation != 3 {
		t.Fatalf("third update refused: %+v %v", third, err)
	}
}

func TestDemoPublishSettlementRestoreBound(t *testing.T) {
	s, _, j := demoSettlementFixture(t, true)
	demoAcceptReadiness(s, demoVersion(j))
	before := time.Now()
	if err := s.finishDemoPublish(t.Context(), j, false); err != nil {
		t.Fatal(err)
	}
	var until int64
	if err := s.store.db.QueryRow(`SELECT settlement_until FROM demo_jobs WHERE id=?`, j.ID).Scan(&until); err != nil {
		t.Fatal(err)
	}
	if until < before.Add(60*time.Second).UnixNano() || until > time.Now().Add(60*time.Second).UnixNano() {
		t.Fatalf("unbounded restore deadline: %d", until)
	}
	s = reopenDemoJobs(t, s)
	demoAcceptReadiness(s, demoVersion(j))
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	var after int64
	if err := s.store.db.QueryRow(`SELECT settlement_until FROM demo_jobs WHERE id=?`, j.ID).Scan(&after); err != nil || after != until {
		t.Fatalf("restart extended restore deadline: %d -> %d: %v", until, after, err)
	}
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET settlement_until=? WHERE id=?`, time.Now().Add(-time.Second).UnixNano(), j.ID); err != nil {
		t.Fatal(err)
	}
	s.demoTransport = demoReadyTransport(func(*http.Request) (*http.Response, error) { t.Fatal("probe after restore deadline"); return nil, nil })
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	demoAssertPlainFailure(t, s, j)
	current, err := s.store.demoByID(t.Context(), j.DemoID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.enqueueDemo(t.Context(), current, demoJobSource()); err != nil {
		t.Fatalf("next update refused: %v", err)
	}
}

func TestDemoPublishSettlementStatusTruth(t *testing.T) {
	s, _, j := demoSettlementFixture(t, true)
	for _, stage := range []string{"settling:starting", "rollback:v0.0.0-demo.1", "restoring:v0.0.0-demo.1"} {
		if _, err := s.store.db.Exec(`UPDATE demo_jobs SET publish_stage=? WHERE id=?`, stage, j.ID); err != nil {
			t.Fatal(err)
		}
		status := demoSettlementStatus(t, s, j)
		if status["state"] != "starting" || status["url"] != nil || status["version"] != nil || status["message"] != demoCopy["DEMO-BUILD-FINISHING"] {
			t.Errorf("misleading %s status: %v", stage, status)
		}
	}
	demoAcceptReadiness(s, "v0.0.0-demo.1")
	if err := s.finishDemoPublish(t.Context(), j, false); err != nil {
		t.Fatal(err)
	}
	status := demoSettlementStatus(t, s, j)
	if status["state"] != "failed" || status["version"] != nil || status["message"] != demoCopy["DEMO-ROLLED-BACK"] {
		t.Errorf("misleading restored status: %v", status)
	}
}

func TestDemoPublishSettlementErrorsIsolated(t *testing.T) {
	for _, fault := range []string{"probe", "channel"} {
		t.Run(fault, func(t *testing.T) {
			s, d, a := demoSettlementFixture(t, true)
			in := demoTestAdmission(t, s.cfg.Demo)
			in.AccountSqid = s.cfg.Demo.Account
			in.job = func(ctx context.Context, tx *sql.Tx, d DemoRow, life AppLife) error {
				_, err := s.insertDemoJob(ctx, tx, d, life, demoJobSource())
				return err
			}
			other, err := s.store.ReserveDemo(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			_, b := demoNextPublication(t, s, other.ID, a)
			// Give the other app a real published generation, then prepare its update.
			if err := s.finishDemoPublish(t.Context(), b, true); err != nil {
				t.Fatal(err)
			}
			_, b = demoNextPublication(t, s, other.ID, b)
			if b.ID < a.ID {
				a, b = b, a
			}
			demoAcceptReadiness(s, "not-ready")
			if fault == "probe" {
				if err := s.finishDemoPublish(t.Context(), a, false); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := s.store.db.Exec(`UPDATE demo_jobs SET publish_stage='settling:starting' WHERE id=?`, a.ID); err != nil {
					t.Fatal(err)
				}
				s.cfg.Releases = demoSettlementReadFault{Store: s.cfg.Releases, key: release.ChannelKey(a.Account, a.App, "edge")}
			}
			s.demoTransport = demoReadyTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == a.Host {
					return nil, errors.New("probe unavailable")
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"X-Carlos-Version": {demoVersion(b)}}, Body: http.NoBody, Request: r}, nil
			})
			var spool string
			if err := s.store.db.QueryRow(`SELECT spool_path FROM demo_jobs WHERE id=?`, b.ID).Scan(&spool); err != nil {
				t.Fatal(err)
			}
			if err := s.publishReadyDemos(t.Context()); err != nil {
				t.Errorf("job failure escaped pass: %v", err)
			}
			row, err := s.readDemoJob(t.Context(), b.ID)
			if err != nil || row.State != "published" {
				t.Errorf("healthy job blocked: %s %v (first app %s)", row.State, err, d.ID)
			}
			if _, err := os.Stat(spool); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("terminal spool not cleaned: %v", err)
			}
		})
	}
}

type demoSettlementReadFault struct {
	release.Store
	key string
}

func (s demoSettlementReadFault) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		return nil, "", errors.New("channel unreadable")
	}
	return s.Store.Get(ctx, key)
}

func TestDemoPublishSettlementChannelBound(t *testing.T) {
	for _, fault := range []string{"unreadable", "changed"} {
		t.Run(fault, func(t *testing.T) {
			s, _, j := demoSettlementFixture(t, true)
			if fault == "unreadable" {
				s.cfg.Releases = demoSettlementReadFault{Store: s.cfg.Releases, key: release.ChannelKey(j.Account, j.App, "edge")}
			} else {
				// An out-of-band rollback changed the channel before settlement.
				if err := release.RootSigner(s.cfg.Key).RollbackAuthorized(t.Context(), s.cfg.Releases, j.Account, j.App, "edge", nil); err != nil {
					t.Fatal(err)
				}
			}
			_ = s.finishDemoPublish(t.Context(), j, false)
			if _, err := s.store.db.Exec(`UPDATE demo_jobs SET settlement_until=? WHERE id=?`, time.Now().Add(-time.Second).UnixNano(), j.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.publishReadyDemos(t.Context()); err != nil {
				t.Fatal(err)
			}
			demoAssertPlainFailure(t, s, j)
		})
	}
}

func TestDemoPublishSettlementReleasesWriterBeforeProbe(t *testing.T) {
	s, _, j := demoSettlementFixture(t, true)
	f := &fakePolicyLeaser{}
	s.cfg.Bucket, s.cfg.PolicyLease = "demo-test", f.leaser
	t.Cleanup(func() { s.ReleasePolicyWriter(context.Background()) })
	probed := false
	s.demoTransport = demoReadyTransport(func(r *http.Request) (*http.Response, error) {
		probed = true
		s.policyStateMu.Lock()
		active := len(s.policyCur.attempts)
		s.policyStateMu.Unlock()
		if active != 0 {
			t.Errorf("policy attempt held across probe: %d", active)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"X-Carlos-Version": {"v0.0.0-demo.1"}}, Body: http.NoBody, Request: r}, nil
	})
	if err := s.finishDemoPublish(t.Context(), j, false); err != nil {
		t.Fatal(err)
	}
	if !probed {
		t.Fatal("restore was not probed")
	}
}

func TestDemoPublishSettlementLastReadyGeneration(t *testing.T) {
	s, d, second := demoSettlementFixture(t, true)
	demoAcceptReadiness(s, demoVersion(second))
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, third := demoNextPublication(t, s, d.ID, second)
	s = reopenDemoJobs(t, s)
	demoAcceptReadiness(s, demoVersion(second))
	if err := s.finishDemoPublish(t.Context(), third, false); err != nil {
		t.Fatal(err)
	}
	ptr, err := release.Channel(t.Context(), s.cfg.Releases, s.cfg.ReleasePub, third.Account, third.App, "edge")
	if err != nil || ptr.Version != demoVersion(second) {
		t.Fatalf("did not restore last ready generation: %+v %v", ptr, err)
	}
	status := demoSettlementStatus(t, s, third)
	if status["state"] != "failed" || status["version"] != nil || status["message"] != demoCopy["DEMO-ROLLED-BACK"] {
		t.Fatalf("restoration: %v", status)
	}
}

func TestDemoPublishSettlementProbeConsumesBound(t *testing.T) {
	s, _, j := demoSettlementFixture(t, true)
	demoAcceptReadiness(s, demoVersion(j))
	if err := s.finishDemoPublish(t.Context(), j, false); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(100 * time.Millisecond)
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET settlement_until=? WHERE id=?`, until.UnixNano(), j.ID); err != nil {
		t.Fatal(err)
	}
	probed := false
	s.demoTransport = demoReadyTransport(func(r *http.Request) (*http.Response, error) {
		probed = true
		deadline, ok := r.Context().Deadline()
		if !ok || deadline.After(until) {
			t.Errorf("probe not bounded by restore deadline: %v", deadline)
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	if err := s.publishReadyDemos(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !probed {
		t.Fatal("probe did not run")
	}
	demoAssertPlainFailure(t, s, j)
}
