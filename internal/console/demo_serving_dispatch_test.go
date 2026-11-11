package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/interactive"
	"golang.org/x/net/websocket"
)

// An operator turning demo serving off while the worker stream is
// dispatching a queued job must not close the stream: the box gets "off"
// on the same connection. The skipped job ends exactly as a job queued
// while serving was already off: still queued and undispatched, failed at
// its deadline with its slot released, and its requester told it failed
// (#897: TestDemoServingStreamConsole saw EOF instead of "off").
func TestDemoServingOffDuringDispatchKeepsTheStream(t *testing.T) {
	type outcome struct {
		queued, failed string // the job's state before and after its deadline
		outbox         int    // dispatch rows for the job, before its deadline
		active         string // the demo's active job after its deadline
		status         string // the requester's status answer, job ID removed
	}
	run := func(t *testing.T, offDuringDispatch bool) outcome {
		s, _ := demoJobServer(t)
		d, j := reserveDemoJob(t, s)
		var once sync.Once
		hooked := make(chan struct{})
		if offDuringDispatch {
			hook := func(id string) {
				if id != j.ID {
					return
				}
				once.Do(func() {
					if err := s.setDemoServing(context.Background(), false, "operator@example.com", time.Now()); err != nil {
						t.Error(err)
					}
					close(hooked)
				})
			}
			demoBeforeDispatch.Store(&hook)
			t.Cleanup(func() { demoBeforeDispatch.Store(nil) })
		} else if err := s.setDemoServing(t.Context(), false, "operator@example.com", time.Now()); err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(s.mux)
		defer ts.Close()
		wsURL, _ := interactive.WebSocketURL(ts.URL + "/api/box/demo-builds")
		ws, err := interactive.DialFrame(t.Context(), wsURL, ts.URL, http.Header{"Authorization": {"Bearer worker-token"}, "Carlos-Tunnel-Name": {"demo/box"}}, demobuild.MaxJobWire*2)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		ready := s.demoJobs.peers["box"].ready
		ready.ServingProbe = 100
		if err = websocket.JSON.Send(ws, ready); err != nil {
			t.Fatal(err)
		}
		ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		for {
			var msg demobuild.StreamMessage
			if err := websocket.JSON.Receive(ws, &msg); err != nil {
				t.Fatalf("the stream ended before serving off arrived: %v", err)
			}
			if msg.Job != nil {
				t.Fatal("a job was dispatched with serving off")
			}
			if msg.Serving != nil && !msg.Serving.Enabled {
				break
			}
		}
		if offDuringDispatch {
			select {
			case <-hooked:
			default:
				t.Fatal("serving was never turned off inside the dispatch window")
			}
		}
		var o outcome
		if err = s.store.db.QueryRow(`SELECT state FROM demo_jobs WHERE id=?`, j.ID).Scan(&o.queued); err != nil {
			t.Fatal(err)
		}
		if err = s.store.db.QueryRow(`SELECT COUNT(*) FROM demo_job_outbox WHERE job_id=?`, j.ID).Scan(&o.outbox); err != nil {
			t.Fatal(err)
		}
		if _, err = s.store.db.Exec(`UPDATE demo_jobs SET deadline=1 WHERE id=?`, j.ID); err != nil {
			t.Fatal(err)
		}
		if err = s.reconcileDemoJobState(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		if err = s.store.db.QueryRow(`SELECT state FROM demo_jobs WHERE id=?`, j.ID).Scan(&o.failed); err != nil {
			t.Fatal(err)
		}
		current, err := s.store.demoByID(t.Context(), d.ID)
		if err != nil {
			t.Fatal(err)
		}
		o.active = current.ActiveJobID
		r := httptest.NewRequest("GET", "/api/demo/jobs/"+j.ID, nil)
		r.RemoteAddr = "192.0.2.1:1000"
		r.SetPathValue("jobID", j.ID)
		w := httptest.NewRecorder()
		s.handleDemoStatus(w, r)
		o.status = strings.ReplaceAll(w.Body.String(), j.ID, "<job>")
		return o
	}
	skipped := run(t, true)
	control := run(t, false)
	if skipped != control {
		t.Fatalf("a job skipped when serving went off mid-dispatch ended as %+v, one queued with serving off as %+v", skipped, control)
	}
	if control.queued != "queued" || control.outbox != 0 || control.failed != "failed" || control.active != "" || !strings.Contains(control.status, `"state":"failed"`) {
		t.Fatalf("a job queued with serving off ended as %+v", control)
	}
}
