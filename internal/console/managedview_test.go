package console

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

func seedShowFleet(t *testing.T, fx *consoleFixture) {
	t.Helper()
	reg := openTestReg(t, fx)
	defer reg.Close()
	if err := reg.UpsertFleet(registry.Fleet{Name: "production", Account: fx.sqid, Bucket: "private-bucket"}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []registry.FleetBox{{Fleet: "production", Label: "box-1", Status: "active", TokenHash: strings.Repeat("a", 64)}, {Fleet: "production", Label: "box-2", Status: "detached", TokenHash: strings.Repeat("a", 64)}} {
		if err := reg.AddFleetBox(b); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFleetShowBYO(t *testing.T) {
	fx, token := fleetFixture(t, "show-byo")
	seedShowFleet(t, fx)
	writeFleetHeartbeat(t, fx, "production", status.Box{Label: "box-1", GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{Release: "v1.2.3"}})
	code, _, body := rawReq(t, http.MethodGet, fleetsURL(fx, fx.sqid)+"/production", token, "")
	if code != 200 {
		t.Fatalf("show = %d %s", code, body)
	}
	for _, secret := range []string{"token_hash", "secret-hash", "private-bucket", "operation"} {
		if strings.Contains(body, secret) {
			t.Fatalf("leaked %q: %s", secret, body)
		}
	}
	var out fleetShowReply
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out.Managed || out.Name != "production" || len(out.Boxes) != 2 {
		t.Fatalf("show: %+v", out)
	}
	if out.Boxes[0].Label != "box-1" || out.Boxes[0].State != "active" || out.Boxes[0].Version != "v1.2.3" || out.Boxes[1].State != "detached" {
		t.Fatalf("boxes: %+v", out.Boxes)
	}
	for _, b := range out.Boxes {
		if b.Checks == nil || len(b.Checks) != 0 {
			t.Fatalf("invented checks: %+v", b)
		}
	}
}

func TestFleetShowMembership(t *testing.T) {
	fx, owner := fleetFixture(t, "show-owner")
	seedShowFleet(t, fx)
	if err := fx.st.AddMember(OpsAccountID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member := cliToken(t, fx, "member@example.com", "show-member")
	for _, token := range []string{owner, member} {
		code, _, body := rawReq(t, http.MethodGet, fleetsURL(fx, fx.sqid)+"/production", token, "")
		if code != 200 {
			t.Fatalf("member show = %d %s", code, body)
		}
	}
	if err := fx.st.CreateAccount(42, "cdef", "other", "other@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	other := cliToken(t, fx, "other@example.com", "show-other")
	want := canonicalNotFound(t)
	for _, path := range []string{fx.sqid + "/production", "cdef/production", "cdef/absent"} {
		code, h, body := rawReq(t, http.MethodGet, fleetsURL(fx, path), other, "")
		assertNotFound(t, path, want, code, h, body)
	}
}
