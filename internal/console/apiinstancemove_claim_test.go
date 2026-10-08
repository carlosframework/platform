package console

import (
	"context"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// With the host claim and the Phase 1 switch both on, every move mutation
// is refused before any write: the Phase 1 request door would otherwise
// CAS the claim to moving with no app admission (claim Plan 5 Task 7).
func TestMoveDoorPhase1RefusedUnderHostClaim(t *testing.T) {
	fx, token := operatorInstanceFixture(t, "code-inst-move-claim")
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	u := instancesURL(fx, "bab", "titogo")
	if code, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"acme.go.tito.io","region":"ie"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	armMoveFleet(t, fx, ieBox("ie-box"), ukBox("uk-box"))
	claimFor(t, fx, "acme.go.tito.io", "ie-box", "ie")
	fx.srv.cfg.HostClaim = true
	moveURL := u + "/acme.go.tito.io/move"
	claim := claimBytes(t, fx, "acme.go.tito.io")
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, moveURL, `{"region":"uk"}`},
		{http.MethodPost, moveURL + "/cut", ""},
		{http.MethodDelete, moveURL, ""},
	} {
		code, _, out := rawReq(t, c.method, c.path, token, c.body)
		if code != http.StatusConflict || errorText(out) != claimMoveUnsupportedMsg {
			t.Fatalf("%s %s under the host claim = %d %s", c.method, c.path, code, out)
		}
	}
	if claimBytes(t, fx, "acme.go.tito.io") != claim {
		t.Fatal("a refused move door wrote the claim")
	}
	rec, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Move != nil {
		t.Fatalf("a refused move door journaled a move: %+v", rec.Move)
	}
}
