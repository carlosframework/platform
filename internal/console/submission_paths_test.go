package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The create paths the one serving judgement (ruled by Paul, 2026-11-14)
// guards beyond the plain create the gate world drives (Fable P2-B): the
// lifetime create, the claim-create door and the claim-create finish. Each
// test switches the app to email submission and creates onto a channel
// whose head does not declare --mail submit: the judgement made under the
// app lock at that path's write refuses it.

// switchSender writes acct/app's sender object switched on, as the agent
// and the gate read it.
func switchSender(t *testing.T, st release.Store, acct, app string) {
	t.Helper()
	body, _ := json.Marshal(mailwire.SenderView{ID: mailwire.SenderAppID, Submission: &mailwire.Submission{On: true, At: time.Now()}})
	key := mailwire.SenderKey(acct, app, mailwire.SenderAppID)
	_, etag, _ := st.Get(context.Background(), key)
	if _, err := st.Put(context.Background(), key, body, etag); err != nil {
		t.Fatal(err)
	}
}

// shipUndeclared ships version of app, not declaring --mail submit, and
// points channel at it.
func shipUndeclared(t *testing.T, fx *consoleFixture, app, channel, version string) {
	t.Helper()
	ctx := context.Background()
	m := release.Manifest{Schema: 1, App: app, Version: version, Kind: "binary", BuiltAt: "2026-11-14T10:00:00Z",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: app}}}
	if err := release.Ship(ctx, fx.rel, fx.sqid, m, map[string][]byte{"linux-amd64": []byte("bin " + version)}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, fx.rel, fx.priv, fx.sqid, app, channel, version); err != nil {
		t.Fatal(err)
	}
}

const undeclaredRefusal = "Switch submission off first"

func TestServingJudgedOnTheLifetimeCreate(t *testing.T) {
	l := newLtOn(t)
	shipUndeclared(t, l.fx, ltApp, "stable", "v-undeclared")
	switchSender(t, l.fx.rel, l.fx.sqid, ltApp)
	code, body := l.create(t, ltOne)
	if code != http.StatusConflict || !strings.Contains(body, undeclaredRefusal) {
		t.Fatalf("lifetime create onto an undeclared head of a switched app: %d %s, want the build refusal", code, body)
	}
	if _, _, err := l.fx.rel.Get(context.Background(), recKey(ltApp, ltOne)); err == nil {
		t.Fatal("the refused lifetime create wrote its record")
	}
}

func TestServingJudgedOnTheClaimCreate(t *testing.T) {
	cx := newClaimCase(t)
	enableInstances(t, cx.consoleFixture, "titogo", titoManifest())
	shipUndeclared(t, cx.consoleFixture, "titogo", "canary/undeclared", "v-undeclared")
	switchSender(t, cx.rel, cx.sqid, "titogo")
	code, _, body := rawReq(t, http.MethodPost, cx.ts.URL+"/api/cli/apps/bab/titogo/instances", cx.bearer,
		`{"host":"new.go.tito.io","region":"ie","channel":"canary/undeclared"}`)
	if code != http.StatusConflict || !strings.Contains(body, undeclaredRefusal) {
		t.Fatalf("claim create onto an undeclared head of a switched app: %d %s, want the build refusal", code, body)
	}
}

func TestServingJudgedOnTheClaimCreateFinish(t *testing.T) {
	fx, _ := copiesWorld(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	switchSender(t, fx.rel, fx.sqid, "shop")
	r := httptest.NewRequest("POST", "/", nil)
	fx.srv.captureCopiesAdmission(r, acct, "shop")
	// The finish re-takes the app lock after the private store's walk,
	// and judges under it before it publishes: edge's head, v1, does not
	// declare --mail submit. No authority implementation is installed: a
	// missed refusal would reach RecordEffects and panic.
	unlocked := context.WithValue(r.Context(), copiesHeldKey{}, copiesHeld{})
	rec := provision.Record{Schema: 1, Account: fx.sqid, App: "shop", Host: "new.example.com", Slug: "new", Region: "fleet/pi", Channel: "edge"}
	body, _ := json.Marshal(rec)
	q := &claimCreateRequest{Context: unlocked, Record: hostops.Record{Body: body}}
	w := httptest.NewRecorder()
	if fx.srv.finishCopiesClaimCreate(w, q, acct, "shop") || w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), undeclaredRefusal) {
		t.Fatalf("claim finish onto an undeclared head of a switched app: %d %s, want the build refusal", w.Code, w.Body.String())
	}
	if fx.srv.appLocks.held(fx.sqid + "/shop") {
		t.Fatal("the finish leaked the app lock")
	}
}

// The declare door holds the app lock the switch door holds (ruled
// 2026-11-14): a re-declare waits for a switch, and a switch for it.
func TestDeclareDoorHoldsTheAppLock(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-declare-lock")
	w.switchOn(t)
	unlock := w.fx.srv.lockApp("bab", "titogo")
	done := make(chan int, 1)
	go func() {
		st, _, _ := rawReq(t, http.MethodPost, w.fx.ts.URL+"/api/cli/apps/bab/titogo/email", w.owner,
			`{"env_prefix":"TITO_SMTP","from":"hello@titogo.bab.oncarlos.com"}`)
		done <- st
	}()
	select {
	case st := <-done:
		unlock()
		t.Fatalf("the declare door answered %d while the app lock was held elsewhere", st)
	case <-time.After(400 * time.Millisecond):
	}
	unlock()
	if st := <-done; st != http.StatusOK {
		t.Fatalf("the declare door, once the lock was free: %d", st)
	}
}
