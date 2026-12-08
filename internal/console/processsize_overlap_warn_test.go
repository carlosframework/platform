package console

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/status"
)

// pzOverlapWorld is the process-size door's world (one 32 GiB box, a rootfs
// record of shop on it, sidekiq declared) with shop at copies, and web's
// default size webSize.
func pzOverlapWorld(t *testing.T, code string, copies int, webSize string) (*consoleFixture, string) {
	t.Helper()
	fx, token := pzReadyWorld(t, code)
	if _, err := appconfig.SetCopies(context.Background(), fx.rel, fx.sqid, "shop", copies); err != nil {
		t.Fatal(err)
	}
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: webSize})
	przPass(fx)
	return fx, token
}

// The process-size door's 200 carries #892's PS-2-C18 report, as every
// policy PUT does (plan 2026-12-08-892-overlap-size-refusal.md): an app
// whose web size already cannot overlap-deploy is reported on a set
// (beside the door's own PZ-17), on the idempotent retry and on a clear,
// none of which changes web's size.
func TestProcessSizeDoorCarriesTheOverlapWarning(t *testing.T) {
	fx, token := pzOverlapWorld(t, "code-pz-ov-warn", 2, "16g")
	// A committed figure in the heartbeat, so the set's own PZ-17 is
	// there to be kept.
	committed := int64(16384)
	pzBeat(t, fx, "pi", "pi-1", 32768, func(m *status.BoxMetrics) { m.SizeCommittedMiB = &committed })
	c18 := fmt.Sprintf(ovC18, pzHost, 2, "16g", "pi-1", "12g")

	set := pzDoorOK(t, fx, token, "sidekiq", "4g").Warnings
	if len(set) != 2 || !strings.HasPrefix(set[0], "warning: during a deploy, web twice") || set[1] != c18 {
		t.Fatalf("set warnings = %q, want the door's PZ-17 then %q", set, c18)
	}
	if got := pzDoorOK(t, fx, token, "sidekiq", "4g").Warnings; !reflect.DeepEqual(got, []string{c18}) {
		t.Fatalf("idempotent retry warnings = %q, want %q", got, []string{c18})
	}
	if got := pzDoorOK(t, fx, token, "sidekiq", "").Warnings; !reflect.DeepEqual(got, []string{c18}) {
		t.Fatalf("clear warnings = %q, want %q", got, []string{c18})
	}
}

// An app whose web size can overlap-deploy gets no overlap warning from the
// door: a small set, its retry and a clear answer none at all.
func TestProcessSizeDoorNoOverlapWarning(t *testing.T) {
	fx, token := pzOverlapWorld(t, "code-pz-ov-none", 2, "4g")
	for _, step := range []struct{ what, size string }{{"set", "4g"}, {"idempotent retry", "4g"}, {"clear", ""}} {
		if got := pzDoorOK(t, fx, token, "sidekiq", step.size).Warnings; len(got) != 0 {
			t.Fatalf("%s warnings = %q, want none", step.what, got)
		}
	}
}

// The door reads its overlap warnings only once it holds no lock: the
// app lock, the app's name lock and the fleet lock (replicaFloorMu) are
// all free while the warning read is stalled, as for the policy PUT
// (TestOverlapPutWarningsReleaseFloorLock).
func TestProcessSizeDoorOverlapWarningsHoldNoLock(t *testing.T) {
	fx, token := pzOverlapWorld(t, "code-pz-ov-locks", 2, "16g")
	acct, err := fx.srv.store.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %s: %v", fx.sqid, err)
	}
	probed := false
	fx.srv.cfg.Releases = warnCopiesStall{Store: fx.srv.cfg.Releases, probe: func() {
		if probed {
			return
		}
		probed = true
		got := make(chan struct{})
		go func() {
			fx.srv.lockApp(fx.sqid, "shop")()
			fx.srv.store.lockAppNames(appNameKey{acct.ID, "shop"})()
			fx.srv.lockReplicaFloor()()
			close(got)
		}()
		select {
		case <-got:
		case <-time.After(2 * time.Second):
			t.Error("a lock the door takes was still held during its warning read")
		}
	}}
	if code, out := pzDoor(t, fx, token, "sidekiq", "4g"); code != http.StatusOK {
		t.Fatalf("set = %d %s", code, out)
	}
	if !probed {
		t.Fatal("the door read no overlap warnings")
	}
}
