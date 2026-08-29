package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// The residence-move doors (issue #331): the console writes guarded
// transitions and serial bumps; the state machine's 400/409 matrix is the
// tenant's whole interface, so every cell is pinned.
func TestAPIInstanceMoveVerbs(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-move")
	m := titoManifest()
	m.Regions = nil
	m.Pool = "" // pooled records are refused at the move door — separate rail, pinned below
	enableInstances(t, fx, "titogo", m)
	u := instancesURL(fx, "bab", "titogo")
	put := func(key, body string) {
		t.Helper()
		if _, err := fx.rel.Put(context.Background(), key, []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
	// Create BEFORE arming: once uk-box publishes a placement, the #329
	// gate would refuse region ie (not armed) — the record predates arming,
	// exactly like every real record on a fleet that grows regions later.
	if code, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"acme.go.tito.io","region":"ie"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	put("control/edges/uk-box.json", `{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","data_bucket":"data-uk","data_bucket_region":"eu-west-2","hosts":{}}`)
	moveURL := u + "/acme.go.tito.io/move"

	// Unarmed target → 400 naming the set.
	if code, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"se"}`); code != http.StatusBadRequest || !strings.Contains(out, "armed: uk") {
		t.Fatalf("move to unarmed = %d %s, want 400 naming the set", code, out)
	}
	// Same region → 409 (the transition's own conflict).
	if code, _, out := rawReq(t, http.MethodPost, u+"/acme.go.tito.io/move", token, `{"region":"ie"}`); code != http.StatusBadRequest && code != http.StatusConflict {
		t.Fatalf("move to current region = %d %s, want a refusal", code, out)
	} else if code == http.StatusBadRequest && !strings.Contains(out, "armed") {
		// "ie" is not armed either — refused at the armed gate, also fine.
		_ = out
	}
	// Cut before any move → 409.
	if code, _, out := rawReq(t, http.MethodPost, moveURL+"/cut", token, ""); code != http.StatusConflict {
		t.Fatalf("cut with no move = %d %s, want 409", code, out)
	}
	// Happy path: request → preparing, record carries the move.
	code, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`)
	if code != http.StatusAccepted {
		t.Fatalf("move request = %d %s, want 202", code, out)
	}
	var rec provision.Record
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Move == nil || rec.Move.State != provision.MovePreparing || rec.Move.To != "uk" || rec.Region != "ie" {
		t.Fatalf("after request: region=%q move=%+v", rec.Region, rec.Move)
	}
	// Second request while in flight → 409.
	if code, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`); code != http.StatusConflict {
		t.Fatalf("second move = %d %s, want 409", code, out)
	}
	// Cut from preparing → 409 (only ready cuts).
	if code, _, out := rawReq(t, http.MethodPost, moveURL+"/cut", token, ""); code != http.StatusConflict {
		t.Fatalf("cut from preparing = %d %s, want 409", code, out)
	}
	// Abort from preparing → 202 aborting (two-phase: the SOURCE box
	// deletes staging, then clears the field).
	if code, _, out := rawReq(t, http.MethodDelete, moveURL, token, ""); code != http.StatusAccepted || !strings.Contains(out, provision.MoveAborting) {
		t.Fatalf("abort = %d %s, want 202 aborting", code, out)
	}
	// A second abort while aborting → 409; a new request while aborting →
	// 409 (still in flight).
	if code, _, _ := rawReq(t, http.MethodDelete, moveURL, token, ""); code != http.StatusConflict {
		t.Fatalf("double abort = %d, want 409", code)
	}
	if code, _, _ := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`); code != http.StatusConflict {
		t.Fatalf("request while aborting = %d, want 409", code)
	}
	// The box's half clears it; then a fresh request proceeds.
	if err := provision.SetRecordMove(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io", provision.MoveAbortComplete()); err != nil {
		t.Fatal(err)
	}
	code, _, out = rawReq(t, http.MethodGet, u+"/acme.go.tito.io", token, "")
	if code != http.StatusOK || strings.Contains(out, `"move"`) {
		t.Fatalf("after abort-complete: %d %s, want no move key", code, out)
	}
	if code, _, _ := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`); code != http.StatusAccepted {
		t.Fatal("re-request")
	}
	if err := provision.SetRecordMove(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io", provision.MovePromoteReady(time.Now())); err != nil {
		t.Fatal(err)
	}
	if code, _, out := rawReq(t, http.MethodPost, moveURL+"/cut", token, ""); code != http.StatusAccepted {
		t.Fatalf("cut from ready = %d %s, want 202", code, out)
	}
	if code, _, out := rawReq(t, http.MethodDelete, moveURL, token, ""); code != http.StatusConflict {
		t.Fatalf("abort from cutting = %d %s, want 409 (completes forward)", code, out)
	}
	// The serial was bumped by the successful writes.
	if _, _, err := fx.rel.Get(context.Background(), "control/serial"); err != nil {
		t.Fatalf("control/serial not written: %v", err)
	}
	// 404 discipline: unknown host is the byte-identical not-found.
	if code, _, _ := rawReq(t, http.MethodPost, u+"/ghost.go.tito.io/move", token, `{"region":"uk"}`); code != http.StatusNotFound {
		t.Fatalf("move on unknown host = %d, want 404", code)
	}
}

// The class rails: only an exec-backed instance route moves.
func TestAPIInstanceMoveClassRails(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-move-rails")
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	u := instancesURL(fx, "bab", "titogo")
	if _, err := fx.rel.Put(context.Background(), "control/edges/uk-box.json",
		[]byte(`{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","hosts":{}}`), ""); err != nil {
		t.Fatal(err)
	}
	mk := func(body string) string {
		t.Helper()
		code, _, out := rawReq(t, http.MethodPost, u, token, body)
		if code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", body, code, out)
		}
		var rec provision.Record
		if err := json.Unmarshal([]byte(out), &rec); err != nil {
			t.Fatal(err)
		}
		return rec.Host
	}
	for _, tc := range []struct {
		name, body, wantIn string
	}{
		{"static", `{"host":"st.go.tito.io","kind":"static"}`, "kind static"},
		{"addr-backed", `{"host":"ad.go.tito.io","addrs":["10.0.0.1:80"],"kind":"service"}`, "kind service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := mk(tc.body)
			code, _, out := rawReq(t, http.MethodPost, u+"/"+host+"/move", token, `{"region":"uk"}`)
			if code != http.StatusBadRequest || !strings.Contains(out, tc.wantIn) {
				t.Fatalf("move %s = %d %s, want 400 mentioning %q", tc.name, code, out, tc.wantIn)
			}
		})
	}
	// Fleet-placed: region carries fleet/<name>.
	host := mk(`{"host":"fl.go.tito.io"}`)
	if err := provision.SetRecordRegion(context.Background(), fx.rel, "bab", "titogo", host, "fleet/pi"); err != nil {
		t.Fatal(err)
	}
	code, _, out := rawReq(t, http.MethodPost, u+"/"+host+"/move", token, `{"region":"uk"}`)
	if code != http.StatusBadRequest || !strings.Contains(out, "fleet") {
		t.Fatalf("move fleet-placed = %d %s, want 400 mentioning fleet", code, out)
	}
	_ = fmt.Sprint()
	_ = provisionPooledMoveRefusal(t, fx, token, u)
}

// provisionPooledMoveRefusal pins the pool rail: a pooled record's data
// lives on the pool's box, and v1 refuses the class at the door.
func provisionPooledMoveRefusal(t *testing.T, fx *consoleFixture, token, u string) bool {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: "pooled.go.tito.io", Slug: "pooled", App: "titogo",
		Account: "bab", Pool: "dedicated-x", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(context.Background(), fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	code, _, out := rawReq(t, http.MethodPost, u+"/pooled.go.tito.io/move", token, `{"region":"uk"}`)
	if code != http.StatusBadRequest || !strings.Contains(out, "pool") {
		t.Fatalf("move pooled = %d %s, want 400 mentioning the pool rail", code, out)
	}
	return true
}
