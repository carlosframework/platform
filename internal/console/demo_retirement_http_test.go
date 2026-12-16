package console

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/interactive"
	"golang.org/x/net/websocket"
)

func TestDemoOfflineRetirementHTTP(t *testing.T) {
	for _, mode := range []string{"ready", "admission-off", "builder-not-ready", "moved-fault"} {
		t.Run(mode, func(t *testing.T) {
			s, d, _, _ := demoPublishFixture(t)
			life, _ := s.store.AppLife(d.AccountID, d.App)
			if err := s.expireDemoLocked(t.Context(), testSigninHold(s), d, time.Unix(life.ExpiresAt, 0)); err != nil {
				t.Fatal(err)
			}
			in := demoTestAdmission(t, s.cfg.Demo)
			in.AccountSqid = d.AccountSqid
			src := demoJobSource()
			in.job = func(ctx context.Context, tx *sql.Tx, d DemoRow, life AppLife) error {
				_, err := s.insertDemoJob(ctx, tx, d, life, src)
				return err
			}
			other, err := s.store.ReserveDemo(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			queued, err := s.enqueueDemo(t.Context(), other, src)
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := s.demoRetirement(t.Context(), d.ID)
			if err != nil {
				t.Fatal(err)
			}
			ready := s.demoJobs.peers["box"].ready
			if mode == "admission-off" {
				s.cfg.Demo.Enabled = false
			}
			if mode == "builder-not-ready" {
				ready = demobuild.WorkerReady{}
			}
			if mode == "moved-fault" {
				ready.MovedCapability = democlaim.MovedCapability
				if _, err := s.store.db.Exec(`ALTER TABLE demo_moved_notices RENAME TO unavailable_notices`); err != nil {
					t.Fatal(err)
				}
			}
			server := httptest.NewServer(s.mux)
			defer server.Close()
			defer s.closeDemoPeers()
			connect := func() *websocket.Conn {
				h := http.Header{"Authorization": {"Bearer worker-token"}, "Carlos-Tunnel-Name": {"demo/box"}}
				target, _ := interactive.WebSocketURL(server.URL + demoBuildStreamPath)
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				ws, err := interactive.DialFrame(ctx, target, server.URL, h, demobuild.MaxJobWire*2)
				if err != nil {
					t.Fatal(err)
				}
				if err := websocket.JSON.Send(ws, ready); err != nil {
					ws.Close()
					t.Fatal(err)
				}
				ws.SetReadDeadline(time.Now().Add(2 * time.Second))
				var msg demobuild.StreamMessage
				if err := websocket.JSON.Receive(ws, &msg); err != nil {
					ws.Close()
					t.Fatal(err)
				}
				if msg.Serving != nil {
					for _, entry := range msg.Serving.Demos {
						if entry.Identity.ID == d.ID {
							t.Fatal("retiring demo retained serving authority")
						}
					}
					if err := websocket.JSON.Receive(ws, &msg); err != nil {
						t.Fatal(err)
					}
				}
				if !bytes.Equal(msg.Retirement, receipt.Wire) || len(msg.Job) > 0 {
					ws.Close()
					t.Fatalf("first replay was not retirement: %+v", msg)
				}
				var after demobuild.StreamMessage
				if err := websocket.JSON.Receive(ws, &after); err != nil {
					ws.Close()
					t.Fatal(err)
				}
				if len(after.Retirement) > 0 || len(after.Job) > 0 {
					ws.Close()
					t.Fatal("expected hint after retirement")
				}
				if mode == "ready" || mode == "moved-fault" {
					if err := websocket.JSON.Receive(ws, &after); err != nil {
						ws.Close()
						t.Fatal(err)
					}
					job, err := demobuild.VerifyJob(s.cfg.ReleasePub, after.Job, time.Now())
					if err != nil || job.ID != queued.ID {
						ws.Close()
						t.Fatalf("queued job did not follow retirement: %v", err)
					}
				}
				if mode != "ready" && mode != "moved-fault" {
					ws.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
					var extra demobuild.StreamMessage
					if err := websocket.JSON.Receive(ws, &extra); err == nil {
						ws.Close()
						t.Fatalf("disabled worker received work: %+v", extra)
					}
				}
				return ws
			}
			first := connect()
			first.Close()
			second := connect()
			defer second.Close()
			if mode == "ready" || mode == "moved-fault" {
				// The existing ten-second heartbeat must keep jobs flowing without
				// replaying a delivered retirement. Connect and wake still replay it.
				second.SetReadDeadline(time.Now().Add(12 * time.Second))
				var tick demobuild.StreamMessage
				if err := websocket.JSON.Receive(second, &tick); err != nil {
					t.Fatal(err)
				}
				if len(tick.Retirement) > 0 || len(tick.Job) > 0 {
					t.Fatal("ticker replayed retirement before queued jobs")
				}
			}
			ack := func(body []byte, token, name, suffix string, want int) {
				req := httptest.NewRequest("POST", "/api/box/demo-retirements/ack"+suffix, bytes.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Carlos-Tunnel-Name", name)
				out := httptest.NewRecorder()
				s.mux.ServeHTTP(out, req)
				if out.Code != want {
					t.Fatalf("ack %s: %d %s", suffix, out.Code, out.Body.String())
				}
			}
			ack(receipt.Wire, "wrong", "demo/box", "", 404)
			ack(receipt.Wire, "worker-token", "demo/other", "", 404)
			ack([]byte("bad"), "worker-token", "demo/box", "", 404)
			ack(bytes.Repeat([]byte("x"), demobuild.MaxJobWire+1), "worker-token", "demo/box", "", 404)
			ack(receipt.Wire, "worker-token", "demo/box", "", 204)
			pending, err := s.pendingDemoRetirements(t.Context(), "demo/box")
			if err != nil || len(pending) != 1 {
				t.Fatalf("first ack lost replay: %d %v", len(pending), err)
			}
			row, _ := s.store.demoByID(t.Context(), d.ID)
			if row.PurgedAt != 0 {
				t.Fatal("released before final acknowledgment")
			}
			// A trigger counts actual acknowledgment writes, exposing duplicate updates.
			if _, err := s.store.db.Exec(`CREATE TABLE ack_writes(n INTEGER); CREATE TRIGGER count_ack AFTER UPDATE OF acknowledged ON demo_retirements BEGIN INSERT INTO ack_writes VALUES(1); END;`); err != nil {
				t.Fatal(err)
			}
			ack(receipt.Wire, "worker-token", "demo/box", "?complete=1", 204)
			var n int
			if err := s.store.db.QueryRow(`SELECT count(*) FROM ack_writes`).Scan(&n); err != nil || n != 1 {
				t.Fatalf("complete wrote ack %d times: %v", n, err)
			}
			pending, err = s.pendingDemoRetirements(t.Context(), "demo/box")
			if err != nil || len(pending) != 0 {
				t.Fatalf("final ack retained replay: %d %v", len(pending), err)
			}
		})
	}
}

func TestDemoRetirementAuditAndWaiting(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	life, _ := s.store.AppLife(d.AccountID, d.App)
	now := time.Unix(life.ExpiresAt, 0)
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	if err := s.expireDemoLocked(t.Context(), testSigninHold(s), d, now); err != nil {
		t.Fatal(err)
	}
	if err := s.expireDemoLocked(t.Context(), testSigninHold(s), d, now.Add(59*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "waiting for its box") {
		t.Fatal("waiting log before bound")
	}
	for _, offset := range []time.Duration{time.Hour, time.Hour + time.Minute, 2 * time.Hour} {
		if err := s.expireDemoLocked(t.Context(), testSigninHold(s), d, now.Add(offset)); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Count(logs.String(), "waiting for its box") != 2 {
		t.Fatalf("waiting log not hourly: %s", logs.String())
	}
	for _, value := range []string{d.ID, d.Host, d.AssignedBox, "DEMO-EXPIRED"} {
		if !strings.Contains(logs.String(), value) {
			t.Fatalf("waiting log missing %s", value)
		}
	}
	receipt, err := s.demoRetirement(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.completeDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, receipt.Wire); err != nil {
		t.Fatal(err)
	}
	if err := s.expireDemoLocked(t.Context(), testSigninHold(s), d, now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.expireDemoLocked(t.Context(), testSigninHold(s), d, now.Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	events, err := s.store.Events(d.AccountID, d.App, 20)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, e := range events {
		counts[e.Action]++
	}
	if counts["demo-retire"] != 1 || counts["demo-purge"] != 1 {
		t.Fatalf("audit=%+v", counts)
	}
	for key, want := range map[string]string{
		"DEMO-EXPIRED-CLEANUP": "cleanup failed. its place stays reserved until cleanup succeeds",
		"DEMO-EXPIRED-WAITING": "cleanup is waiting for its box. if the box is offline, cleanup resumes when it reconnects. its place stays reserved",
		"DEMO-EXPIRED-PURGED":  "The expired demo has been permanently removed.",
		"DEMO-EXPIRED":         "This demo has expired and will be removed permanently.",
	} {
		if got := demoCopy[key]; got != want {
			t.Errorf("approved copy %s = %q, want %q", key, got, want)
		}
	}
}

func TestDemoRetirementFailureLog(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	life, _ := s.store.AppLife(d.AccountID, d.App)
	s.cfg.Releases = &demoExpiryFault{Store: s.cfg.Releases, reads: true}
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	s.expireDemos(t.Context(), time.Unix(life.ExpiresAt, 0), true)
	for _, value := range []string{"DEMO-EXPIRED", demoCopy["DEMO-EXPIRED-CLEANUP"], d.ID, d.Host, d.AssignedBox} {
		if !strings.Contains(logs.String(), value) {
			t.Fatalf("missing %q: %s", value, logs.String())
		}
	}
}
