package console

// The ledger CLI API (apiledger.go): the ONLY write path to ledgers/ from
// outside a box. The properties that matter, in the order they'd hurt if
// lost: the writer stamped on an entry is the AUTHENTICATED identity and
// nothing a client sent, every route is member-gated through apiAccountApp
// (so an unknown account and someone else's are the identical 404), and the
// caps — 64 KiB payload, 4 MiB blob, a validated ledger name — are enforced
// before anything touches the store.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/release"
)

// postBody is postJSON's raw-body cousin: these tests send bodies that are
// deliberately not round-trippable through json.Marshal (an oversize
// payload, a body carrying a field the server must ignore), and read the
// response as bytes so it can be decoded into a typed struct.
func postBody(t *testing.T, u, bearer, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, u, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, out
}

// ledgerFixture is a console with titogo claimed in the ops account and a
// MEMBER (not owner) token for it — member-level is exactly the gate this
// API grants, the same one promote uses.
func ledgerFixture(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	return fx, cliToken(t, fx, "alice@keymail.dev", code)
}

// TestAPILedgerAppendAndHead: an append round-trips through HEAD, and the
// writer on the stored entry is the token's identity — never anything the
// client put in the body (the request below tries to set one).
func TestAPILedgerAppendAndHead(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-append")

	status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", token,
		`{"payload":{"kg_central":1},"writer":"attacker@example.com"}`)
	if status != http.StatusOK {
		t.Fatalf("append = %d %s", status, out)
	}
	var a ledger.Appended
	if err := json.Unmarshal(out, &a); err != nil {
		t.Fatalf("append body %s: %v", out, err)
	}
	if a.Count != 1 || a.Key == "" || a.SHA256 == "" {
		t.Fatalf("append = %+v, want count 1 with a key and sha", a)
	}

	status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/head", token)
	if status != http.StatusOK {
		t.Fatalf("head = %d %s", status, body)
	}
	var h ledger.Head
	if err := json.Unmarshal([]byte(body), &h); err != nil {
		t.Fatalf("head body %s: %v", body, err)
	}
	if h.HeadKey != a.Key || h.HeadSHA256 != a.SHA256 || h.Count != 1 {
		t.Fatalf("head = %+v, want it to name the appended entry %+v", h, a)
	}

	// The writer is the token's identity, stamped server-side. The body's
	// own "writer" field must have gone nowhere.
	eb, _, err := fx.rel.Get(context.Background(), a.Key)
	if err != nil {
		t.Fatalf("stored entry %s: %v", a.Key, err)
	}
	var e ledger.Entry
	if err := json.Unmarshal(eb, &e); err != nil {
		t.Fatal(err)
	}
	if e.Writer != "alice@keymail.dev" {
		t.Fatalf("entry writer = %q, want the authenticated identity alice@keymail.dev (%+v)", e.Writer, e)
	}
	if bytes.Contains(eb, []byte("attacker@example.com")) {
		t.Fatalf("stored entry carries a client-supplied writer: %s", eb)
	}
}

// TestAPILedgerAuthz: no token is the same 401 every CLI door gives, and a
// non-member — whether the account is one they don't belong to or an app it
// never claimed — gets the byte-identical 404 apiAccountApp already
// produces, on the WRITE routes too.
func TestAPILedgerAuthz(t *testing.T) {
	fx, _ := ledgerFixture(t, "code-ledger-authz")

	status, _ := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", "",
		`{"payload":1}`)
	if status != http.StatusUnauthorized {
		t.Fatalf("append with no token = %d, want 401", status)
	}

	// (a) member of nothing, probing a real account+app.
	eve := cliToken(t, fx, "eve@keymail.dev", "code-ledger-eve")
	statusA, bodyA := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", eve,
		`{"payload":1}`)
	if statusA != http.StatusNotFound {
		t.Fatalf("append as non-member = %d, want 404", statusA)
	}
	// (b) member of bab, but an app it never claimed.
	if err := fx.st.AddMember(OpsAccountID, "frank@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	frank := cliToken(t, fx, "frank@keymail.dev", "code-ledger-frank")
	statusB, bodyB := postBody(t, fx.ts.URL+"/api/cli/apps/bab/ghost-app/ledgers/carbon/append", frank,
		`{"payload":1}`)
	if statusB != http.StatusNotFound {
		t.Fatalf("append against an unclaimed app = %d, want 404", statusB)
	}
	if !bytes.Equal(bodyA, bodyB) {
		t.Fatalf("the two refusals are not byte-identical:\n(a) %q\n(b) %q", bodyA, bodyB)
	}
	if string(bodyA) != "404 page not found\n" {
		t.Fatalf("refusal body = %q, want the stdlib http.NotFound output", bodyA)
	}

	// Nothing was written by any of the refused calls.
	if _, _, err := fx.rel.Get(context.Background(), ledger.HeadKey("bab", "titogo", "carbon")); err == nil {
		t.Fatalf("a ledger HEAD exists after only refused appends, want none")
	}

	// The read routes refuse identically.
	if st, body := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers", eve); st != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("list as non-member = %d %q, want the identical 404", st, body)
	}
	if st, body := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/head", eve); st != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("head as non-member = %d %q, want the identical 404", st, body)
	}
}

// TestAPILedgerRejects: a name that isn't a ledger name, and a payload over
// the 64 KiB cap, are both refused before anything lands in the store.
func TestAPILedgerRejects(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-rejects")

	// Bad ledger name in the path — uppercase and a space.
	status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/Not%20Valid/append", token,
		`{"payload":1}`)
	if status != http.StatusBadRequest {
		t.Fatalf("bad ledger name = %d %s, want 400", status, out)
	}
	// A traversal attempt in the name segment, which would otherwise become
	// bucket key segments.
	status, out = postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/..%2f..%2fetc/append", token,
		`{"payload":1}`)
	if status != http.StatusBadRequest && status != http.StatusNotFound {
		t.Fatalf("traversal ledger name = %d %s, want a refusal", status, out)
	}

	// Oversized payload: over the cap, but under MaxBytesReader's limit, so
	// this is the handler's own arithmetic refusing it, not the reader's.
	big := `{"payload":"` + strings.Repeat("x", ledger.MaxPayload) + `"}`
	status, out = postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", token, big)
	if status != http.StatusBadRequest && status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize payload = %d %s, want 400 or 413", status, out)
	}
	// Far oversized: MaxBytesReader cuts this one off.
	huge := `{"payload":"` + strings.Repeat("x", ledger.MaxPayload+64<<10) + `"}`
	status, out = postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", token, huge)
	if status != http.StatusBadRequest && status != http.StatusRequestEntityTooLarge {
		t.Fatalf("far-oversize payload = %d %s, want 400 or 413", status, out)
	}
	// A body with no payload at all.
	status, out = postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", token, `{}`)
	if status != http.StatusBadRequest {
		t.Fatalf("missing payload = %d %s, want 400", status, out)
	}

	// None of the refusals created a chain.
	if _, _, err := fx.rel.Get(context.Background(), ledger.HeadKey("bab", "titogo", "carbon")); err == nil {
		t.Fatalf("carbon HEAD exists after only refused appends, want none")
	}
}

// TestAPILedgerPublishAndList: the opt-in manifest round-trips, and the
// listing names both the manifest and the ledgers that actually exist —
// derived from the HEAD keys in the bucket, not from the manifest.
func TestAPILedgerPublishAndList(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-publish")

	// A write happens with NO manifest present: opt-in gates serving, not
	// writing (spec §2.3).
	if status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", token,
		`{"payload":{"n":1}}`); status != http.StatusOK {
		t.Fatalf("append before any publish = %d %s, want 200 (opt-in gates serving, not writing)", status, out)
	}

	// Before publishing, the manifest reads back null and the ledger is
	// still listed.
	status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers", token)
	if status != http.StatusOK {
		t.Fatalf("list before publish = %d %s", status, body)
	}
	var pre struct {
		Manifest *ledger.Manifest `json:"manifest"`
		Ledgers  []string         `json:"ledgers"`
	}
	if err := json.Unmarshal([]byte(body), &pre); err != nil {
		t.Fatalf("list body %s: %v", body, err)
	}
	if pre.Manifest != nil {
		t.Fatalf("manifest before publish = %+v, want null", pre.Manifest)
	}
	if len(pre.Ledgers) != 1 || pre.Ledgers[0] != "carbon" {
		t.Fatalf("ledgers before publish = %v, want [carbon]", pre.Ledgers)
	}

	status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/publish", token,
		`{"public":true,"ledgers":["carbon"],"title":"Titogo"}`)
	if status != http.StatusOK {
		t.Fatalf("publish = %d %s", status, out)
	}

	// A second entry and a blob under the same chain: the listing is
	// delimiter-aware, so neither the entries/ nor the blobs/ directory may
	// surface as a ledger name, however much history accrues.
	if status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", token,
		`{"payload":{"n":2}}`); status != http.StatusOK {
		t.Fatalf("second append = %d %s", status, out)
	}
	if _, err := fx.rel.Put(context.Background(),
		ledger.BlobKey("bab", "titogo", "carbon", strings.Repeat("a", 64)), []byte("x"), ""); err != nil {
		t.Fatal(err)
	}

	status, body = getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers", token)
	if status != http.StatusOK || !strings.Contains(body, `"carbon"`) {
		t.Fatalf("list = %d %s, want carbon among the ledgers", status, body)
	}
	var post struct {
		Manifest *ledger.Manifest `json:"manifest"`
		Ledgers  []string         `json:"ledgers"`
	}
	if err := json.Unmarshal([]byte(body), &post); err != nil {
		t.Fatalf("list body %s: %v", body, err)
	}
	if post.Manifest == nil || !post.Manifest.Public || post.Manifest.Title != "Titogo" ||
		len(post.Manifest.Ledgers) != 1 || post.Manifest.Ledgers[0] != "carbon" {
		t.Fatalf("manifest after publish = %+v, want the published one", post.Manifest)
	}
	if post.Manifest.Schema != ledger.Schema {
		t.Fatalf("manifest schema = %d, want %d (stamped server-side)", post.Manifest.Schema, ledger.Schema)
	}
	if len(post.Ledgers) != 1 || post.Ledgers[0] != "carbon" {
		t.Fatalf("ledgers = %v, want exactly [carbon] — entries/ and blobs/ are not ledgers", post.Ledgers)
	}

	// Publishing is a visibility change, so it leaves an audit line naming
	// who did it, the flag, and the ledgers — the same trail promote,
	// rollback and ship write to.
	events, err := fx.st.Events(OpsAccountID, "titogo", 10)
	if err != nil {
		t.Fatal(err)
	}
	var pub *Event
	for i := range events {
		if events[i].Action == "ledger-publish" {
			pub = &events[i]
		}
	}
	if pub == nil {
		t.Fatalf("events = %v, want a ledger-publish row", events)
	}
	if pub.Address != "alice@keymail.dev" {
		t.Fatalf("ledger-publish address = %q, want the authenticated identity", pub.Address)
	}
	if !strings.Contains(pub.Detail, "public=true") || !strings.Contains(pub.Detail, "carbon") ||
		!strings.Contains(pub.Detail, "(cli)") {
		t.Fatalf("ledger-publish detail = %q, want the flag, the ledgers and the CLI marker", pub.Detail)
	}

	// A manifest naming a ledger that isn't a ledger name is refused.
	if status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/publish", token,
		`{"public":true,"ledgers":["Not Valid"]}`); status != http.StatusBadRequest {
		t.Fatalf("publish with a bad ledger name = %d %s, want 400", status, out)
	}
}

// publishLedgers posts one publish call and decodes the RESULTING manifest
// the handler answers with — the shape a CLI needs in order to tell the user
// what is public now rather than what they just asked for.
func publishLedgers(t *testing.T, fx *consoleFixture, token, body string) (int, ledger.Manifest) {
	t.Helper()
	status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/publish", token, body)
	var m ledger.Manifest
	if status == http.StatusOK {
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatalf("publish body %s: %v", out, err)
		}
	}
	return status, m
}

// TestAPILedgerPublishIsAdditive is the defect this handler was written
// around: an app's manifest is a SET of published ledgers accrued over
// separate publish calls, and the edge reads that set as a per-ledger
// ALLOWLIST. A publish that replaced the whole manifest would silently
// unpublish every ledger the caller didn't name in this one call — while the
// CLI printed a success line — and would make publishing two ledgers
// impossible one call at a time.
func TestAPILedgerPublishIsAdditive(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-additive")

	status, m := publishLedgers(t, fx, token, `{"public":true,"ledgers":["carbon"],"title":"Titogo"}`)
	if status != http.StatusOK {
		t.Fatalf("first publish = %d", status)
	}
	if !m.Public || len(m.Ledgers) != 1 || m.Ledgers[0] != "carbon" || m.Title != "Titogo" {
		t.Fatalf("first publish = %+v", m)
	}

	// Publishing a SECOND ledger keeps the first, and an omitted title keeps
	// the stored one (a caller publishing one more chain is not asking to
	// erase the app's title).
	status, m = publishLedgers(t, fx, token, `{"public":true,"ledgers":["prompts"]}`)
	if status != http.StatusOK {
		t.Fatalf("second publish = %d", status)
	}
	if len(m.Ledgers) != 2 || m.Ledgers[0] != "carbon" || m.Ledgers[1] != "prompts" {
		t.Fatalf("second publish = %+v, want [carbon prompts] in order", m.Ledgers)
	}
	if m.Title != "Titogo" {
		t.Fatalf("title = %q, want the stored title preserved when the request omits one", m.Title)
	}

	// Re-publishing one that is already public is idempotent — no duplicate.
	if _, m = publishLedgers(t, fx, token, `{"public":true,"ledgers":["carbon"]}`); len(m.Ledgers) != 2 {
		t.Fatalf("re-publish = %+v, want no duplicate", m.Ledgers)
	}
	// A non-empty title replaces the stored one.
	if _, m = publishLedgers(t, fx, token, `{"public":true,"ledgers":["carbon"],"title":"Tito"}`); m.Title != "Tito" {
		t.Fatalf("title = %q, want the new one", m.Title)
	}

	// The store agrees with what the handler reported.
	stored, err := ledger.ReadManifest(context.Background(), fx.rel, "bab", "titogo")
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Ledgers) != 2 || stored.Title != "Tito" || !stored.Public {
		t.Fatalf("stored manifest = %+v, want it to match the reported state", stored)
	}
}

// TestAPILedgerUnpublishRemovesOne: unpublish is the mirror — it removes the
// named ledgers and flips public off ONLY when nothing is left. Unpublishing
// one of two chains must not take the other one dark.
func TestAPILedgerUnpublishRemovesOne(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-unpublish")

	if status, _ := publishLedgers(t, fx, token, `{"public":true,"ledgers":["carbon","prompts"],"title":"T"}`); status != http.StatusOK {
		t.Fatalf("publish = %d", status)
	}

	status, m := publishLedgers(t, fx, token, `{"public":false,"ledgers":["carbon"]}`)
	if status != http.StatusOK {
		t.Fatalf("unpublish = %d", status)
	}
	if !m.Public {
		t.Fatalf("unpublish of one of two = %+v, want public still true", m)
	}
	if len(m.Ledgers) != 1 || m.Ledgers[0] != "prompts" {
		t.Fatalf("unpublish left %v, want [prompts]", m.Ledgers)
	}

	// Unpublishing the last one empties the list AND flips public off, so
	// the app's own ledgers.json index stops serving too.
	status, m = publishLedgers(t, fx, token, `{"public":false,"ledgers":["prompts"]}`)
	if status != http.StatusOK {
		t.Fatalf("final unpublish = %d", status)
	}
	if m.Public || len(m.Ledgers) != 0 {
		t.Fatalf("final unpublish = %+v, want public:false and an empty list", m)
	}
	if m.Title != "T" {
		t.Fatalf("title = %q, want it kept — unpublishing is not forgetting", m.Title)
	}
}

// TestAPILedgerUnpublishWithoutManifest: unpublishing an app that never
// published is a no-op success, not a 404 and not a manifest conjured out of
// nothing.
func TestAPILedgerUnpublishWithoutManifest(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-unpublish-none")

	status, m := publishLedgers(t, fx, token, `{"public":false,"ledgers":["carbon"]}`)
	if status != http.StatusOK {
		t.Fatalf("unpublish with no manifest = %d, want 200", status)
	}
	if m.Public || len(m.Ledgers) != 0 {
		t.Fatalf("= %+v, want the zero manifest", m)
	}
	if _, _, err := fx.rel.Get(context.Background(), ledger.ManifestKey("bab", "titogo")); err == nil {
		t.Fatal("a no-op unpublish wrote a manifest, want none")
	}
}

// TestAPILedgerPublishTitleCap: the title is member-supplied text served
// publicly at ledgers.json, so it is bounded at the write door — the same
// place every other public-facing input on this API is bounded.
func TestAPILedgerPublishTitleCap(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-title")

	long := `{"public":true,"ledgers":["carbon"],"title":"` + strings.Repeat("t", 121) + `"}`
	status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/publish", token, long)
	if status != http.StatusBadRequest {
		t.Fatalf("oversize title = %d %s, want 400", status, out)
	}
	if !strings.Contains(string(out), "title too long") {
		t.Fatalf("refusal = %s, want it to name the cap", out)
	}
	if _, _, err := fx.rel.Get(context.Background(), ledger.ManifestKey("bab", "titogo")); err == nil {
		t.Fatal("a refused publish wrote a manifest")
	}

	// Exactly at the cap is fine, and surrounding whitespace is trimmed
	// rather than counted.
	at := strings.Repeat("t", 120)
	status, m := publishLedgers(t, fx, token, `{"public":true,"ledgers":["carbon"],"title":"  `+at+`  "}`)
	if status != http.StatusOK {
		t.Fatalf("title at the cap = %d, want 200", status)
	}
	if m.Title != at {
		t.Fatalf("title = %q, want it trimmed to the %d-byte value", m.Title, len(at))
	}
}

// TestAPILedgerPublishCountCap: the manifest became read-modify-write, which
// removed the implicit bound the 8 KiB request cap used to give a whole-value
// replace — names now ACCUMULATE. ledgers.json is member-supplied content
// served publicly at the edge, held in the edge's in-memory cache and
// linearly scanned on every ledger request, so the set is bounded at the
// write door, on the RESULTING manifest, like every other public-facing input
// here.
func TestAPILedgerPublishCountCap(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-count")

	names := make([]string, 0, maxLedgerCount)
	for i := range maxLedgerCount {
		names = append(names, fmt.Sprintf("l%d", i))
	}
	full, err := json.Marshal(map[string]any{"public": true, "ledgers": names, "title": "T"})
	if err != nil {
		t.Fatal(err)
	}
	status, m := publishLedgers(t, fx, token, string(full))
	if status != http.StatusOK {
		t.Fatalf("publish of %d ledgers = %d, want 200 (the cap is a ceiling, not a fence below it)", maxLedgerCount, status)
	}
	if len(m.Ledgers) != maxLedgerCount {
		t.Fatalf("published %d ledgers, want %d", len(m.Ledgers), maxLedgerCount)
	}

	// The one that would step over is refused as the caller's fault, and
	// nothing new is written: not the name, not the title that rode with it.
	status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/publish", token,
		`{"public":true,"ledgers":["overflow"],"title":"nope"}`)
	if status != http.StatusBadRequest {
		t.Fatalf("publish over the cap = %d %s, want 400", status, out)
	}
	if !strings.Contains(string(out), "too many public ledgers") {
		t.Fatalf("refusal = %s, want it to name the cap", out)
	}
	stored, err := ledger.ReadManifest(context.Background(), fx.rel, "bab", "titogo")
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Ledgers) != maxLedgerCount || slices.Contains(stored.Ledgers, "overflow") {
		t.Fatalf("stored manifest = %+v, want the refused publish to have written nothing", stored)
	}
	if stored.Title != "T" {
		t.Fatalf("title = %q, want the refused publish to have left it alone", stored.Title)
	}

	// Re-publishing one that is ALREADY on the list at the cap is fine — the
	// bound is on the resulting set, and that set does not grow.
	if status, m := publishLedgers(t, fx, token, `{"public":true,"ledgers":["l0"]}`); status != http.StatusOK ||
		len(m.Ledgers) != maxLedgerCount {
		t.Fatalf("idempotent re-publish at the cap = %d %+v, want 200 and no growth", status, m.Ledgers)
	}

	// And the way back down is never blocked: an app that hit the cap must
	// still be able to unpublish.
	status, m = publishLedgers(t, fx, token, `{"public":false,"ledgers":["l0"]}`)
	if status != http.StatusOK {
		t.Fatalf("unpublish at the cap = %d, want 200", status)
	}
	if len(m.Ledgers) != maxLedgerCount-1 || slices.Contains(m.Ledgers, "l0") {
		t.Fatalf("unpublish at the cap left %v", m.Ledgers)
	}
}

// TestAPILedgerHeadMissing: a ledger that was never written is the same
// stdlib 404 as an app you can't see — there is nothing to distinguish.
func TestAPILedgerHeadMissing(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-head-missing")

	status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/nothing-here/head", token)
	if status != http.StatusNotFound {
		t.Fatalf("head of an unwritten ledger = %d %q, want 404", status, body)
	}
}

// TestAPILedgerBlob: raw bytes upload content-addressed, the returned sha
// is what the bytes hash to, and a re-upload of the same bytes is the same
// answer.
func TestAPILedgerBlob(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-blob")

	req, err := http.NewRequest(http.MethodPost,
		fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/prompts/blobs",
		bytes.NewReader([]byte("corpus")))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("blob = %d %s", res.StatusCode, raw)
	}
	var out struct {
		SHA256 string `json:"sha256"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("blob body %s: %v", raw, err)
	}
	want := ledger.SHA256Hex([]byte("corpus"))
	if out.SHA256 != want {
		t.Fatalf("blob sha256 = %q, want %q (computed from the bytes sent)", out.SHA256, want)
	}
	stored, _, err := fx.rel.Get(context.Background(), ledger.BlobKey("bab", "titogo", "prompts", want))
	if err != nil {
		t.Fatalf("stored blob: %v", err)
	}
	if !bytes.Equal(stored, []byte("corpus")) {
		t.Fatalf("stored blob = %q, want the bytes sent", stored)
	}

	// A bad ledger name in the path refuses before the body is read.
	if status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/Not%20Valid/blobs", token,
		"corpus"); status != http.StatusBadRequest {
		t.Fatalf("blob with a bad ledger name = %d %s, want 400", status, out)
	}
}

// TestAPILedgerWritesAreRateLimited: every WRITE door here passes the same
// write budget its promote/rollback/new-account siblings do, keyed on the
// address. Without it, the one API that appends an object per call is the
// one API with no bound on how fast a token can fill a bucket.
func TestAPILedgerWritesAreRateLimited(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-ratelimit")

	limited := false
	for i := 0; i < cliWriteBurst+3; i++ {
		status, _ := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", token,
			`{"payload":{"n":1}}`)
		if status == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatalf("append was never rate-limited in %d attempts", cliWriteBurst+3)
	}

	// The budget is shared across the write doors — an exhausted address
	// cannot simply switch verb. (Same limiter, same key: this is what
	// proves publish and blobs pass it too, not just append.)
	if status, _ := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/publish", token,
		`{"public":true,"ledgers":["carbon"]}`); status != http.StatusTooManyRequests {
		t.Fatalf("publish on an exhausted budget = %d, want 429", status)
	}
	req, err := http.NewRequest(http.MethodPost,
		fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/prompts/blobs", bytes.NewReader([]byte("corpus")))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("blob on an exhausted budget = %d, want 429", res.StatusCode)
	}

	// The READ doors are unlimited, like their read-only siblings — an
	// exhausted write budget must not blind a CLI to what it already wrote.
	if status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers", token); status != http.StatusOK {
		t.Fatalf("list on an exhausted write budget = %d %s, want 200", status, body)
	}
	if status, _ := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/head", token); status != http.StatusOK {
		t.Fatalf("head on an exhausted write budget = %d, want 200", status)
	}
}

// casStore loses every HEAD race, the way a chain under more concurrent
// writers than the retry loop can outlast behaves.
type casStore struct{ release.Store }

func (c casStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if strings.HasSuffix(key, "/HEAD.json") || strings.HasSuffix(key, "/ledgers.json") {
		return "", release.ErrCASConflict
	}
	return c.Store.Put(ctx, key, body, ifMatch)
}

// brokenStore is a bucket the console cannot reach, whose error text is
// exactly the kind that must never reach a client.
type brokenStore struct{ release.Store }

const brokenStoreErr = "AccessDenied: s3://carlos-prod-secret-bucket/ledgers request id ABC123"

func (b brokenStore) Put(context.Context, string, []byte, string) (string, error) {
	return "", errors.New(brokenStoreErr)
}

func (b brokenStore) ListDirs(context.Context, string) ([]string, error) {
	return nil, errors.New(brokenStoreErr)
}

// Get fails too, because a bucket the console cannot reach cannot be read
// either — and the READ door has to answer that the same way the write
// doors do. It must NOT be os.ErrNotExist: "there is nothing here" is a
// 404, and a bucket that is refusing us is not the same fact.
func (b brokenStore) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", errors.New(brokenStoreErr)
}

// TestAPILedgerStoreFailureStatuses: a failure that is not the caller's
// fault must not be reported as if it were. Contention is retry-worthy
// (503), a broken bucket is not (500), and neither answer may echo the
// store's own error text — bucket names and request ids are for the log.
func TestAPILedgerStoreFailureStatuses(t *testing.T) {
	t.Run("contention is 503", func(t *testing.T) {
		fx, token := ledgerFixture(t, "code-ledger-busy")
		fx.srv.cfg.Releases = casStore{fx.rel}

		status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", token,
			`{"payload":{"n":1}}`)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("append under total contention = %d %s, want 503", status, out)
		}
		if !strings.Contains(string(out), "try again") {
			t.Fatalf("contention error = %s, want it to invite a retry", out)
		}
		if strings.Contains(string(out), "CAS") || strings.Contains(string(out), "HEAD.json") {
			t.Fatalf("contention error leaks store internals: %s", out)
		}
		// Publish's own lost race is the same retry-worthy answer.
		if status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/publish", token,
			`{"public":true,"ledgers":["carbon"]}`); status != http.StatusServiceUnavailable {
			t.Fatalf("publish under total contention = %d %s, want 503", status, out)
		}
	})

	t.Run("a broken bucket is 500 and says nothing", func(t *testing.T) {
		fx, token := ledgerFixture(t, "code-ledger-broken")
		fx.srv.cfg.Releases = brokenStore{fx.rel}

		type answer struct {
			what   string
			status int
			body   string
		}
		appendStatus, appendBody := postBody(t,
			fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", token, `{"payload":{"n":1}}`)
		publishStatus, publishBody := postBody(t,
			fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/publish", token, `{"public":true,"ledgers":["carbon"]}`)
		listStatus, listBody := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers", token)
		// The read door is the fourth: a broken bucket is a 500 there too,
		// and specifically NOT the 404 a chain nobody has written yet gets.
		// Answering "no such ledger" to "we could not reach the store" is
		// how an accrual tool comes to believe a chain is empty.
		entriesStatus, entriesBody := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/entries", token)
		cases := []answer{
			{"append", appendStatus, string(appendBody)},
			{"publish", publishStatus, string(publishBody)},
			{"list", listStatus, listBody},
			{"entries", entriesStatus, entriesBody},
		}

		for _, c := range cases {
			if c.status != http.StatusInternalServerError {
				t.Errorf("%s against a broken bucket = %d %s, want 500", c.what, c.status, c.body)
			}
			if strings.Contains(c.body, "AccessDenied") ||
				strings.Contains(c.body, "carlos-prod-secret-bucket") ||
				strings.Contains(c.body, "ABC123") {
				t.Errorf("%s leaked the store's error text to the client: %s", c.what, c.body)
			}
		}
	})
}

// ---- the chain read door -------------------------------------------------
//
// GET .../ledgers/{ledger}/entries is the one door an accrual tool has: it
// runs on a contributor machine with NO bucket credentials, and it must be
// able to see what it already appended before it appends again. Everything
// it returns has been walked by ledger.Walk — re-hashed, prefix-pinned, and
// checked to name this ledger — because a dedup decision made on unchecked
// bytes is not a dedup decision.

// ledgerEntriesPage is the read door's response shape, decoded.
type ledgerEntriesPage struct {
	Entries []ledger.Step  `json:"entries"`
	Next    *ledger.Cursor `json:"next"`
	Count   int            `json:"count"`
}

// appendN puts n entries on carbon through the API, so the chain under test
// is one the write door actually produced.
func appendN(t *testing.T, fx *consoleFixture, token string, n int) {
	t.Helper()
	for i := range n {
		status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", token,
			fmt.Sprintf(`{"payload":{"i":%d}}`, i))
		if status != http.StatusOK {
			t.Fatalf("append %d = %d %s", i, status, out)
		}
	}
}

func getEntries(t *testing.T, fx *consoleFixture, token, query string) (int, string, ledgerEntriesPage) {
	t.Helper()
	status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/entries"+query, token)
	var page ledgerEntriesPage
	if status == http.StatusOK {
		if err := json.Unmarshal([]byte(body), &page); err != nil {
			t.Fatalf("entries body %s: %v", body, err)
		}
	}
	return status, body, page
}

// TestAPILedgerEntriesWalksBackFromHead: no cursor means start at HEAD,
// newest first, and every entry carries the key and sha it was verified
// against — the two halves a caller needs to resume.
func TestAPILedgerEntriesWalksBackFromHead(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-entries")
	appendN(t, fx, token, 3)

	status, body, page := getEntries(t, fx, token, "")
	if status != http.StatusOK {
		t.Fatalf("entries = %d %s", status, body)
	}
	if page.Count != 3 || len(page.Entries) != 3 {
		t.Fatalf("page = %+v, want 3 entries and count 3", page)
	}
	if string(page.Entries[0].Entry.Payload) != `{"i":2}` {
		t.Fatalf("first entry payload = %s, want the newest {\"i\":2}", page.Entries[0].Entry.Payload)
	}
	if page.Next != nil {
		t.Fatalf("next = %+v after walking a 3-entry chain in one page, want null", page.Next)
	}
	// Every sha returned is the sha of the stored bytes — the door hands
	// back nothing it did not re-hash.
	for _, s := range page.Entries {
		stored, _, err := fx.rel.Get(context.Background(), s.Key)
		if err != nil {
			t.Fatalf("stored %s: %v", s.Key, err)
		}
		if ledger.SHA256Hex(stored) != s.SHA256 {
			t.Fatalf("entry %s carries sha %s, stored bytes hash to %s", s.Key, s.SHA256, ledger.SHA256Hex(stored))
		}
		if s.Entry.Writer != "alice@keymail.dev" {
			t.Fatalf("entry writer = %q, want the authenticated identity", s.Entry.Writer)
		}
	}
}

// TestAPILedgerEntriesPagesWithCursor: limit bounds the page, next names
// where to resume, and resuming from it sees the rest exactly once.
func TestAPILedgerEntriesPagesWithCursor(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-entries-page")
	appendN(t, fx, token, 4)

	status, body, first := getEntries(t, fx, token, "?limit=2")
	if status != http.StatusOK {
		t.Fatalf("entries = %d %s", status, body)
	}
	if first.Count != 2 || first.Next == nil {
		t.Fatalf("first page = %+v, want 2 entries and a cursor", first)
	}

	q := "?from=" + url.QueryEscape(first.Next.Key) + "&from_sha256=" + url.QueryEscape(first.Next.SHA256) + "&limit=2"
	status, body, second := getEntries(t, fx, token, q)
	if status != http.StatusOK {
		t.Fatalf("resumed entries = %d %s", status, body)
	}
	if second.Count != 2 || second.Next != nil {
		t.Fatalf("second page = %+v, want the last 2 entries and a null cursor", second)
	}

	var seen []string
	for _, s := range append(append([]ledger.Step{}, first.Entries...), second.Entries...) {
		seen = append(seen, string(s.Entry.Payload))
	}
	want := `{"i":3},{"i":2},{"i":1},{"i":0}`
	if strings.Join(seen, ",") != want {
		t.Fatalf("paged walk saw %v, want %s", seen, want)
	}
}

// TestAPILedgerEntriesRejectsBadLimit: the limit a client sends is the work
// the console does, so it is bounded here — zero, negative, past MaxWalk and
// non-numeric are all the caller's 400, never a silent substitution.
func TestAPILedgerEntriesRejectsBadLimit(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-entries-limit")
	appendN(t, fx, token, 1)

	for _, q := range []string{"?limit=0", "?limit=-1", "?limit=abc",
		fmt.Sprintf("?limit=%d", ledger.MaxWalk+1)} {
		if status, body, _ := getEntries(t, fx, token, q); status != http.StatusBadRequest {
			t.Errorf("entries%s = %d %s, want 400", q, status, body)
		}
	}
	if status, body, _ := getEntries(t, fx, token, fmt.Sprintf("?limit=%d", ledger.MaxWalk)); status != http.StatusOK {
		t.Fatalf("entries at the cap itself = %d %s, want 200", status, body)
	}
}

// TestAPILedgerEntriesRequiresCursorSHA: a key with no sha is a request to
// return bytes with nothing to check them against. Refused — and so is a sha
// with no key, which is the same mistake from the other end.
func TestAPILedgerEntriesRequiresCursorSHA(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-entries-cursor")
	appendN(t, fx, token, 2)

	status, body, page := getEntries(t, fx, token, "")
	if status != http.StatusOK {
		t.Fatalf("entries = %d %s", status, body)
	}
	key := page.Entries[0].Key

	if status, body, _ := getEntries(t, fx, token, "?from="+url.QueryEscape(key)); status != http.StatusBadRequest {
		t.Errorf("from with no from_sha256 = %d %s, want 400", status, body)
	}
	if status, body, _ := getEntries(t, fx, token, "?from_sha256="+page.Entries[0].SHA256); status != http.StatusBadRequest {
		t.Errorf("from_sha256 with no from = %d %s, want 400", status, body)
	}

	// A cursor pointing at an object outside this ledger's own entries/ is
	// the CALLER's mistake, not a broken bucket: ledger.Walk refuses to
	// follow it either way, but a 500 "could not reach the ledger store"
	// would be a lie about whose fault it is and what to do about it.
	foreign := "?from=" + url.QueryEscape(ledger.Prefix("bab", "titogo", "iron")+"entries/x.json") +
		"&from_sha256=" + strings.Repeat("a", 64)
	if status, body, _ := getEntries(t, fx, token, foreign); status != http.StatusBadRequest {
		t.Errorf("a cursor outside this ledger = %d %s, want 400", status, body)
	}
}

// TestAPILedgerEntries404sUnknownChain: a ledger nothing was ever appended
// to is the same bare 404 head gives — there is nothing to distinguish, and
// nothing that should be.
func TestAPILedgerEntries404sUnknownChain(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-entries-missing")

	status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/nothing-here/entries", token)
	if status != http.StatusNotFound {
		t.Fatalf("entries of an unwritten ledger = %d %q, want 404", status, body)
	}
	if body != "404 page not found\n" {
		t.Fatalf("refusal body = %q, want the stdlib http.NotFound output", body)
	}
	// A ledger name that isn't one never reaches the store.
	if status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/Not%20Valid/entries", token); status != http.StatusBadRequest {
		t.Fatalf("entries with a bad ledger name = %d %s, want 400", status, body)
	}
}

// TestAPILedgerEntriesIdentical404ForForeignApp: the read door is gated by
// apiAccountApp like every other route here, so a non-member's refusal is
// byte-identical to a real chain's absence. A read door that answered
// differently would be the probe oracle the write doors are not.
func TestAPILedgerEntriesIdentical404ForForeignApp(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-entries-authz")
	appendN(t, fx, token, 1)

	eve := cliToken(t, fx, "eve@keymail.dev", "code-ledger-entries-eve")
	statusA, bodyA := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/entries", eve)
	if statusA != http.StatusNotFound {
		t.Fatalf("entries as a non-member = %d %q, want 404", statusA, bodyA)
	}
	statusB, bodyB := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/nothing-here/entries", token)
	if statusB != http.StatusNotFound {
		t.Fatalf("entries of an absent chain = %d %q, want 404", statusB, bodyB)
	}
	if bodyA != bodyB {
		t.Fatalf("the two refusals differ:\n(non-member) %q\n(absent chain) %q", bodyA, bodyB)
	}
	// No token at all is the 401 every CLI door gives.
	if status, _ := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/entries", ""); status != http.StatusUnauthorized {
		t.Fatalf("entries with no token = %d, want 401", status)
	}
}

// TestAPILedgerEntriesIgnoresPublicFlag: this is a MEMBER door, not a public
// one. Accrual must read a chain that was never published — the opt-in
// manifest gates SERVING at the edge, never a member's own read (spec §2.3).
func TestAPILedgerEntriesIgnoresPublicFlag(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-entries-private")
	appendN(t, fx, token, 1)

	// Nothing published: no ledgers.json exists at all.
	if _, _, err := fx.rel.Get(context.Background(), ledger.ManifestKey("bab", "titogo")); err == nil {
		t.Fatal("the fixture published a manifest — this test needs an unpublished app")
	}
	status, body, page := getEntries(t, fx, token, "")
	if status != http.StatusOK {
		t.Fatalf("entries on an unpublished chain = %d %s, want 200", status, body)
	}
	if page.Count != 1 {
		t.Fatalf("page = %+v, want the one appended entry", page)
	}

	// Explicitly unpublished is the same: the flag governs the edge, not this.
	if status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/publish", token,
		`{"public":false,"ledgers":["carbon"]}`); status != http.StatusOK {
		t.Fatalf("unpublish = %d %s", status, out)
	}
	if status, body, page := getEntries(t, fx, token, ""); status != http.StatusOK || page.Count != 1 {
		t.Fatalf("entries after an unpublish = %d %s (%+v), want 200 with the entry", status, body, page)
	}

	// And the read door carries no write budget, exactly like head/list.
	for range 40 {
		if status, _, _ := getEntries(t, fx, token, ""); status != http.StatusOK {
			t.Fatalf("entries became %d under repeated reads — the read door must be unlimited", status)
		}
	}
}

// TestAPILedgerEntriesRespectsByteBudget: limit is not the only bound. A
// page of 200 entries at the payload cap is ~13 MiB of response body nobody
// asked for, so ledger.Walk stops at MaxWalkBytes too — and the read door
// hands back the short page with the cursor to resume from, exactly as it
// does for a page cut short by limit.
func TestAPILedgerEntriesRespectsByteBudget(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-budget")

	// Written straight to the store rather than through the append door: the
	// per-person write budget is 30 requests a window and this chain needs
	// more entries than that, and the door under test here is the READ one.
	const n, pad = 40, 60000
	filler := strings.Repeat("x", pad)
	for i := range n {
		p := json.RawMessage(fmt.Sprintf(`{"i":%d,"pad":%q}`, i, filler))
		if _, err := ledger.Append(context.Background(), fx.rel, "bab", "titogo", "carbon",
			"alice@keymail.dev", p, time.Now); err != nil {
			t.Fatal(err)
		}
	}

	status, body := getRaw(t, fx.ts.URL+
		fmt.Sprintf("/api/cli/apps/bab/titogo/ledgers/carbon/entries?limit=%d", ledger.MaxWalk), token)
	if status != http.StatusOK {
		t.Fatalf("entries = %d %s", status, body)
	}
	var page ledgerEntriesPage
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatalf("entries body: %v", err)
	}
	if page.Count == 0 || page.Count >= n {
		t.Fatalf("count = %d of %d entries at limit %d, want a page cut short by the byte budget",
			page.Count, n, ledger.MaxWalk)
	}
	if page.Next == nil {
		t.Fatal("next = null on a page that stopped short of genesis — a client would believe it had the whole chain")
	}
	if len(body) > ledger.MaxWalkBytes+1<<20 {
		t.Fatalf("response body is %d bytes, want it bounded near the %d budget", len(body), ledger.MaxWalkBytes)
	}
}

// alteringStore answers reads with bytes the chain never hashed — the shape
// of every real corruption, whether a hand-edited object or a half-written
// upload. Only the entries are altered; HEAD still parses, so the failure is
// the walk's re-hash and not a missing object.
type alteringStore struct{ release.Store }

func (a alteringStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	b, etag, err := a.Store.Get(ctx, key)
	if err == nil && strings.Contains(key, "/entries/") {
		b = append(append([]byte{}, b...), ' ')
	}
	return b, etag, err
}

// TestAPILedgerEntriesChainIntegrityFailureIs500AndNamesTheProblem: a member
// reading their own app's chain is entitled to know the difference between
// "we could not reach the store" and "the store answered and the answer was
// wrong" — while still learning no key, no sha, no bucket and no request id.
// It stays a 500: it is not the caller's fault, and it is not retry-worthy.
func TestAPILedgerEntriesChainIntegrityFailureIs500AndNamesTheProblem(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-tampered")
	appendN(t, fx, token, 2)
	fx.srv.cfg.Releases = alteringStore{fx.rel}

	status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/entries", token)
	if status != http.StatusInternalServerError {
		t.Fatalf("entries over a tampered chain = %d %s, want 500", status, body)
	}
	if !strings.Contains(body, "failed verification") {
		t.Fatalf("body = %s, want it to say the chain failed verification rather than that the store was unreachable", body)
	}
	if strings.Contains(body, "could not reach") {
		t.Fatalf("body = %s, want the integrity answer, not the generic store one", body)
	}
	for _, leak := range []string{"entries/", "sha", "ledgers/bab"} {
		if strings.Contains(body, leak) {
			t.Fatalf("body = %s, want no store internals (%q leaked)", body, leak)
		}
	}
}

// TestAPILedgerAppendCorruptHeadIsChainFailureNot500Retry: the WRITE door has
// the same distinction to make as the read door, and more at stake. A HEAD
// the store answers with but that does not parse is corruption; answering
// "could not reach the ledger store" tells a writer to retry, and a retry
// against an unparseable HEAD retries forever.
func TestAPILedgerAppendCorruptHeadIsChainFailureNot500Retry(t *testing.T) {
	fx, token := ledgerFixture(t, "code-ledger-badhead")
	appendN(t, fx, token, 1)
	headKey := ledger.HeadKey("bab", "titogo", "carbon")
	_, etag, err := fx.rel.Get(context.Background(), headKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), headKey, []byte("{not a head"), etag); err != nil {
		t.Fatal(err)
	}

	status, out := postBody(t, fx.ts.URL+"/api/cli/apps/bab/titogo/ledgers/carbon/append", token,
		`{"payload":{"n":1}}`)
	if status != http.StatusInternalServerError {
		t.Fatalf("append against a corrupt HEAD = %d %s, want 500", status, out)
	}
	if !strings.Contains(string(out), "failed verification") {
		t.Fatalf("body = %s, want the chain-verification answer — a writer told to retry an unparseable HEAD retries forever", out)
	}
	if strings.Contains(string(out), "could not reach") || strings.Contains(string(out), "try again") {
		t.Fatalf("body = %s, want no invitation to retry", out)
	}
	for _, leak := range []string{"HEAD.json", "ledgers/bab"} {
		if strings.Contains(string(out), leak) {
			t.Fatalf("body = %s, want no store internals (%q leaked)", out, leak)
		}
	}
}
