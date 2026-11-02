//go:build linux

package host

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

func TestStatelessRunAndInteractive(t *testing.T) {
	t.Run("run", func(t *testing.T) {
		store := release.NewDirStore(t.TempDir())
		rec, req := pickedRun(t, store, 60)
		handle := &fakeHandle{polls: make(chan instancectl.CmdStatus, 1)}
		handle.polls <- instancectl.CmdStatus{State: instancectl.CmdDone, InvocationID: "inv1", Code: "exited", Status: "0", Result: "success"}
		launcher := &fakeLauncher{handle: handle}
		w := execWorker(t, store, launcher, "boot-1")
		w.routes = func(host string) (*registry.Route, error) {
			rt, _ := runOwnedRoute(runHost)(host)
			if rt != nil {
				rt.Stateless = true
				rt.Hibernate = false
			}
			return rt, nil
		}
		rt, ok := w.owned(rec)
		if !ok {
			t.Fatal("stateless run was not owned")
		}
		run := newRunHandle()
		w.active[req.ID] = run
		w.execute(context.Background(), rec, req, rt, run)
		result, err := runs.ReadResult(context.Background(), store, rec.Account, rec.App, req.ID)
		if err != nil || result.Exit != 0 || launcher.started() != 1 || !handle.released || handle.stops == 0 {
			t.Fatalf("run result=%+v err=%v starts=%d", result, err, launcher.started())
		}
		rec.Account = "other"
		if _, ok := w.owned(rec); ok {
			t.Fatal("stateless bypassed account ownership")
		}
	})
	t.Run("session", func(t *testing.T) {
		wd := newIxWorld(t)
		rt := ixRoute(ixHost)
		rt.Stateless = true
		rt.Hibernate = false
		wd.w.routes = ixRoutes(rt)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		defer wd.w.shutdown(ctx)
		_, foreign, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		forged := ixRecord(ixID(t), time.Now().Add(time.Minute))
		wd.grant(forged, foreign, nil)
		wd.w.note(forged)
		wd.w.pass(context.Background())
		wd.wait()
		if len(wd.launch.calls()) != 0 || wd.dialed.Load() != 0 {
			t.Fatal("stateless bypassed signed grant")
		}
		wd.session()
		wd.door.wantStatus(t, interactive.StateStarting)
		wd.door.wantStatus(t, interactive.StateStarted)
		if len(wd.launch.calls()) != 1 {
			t.Fatal("session did not execute once")
		}
		wd.w.shutdown(ctx)
		end := wd.door.wantEnd(t)
		if end.Reason != interactive.EndInterrupted || end.Detail != activator.StopShutdown {
			t.Fatalf("end=%+v", end)
		}
		if stops, releases := wd.launch.handle.stopped(); len(stops) == 0 || releases != 1 {
			t.Fatalf("stops=%d releases=%d", len(stops), releases)
		}
		if _, ok := wd.w.owned(provision.Record{Host: ixHost, Account: "other", App: "shop"}); ok {
			t.Fatal("stateless bypassed session ownership")
		}
	})
}
