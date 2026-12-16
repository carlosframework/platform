package console

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/registry"
)

// Whole-branch review round 2 (#852, ruling R22).

// TestSigninSetRefusesAnUnreadRotationKey (P1 #1): a rotation key that
// exists but cannot be read may be the key the edge signs with, so
// activation refuses, where ordinary forwarding treats it as no rotation.
// Nothing commits.
func TestSigninSetRefusesAnUnreadRotationKey(t *testing.T) {
	fx := newSigninSetFx(t)
	defer fx.put(t, edgeproof.NextMeshKeyObject, strings.Repeat("ab", 16))()
	store := &signinFaultStore{Store: fx.srv.cfg.Releases}
	old := fx.srv.cfg.Releases
	fx.srv.cfg.Releases = store
	defer func() { fx.srv.cfg.Releases = old }()
	store.get(func(k string) error {
		if k == edgeproof.NextMeshKeyObject {
			return errors.New("timed out")
		}
		return nil
	})
	code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	if code != 503 || a.Error != signinNoKeysMsg {
		t.Fatalf("set with an unread rotation key = %d %q, want 503 %q", code, a.Error, signinNoKeysMsg)
	}
	if row := fx.gateRow(t, fx.app); row != nil {
		t.Fatalf("a refused set committed %v", row)
	}
	// Forwarding's tolerant read is unchanged: the bad .next is no rotation.
	cur, next, err := edgeproof.LoadKeys(context.Background(), store)
	if err != nil || len(cur) == 0 || next != nil {
		t.Fatalf("LoadKeys = %d, %v, %v; want the current key and no rotation", len(cur), next, err)
	}
}

// TestSigninStaleLocalRowKeepsTheRecordHost (P2 #2): the console box's own
// registry row has not converged yet and carries no sign-in gate, but the
// record it already read does: the page shows the record host, never the
// alias the edge answers with 401.
func TestSigninStaleLocalRowKeepsTheRecordHost(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.on(t)
	if rec := fx.stored(t); rec.SignIn == nil {
		t.Fatal("fixture: the record carries no sign-in gate")
	}
	nsHold(t, fx.consoleFixture, "harbour", fx.acct)
	fx.addRoute(t, registry.Route{Host: fx.host, App: fx.app, Account: fx.acct, Kind: "static", Status: "ready", Channel: "stable", Provisioned: true})
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetGate(fx.host, "", ""); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	fx.srv.resetDisplayNamespaces()
	c, _ := fx.browser(t, fx.owner)
	for _, p := range []string{"/a/" + fx.acct + "/apps/" + fx.app, "/a/" + fx.acct + "/apps/" + fx.app + "/instances"} {
		_, _, body := get(t, c, fx.ts.URL+p)
		if !strings.Contains(body, `href="https://`+fx.host+`"`) || strings.Contains(body, "shop.harbour."+signinFxAppsDomain) {
			t.Errorf("%s does not advertise the record host %s alone", p, fx.host)
		}
	}
}

// TestSigninSetAuditHoldsNothing (P2 #3): with the store's one connection
// taken when the committed set audits, the finisher has already been woken
// and set still answers in time.
func TestSigninSetAuditHoldsNothing(t *testing.T) {
	fx := newSigninSetFx(t)
	var tx *sql.Tx
	woken := false
	useSetStage(t, func(stage string) {
		if stage != "audit" {
			return
		}
		f := &fx.srv.signinShape().finish
		f.mu.Lock()
		woken = f.woken[signinApp{fx.acctID, fx.app}]
		f.mu.Unlock()
		var err error
		if tx, err = fx.st.db.BeginTx(context.Background(), nil); err != nil {
			t.Error(err)
		}
	})
	free := func() {
		if tx != nil {
			tx.Rollback()
		}
	}
	ch := fx.setAsync(t)
	var got setAnswer
	select {
	case got = <-ch:
		free()
	case <-time.After(signinAuditWithin + 5*time.Second):
		free()
		<-ch
		t.Fatal("set was still waiting on its audit")
	}
	if got.code != 200 || got.a.State != "on" {
		t.Fatalf("set = %d %+v", got.code, got.a)
	}
	if tx == nil {
		t.Fatal("fixture: set never reached its audit")
	}
	if !woken {
		t.Error("the finisher was not woken before the audit")
	}
}
