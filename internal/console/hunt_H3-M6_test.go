package console

import (
	"net/http"
	"testing"
	"time"
)

// hunt H3-M6 (Opus verifier). titogo once ran acme.go.tito.io homed in ie
// and its record was deleted; its replica stays at instances/acme.go.tito.io
// in ie's data bucket. A second app, shopapp, whose instance domain is the
// same go.tito.io (an operator-set domain; the member enable door pins every
// app of an account to <sqid>.<AppsDomain>, which is just as shared within
// the account), creates acme.go.tito.io homed in ie through a console whose
// own region is uk. leftoverCheckApplies (createleftovers.go:43) skips every
// record outside the console's region, so the create is not checked, and the
// box's restorePlain (activator/backend_exec.go:829) restores from the
// host-only prefix with no owner check. SECURE: refused (409).
func TestHunt_H3_M6_CrossAppCreateOnALeftoverHostOutOfRegion(t *testing.T) {
	fx := leftoverFixture(t, "code-hunt-m6")
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shopapp", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	m := titoManifest()
	m.App, m.Pool = "shopapp", ""
	enableInstances(t, fx.consoleFixture, "shopapp", m)
	fx.leaveReplica(t, "acme.go.tito.io") // titogo's, from the deleted record

	fx.srv.cfg.Region = "uk"
	status, _, out := rawReq(t, http.MethodPost, instancesURL(fx.consoleFixture, "bab", "shopapp"), fx.token,
		`{"host":"acme.go.tito.io","region":"ie"}`)
	if status != http.StatusConflict {
		t.Fatalf("H3-M6: shopapp's create on titogo's leftover host = %d %s (replica clients opened: %d); want 409",
			status, out, fx.opens.Load())
	}
}
