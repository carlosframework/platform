package console

// Rootfs apps Plan 6 Task 7a (PF-2): the run door admits a rootfs
// instance, which never hibernates (the platform runs its process always),
// on a platform box, and (Task 16, ruling R7) on a customer fleet, whose
// box carries the run over the console's run door.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// putAcctShopRecord writes an instance record of fx's shop app in its
// account, with the fields a hibernating exec instance has, overridden by
// whatever rec sets.
func putAcctShopRecord(t *testing.T, fx *interactiveFx, rec provision.Record) {
	t.Helper()
	rec.App, rec.Account = "shop", fx.acct
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	if rec.Hibernate == nil {
		yes := true
		rec.Hibernate = &yes
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), provision.RecordKey(rec.Account, rec.App, rec.Host), body, ""); err != nil {
		t.Fatal(err)
	}
}

func (fx *interactiveFx) runsURL(host string) string {
	return fx.ts.URL + "/api/cli/apps/" + fx.acct + "/shop/instances/" + host + "/runs"
}

func TestRunDoorAdmitsRootfsResident(t *testing.T) {
	fx := newInteractiveFx(t, 7, "run-rootfs")
	no := false
	putAcctShopRecord(t, fx, provision.Record{Host: "rootfs.example.com", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "uk"})
	if status, body := postRun(t, fx.runsURL("rootfs.example.com"), fx.alice, okMeta(), nil); status != http.StatusAccepted {
		t.Fatalf("a rootfs instance on a platform box: %d %s, want 202", status, body)
	}
	// An always-on binary instance is still refused, with today's sentence.
	putAcctShopRecord(t, fx, provision.Record{Host: "awake.example.com", Hibernate: &no, Region: "uk"})
	status, body := postRun(t, fx.runsURL("awake.example.com"), fx.alice, okMeta(), nil)
	if status != http.StatusConflict || errorOf(t, body) != "awake.example.com does not sleep, so the platform does not run its process" {
		t.Errorf("an always-on binary instance: %d %s, want today's refusal", status, body)
	}
}

func TestRunDoorAdmitsARootfsFleetInstance(t *testing.T) {
	fx := newInteractiveFx(t, 7, "run-rootfs-fleet")
	no := false
	putAcctShopRecord(t, fx, provision.Record{Host: "fleet.example.com", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "fleet/home"})
	status, body := postRun(t, fx.runsURL("fleet.example.com"), fx.alice, okMeta(), nil)
	if status != http.StatusAccepted || strings.Contains(body, "runs on your fleet") || strings.Contains(body, "does not sleep") {
		t.Fatalf("a rootfs instance on a fleet: %d %s, want 202", status, body)
	}
}
