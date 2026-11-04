package console

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/carlosframework/platform/internal/demobuild"
)

func TestDemoSupersededJobStatus(t *testing.T) {
	for _, original := range []string{"published", "failed"} {
		t.Run(original, func(t *testing.T) {
			s, d, j, _ := demoPublishFixture(t)
			if original == "published" {
				demoAcceptReadiness(s, demoVersion(j))
				if err := s.publishReadyDemos(t.Context()); err != nil {
					t.Fatal(err)
				}
				if got := demoSettlementStatus(t, s, j); got["state"] != "live" {
					t.Fatalf("before update: %v", got)
				}
			} else {
				if _, err := s.store.db.Exec(`UPDATE demo_jobs SET state='failed',publish_stage='rolled-back' WHERE id=?`, j.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := s.store.db.Exec(`UPDATE demo_apps SET active_job_id='' WHERE demo_id=?`, d.ID); err != nil {
					t.Fatal(err)
				}
			}
			current, err := s.store.demoByID(t.Context(), d.ID)
			if err != nil {
				t.Fatal(err)
			}
			next, err := s.enqueueDemo(t.Context(), current, demoJobSource())
			if err != nil {
				t.Fatal(err)
			}
			for _, nextState := range []string{"queued", "published", "failed"} {
				if _, err := s.store.db.Exec(`UPDATE demo_jobs SET state=? WHERE id=?`, nextState, next.ID); err != nil {
					t.Fatal(err)
				}
				got := demoSettlementStatus(t, s, j)
				if got["state"] != "superseded" || got["message"] != "A newer update replaced this job. Follow the newer update's status URL." || got["url"] != nil {
					t.Fatalf("previous %s, next %s: %v", original, nextState, got)
				}
			}
			// A new lifetime or expired app must never be described as supersession.
			if _, err := s.store.db.Exec(`UPDATE apps SET lifetime='replacement' WHERE demo_id=?`, d.ID); err != nil {
				t.Fatal(err)
			}
			if got := demoSettlementStatus(t, s, j); got["state"] != "failed" {
				t.Fatalf("replaced lifetime: %v", got)
			}
			if _, err := s.store.db.Exec(`UPDATE apps SET lifetime=? WHERE demo_id=?`, j.Lifetime, d.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.db.Exec(`UPDATE apps SET expires_at=1 WHERE demo_id=?`, d.ID); err != nil {
				t.Fatal(err)
			}
			if got := demoSettlementStatus(t, s, j); got["state"] == "superseded" {
				t.Fatalf("expired: %v", got)
			}
		})
	}
}

func TestDemoWorkerReconnectRefusal(t *testing.T) {
	for _, update := range []bool{false, true} {
		t.Run(map[bool]string{false: "create", true: "update"}[update], func(t *testing.T) {
			s, _ := demoJobServer(t)
			source := demoHTTPSource(t)
			publish := func(token string) *demoRecorder {
				r := httptest.NewRequest("POST", "/api/demo/apps", bytes.NewReader(source))
				r.RemoteAddr = "192.0.2.1:1"
				r.Header.Set("Content-Type", "application/gzip")
				if token != "" {
					r.Header.Set("Authorization", "Bearer "+token)
				}
				w := newDemoRecorder()
				s.mux.ServeHTTP(w, r)
				return w
			}
			token := ""
			if update {
				w := publish("")
				if w.Code != 202 {
					t.Fatalf("create: %d %s", w.Code, w.Body.String())
				}
				var got struct{ ClaimToken, JobID string }
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				token = got.ClaimToken
				if token == "" || !demobuild.ValidJobID(got.JobID) {
					t.Fatal("missing create credential/job")
				}
				if _, err := s.store.db.Exec(`UPDATE demo_jobs SET state='published' WHERE id=?`, got.JobID); err != nil {
					t.Fatal(err)
				}
				if _, err := s.store.db.Exec(`UPDATE demo_apps SET active_job_id=''`); err != nil {
					t.Fatal(err)
				}
			}
			snapshot := func() [3]int {
				var out [3]int
				if err := s.store.db.QueryRow(`SELECT (SELECT count(*) FROM demo_admissions), (SELECT coalesce(sum(update_attempts),0) FROM demo_apps), (SELECT count(*) FROM demo_jobs)`).Scan(&out[0], &out[1], &out[2]); err != nil {
					t.Fatal(err)
				}
				return out
			}
			before := snapshot()
			peers := s.demoJobs.peers
			s.demoJobs.peers = nil
			for range 2 {
				w := publish(token)
				if w.Code != 503 || w.Header().Get("Retry-After") != "15" || w.Header().Get("Cache-Control") != "no-store" {
					t.Errorf("refusal: %d %v %s", w.Code, w.Header(), w.Body.String())
				}
				var got map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if got["error"] != "Demo builds are unavailable right now. Try again shortly." {
					t.Errorf("message: %v", got)
				}
				if after := snapshot(); after != before {
					t.Fatalf("refusal charged budget or made job: %v -> %v", before, after)
				}
			}
			s.demoJobs.peers = peers
			if w := publish(token); w.Code != 202 {
				t.Fatalf("reconnected: %d %s", w.Code, w.Body.String())
			}
		})
	}
}
