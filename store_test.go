// Tests for `carlos store` (issue #55): the wire shape the four apiSession
// methods send (request body/method/path, matching apistore_test.go's server
// side), the honesty rules the print* functions must follow (create/status/
// grant/rotate — no line claims a box has converged), and the two ways the
// verb refuses before it ever dials anything (no -app, direct bucket mode) —
// driven through the real binary via carlosTestEnv + a scratch cmd.Dir, the
// same isolation restart_test.go's refusal tests use.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

// ---- apiSession.store* wire shape -------------------------------------------

// TestAPISessionStoreCreateWireShape pins handleAPIStoreCreate's contract: a
// bearer POST to .../store, and — the review-tested case — a bare create
// (no -env-prefix) sends the literal `{}` body, never a key with an empty
// string value, since the door treats an ABSENT key and an empty one the
// same way but a differently-shaped body is still the wrong thing to send.
func TestAPISessionStoreCreateWireShape(t *testing.T) {
	var gotPath, gotMethod, gotAuth, gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod, gotAuth = r.URL.RequestURI(), r.Method, r.Header.Get("Authorization")
		body := new(bytes.Buffer)
		body.ReadFrom(r.Body)
		gotBody = body.String()
		json.NewEncoder(w).Encode(map[string]any{
			"app": "keymail", "backend": "aws",
			"declared":       map[string]any{"env_prefix": "CARLOS_STORE", "at": "2026-08-10T12:00:00Z", "by": "a@keymail.dev"},
			"grant":          nil,
			"provisioned":    nil,
			"env_names":      []string{"CARLOS_STORE_BUCKET", "CARLOS_STORE_REGION"},
			"pending_finish": false,
			"missing_vars":   []string{},
		})
	}))
	defer ts.Close()

	res, err := newTestSession(ts.URL).storeCreate(context.Background(), apiAcct{Seg: "keymail-team"}, "keymail", "")
	if err != nil {
		t.Fatalf("storeCreate: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %s, want POST", gotMethod)
	}
	if gotPath != "/api/cli/apps/keymail-team/keymail/store" {
		t.Fatalf("path = %s", gotPath)
	}
	if gotAuth != "Bearer cli-token" {
		t.Fatalf("auth = %q", gotAuth)
	}
	if strings.TrimSpace(gotBody) != "{}" {
		t.Fatalf("body = %q, want the bare {} a default create sends", gotBody)
	}
	if res.App != "keymail" || res.Backend != "aws" {
		t.Fatalf("result = %+v, want the console's echo", res)
	}
	if res.Declared == nil || res.Declared.EnvPrefix != "CARLOS_STORE" {
		t.Fatalf("Declared = %+v, want the echoed prefix", res.Declared)
	}
}

// TestAPISessionStoreCreateSendsChosenPrefix pins the other half: a chosen
// -env-prefix travels verbatim, not silently defaulted client-side (the
// server owns the default, per handleAPIStoreCreate's own doc comment).
func TestAPISessionStoreCreateSendsChosenPrefix(t *testing.T) {
	var gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		body.ReadFrom(r.Body)
		gotBody = body.String()
		json.NewEncoder(w).Encode(map[string]any{
			"app": "keymail", "backend": "aws",
			"declared":       map[string]any{"env_prefix": "TITO_S3", "at": "2026-08-10T12:00:00Z", "by": "a@keymail.dev"},
			"env_names":      []string{"TITO_S3_BUCKET"},
			"pending_finish": false,
			"missing_vars":   []string{},
		})
	}))
	defer ts.Close()

	if _, err := newTestSession(ts.URL).storeCreate(context.Background(), apiAcct{Seg: "acct"}, "keymail", "TITO_S3"); err != nil {
		t.Fatalf("storeCreate: %v", err)
	}
	var sent struct {
		EnvPrefix string `json:"env_prefix"`
	}
	if err := json.Unmarshal([]byte(gotBody), &sent); err != nil || sent.EnvPrefix != "TITO_S3" {
		t.Fatalf("body = %q, want env_prefix TITO_S3", gotBody)
	}
}

// TestAPISessionStoreGetWireShape pins handleAPIStoreGet's contract: a GET
// to the same .../store path, decoding the full reply including drift and
// pending-finish.
func TestAPISessionStoreGetWireShape(t *testing.T) {
	var gotPath, gotMethod string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.RequestURI(), r.Method
		json.NewEncoder(w).Encode(map[string]any{
			"app": "keymail", "backend": "aws",
			"declared":       map[string]any{"env_prefix": "CARLOS_STORE", "at": "2026-08-10T12:00:00Z", "by": "a@keymail.dev"},
			"grant":          map[string]any{"backend": "aws", "at": "2026-08-10T12:01:00Z", "by": "ops@keymail.dev"},
			"provisioned":    map[string]any{"bucket": "b1", "region": "eu-west-1", "iam_user": "u1", "user_arn": "arn:aws:iam::1:user/u1", "key_id": "AKIA1", "at": "2026-08-10T12:02:00Z"},
			"env_names":      []string{"CARLOS_STORE_BUCKET", "CARLOS_STORE_REGION", "CARLOS_STORE_ACCESS_KEY", "CARLOS_STORE_SECRET_KEY"},
			"pending_finish": true,
			"missing_vars":   []string{"CARLOS_STORE_SECRET_KEY"},
		})
	}))
	defer ts.Close()

	res, err := newTestSession(ts.URL).storeGet(context.Background(), apiAcct{Seg: "acct"}, "keymail")
	if err != nil {
		t.Fatalf("storeGet: %v", err)
	}
	if gotMethod != http.MethodGet || gotPath != "/api/cli/apps/acct/keymail/store" {
		t.Fatalf("method/path = %s %s, want GET .../store", gotMethod, gotPath)
	}
	if !res.PendingFinish {
		t.Fatal("PendingFinish = false, want true")
	}
	if len(res.MissingVars) != 1 || res.MissingVars[0] != "CARLOS_STORE_SECRET_KEY" {
		t.Fatalf("MissingVars = %v, want the one undelivered var", res.MissingVars)
	}
	if res.Provisioned == nil || res.Provisioned.KeyID != "AKIA1" {
		t.Fatalf("Provisioned = %+v, want the echoed key id", res.Provisioned)
	}
}

// TestAPISessionStoreGetNotDeclaredSurfacesServerText pins the real (not
// byte-identical-membership) 404 handleAPIStoreGet answers once membership
// is already proven: "no store is declared" reaches the terminal verbatim.
func TestAPISessionStoreGetNotDeclaredSurfacesServerText(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"error": "no store is declared for this app — run `carlos store create`"})
	}))
	defer ts.Close()

	_, err := newTestSession(ts.URL).storeGet(context.Background(), apiAcct{Seg: "acct"}, "keymail")
	if err == nil || !strings.Contains(err.Error(), "no store is declared") {
		t.Fatalf("storeGet 404 = %v, want the server's own text", err)
	}
}

// TestAPISessionStoreGrantWireShape pins handleAPIStoreGrant's contract: a
// POST to .../store/grant, and — the review-tested case — a bare grant (no
// -bucket) sends `{}`.
func TestAPISessionStoreGrantWireShape(t *testing.T) {
	var gotPath, gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		body := new(bytes.Buffer)
		body.ReadFrom(r.Body)
		gotBody = body.String()
		json.NewEncoder(w).Encode(map[string]any{
			"app": "keymail", "backend": "aws",
			"provisioned":    map[string]any{"bucket": "carlos-keymail-abc", "region": "eu-west-1", "iam_user": "carlos-keymail", "user_arn": "arn:aws:iam::1:user/carlos-keymail", "key_id": "AKIA1", "at": "2026-08-10T12:02:00Z"},
			"env_names":      []string{"CARLOS_STORE_BUCKET"},
			"pending_finish": false,
			"missing_vars":   []string{},
		})
	}))
	defer ts.Close()

	res, err := newTestSession(ts.URL).storeGrant(context.Background(), apiAcct{Seg: "acct"}, "keymail", "", apiStoreCredential{})
	if err != nil {
		t.Fatalf("storeGrant: %v", err)
	}
	if gotPath != "/api/cli/apps/acct/keymail/store/grant" {
		t.Fatalf("path = %q, want the grant door", gotPath)
	}
	if strings.TrimSpace(gotBody) != "{}" {
		t.Fatalf("body = %q, want the bare {} a default grant sends", gotBody)
	}
	if res.Provisioned == nil || res.Provisioned.Bucket != "carlos-keymail-abc" {
		t.Fatalf("Provisioned = %+v, want the minted bucket echoed", res.Provisioned)
	}
}

// TestAPISessionStoreGrantSendsChosenBucket pins the adopt case: a -bucket
// travels verbatim in the request body.
func TestAPISessionStoreGrantSendsChosenBucket(t *testing.T) {
	var gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		body.ReadFrom(r.Body)
		gotBody = body.String()
		json.NewEncoder(w).Encode(map[string]any{"app": "keymail", "env_names": []string{}, "missing_vars": []string{}})
	}))
	defer ts.Close()

	if _, err := newTestSession(ts.URL).storeGrant(context.Background(), apiAcct{Seg: "acct"}, "keymail", "my-existing-bucket", apiStoreCredential{}); err != nil {
		t.Fatalf("storeGrant: %v", err)
	}
	var sent struct {
		Bucket string `json:"bucket"`
	}
	if err := json.Unmarshal([]byte(gotBody), &sent); err != nil || sent.Bucket != "my-existing-bucket" {
		t.Fatalf("body = %q, want bucket my-existing-bucket", gotBody)
	}
}

// TestAPISessionStoreGrant403SurfacesVerbatim pins the operator-allowlist
// refusal: printed exactly as the console worded it, never pattern-matched
// or rewritten — the same rule apiErrorFromBody already gives every other
// verb's server diagnosis.
func TestAPISessionStoreGrant403SurfacesVerbatim(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]string{"error": "store grants need a deployment operator (CARLOS_STORE_OPERATORS)"})
	}))
	defer ts.Close()

	_, err := newTestSession(ts.URL).storeGrant(context.Background(), apiAcct{Seg: "acct"}, "keymail", "", apiStoreCredential{})
	if err == nil || err.Error() != "store grants need a deployment operator (CARLOS_STORE_OPERATORS)" {
		t.Fatalf("storeGrant 403 = %v, want the console's own text byte-for-byte", err)
	}
}

// TestAPISessionStoreRotateWireShape pins handleAPIStoreRotate's contract:
// POST .../store/rotate, no body.
func TestAPISessionStoreRotateWireShape(t *testing.T) {
	var gotPath, gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		body := new(bytes.Buffer)
		body.ReadFrom(r.Body)
		gotBody = body.String()
		json.NewEncoder(w).Encode(map[string]any{
			"app":            "keymail",
			"provisioned":    map[string]any{"bucket": "b1", "region": "eu-west-1", "key_id": "AKIA2", "prev_key_id": "AKIA1", "at": "2026-08-10T12:03:00Z"},
			"pending_finish": true,
			"env_names":      []string{},
			"missing_vars":   []string{},
		})
	}))
	defer ts.Close()

	res, err := newTestSession(ts.URL).storeRotate(context.Background(), apiAcct{Seg: "acct"}, "keymail", false, apiStoreCredential{})
	if err != nil {
		t.Fatalf("storeRotate: %v", err)
	}
	if gotPath != "/api/cli/apps/acct/keymail/store/rotate" {
		t.Fatalf("path = %q, want the rotate door (not /finish)", gotPath)
	}
	if strings.TrimSpace(gotBody) != "{}" {
		t.Fatalf("body = %q, want no arguments", gotBody)
	}
	if res.Provisioned == nil || res.Provisioned.KeyID != "AKIA2" {
		t.Fatalf("Provisioned = %+v, want the new key echoed", res.Provisioned)
	}
}

// TestAPISessionStoreRotateFinishHitsFinishDoor pins the ONE thing that
// distinguishes rotate from rotate -finish on the wire: which path is
// POSTed. Everything else about the request is identical.
func TestAPISessionStoreRotateFinishHitsFinishDoor(t *testing.T) {
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		json.NewEncoder(w).Encode(map[string]any{
			"app":            "keymail",
			"provisioned":    map[string]any{"bucket": "b1", "region": "eu-west-1", "key_id": "AKIA2", "at": "2026-08-10T12:04:00Z"},
			"pending_finish": false,
			"env_names":      []string{},
			"missing_vars":   []string{},
		})
	}))
	defer ts.Close()

	res, err := newTestSession(ts.URL).storeRotate(context.Background(), apiAcct{Seg: "acct"}, "keymail", true, apiStoreCredential{})
	if err != nil {
		t.Fatalf("storeRotate(finish=true): %v", err)
	}
	if gotPath != "/api/cli/apps/acct/keymail/store/rotate/finish" {
		t.Fatalf("path = %q, want the finish door", gotPath)
	}
	if res.PendingFinish {
		t.Fatal("PendingFinish = true after finish, want false")
	}
}

// TestAPISessionStoreRotateConflictSurfacesVerbatim pins the "nothing
// provisioned to rotate" 409, printed as the console worded it.
func TestAPISessionStoreRotateConflictSurfacesVerbatim(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"error": "no provisioned store to rotate — grant one first"})
	}))
	defer ts.Close()

	_, err := newTestSession(ts.URL).storeRotate(context.Background(), apiAcct{Seg: "acct"}, "keymail", false, apiStoreCredential{})
	if err == nil || !strings.Contains(err.Error(), "grant one first") {
		t.Fatalf("storeRotate 409 = %v, want the console's own text", err)
	}
}

// ---- print* output honesty ---------------------------------------------------
//
// Each print function is driven directly against a literal apiStoreReply —
// no stub server, no credential file — so the wording rules stay pinned
// independent of the wire plumbing above.

func TestPrintStoreCreate(t *testing.T) {
	var buf bytes.Buffer
	printStoreCreate(&buf, apiStoreReply{
		App:      "keymail",
		Backend:  "aws",
		Declared: &apiStoreDeclared{EnvPrefix: "CARLOS_STORE"},
		EnvNames: []string{"CARLOS_STORE_BUCKET", "CARLOS_STORE_REGION"},
	})
	out := buf.String()
	for _, want := range []string{"keymail", "CARLOS_STORE", "CARLOS_STORE_BUCKET", "CARLOS_STORE_REGION",
		"nothing is provisioned", "operator grants it"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printStoreCreate missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "CARLOS_STORE_BACKEND") {
		t.Fatalf("printStoreCreate with a configured backend must not print the not-configured line:\n%s", out)
	}
}

// TestPrintStoreCreateNoBackendWarnsOperatorGap pins the honesty rule: a
// deployment with NO object storage backend at all must say so, naming the
// env var an operator sets — a member cannot see CARLOS_STORE_BACKEND for
// themselves, and "declared, nothing happening" with no way to tell a queued
// request from one that will never be granted fails the no-infra-access rule.
func TestPrintStoreCreateNoBackendWarnsOperatorGap(t *testing.T) {
	var buf bytes.Buffer
	printStoreCreate(&buf, apiStoreReply{
		App:      "keymail",
		Backend:  "",
		Declared: &apiStoreDeclared{EnvPrefix: "CARLOS_STORE"},
		EnvNames: []string{"CARLOS_STORE_BUCKET"},
	})
	out := buf.String()
	if !strings.Contains(out, "CARLOS_STORE_BACKEND") {
		t.Fatalf("printStoreCreate with backend==\"\" must name CARLOS_STORE_BACKEND:\n%s", out)
	}
	if !strings.Contains(out, "no object storage backend") {
		t.Fatalf("printStoreCreate with backend==\"\" must say this deployment has none:\n%s", out)
	}
}

func TestPrintStoreGrant(t *testing.T) {
	var buf bytes.Buffer
	printStoreGrant(&buf, apiStoreReply{
		App: "keymail",
		Provisioned: &apiStoreProvisioned{
			Bucket: "carlos-keymail-abc", Region: "eu-west-1", Principal: "carlos-keymail",
		},
	})
	out := buf.String()
	for _, want := range []string{"keymail", "carlos-keymail-abc", "eu-west-1", "carlos-keymail",
		"sealed into the app's config", "within seconds"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printStoreGrant missing %q:\n%s", want, out)
		}
	}
	// The lesson restart.go paid for: never claim a box has already acted.
	for _, mustNotClaim := range []string{"instance has the", "instances have the", "delivered"} {
		if strings.Contains(strings.ToLower(out), strings.ToLower(mustNotClaim)) {
			t.Fatalf("printStoreGrant over-claims delivery already happened (%q):\n%s", mustNotClaim, out)
		}
	}
}

func TestPrintStoreRotate(t *testing.T) {
	var buf bytes.Buffer
	printStoreRotate(&buf, apiStoreReply{
		App:         "keymail",
		Provisioned: &apiStoreProvisioned{KeyID: "AKIANEW"},
	}, false)
	out := buf.String()
	for _, want := range []string{"keymail", "AKIANEW", "old key stays active", "carlos store rotate --finish --app keymail"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printStoreRotate missing %q:\n%s", want, out)
		}
	}
}

func TestPrintStoreRotateFinish(t *testing.T) {
	var buf bytes.Buffer
	printStoreRotate(&buf, apiStoreReply{App: "keymail"}, true)
	out := buf.String()
	if !strings.Contains(out, "previous key deleted") || !strings.Contains(out, "keymail") {
		t.Fatalf("printStoreRotate(finish) = %q, want the previous-key-deleted confirmation", out)
	}
	if strings.Contains(out, "stays active") {
		t.Fatalf("finish output must not repeat the pending-finish nag:\n%s", out)
	}
}

// TestPrintStoreStatusPendingFinishNag pins the nag: a status read on a
// half-rotated store must name the exact finish command.
func TestPrintStoreStatusPendingFinishNag(t *testing.T) {
	var buf bytes.Buffer
	printStoreStatus(&buf, apiStoreReply{
		App:      "keymail",
		Backend:  "aws",
		Declared: &apiStoreDeclared{EnvPrefix: "CARLOS_STORE"},
		Provisioned: &apiStoreProvisioned{
			Bucket: "b1", Region: "eu-west-1", Principal: "u1", KeyID: "AKIA2", PrevKeyID: "AKIA1",
		},
		PendingFinish: true,
	})
	out := buf.String()
	if !strings.Contains(out, "pending finish") {
		t.Fatalf("status output missing the pending-finish nag:\n%s", out)
	}
	if !strings.Contains(out, "carlos store rotate --finish --app keymail") {
		t.Fatalf("status output does not name the exact finish command:\n%s", out)
	}
	if !strings.Contains(out, "last credential change") {
		t.Fatalf("status output must label the provisioned timestamp \"last credential change\":\n%s", out)
	}
	if strings.Contains(out, "provisioned at") {
		t.Fatalf("status output must NOT say \"provisioned at\" — that label goes stale on rotate/repair:\n%s", out)
	}
}

// TestPrintStoreStatusMissingVarsWarnsDriftAndRepair pins the drift warning:
// it must name `carlos store grant` as the repair AND note that a re-run
// rotates the credential — the two facts the reviewer required together, so
// nobody re-runs grant expecting a no-op.
func TestPrintStoreStatusMissingVarsWarnsDriftAndRepair(t *testing.T) {
	var buf bytes.Buffer
	printStoreStatus(&buf, apiStoreReply{
		App:      "keymail",
		Backend:  "aws",
		Declared: &apiStoreDeclared{EnvPrefix: "CARLOS_STORE"},
		Provisioned: &apiStoreProvisioned{
			Bucket: "b1", Region: "eu-west-1", Principal: "u1", KeyID: "AKIA1",
		},
		MissingVars: []string{"CARLOS_STORE_SECRET_KEY"},
	})
	out := buf.String()
	if !strings.Contains(out, "CARLOS_STORE_SECRET_KEY") {
		t.Fatalf("status output missing the drifted variable's name:\n%s", out)
	}
	if !strings.Contains(out, "carlos store grant --app keymail") {
		t.Fatalf("status output does not name the repair command:\n%s", out)
	}
	if !strings.Contains(out, "rotates the credential") {
		t.Fatalf("status output does not warn that the repair rotates the credential:\n%s", out)
	}
}

// TestPrintStoreStatusNoBackend pins the same not-configured line status
// owes that create does.
func TestPrintStoreStatusNoBackend(t *testing.T) {
	var buf bytes.Buffer
	printStoreStatus(&buf, apiStoreReply{App: "keymail", Backend: "", Declared: &apiStoreDeclared{EnvPrefix: "CARLOS_STORE"}})
	out := buf.String()
	if !strings.Contains(out, "CARLOS_STORE_BACKEND") {
		t.Fatalf("status output with backend==\"\" must name CARLOS_STORE_BACKEND:\n%s", out)
	}
}

// TestPrintStoreStatusNotDeclared pins the "nothing to show" shape — no
// panics on nil blocks, and the create command named as the way forward.
func TestPrintStoreStatusNotDeclared(t *testing.T) {
	var buf bytes.Buffer
	printStoreStatus(&buf, apiStoreReply{App: "keymail", Backend: "aws"})
	out := buf.String()
	if !strings.Contains(out, "not declared") || !strings.Contains(out, "carlos store create --app keymail") {
		t.Fatalf("status output for an undeclared store = %q, want the create pointer", out)
	}
}

// TestPrintStoreStatusDeclaredNotProvisioned pins the waiting-on-an-operator
// state: a declared-but-not-granted store must say it is waiting, not
// silently omit the provisioned section.
func TestPrintStoreStatusDeclaredNotProvisioned(t *testing.T) {
	var buf bytes.Buffer
	printStoreStatus(&buf, apiStoreReply{
		App: "keymail", Backend: "aws",
		Declared: &apiStoreDeclared{EnvPrefix: "CARLOS_STORE"},
	})
	out := buf.String()
	if !strings.Contains(out, "waiting on a deployment operator") {
		t.Fatalf("status output for a declared-not-granted store missing the waiting line:\n%s", out)
	}
	if !strings.Contains(out, "carlos store grant --app keymail") {
		t.Fatalf("status output missing the grant pointer:\n%s", out)
	}
}

// ---- runStore dispatch / refusals (real binary) -----------------------------

// TestStoreVerbDispatchAndRefusals drives the real binary through
// carlosTestEnv with a scratch cmd.Dir — the repo rule (AGENTS.md) — so a
// logged-in laptop's real credential and console can never be what this test
// exercises: unknown sub-verb, missing -app on each sub-verb, and direct
// bucket mode refused with store's own sentence.
func TestStoreVerbDispatchAndRefusals(t *testing.T) {
	bin := buildCarlos(t)
	scratch := t.TempDir()
	run := func(env []string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = carlosTestEnv(t, env...)
		cmd.Dir = scratch
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// No sub-verb at all, and an unknown one: both print the usage block.
	for _, args := range [][]string{{"store"}, {"store", "wat"}} {
		out, err := run(nil, args...)
		if err == nil {
			t.Fatalf("carlos %v exited 0:\n%s", args, out)
		}
		if !strings.Contains(out, "usage: carlos store <create|status|grant|rotate>") {
			t.Fatalf("carlos %v = %q, want the store usage block", args, out)
		}
	}

	// -app is resolvable since the project-defaults spec (2026-08-13), so a
	// missing -app with nothing configured stops on the REAL blocker — no
	// session — not on a usage line for a flag that is no longer required.
	for _, sub := range []string{"create", "status", "grant", "rotate"} {
		out, err := run(nil, "store", sub)
		if err == nil {
			t.Fatalf("carlos store %s with no --app exited 0:\n%s", sub, out)
		}
		if !strings.Contains(out, "no deployment target configured") {
			t.Fatalf("carlos store %s with no --app = %q, want the no-target refusal", sub, out)
		}
	}

	// Direct bucket mode: refused in store's OWN words, naming the login
	// that fixes it — never another verb's advice.
	out, err := run([]string{"CARLOS_DEPLOYMENT_DIR=" + t.TempDir()}, "store", "status", "-app", "keymail")
	if err == nil {
		t.Fatalf("store in direct bucket mode exited 0:\n%s", out)
	}
	if !strings.Contains(out, "carlos store works through a console") || !strings.Contains(out, "carlos auth login") {
		t.Fatalf("direct-mode refusal = %q, want store's own message and the login fix", out)
	}

	// A malshaped app name is refused at the terminal before any dial.
	out, err = run(nil, "store", "status", "-app", "Not An App")
	if err == nil {
		t.Fatalf("store status with a bad app name exited 0:\n%s", out)
	}
	if !strings.Contains(out, "not a usable app name") {
		t.Fatalf("bad app name = %q, want the name gate", out)
	}
}

// ---- what the CLI must not claim on a backend that cannot mint -----------

// A grant on a bucket-policy backend says how the key is confined. The
// sentence exists because the AWS-shaped assumption — "this credential only
// reaches my bucket, full stop" — is very nearly true here but not exactly,
// and the gap is one an operator can act on and a member cannot.
func TestPrintStoreGrantNamesBucketPolicyIsolation(t *testing.T) {
	var buf bytes.Buffer
	printStoreGrant(&buf, apiStoreReply{
		App:       "keymail",
		Backend:   "s3",
		Isolation: "bucket-policy",
		Provisioned: &apiStoreProvisioned{
			Bucket: "carlos-keymail-abc", Region: "nbg1", Principal: "carlos-keymail",
		},
	})
	out := buf.String()
	for _, want := range []string{"bucket's own policy", "did not create is not covered"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printStoreGrant missing %q:\n%s", want, out)
		}
	}
}

// A deployment that turned the policy off gets a WARNING, not a muted aside:
// the delivered key reaches every bucket the deployment's own credential
// reaches, and somebody is about to put data in it.
func TestPrintStoreGrantWarnsWhenNothingConfinesTheKey(t *testing.T) {
	var buf bytes.Buffer
	printStoreGrant(&buf, apiStoreReply{
		App: "keymail", Backend: "s3", Isolation: "none",
		Provisioned: &apiStoreProvisioned{Bucket: "b", Region: "nbg1", Principal: "p"},
	})
	out := buf.String()
	for _, want := range []string{"without per-bucket isolation", "CARLOS_STORE_BUCKET_POLICY=off"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printStoreGrant missing %q:\n%s", want, out)
		}
	}
}

// A credential-scoped backend says nothing at all: the confinement is exactly
// what anyone would assume, and a line restating it would be noise on the
// flagship path.
func TestPrintStoreGrantSaysNothingAboutIsolationOnAWS(t *testing.T) {
	var buf bytes.Buffer
	printStoreGrant(&buf, apiStoreReply{
		App: "keymail", Backend: "aws", Isolation: "credential", MintsKeys: true,
		Provisioned: &apiStoreProvisioned{Bucket: "b", Region: "eu-west-1", Principal: "p"},
	})
	if out := buf.String(); strings.Contains(out, "isolation") || strings.Contains(out, "policy") {
		t.Fatalf("printStoreGrant should not discuss isolation on a credential-scoped backend:\n%s", out)
	}
}

// "deleted" is only true where the console could delete it. On a backend with
// no key API the key was revoked from the bucket and still EXISTS in the
// operator's account — saying "deleted" would leave a live credential nobody
// goes back to clean up.
func TestPrintStoreRotateFinishDoesNotClaimAKeyItCannotDelete(t *testing.T) {
	var buf bytes.Buffer
	printStoreRotate(&buf, apiStoreReply{App: "keymail", Backend: "s3", MintsKeys: false}, true)
	out := buf.String()
	if strings.Contains(out, "deleted") {
		t.Fatalf("finish on a non-minting backend must not claim the key was deleted:\n%s", out)
	}
	for _, want := range []string{"revoked", "still exists", "delete it there"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printStoreRotate(finish) missing %q:\n%s", want, out)
		}
	}
}

// The flagship path is unmoved: where the console really did delete the key,
// it still says so.
func TestPrintStoreRotateFinishStillSaysDeletedOnAMintingBackend(t *testing.T) {
	var buf bytes.Buffer
	printStoreRotate(&buf, apiStoreReply{App: "keymail", Backend: "aws", MintsKeys: true}, true)
	if out := buf.String(); !strings.Contains(out, "previous key deleted") {
		t.Fatalf("finish on a minting backend must still say deleted:\n%s", out)
	}
}

// status tells a member how rotation works here BEFORE they need it. A member
// who discovers at 2am that rotating means finding an operator with access to
// the Hetzner console has discovered it too late.
func TestPrintStoreStatusSaysHowToRotateOnANonMintingBackend(t *testing.T) {
	var buf bytes.Buffer
	printStoreStatus(&buf, apiStoreReply{
		App: "keymail", Backend: "s3", MintsKeys: false, Isolation: "bucket-policy",
		Declared: &apiStoreDeclared{EnvPrefix: "CARLOS_STORE"},
		Provisioned: &apiStoreProvisioned{
			Bucket: "carlos-keymail-abc", Region: "nbg1", Principal: "bucket-policy:carlos-keymail-abc", KeyID: "HETZKEY",
		},
	})
	out := buf.String()
	for _, want := range []string{"no API for creating keys", "--access-key"} {
		if !strings.Contains(out, want) {
			t.Fatalf("printStoreStatus missing %q:\n%s", want, out)
		}
	}
}

// And says nothing of the sort where rotation IS the member's own verb.
func TestPrintStoreStatusIsQuietAboutRotationOnAMintingBackend(t *testing.T) {
	var buf bytes.Buffer
	printStoreStatus(&buf, apiStoreReply{
		App: "keymail", Backend: "aws", MintsKeys: true, Isolation: "credential",
		Declared:    &apiStoreDeclared{EnvPrefix: "CARLOS_STORE"},
		Provisioned: &apiStoreProvisioned{Bucket: "b", Region: "eu-west-1", Principal: "p", KeyID: "AKIA1"},
	})
	if out := buf.String(); strings.Contains(out, "no API for creating keys") {
		t.Fatalf("printStoreStatus must not print the manual-rotation note on AWS:\n%s", out)
	}
}

// The secret may come from the environment instead of the command line, which
// is the difference between a credential in your shell history and one not.
func TestStoreCredentialFlagsReadTheSecretFromTheEnvironment(t *testing.T) {
	t.Setenv("CARLOS_STORE_SUPPLIED_SECRET", "from-the-env")
	fs := flag.NewFlagSet("store grant", flag.ContinueOnError)
	credFor := storeCredentialFlags(fs, "deliver to this app")
	if err := fs.Parse([]string{"--access-key", "HETZKEY"}); err != nil {
		t.Fatal(err)
	}
	got := credFor()
	if got.AccessKeyID != "HETZKEY" || got.SecretKey != "from-the-env" {
		t.Fatalf("credential = %+v, want HETZKEY/from-the-env", got)
	}
}

// An explicit --secret-key wins over the environment: the flag is what the
// operator just typed, and silently preferring a stale environment variable
// would deliver a credential they did not choose.
func TestStoreCredentialFlagsPreferTheExplicitSecret(t *testing.T) {
	t.Setenv("CARLOS_STORE_SUPPLIED_SECRET", "from-the-env")
	fs := flag.NewFlagSet("store grant", flag.ContinueOnError)
	credFor := storeCredentialFlags(fs, "deliver to this app")
	if err := fs.Parse([]string{"--access-key", "K", "--secret-key", "typed"}); err != nil {
		t.Fatal(err)
	}
	if got := credFor(); got.SecretKey != "typed" {
		t.Fatalf("secret = %q, want the typed one", got.SecretKey)
	}
}

// TestPrintStoreStatusSize: a provisioned store prints its swept size with
// the sweep's date, "not measured yet" before any sweep, and a warning (never
// a 0) when the sweep could not read the bucket.
func TestPrintStoreStatusSize(t *testing.T) {
	base := apiStoreReply{App: "keymail", Backend: "aws", MintsKeys: true,
		Declared:    &apiStoreDeclared{EnvPrefix: "CARLOS_STORE"},
		Provisioned: &apiStoreProvisioned{Bucket: "b1", Region: "eu-west-1", Principal: "u1", KeyID: "AKIA1"}}
	for _, tc := range []struct {
		name string
		size *apiStoreSize
		want string
	}{
		{"swept", &apiStoreSize{AsOf: "2026-09-17", StoreBytes: 3 << 30}, "size: 3.0GB (as of 2026-09-17)"},
		{"never", nil, "size: not measured yet"},
		{"unswept", &apiStoreSize{AsOf: "2026-09-17", Unswept: true}, "could not read this bucket"},
	} {
		var buf bytes.Buffer
		res := base
		res.Size = tc.size
		printStoreStatus(&buf, res)
		if !strings.Contains(buf.String(), tc.want) {
			t.Errorf("%s: output missing %q:\n%s", tc.name, tc.want, buf.String())
		}
	}
}
