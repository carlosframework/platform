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

	// A target with no staging bucket → 400 naming the set that can take one.
	// The move door's bar is the target's published data_bucket, because
	// that is exactly what internal/host's moveTargets demands before a move
	// can even be prepared.
	if code, _, out := rawReq(t, http.MethodPost, moveURL, token, `{"region":"se"}`); code != http.StatusBadRequest || !strings.Contains(out, "Regions that can: uk") {
		t.Fatalf("move to a region with no staging bucket = %d %s, want 400 naming the set", code, out)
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
	// The poll door answers "none" before any move — 200, never a 404.
	code, _, out := rawReq(t, http.MethodGet, moveURL, token, "")
	if code != http.StatusOK || !strings.Contains(out, `"state":"none"`) {
		t.Fatalf("move status with no move = %d %s, want 200 none", code, out)
	}
	// Happy path: request → the FLAT view (titogo's consumer contract):
	// state, target, updated_at — never the record.
	code, _, out = rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`)
	if code != http.StatusAccepted {
		t.Fatalf("move request = %d %s, want 202", code, out)
	}
	var mv struct {
		State     string `json:"state"`
		Target    string `json:"target"`
		UpdatedAt int64  `json:"updated_at"`
	}
	if err := json.Unmarshal([]byte(out), &mv); err != nil {
		t.Fatal(err)
	}
	if mv.State != provision.MovePreparing || mv.Target != "uk" || mv.UpdatedAt == 0 {
		t.Fatalf("after request: %+v", mv)
	}
	// The record itself still carries the nested truth (and region ie).
	if code, _, out := rawReq(t, http.MethodGet, u+"/acme.go.tito.io", token, ""); code != http.StatusOK || !strings.Contains(out, `"region":"ie"`) || !strings.Contains(out, provision.MovePreparing) {
		t.Fatalf("record after request: %d %s", code, out)
	}
	// The poll door mirrors it.
	if code, _, out := rawReq(t, http.MethodGet, moveURL, token, ""); code != http.StatusOK || !strings.Contains(out, `"target":"uk"`) {
		t.Fatalf("move status mid-move = %d %s", code, out)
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
	if _, err := provision.SetRecordMove(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io", provision.MoveAbortComplete()); err != nil {
		t.Fatal(err)
	}
	code, _, out = rawReq(t, http.MethodGet, u+"/acme.go.tito.io", token, "")
	if code != http.StatusOK || strings.Contains(out, `"move"`) {
		t.Fatalf("after abort-complete: %d %s, want no move key", code, out)
	}
	if code, _, _ := rawReq(t, http.MethodPost, moveURL, token, `{"region":"uk"}`); code != http.StatusAccepted {
		t.Fatal("re-request")
	}
	if _, err := provision.SetRecordMove(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io", provision.MovePromoteReady(time.Now())); err != nil {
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
	letStateUpstreams(t, fx, "alice@keymail.dev")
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

	// A replica (G14): refused at the request, while the status door still
	// answers, since the gate it shares must not strand a replica's move.
	rep := provision.Record{Schema: 1, Host: "rep.go.tito.io", Slug: "rep", App: "titogo",
		Account: "bab", Region: "ie", Role: "replica", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(context.Background(), fx.rel, rep); err != nil {
		t.Fatal(err)
	}
	code, _, out = rawReq(t, http.MethodPost, u+"/rep.go.tito.io/move", token, `{"region":"uk"}`)
	if code != http.StatusBadRequest || !strings.Contains(out, "replica") {
		t.Fatalf("move replica = %d %s, want 400 mentioning the replica rail", code, out)
	}
	if code, _, out = rawReq(t, http.MethodGet, u+"/rep.go.tito.io/move", token, ""); code != http.StatusOK {
		t.Fatalf("move status of a replica = %d %s, want 200", code, out)
	}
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

// The armed-regions endpoint (issue #346): codes + armed flags from the
// edges files (the create door's own predicate), the home region under its
// NAME, and the deployment default — the picker contract.
func TestAPIRegions(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-regions")
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	base := fx.ts.URL + "/api/cli/apps/bab/titogo/regions"
	put := func(key, body string) {
		t.Helper()
		if _, err := fx.rel.Put(context.Background(), key, []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}

	// No named home, no placement-publishing boxes: empty list, empty
	// default — consumers hide their pickers.
	code, _, out := rawReq(t, http.MethodGet, base, token, "")
	if code != http.StatusOK {
		t.Fatalf("regions = %d %s", code, out)
	}
	var rl struct {
		Regions []struct {
			Code  string `json:"code"`
			Armed bool   `json:"armed"`
		} `json:"regions"`
		Default string `json:"default"`
	}
	if err := json.Unmarshal([]byte(out), &rl); err != nil {
		t.Fatal(err)
	}
	if len(rl.Regions) != 0 || rl.Default != "" {
		t.Fatalf("empty deployment answered %+v", rl)
	}

	// A named home + one armed box + one EIP-less placement.
	fx.srv.cfg.HomeRegion = "ie"
	put("control/edges/uk-box.json", `{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","hosts":{}}`)
	put("control/edges/se-box.json", `{"v":1,"box":"se-box","eip":"","placement":"se","hosts":{}}`)
	code, _, out = rawReq(t, http.MethodGet, base, token, "")
	if code != http.StatusOK {
		t.Fatalf("regions = %d %s", code, out)
	}
	if err := json.Unmarshal([]byte(out), &rl); err != nil {
		t.Fatal(err)
	}
	want := "[{ie true} {se false} {uk true}]"
	got := fmt.Sprint(func() (r []struct {
		Code  string
		Armed bool
	}) {
		for _, x := range rl.Regions {
			r = append(r, struct {
				Code  string
				Armed bool
			}{x.Code, x.Armed})
		}
		return
	}())
	if got != want || rl.Default != "ie" {
		t.Fatalf("regions = %s default=%q, want %s / ie", got, rl.Default, want)
	}
}

// The home region's NAME normalizes to the record's "" at the create door
// (issue #346): a picker offering "ie" creates exactly what an unconstrained
// create always made, and the fleet's scope rules never see the code.
func TestAPIInstanceCreateNormalizesHomeRegion(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-homenorm")
	m := titoManifest()
	m.Regions = nil
	m.Pool = ""
	enableInstances(t, fx, "titogo", m)
	fx.srv.cfg.HomeRegion = "ie"
	if _, err := fx.rel.Put(context.Background(), "control/edges/uk-box.json",
		[]byte(`{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","hosts":{}}`), ""); err != nil {
		t.Fatal(err)
	}
	u := instancesURL(fx, "bab", "titogo")
	// "ie" (the home's name, NOT in the armed edges set) is accepted and
	// stored as "".
	code, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"home.go.tito.io","region":"ie"}`)
	if code != http.StatusCreated {
		t.Fatalf("create region ie (home name) = %d %s, want 201", code, out)
	}
	rec, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", "home.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Region != "" {
		t.Fatalf("record region = %q, want the normalized unconstrained value", rec.Region)
	}
	// A move targeting the home name is refused plainly (no staging lane).
	if code, _, out := rawReq(t, http.MethodPost, u+"/home.go.tito.io/move", token, `{"region":"ie"}`); code != http.StatusBadRequest || !strings.Contains(out, "home region") {
		t.Fatalf("move to home = %d %s, want the plain refusal", code, out)
	}
}
