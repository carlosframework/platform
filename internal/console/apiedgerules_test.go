package console

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgerules"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// edgeRulesReq is one request to an app's edge-rules door on the fixture's
// account.
func edgeRulesReq(t *testing.T, fx *consoleFixture, method, token, body string, hdr map[string]string) (int, http.Header, string) {
	t.Helper()
	return rawReqHeader(t, method, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/titogo/edge-rules", token, body, hdr)
}

// edgeRulesOwner is the fixture with an owner's CLI token: paul owns the
// ops account the fixture's titogo lives in. Its store streams from the
// DirStore through Open, as every store the console runs on does: the GET
// reads only through Open (readEdgeRulesObject).
func edgeRulesOwner(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx, _ := instanceFixture(t, code)
	fx.rel.(*deletableStore).streams.Store(true)
	return fx, cliToken(t, fx, "paul@keymail.dev", code+"-owner")
}

func decodeEdgeRules(t *testing.T, body string) edgerules.Rules {
	t.Helper()
	var r edgerules.Rules
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	return r
}

// storedEdgeRules is the object as the bucket holds it.
func storedEdgeRules(t *testing.T, fx *consoleFixture) (edgerules.Rules, string) {
	t.Helper()
	b, etag, err := fx.rel.Get(context.Background(), edgerules.Key(fx.sqid, "titogo"))
	if err != nil {
		t.Fatalf("stored edge rules: %v", err)
	}
	r, err := edgerules.Parse(b)
	if err != nil {
		t.Fatalf("stored edge rules %s: %v", b, err)
	}
	return r, etag
}

func TestEdgeRulesGetAbsent(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-get")
	status, h, body := edgeRulesReq(t, fx, http.MethodGet, owner, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET = %d %s", status, body)
	}
	if got := strings.TrimSpace(body); got != `{"schema":1,"headers":[],"paths":[]}` {
		t.Fatalf("absent body = %s", got)
	}
	if e := h.Get("ETag"); e != "" {
		t.Fatalf("absent ETag = %q, want empty", e)
	}
}

func TestEdgeRulesPutCreateThenReplace(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-cas")
	create := map[string]string{"If-None-Match": "*"}
	status, h, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"schema":1,"headers":["X-Tito-Partner-Brand"],"paths":[]}`, create)
	if status != http.StatusOK {
		t.Fatalf("create = %d %s", status, body)
	}
	etag := h.Get("ETag")
	if etag == "" {
		t.Fatal("create answered no ETag")
	}
	if _, stored := storedEdgeRules(t, fx); stored != etag {
		t.Fatalf("create ETag %q, stored %q", etag, stored)
	}
	if r := decodeEdgeRules(t, body); len(r.Headers) != 1 || r.Headers[0] != "X-Tito-Partner-Brand" || r.Schema != 1 {
		t.Fatalf("create body = %+v", r)
	}
	// GET answers the same object and its ETag.
	if status, h, body := edgeRulesReq(t, fx, http.MethodGet, owner, "", nil); status != http.StatusOK || h.Get("ETag") != etag {
		t.Fatalf("GET after create = %d etag %q, want %q (%s)", status, h.Get("ETag"), etag, body)
	}

	// A second create loses: the object exists.
	status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":["X-Other-Thing"]}`, create)
	if status != http.StatusPreconditionFailed {
		t.Fatalf("second create = %d %s, want 412", status, body)
	}
	if r, _ := storedEdgeRules(t, fx); len(r.Headers) != 1 || r.Headers[0] != "X-Tito-Partner-Brand" {
		t.Fatalf("a refused create wrote anyway: %+v", r)
	}

	// A replace with the ETag the create returned succeeds.
	status, h, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"schema":1,"headers":["X-Tito-Partner-Brand"],"paths":["/__internal"]}`, map[string]string{"If-Match": etag})
	if status != http.StatusOK {
		t.Fatalf("replace = %d %s", status, body)
	}
	next := h.Get("ETag")
	if next == "" || next == etag {
		t.Fatalf("replace ETag = %q (was %q)", next, etag)
	}
	if r, _ := storedEdgeRules(t, fx); len(r.Paths) != 1 || r.Paths[0] != "/__internal" {
		t.Fatalf("replace stored %+v", r)
	}

	// A stale ETag loses.
	status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"paths":["/__other"]}`, map[string]string{"If-Match": etag})
	if status != http.StatusPreconditionFailed {
		t.Fatalf("stale replace = %d %s, want 412", status, body)
	}
	if r, stored := storedEdgeRules(t, fx); stored != next || len(r.Paths) != 1 || r.Paths[0] != "/__internal" {
		t.Fatalf("a stale replace wrote anyway: %+v %q", r, stored)
	}

	// Clearing writes an empty object, never a delete (the plan's erratum):
	// a missing list is an empty one.
	status, h, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":[]}`, map[string]string{"If-Match": next})
	if status != http.StatusOK {
		t.Fatalf("clear = %d %s", status, body)
	}
	if got := strings.TrimSpace(body); got != `{"schema":1,"headers":[],"paths":[]}` {
		t.Fatalf("clear body = %s", got)
	}
	if r, stored := storedEdgeRules(t, fx); !r.Empty() || stored != h.Get("ETag") {
		t.Fatalf("clear stored %+v %q, answered ETag %q", r, stored, h.Get("ETag"))
	}
}

func TestEdgeRulesPutValidates(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-valid")
	status, _, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"schema":1,"headers":["Host"],"paths":[]}`, map[string]string{"If-None-Match": "*"})
	if status != http.StatusBadRequest {
		t.Fatalf("Host = %d %s, want 400", status, body)
	}
	// The approved refusal (api.reserved.framingHeader), naming the entry.
	if msg := jsonErrorText(t, body); msg != "Host: requests need this header to work, so an app cannot reserve it" {
		t.Fatalf("error %q, want the approved framing-header refusal naming Host", msg)
	}
	if _, _, err := fx.rel.Get(context.Background(), edgerules.Key(fx.sqid, "titogo")); err == nil {
		t.Fatal("a refused PUT wrote the object")
	}
	// A schema this build does not write is refused, not downgraded.
	status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"schema":2,"headers":["X-Tito-Partner-Brand"]}`, map[string]string{"If-None-Match": "*"})
	if status != http.StatusBadRequest {
		t.Fatalf("schema 2 = %d %s, want 400", status, body)
	}
}

func TestEdgeRulesPutNeedsPrecondition(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-428")
	status, _, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"schema":1,"headers":["X-Tito-Partner-Brand"],"paths":[]}`, nil)
	if status != http.StatusPreconditionRequired {
		t.Fatalf("no precondition = %d %s, want 428", status, body)
	}
	if _, _, err := fx.rel.Get(context.Background(), edgerules.Key(fx.sqid, "titogo")); err == nil {
		t.Fatal("a refused PUT wrote the object")
	}
}

// TestEdgeRulesPutRefusesIfMatchStar: If-Match: * is no compare at all (the
// store would replace whatever is there), so the door answers it as it
// answers no precondition, 428, and writes nothing, absent object or not.
func TestEdgeRulesPutRefusesIfMatchStar(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-star")
	star := map[string]string{"If-Match": "*"}
	status, _, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":["X-Tito-Partner-Brand"]}`, star)
	if status != http.StatusPreconditionRequired {
		t.Fatalf("If-Match: * on no object = %d %s, want 428", status, body)
	}
	if _, _, err := fx.rel.Get(context.Background(), edgerules.Key(fx.sqid, "titogo")); err == nil {
		t.Fatal("a refused PUT wrote the object")
	}
	status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"paths":["/__internal"]}`, map[string]string{"If-None-Match": "*"})
	if status != http.StatusOK {
		t.Fatalf("create = %d %s", status, body)
	}
	_, etag := storedEdgeRules(t, fx)
	status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"paths":[]}`, map[string]string{"If-Match": " * "})
	if status != http.StatusPreconditionRequired {
		t.Fatalf("If-Match: * on an object = %d %s, want 428", status, body)
	}
	if r, stored := storedEdgeRules(t, fx); stored != etag || len(r.Paths) != 1 {
		t.Fatalf("a refused PUT wrote: %+v %q (was %q)", r, stored, etag)
	}
}

// TestEdgeRulesGetGarbled: a stored object that does not parse answers 502
// with its ETag, and a PUT on that ETag replaces it (what carlos reserved
// clear does with it).
func TestEdgeRulesGetGarbled(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-garbled")
	etag, err := fx.rel.Put(context.Background(), edgerules.Key(fx.sqid, "titogo"), []byte(`{"schema":1,"headers":["Host"]}`), "")
	if err != nil {
		t.Fatal(err)
	}
	status, h, body := edgeRulesReq(t, fx, http.MethodGet, owner, "", nil)
	if status != http.StatusBadGateway || h.Get("ETag") != etag {
		t.Fatalf("garbled GET = %d ETag %q, want 502 with %q (%s)", status, h.Get("ETag"), etag, body)
	}
	status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":[],"paths":[]}`, map[string]string{"If-Match": etag})
	if status != http.StatusOK {
		t.Fatalf("replace the garbled object = %d %s", status, body)
	}
	if r, _ := storedEdgeRules(t, fx); !r.Empty() {
		t.Fatalf("stored %+v, want empty", r)
	}
}

// TestEdgeRulesPutAudits: each successful PUT writes one audit row, action
// edge-rules, in the approved words (audit.reserved.*): the lists as stored,
// ", " between entries, "none" for an empty list, and the clear sentence
// when both are empty. A refused PUT writes none.
func TestEdgeRulesPutAudits(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-audit")
	rows := func() []Event {
		t.Helper()
		events, err := fx.st.Events(OpsAccountID, "titogo", 50)
		if err != nil {
			t.Fatal(err)
		}
		var out []Event
		for _, e := range events {
			if e.Action == "edge-rules" {
				out = append(out, e)
			}
		}
		return out
	}
	put := func(body string, hdr map[string]string) string {
		t.Helper()
		status, h, resp := edgeRulesReq(t, fx, http.MethodPut, owner, body, hdr)
		if status != http.StatusOK {
			t.Fatalf("PUT %s = %d %s", body, status, resp)
		}
		return h.Get("ETag")
	}
	etag := put(`{"headers":["x-tito-auth-*","X-Tito-Partner-Brand"],"paths":["/__INTERNAL","/ops"]}`, map[string]string{"If-None-Match": "*"})
	etag = put(`{"headers":["X-Tito-Partner-Brand"],"paths":[]}`, map[string]string{"If-Match": etag})
	if status, _, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":["Host"]}`, map[string]string{"If-Match": etag}); status != http.StatusBadRequest {
		t.Fatalf("Host = %d %s, want 400", status, body)
	}
	etag = put(`{"headers":[],"paths":[],"cdn_client_ip":true}`, map[string]string{"If-Match": etag})
	put(`{"headers":[],"paths":[]}`, map[string]string{"If-Match": etag})

	want := []string{ // newest first
		"removed all reserved headers and private paths, and stopped passing CDN address headers (cli)",
		"set reserved headers to none, private paths to none and CDN address headers to passed (cli)",
		"set reserved headers to X-Tito-Partner-Brand, private paths to none and CDN address headers to removed (cli)",
		"set reserved headers to X-Tito-Auth-*, X-Tito-Partner-Brand, private paths to /__internal, /ops and CDN address headers to removed (cli)",
	}
	got := rows()
	if len(got) != len(want) {
		t.Fatalf("edge-rules rows = %+v, want %d", got, len(want))
	}
	for i, e := range got {
		if e.Detail != want[i] || e.Address != "paul@keymail.dev" {
			t.Errorf("row %d = %q by %q, want %q by paul@keymail.dev", i, e.Detail, e.Address, want[i])
		}
	}
}

func TestEdgeRulesPutNormalizes(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-norm")
	status, _, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":["x-tito-auth-*"],"paths":["/__INTERNAL"]}`, map[string]string{"If-None-Match": "*"})
	if status != http.StatusOK {
		t.Fatalf("PUT = %d %s", status, body)
	}
	want := edgerules.Rules{Schema: 1, Headers: []string{"X-Tito-Auth-*"}, Paths: []string{"/__internal"}}
	for what, got := range map[string]edgerules.Rules{"answer": decodeEdgeRules(t, body), "stored": func() edgerules.Rules { r, _ := storedEdgeRules(t, fx); return r }()} {
		if got.Schema != want.Schema || strings.Join(got.Headers, ",") != strings.Join(want.Headers, ",") || strings.Join(got.Paths, ",") != strings.Join(want.Paths, ",") {
			t.Errorf("%s = %+v, want %+v", what, got, want)
		}
	}
}

// TestEdgeRulesAppTokenRefused: the app's own token is refused at both
// methods, with exactly the answer the telemetry door (telemetryGate's
// routes) gives it: the route's role check refuses it before the door's own
// gate runs. Owner authority holds too, and the door's gate says it in the
// edge rules' own approved words (api.reserved.ownerOnly), not the
// telemetry door's: a member is refused, and so is an Operate credential
// whose minter is not an owner, each with the telemetry door's status.
func TestEdgeRulesAppTokenRefused(t *testing.T) {
	const ownerOnly = "only an account owner can read or change an app's reserved headers and private paths"
	fx, member := instanceFixture(t, "code-edgerules-app")
	inst := serviceToken(t, fx.st, OpsAccountID, "router", "titogo", svcrole.Instance)
	op := serviceToken(t, fx.st, OpsAccountID, "ops", "titogo", svcrole.Operate)
	telemetryURL := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/titogo/telemetry"
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		body := ""
		if method == http.MethodPut {
			body = `{"headers":["X-Tito-Partner-Brand"]}`
		}
		hdr := map[string]string{"If-None-Match": "*"}
		wantStatus, _, wantBody := rawReqHeader(t, method, telemetryURL, inst, `{"errors":{"log_level":"warn"}}`, nil)
		if method == http.MethodGet {
			wantStatus, _, wantBody = rawReqHeader(t, method, telemetryURL, inst, "", nil)
		}
		if wantStatus == http.StatusOK {
			t.Fatalf("telemetry %s let the app token through", method)
		}
		status, _, got := edgeRulesReq(t, fx, method, inst, body, hdr)
		if status != wantStatus || got != wantBody {
			t.Errorf("app token %s = %d %q, want the telemetry door's %d %q", method, status, got, wantStatus, wantBody)
		}
		// The owner rule: the telemetry door's status, the edge rules' words.
		ownerStatus, _, ownerBody := rawReqHeader(t, http.MethodPut, telemetryURL, member, `{"errors":{"log_level":"warn"}}`, nil)
		if ownerStatus != http.StatusForbidden || !strings.Contains(jsonErrorText(t, ownerBody), "telemetry settings") {
			t.Fatalf("telemetry PUT by a member = %d %s, want telemetryGate's 403", ownerStatus, ownerBody)
		}
		for who, tok := range map[string]string{"member": member, "operate token minted by a non-owner": op} {
			status, _, got = edgeRulesReq(t, fx, method, tok, body, hdr)
			if status != ownerStatus || jsonErrorText(t, got) != ownerOnly {
				t.Errorf("%s %s = %d %s, want %d with %q", who, method, status, got, ownerStatus, ownerOnly)
			}
		}
	}
	if _, _, err := fx.rel.Get(context.Background(), edgerules.Key(fx.sqid, "titogo")); err == nil {
		t.Fatal("a refused PUT wrote the object")
	}
	// An Operate credential minted by an owner passes.
	makeOwner(t, fx, "paul@example.test")
	if status, _, body := edgeRulesReq(t, fx, http.MethodPut, op, `{"headers":["X-Tito-Partner-Brand"]}`, map[string]string{"If-None-Match": "*"}); status != http.StatusOK {
		t.Fatalf("operate PUT = %d %s", status, body)
	}
}

func TestEdgeRulesWriteBumpsAppScope(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-gen")
	wrapped, ok := fx.rel.(*deletableStore)
	if !ok {
		t.Fatalf("fixture store is %T, want the seeded *deletableStore", fx.rel)
	}
	ds, ok := wrapped.Store.(*release.DirStore)
	if !ok {
		t.Fatalf("fixture store wraps %T, want *release.DirStore", wrapped.Store)
	}
	ds.EnableChangeIndex()
	ctx := context.Background()
	scope := "apps/" + fx.sqid + "/titogo"
	before, _, err := release.ReadChangeIndex(ctx, fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	status, _, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"paths":["/__internal"]}`, map[string]string{"If-None-Match": "*"})
	if status != http.StatusOK {
		t.Fatalf("PUT = %d %s", status, body)
	}
	after, _, err := release.ReadChangeIndex(ctx, fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	if after.Entries[scope] <= before.Entries[scope] {
		t.Fatalf("%s generation %d -> %d, want a bump", scope, before.Entries[scope], after.Entries[scope])
	}
}

// edgeRulesAuditCount is how many edge-rules audit rows the fixture's
// titogo has.
func edgeRulesAuditCount(t *testing.T, fx *consoleFixture) int {
	t.Helper()
	events, err := fx.st.Events(OpsAccountID, "titogo", 200)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Action == "edge-rules" {
			n++
		}
	}
	return n
}

// TestEdgeRulesPutReadsTheWholeBody (Astra R1 P1-10): the door reads the
// whole body under its cap and acts only on exactly one JSON value followed
// by EOF. A valid setting followed by anything else, a second value, more
// than the cap of trailing data, an unknown field or an oversize body is
// refused, and leaves the stored object (its ETag) and the audit trail as
// they were.
func TestEdgeRulesPutReadsTheWholeBody(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-body")
	status, h, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":["X-Tito-Partner-Brand"],"paths":["/__internal"]}`, map[string]string{"If-None-Match": "*"})
	if status != http.StatusOK {
		t.Fatalf("create = %d %s", status, body)
	}
	etag := h.Get("ETag")
	audits := edgeRulesAuditCount(t, fx)
	for _, c := range []struct {
		name, body string
		status     int
	}{
		{"trailing data", `{"headers":[],"paths":[]} x`, http.StatusBadRequest},
		{"a second value", `{"headers":[],"paths":[]}{"paths":["/a"]}`, http.StatusBadRequest},
		{"trailing data past the cap", `{"headers":[],"paths":[]}` + strings.Repeat("x", edgeRulesBodyLimit+1), http.StatusRequestEntityTooLarge},
		{"an unknown field", `{"headers":[],"pathz":["/__internal"]}`, http.StatusBadRequest},
		{"an oversize body", `{"headers":["` + strings.Repeat("a", edgeRulesBodyLimit) + `"]}`, http.StatusRequestEntityTooLarge},
	} {
		status, _, got := edgeRulesReq(t, fx, http.MethodPut, owner, c.body, map[string]string{"If-Match": etag})
		if status != c.status {
			t.Errorf("%s = %d %s, want %d", c.name, status, got, c.status)
		}
		if r, stored := storedEdgeRules(t, fx); stored != etag || len(r.Headers) != 1 || len(r.Paths) != 1 {
			t.Errorf("%s changed the stored object: %+v %q (was %q)", c.name, r, stored, etag)
		}
		if n := edgeRulesAuditCount(t, fx); n != audits {
			t.Errorf("%s: audit rows %d, want %d", c.name, n, audits)
		}
	}
}

// TestEdgeRulesPutEmptyBodyOfUnknownLength: an empty body is the empty
// setting by the bytes read, not by the transport's framing, so an empty
// body sent with no Content-Length (chunked) clears as one sent with
// Content-Length: 0 does.
func TestEdgeRulesPutEmptyBodyOfUnknownLength(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-empty")
	status, h, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":["X-Tito-Partner-Brand"]}`, map[string]string{"If-None-Match": "*"})
	if status != http.StatusOK {
		t.Fatalf("create = %d %s", status, body)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/cli/apps/"+fx.sqid+"/titogo/edge-rules", io.NopCloser(strings.NewReader("")))
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer "+owner)
	req.Header.Set("If-Match", h.Get("ETag"))
	rec := httptest.NewRecorder()
	fx.ts.Config.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty body of unknown length = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if r, stored := storedEdgeRules(t, fx); !r.Empty() || stored != rec.Header().Get("ETag") {
		t.Fatalf("stored %+v %q, want the empty setting on %q", r, stored, rec.Header().Get("ETag"))
	}
}

// TestEdgeRulesPutDelayedPastRemoval (Astra R1 P1-11) is the settings
// writers' removal race (TestSettingWriteDelayedPastUnpublish) at this door:
// a create-only PUT admitted for the app, held after admission until the app
// is removed (and, in "replaced", made again under the same name as a new
// app), writes no object, audits nothing and answers 404.
func TestEdgeRulesPutDelayedPastRemoval(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		name := "removed"
		if replaced {
			name = "replaced"
		}
		t.Run(name, func(t *testing.T) {
			fx, owner := edgeRulesOwner(t, "code-edgerules-race-"+name)
			arrived, proceed := make(chan struct{}), make(chan struct{})
			var once sync.Once
			fx.srv.appSettingHook = func(sqid, app string) {
				if app == "titogo" {
					once.Do(func() { close(arrived) })
					<-proceed
				}
			}
			done := make(chan int, 1)
			go func() {
				status, _, _ := edgeRulesReq(t, fx, http.MethodPut, owner, `{"paths":["/__internal"]}`, map[string]string{"If-None-Match": "*"})
				done <- status
			}()
			select {
			case <-arrived:
			case <-time.After(10 * time.Second):
				t.Fatal("the PUT never reached the barrier")
			}
			if err := fx.st.TrashAppRow(OpsAccountID, "titogo", time.Now()); err != nil {
				t.Fatal(err)
			}
			if replaced {
				if err := fx.st.PurgeAppRow(OpsAccountID, "titogo"); err != nil {
					t.Fatal(err)
				}
				if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			close(proceed)
			select {
			case status := <-done:
				if status != http.StatusNotFound {
					t.Fatalf("the delayed PUT answered %d, want 404", status)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the delayed PUT never answered")
			}
			if _, _, err := fx.rel.Get(context.Background(), edgerules.Key(fx.sqid, "titogo")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the delayed PUT wrote the object (err %v)", err)
			}
			if n := edgeRulesAuditCount(t, fx); n != 0 {
				t.Fatalf("the delayed PUT audited %d rows", n)
			}
		})
	}
}

// TestEdgeRulesGetBoundedRead (Astra R1 P2): the stored object is read
// through a cap, and an object over it answers as a garbled one does: 502
// with its ETag, so carlos reserved clear can replace it.
func TestEdgeRulesGetBoundedRead(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-big")
	// A valid setting padded past the cap with whitespace, which a whole
	// read would parse: only the cap refuses it.
	big := []byte(`{"schema":1,"headers":[],"paths":[]}` + strings.Repeat(" ", edgeRulesObjectMax))
	etag, err := fx.rel.Put(context.Background(), edgerules.Key(fx.sqid, "titogo"), big, "")
	if err != nil {
		t.Fatal(err)
	}
	status, h, body := edgeRulesReq(t, fx, http.MethodGet, owner, "", nil)
	if status != http.StatusBadGateway || h.Get("ETag") != etag {
		t.Fatalf("oversize GET = %d ETag %q, want 502 with %q (%s)", status, h.Get("ETag"), etag, body)
	}
	if len(body) > 1024 {
		t.Fatalf("oversize GET answered %d bytes", len(body))
	}
	status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":[],"paths":[]}`, map[string]string{"If-Match": etag})
	if status != http.StatusOK {
		t.Fatalf("replace the oversize object = %d %s", status, body)
	}
}

// TestEdgeRulesPutBodyIsAnObject (Astra R2 P1-7): a body that is not empty
// must be one JSON object. null (which decodes into the empty setting) and
// every other non-object value is 400, and leaves the stored object (its
// ETag) and the audit trail as they were. Zero bytes still clear, and {} is
// still the empty setting.
func TestEdgeRulesPutBodyIsAnObject(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-object")
	status, h, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":["X-Tito-Partner-Brand"],"paths":["/__internal"]}`, map[string]string{"If-None-Match": "*"})
	if status != http.StatusOK {
		t.Fatalf("create = %d %s", status, body)
	}
	etag := h.Get("ETag")
	audits := edgeRulesAuditCount(t, fx)
	for _, b := range []string{`null`, ` null `, `[]`, `"x"`, `1`, `true`} {
		status, _, got := edgeRulesReq(t, fx, http.MethodPut, owner, b, map[string]string{"If-Match": etag})
		if status != http.StatusBadRequest {
			t.Errorf("%q = %d %s, want 400", b, status, got)
		}
		if r, stored := storedEdgeRules(t, fx); stored != etag || len(r.Headers) != 1 || len(r.Paths) != 1 {
			t.Errorf("%q changed the stored object: %+v %q (was %q)", b, r, stored, etag)
		}
		if n := edgeRulesAuditCount(t, fx); n != audits {
			t.Errorf("%q: audit rows %d, want %d", b, n, audits)
		}
	}
	status, h, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{}`, map[string]string{"If-Match": etag})
	if status != http.StatusOK {
		t.Fatalf("{} = %d %s, want 200", status, body)
	}
	if r, _ := storedEdgeRules(t, fx); !r.Empty() {
		t.Fatalf("{} stored %+v, want the empty setting", r)
	}
	status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, ``, map[string]string{"If-Match": h.Get("ETag")})
	if status != http.StatusOK {
		t.Fatalf("zero bytes = %d %s, want 200", status, body)
	}
}

// TestEdgeRulesPutReplacedDuringBodyRead (Astra R2 P1-4): the app's
// lifetime is taken at admission, before the body is read. A create-only
// PUT whose app is removed and made again under the same name while its
// body is still arriving writes nothing to the new app, audits nothing and
// answers 404. The body comes through a pipe, so the first half is known to
// be read (and so the request admitted) before the app is replaced.
func TestEdgeRulesPutReplacedDuringBodyRead(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-bodyrace")
	pr, pw := io.Pipe()
	req := httptest.NewRequest(http.MethodPut, "/api/cli/apps/"+fx.sqid+"/titogo/edge-rules", pr)
	req.ContentLength = -1
	req.Header.Set("Authorization", "Bearer "+owner)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-None-Match", "*")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fx.ts.Config.Handler.ServeHTTP(rec, req)
	}()
	// A pipe write returns once the handler has read it.
	if _, err := io.WriteString(pw, `{"paths":`); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.TrashAppRow(OpsAccountID, "titogo", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(OpsAccountID, "titogo"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(pw, `["/__internal"]}`); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the PUT never answered")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("the PUT replaced during its body read answered %d %s, want 404", rec.Code, rec.Body.String())
	}
	if _, _, err := fx.rel.Get(context.Background(), edgerules.Key(fx.sqid, "titogo")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the PUT wrote the new app's object (err %v)", err)
	}
	if n := edgeRulesAuditCount(t, fx); n != 0 {
		t.Fatalf("the PUT audited %d rows", n)
	}
}

// TestEdgeRulesPutReplacedAfterTheGate (Astra R3 P1-6): the app's
// lifetime and link are the ones the gate admitted, read in the same read
// that applied the door's linked policy. An app replaced just after the gate
// (removed and made again under the same name, as an ordinary app or as a
// linked one, which this door refuses) is not the one the PUT writes to: it
// answers 404, and the stored object's ETag and the audit trail are as the
// replacement left them.
func TestEdgeRulesPutReplacedAfterTheGate(t *testing.T) {
	for _, linked := range []bool{false, true} {
		name := "by an ordinary app"
		if linked {
			name = "by a linked app"
		}
		t.Run(name, func(t *testing.T) {
			fx, owner := edgeRulesOwner(t, "code-edgerules-gaterace")
			status, h, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"paths":["/__internal"]}`, map[string]string{"If-None-Match": "*"})
			if status != http.StatusOK {
				t.Fatalf("create = %d %s", status, body)
			}
			etag := h.Get("ETag")
			audits := -1
			fx.srv.edgeRulesGateHook = func(sqid, app string) {
				if err := fx.st.TrashAppRow(OpsAccountID, "titogo", time.Now()); err != nil {
					t.Fatal(err)
				}
				if err := fx.st.PurgeAppRow(OpsAccountID, "titogo"); err != nil {
					t.Fatal(err)
				}
				var err error
				if linked {
					_, err = fx.st.CreateLinkedApp(OpsAccountID, "titogo", "link:0123456789ab", "0123456789ab", time.Now())
				} else {
					_, err = fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", time.Now())
				}
				if err != nil {
					t.Fatal(err)
				}
				audits = edgeRulesAuditCount(t, fx)
			}
			req := httptest.NewRequest(http.MethodPut, "/api/cli/apps/"+fx.sqid+"/titogo/edge-rules", strings.NewReader(`{"paths":["/__other"]}`))
			req.Header.Set("Authorization", "Bearer "+owner)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("If-Match", etag)
			rec := httptest.NewRecorder()
			fx.ts.Config.Handler.ServeHTTP(rec, req)
			if audits < 0 {
				t.Fatalf("the PUT never passed the gate: %d %s", rec.Code, rec.Body.String())
			}
			if rec.Code != http.StatusNotFound {
				t.Errorf("the PUT whose app was replaced after the gate answered %d %s, want 404", rec.Code, rec.Body.String())
			}
			if r, stored := storedEdgeRules(t, fx); stored != etag || len(r.Paths) != 1 || r.Paths[0] != "/__internal" {
				t.Errorf("the PUT changed the stored object: %+v %q (was %q)", r, stored, etag)
			}
			if n := edgeRulesAuditCount(t, fx); n != audits {
				t.Errorf("the PUT audited: %d rows, want %d", n, audits)
			}
		})
	}
}

// TestEdgeRulesGetChecksTheStoredForm (Astra R2 P2, console and host
// agree): an object another writer stored whose path fits the byte limit
// as written but not lower-cased (U+023A is two bytes, its lower case
// U+2C65 three) is refused by the host, which keeps its old row. The GET
// says so too: 502 with the ETag, as an object that does not parse, so
// carlos reserved clear can replace it.
func TestEdgeRulesGetChecksTheStoredForm(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-storedform")
	long := "/" + strings.Repeat("Ⱥ", 60)
	if _, err := edgerules.Parse([]byte(`{"schema":1,"headers":[],"paths":["` + long + `"]}`)); err != nil {
		t.Fatalf("the path should parse as written: %v", err)
	}
	if _, err := edgerules.NormalizeValid(edgerules.Rules{Paths: []string{long}}); err == nil {
		t.Fatal("the path should not be valid lower-cased")
	}
	etag, err := fx.rel.Put(context.Background(), edgerules.Key(fx.sqid, "titogo"), []byte(`{"schema":1,"headers":[],"paths":["`+long+`"]}`), "")
	if err != nil {
		t.Fatal(err)
	}
	status, h, body := edgeRulesReq(t, fx, http.MethodGet, owner, "", nil)
	if status != http.StatusBadGateway || h.Get("ETag") != etag {
		t.Fatalf("GET = %d ETag %q, want 502 with %q (%s)", status, h.Get("ETag"), etag, body)
	}
	status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":[],"paths":[]}`, map[string]string{"If-Match": etag})
	if status != http.StatusOK {
		t.Fatalf("replace it = %d %s", status, body)
	}
}

// edgeRulesGetCounter is a store that counts Get, and streams through Open
// from the store under it.
type edgeRulesGetCounter struct {
	release.Store
	gets atomic.Int32
}

func (c *edgeRulesGetCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.gets.Add(1)
	return c.Store.Get(ctx, key)
}

func (c *edgeRulesGetCounter) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return release.OpenObject(ctx, c.Store, key)
}

// TestEdgeRulesGetDirStoreStreams (Astra R2 P2, memory bound): a DirStore
// streams with no ETag, and the GET still never reads the object whole. It
// reads through Open alone (no Get), keeps only the capped prefix, and names
// the version it read by hashing that same stream, as DirStore's own ETag
// does. A small object answers 200 with the store's ETag; an object over
// the cap answers 502 with it, and a PUT on that ETag replaces it.
func TestEdgeRulesGetDirStoreStreams(t *testing.T) {
	fx, owner := edgeRulesOwner(t, "code-edgerules-dirstream")
	counter := &edgeRulesGetCounter{Store: fx.rel}
	fx.srv.cfg.Releases = counter
	key := edgerules.Key(fx.sqid, "titogo")
	etag, err := fx.rel.Put(context.Background(), key, []byte(`{"schema":1,"headers":["X-Tito-Partner-Brand"],"paths":[]}`), "")
	if err != nil {
		t.Fatal(err)
	}
	status, h, body := edgeRulesReq(t, fx, http.MethodGet, owner, "", nil)
	if status != http.StatusOK || h.Get("ETag") != etag {
		t.Fatalf("GET = %d ETag %q, want 200 with %q (%s)", status, h.Get("ETag"), etag, body)
	}
	big := []byte(`{"schema":1,"headers":[],"paths":[]}` + strings.Repeat(" ", 4*edgeRulesObjectMax))
	if etag, err = fx.rel.Put(context.Background(), key, big, etag); err != nil {
		t.Fatal(err)
	}
	status, h, body = edgeRulesReq(t, fx, http.MethodGet, owner, "", nil)
	if status != http.StatusBadGateway || h.Get("ETag") != etag {
		t.Fatalf("oversize GET = %d ETag %q, want 502 with %q (%s)", status, h.Get("ETag"), etag, body)
	}
	if n := counter.gets.Load(); n != 0 {
		t.Fatalf("the GET read the object whole with Get %d times", n)
	}
	status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":[],"paths":[]}`, map[string]string{"If-Match": etag})
	if status != http.StatusOK {
		t.Fatalf("replace the oversize object = %d %s", status, body)
	}
}

// edgeRulesInstance gives the fixture's titogo one instance record in
// region (a fleet's is "fleet/<name>").
func edgeRulesInstance(t *testing.T, fx *consoleFixture, host, region string) {
	t.Helper()
	if err := provision.CreateRecord(context.Background(), fx.rel, provision.Record{Schema: 1, Host: host, Slug: "acme",
		App: "titogo", Account: fx.sqid, Channel: "stable", Region: region, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

// TestEdgeRulesPutRefusesFleetApps (R2 dispositions C2): fleet boxes do not
// read edge rules in v1, so an app with an instance on one of the account's
// fleets cannot be given any. The PUT answers 409 with the approved
// api.reserved.fleet sentence, stores nothing and audits nothing. Clearing
// (both lists empty, or zero bytes) stays allowed, and an app whose
// instances are all off fleets is unaffected.
func TestEdgeRulesPutRefusesFleetApps(t *testing.T) {
	const want = `{"error":"titogo runs on a fleet, and reserved headers, private paths and CDN address headers don't work on fleets yet"}`
	t.Run("fleet", func(t *testing.T) {
		fx, owner := edgeRulesOwner(t, "code-edgerules-fleet")
		edgeRulesInstance(t, fx, "acme.go.tito.io", "ie")
		edgeRulesInstance(t, fx, "fleet.go.tito.io", "fleet/acme")
		for _, b := range []string{`{"headers":["X-Tito-Partner-Brand"]}`, `{"paths":["/__internal"]}`, `{"cdn_client_ip":true}`} {
			status, _, body := edgeRulesReq(t, fx, http.MethodPut, owner, b, map[string]string{"If-None-Match": "*"})
			if status != http.StatusConflict || strings.TrimSpace(body) != want {
				t.Errorf("%s on a fleet app = %d %s, want 409 %s", b, status, body, want)
			}
		}
		if _, _, err := fx.rel.Get(context.Background(), edgerules.Key(fx.sqid, "titogo")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the refused PUT stored the object (err %v)", err)
		}
		if n := edgeRulesAuditCount(t, fx); n != 0 {
			t.Fatalf("the refused PUT audited %d rows", n)
		}
		status, h, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":[],"paths":[]}`, map[string]string{"If-None-Match": "*"})
		if status != http.StatusOK {
			t.Fatalf("clear on a fleet app = %d %s, want 200", status, body)
		}
		status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, ``, map[string]string{"If-Match": h.Get("ETag")})
		if status != http.StatusOK {
			t.Fatalf("zero-byte clear on a fleet app = %d %s, want 200", status, body)
		}
	})
	t.Run("not on a fleet", func(t *testing.T) {
		fx, owner := edgeRulesOwner(t, "code-edgerules-nofleet")
		edgeRulesInstance(t, fx, "acme.go.tito.io", "ie")
		status, _, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"paths":["/__internal"]}`, map[string]string{"If-None-Match": "*"})
		if status != http.StatusOK {
			t.Fatalf("PUT on an app off fleets = %d %s, want 200", status, body)
		}
	})
}

// TestEdgeRulesPutRefusesLegacyFleetApps (Astra R3 P1-5): an instance
// placed on a fleet by an older build carries its placement only on its
// registry route (TestAppPlacementFallsBackToRouteWhenStoreEmpty's shape: no
// record, no placement column). The PUT refuses rules for it as for a
// record on a fleet, and clearing stays allowed. A forward row is never a
// legacy placement (legacyFleetFromRoutes), and another account's or
// another app's fleet row is not this app's, so neither refuses.
func TestEdgeRulesPutRefusesLegacyFleetApps(t *testing.T) {
	const want = `{"error":"titogo runs on a fleet, and reserved headers, private paths and CDN address headers don't work on fleets yet"}`
	t.Run("legacy route", func(t *testing.T) {
		fx, owner := edgeRulesOwner(t, "code-edgerules-legacy")
		reg := openTestReg(t, fx)
		if err := reg.Upsert(registry.Route{Host: "acme.go.tito.io", Kind: "instance", App: "titogo", Account: fx.sqid, Region: "fleet/pi"}); err != nil {
			t.Fatal(err)
		}
		for _, b := range []string{`{"headers":["X-Tito-Partner-Brand"]}`, `{"paths":["/__internal"]}`} {
			status, _, body := edgeRulesReq(t, fx, http.MethodPut, owner, b, map[string]string{"If-None-Match": "*"})
			if status != http.StatusConflict || strings.TrimSpace(body) != want {
				t.Errorf("%s on a legacy fleet app = %d %s, want 409 %s", b, status, body, want)
			}
		}
		if _, _, err := fx.rel.Get(context.Background(), edgerules.Key(fx.sqid, "titogo")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the refused PUT stored the object (err %v)", err)
		}
		if n := edgeRulesAuditCount(t, fx); n != 0 {
			t.Fatalf("the refused PUT audited %d rows", n)
		}
		status, h, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":[],"paths":[]}`, map[string]string{"If-None-Match": "*"})
		if status != http.StatusOK {
			t.Fatalf("clear on a legacy fleet app = %d %s, want 200", status, body)
		}
		status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, ``, map[string]string{"If-Match": h.Get("ETag")})
		if status != http.StatusOK {
			t.Fatalf("zero-byte clear on a legacy fleet app = %d %s, want 200", status, body)
		}
	})
	t.Run("forward and other rows", func(t *testing.T) {
		fx, owner := edgeRulesOwner(t, "code-edgerules-legacy-other")
		reg := openTestReg(t, fx)
		if err := reg.PutForward(registry.Route{Host: "fwd.go.tito.io", Kind: registry.KindForward, App: "titogo", Account: fx.sqid, Channel: "stable", Region: "fleet/pi"}); err != nil {
			t.Fatal(err)
		}
		for _, rt := range []registry.Route{
			{Host: "theirs.go.tito.io", Kind: "instance", App: "titogo", Account: "bac", Region: "fleet/theirs"},
			{Host: "sibling.go.tito.io", Kind: "instance", App: "shop", Account: fx.sqid, Region: "fleet/pi"},
		} {
			if err := reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
		}
		status, _, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"paths":["/__internal"]}`, map[string]string{"If-None-Match": "*"})
		if status != http.StatusOK {
			t.Fatalf("PUT with only a forward row and other apps' fleet rows = %d %s, want 200", status, body)
		}
	})
}

// TestEdgeRulesPutRefusesStoredFleetPlacementWithoutRegistry (Astra R4
// P1-5): a console with no route registry still reads the app's effective
// stored placement, as sizeAppPlacement does. An app placed on a fleet with
// no instance record yet is refused rules: 409 with the approved sentence,
// the stored object's ETag unchanged and no audit row. Clearing stays
// allowed.
func TestEdgeRulesPutRefusesStoredFleetPlacementWithoutRegistry(t *testing.T) {
	const want = `{"error":"titogo runs on a fleet, and reserved headers, private paths and CDN address headers don't work on fleets yet"}`
	fx, owner := edgeRulesOwner(t, "code-edgerules-stored-fleet")
	fx.srv.cfg.Registry = ""
	status, h, body := edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":[],"paths":[]}`, map[string]string{"If-None-Match": "*"})
	if status != http.StatusOK {
		t.Fatalf("first clear = %d %s, want 200", status, body)
	}
	etag := h.Get("ETag")
	audits := edgeRulesAuditCount(t, fx)
	if err := fx.st.SetAppPlacement(OpsAccountID, "titogo", "fleet/pi"); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{`{"headers":["X-Tito-Partner-Brand"]}`, `{"paths":["/__internal"]}`} {
		status, _, body := edgeRulesReq(t, fx, http.MethodPut, owner, b, map[string]string{"If-Match": etag})
		if status != http.StatusConflict || strings.TrimSpace(body) != want {
			t.Errorf("%s on an app placed on a fleet, no registry = %d %s, want 409 %s", b, status, body, want)
		}
	}
	if _, got := storedEdgeRules(t, fx); got != etag {
		t.Fatalf("the refused PUT changed the stored object's ETag: %q, was %q", got, etag)
	}
	if n := edgeRulesAuditCount(t, fx); n != audits {
		t.Fatalf("the refused PUT audited: %d rows, want %d", n, audits)
	}
	status, _, body = edgeRulesReq(t, fx, http.MethodPut, owner, `{"headers":[],"paths":[]}`, map[string]string{"If-Match": etag})
	if status != http.StatusOK {
		t.Fatalf("clear on an app placed on a fleet, no registry = %d %s, want 200", status, body)
	}
}
