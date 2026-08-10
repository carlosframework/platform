package console

// The member half of the object-storage door (issue #55): declare a store,
// then ask what became of it. What is pinned here, in the order it would hurt
// if lost: a stranger probing either door learns nothing (the byte-identical
// 404 the whole /api/cli surface keeps); the env prefix a provisioned store
// delivers under cannot be changed out from under the app; and `status` tells
// the truth about delivery — which variables have NOT arrived, and whether a
// rotation is still half-done — because that is the only sight a member with
// no box access has of either.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

func storeFixture(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	// A MEMBER, not an owner: declaring your own app's store is a member
	// action, like promote below stable — the operator half (grant, rotate,
	// destroy) is a different door with a different authority.
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	return fx, cliToken(t, fx, "alice@keymail.dev", code)
}

func storeURL(fx *consoleFixture, app string) string {
	return fx.ts.URL + "/api/cli/apps/bab/" + app + "/store"
}

// storedRecord reads the record straight out of the bucket — the check that a
// 200 actually landed, and that a refusal left nothing behind. nil means no
// object at all.
func storedRecord(t *testing.T, fx *consoleFixture, app string) *objstore.Record {
	t.Helper()
	rec, _, err := objstore.Get(context.Background(), fx.rel, release.OpsAccount, app)
	if err != nil {
		t.Fatalf("read store record: %v", err)
	}
	return rec
}

// putRecord hand-writes a record the console itself would only reach through
// the operator doors (Task 9's grant/rotate) — the state this door has to
// REPORT on, and refuse to contradict, long before that door exists.
func putRecord(t *testing.T, fx *consoleFixture, app string, rec *objstore.Record) {
	t.Helper()
	if _, err := objstore.Put(context.Background(), fx.rel, release.OpsAccount, app, rec, ""); err != nil {
		t.Fatalf("seed store record: %v", err)
	}
}

func strList(t *testing.T, out map[string]any, key string) []string {
	t.Helper()
	raw, ok := out[key].([]any)
	if !ok {
		t.Fatalf("%s = %#v, want a list", key, out[key])
	}
	got := make([]string, len(raw))
	for i, v := range raw {
		s, ok := v.(string)
		if !ok {
			t.Fatalf("%s[%d] = %#v, want a string", key, i, v)
		}
		got[i] = s
	}
	return got
}

func block(t *testing.T, out map[string]any, key string) map[string]any {
	t.Helper()
	m, ok := out[key].(map[string]any)
	if !ok {
		t.Fatalf("%s = %#v, want an object", key, out[key])
	}
	return m
}

// ---- declare ----------------------------------------------------------------

// TestAPIStoreDeclareWritesTheRecord: the whole happy path. An empty body
// means the default prefix, the record lands in the bucket with the caller as
// its author, the answer names the variables the app will eventually be given,
// and NO serial is bumped — nothing a box reads has changed, so waking the
// fleet would be noise.
func TestAPIStoreDeclareWritesTheRecord(t *testing.T) {
	fx, token := storeFixture(t, "code-store-declare")
	if rec := storedRecord(t, fx, "titogo"); rec != nil {
		t.Fatalf("a store record exists before any declaration: %+v", rec)
	}

	status, out := postJSON(t, storeURL(fx, "titogo"), map[string]any{}, token)
	if status != http.StatusOK {
		t.Fatalf("declare = %d %v, want 200", status, out)
	}
	if str(t, out, "app") != "titogo" {
		t.Fatalf("app = %v, want titogo", out["app"])
	}
	declared := block(t, out, "declared")
	if declared["env_prefix"] != objstore.DefaultEnvPrefix {
		t.Fatalf("env_prefix = %v, want the default %q", declared["env_prefix"], objstore.DefaultEnvPrefix)
	}
	if declared["by"] != "alice@keymail.dev" {
		t.Fatalf("declared.by = %v, want the caller", declared["by"])
	}
	if out["grant"] != nil || out["provisioned"] != nil {
		t.Fatalf("grant/provisioned = %v/%v, want null on a fresh declaration", out["grant"], out["provisioned"])
	}
	// This fixture configures no backend, and the answer says so — the field
	// is what separates "queued behind an operator" from "this deployment
	// will never provision one".
	if out["backend"] != "" {
		t.Fatalf("backend = %v, want \"\" on a deployment with no object storage", out["backend"])
	}
	// No endpoint name: this deployment provisions none, and a name the app
	// will never be given would send someone hunting for a missing variable.
	wantNames := []string{"CARLOS_STORE_BUCKET", "CARLOS_STORE_REGION", "CARLOS_STORE_ACCESS_KEY", "CARLOS_STORE_SECRET_KEY"}
	if got := strList(t, out, "env_names"); strings.Join(got, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("env_names = %v, want %v", got, wantNames)
	}
	if out["pending_finish"] != false {
		t.Fatalf("pending_finish = %v, want false", out["pending_finish"])
	}
	if got := strList(t, out, "missing_vars"); len(got) != 0 {
		t.Fatalf("missing_vars = %v, want empty until the store is provisioned", got)
	}

	rec := storedRecord(t, fx, "titogo")
	if rec == nil || rec.Declared == nil {
		t.Fatalf("record after a 200 = %+v, want a declaration in the bucket", rec)
	}
	if rec.App != "titogo" || rec.Schema != objstore.Schema {
		t.Fatalf("record = %+v, want app titogo at schema %d", rec, objstore.Schema)
	}
	if rec.Declared.EnvPrefix != objstore.DefaultEnvPrefix || rec.Declared.By != "alice@keymail.dev" {
		t.Fatalf("record declaration = %+v", rec.Declared)
	}
	// Nothing box-visible changed: no version moved, no config was written.
	if got := serial(t, fx); got != 0 {
		t.Fatalf("serial after a declaration = %d, want 0 — declaring delivers nothing to a box", got)
	}
	auditedBy(t, fx, "titogo", "store-create", "alice@keymail.dev", objstore.DefaultEnvPrefix)
}

// TestAPIStoreDeclareHonoursThePrefixAndIsIdempotent: a chosen prefix renames
// every delivered variable, and re-declaring the SAME prefix is a refresh, not
// a conflict — `carlos store create` has to be safe to run twice, including by
// a second member of the same account.
func TestAPIStoreDeclareHonoursThePrefixAndIsIdempotent(t *testing.T) {
	fx, token := storeFixture(t, "code-store-prefix")

	status, out := postJSON(t, storeURL(fx, "titogo"), map[string]any{"env_prefix": "BLOBS"}, token)
	if status != http.StatusOK {
		t.Fatalf("declare = %d %v", status, out)
	}
	wantNames := []string{"BLOBS_BUCKET", "BLOBS_REGION", "BLOBS_ACCESS_KEY", "BLOBS_SECRET_KEY"}
	if got := strList(t, out, "env_names"); strings.Join(got, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("env_names = %v, want %v", got, wantNames)
	}

	if err := fx.st.AddMember(OpsAccountID, "bob@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	bob := cliToken(t, fx, "bob@keymail.dev", "code-store-prefix-bob")
	status, out = postJSON(t, storeURL(fx, "titogo"), map[string]any{"env_prefix": "BLOBS"}, bob)
	if status != http.StatusOK {
		t.Fatalf("same-prefix re-declare = %d %v, want 200", status, out)
	}
	rec := storedRecord(t, fx, "titogo")
	if rec == nil || rec.Declared == nil || rec.Declared.EnvPrefix != "BLOBS" {
		t.Fatalf("record after re-declare = %+v", rec)
	}
	// Refreshed, not merely tolerated: the trail says who asked most recently.
	if rec.Declared.By != "bob@keymail.dev" {
		t.Fatalf("declared.by = %q, want the second caller", rec.Declared.By)
	}
}

// TestAPIStoreDeclareRefusesAnInvalidPrefix: the refusal names the charset,
// because a caller who typed a lowercase prefix has to learn the rule from the
// answer — and nothing is written, so a corrected retry starts from nothing.
func TestAPIStoreDeclareRefusesAnInvalidPrefix(t *testing.T) {
	fx, token := storeFixture(t, "code-store-badprefix")

	for _, bad := range []string{"blobs", "9BLOBS", "BLOBS-X", strings.Repeat("A", 33)} {
		status, out := postJSON(t, storeURL(fx, "titogo"), map[string]any{"env_prefix": bad}, token)
		if status != http.StatusBadRequest {
			t.Fatalf("declare %q = %d %v, want 400", bad, status, out)
		}
		if !strings.Contains(str(t, out, "error"), "^[A-Z][A-Z0-9_]{0,31}$") {
			t.Fatalf("declare %q error = %q, want the charset named", bad, out["error"])
		}
		if rec := storedRecord(t, fx, "titogo"); rec != nil {
			t.Fatalf("a refused declaration wrote a record: %+v", rec)
		}
	}
}

// TestAPIStoreNamesTheDeploymentBackend: a member with no infra access has no
// other way to tell a declaration waiting on an operator from one waiting on a
// deployment that has no object storage at all — and both doors have to agree
// about it, since `carlos store create` is where most people will look first.
func TestAPIStoreNamesTheDeploymentBackend(t *testing.T) {
	fx, token := storeFixture(t, "code-store-backend")
	fx.srv.cfg.StoreDeployment = objstore.Deployment{
		Backend: "aws", Region: "eu-west-1", BucketPrefix: "carlos-",
	}

	status, out := postJSON(t, storeURL(fx, "titogo"), map[string]any{}, token)
	if status != http.StatusOK {
		t.Fatalf("declare = %d %v", status, out)
	}
	if out["backend"] != "aws" {
		t.Fatalf("declare backend = %v, want aws", out["backend"])
	}
	status, out = getJSON(t, storeURL(fx, "titogo"), token)
	if status != http.StatusOK {
		t.Fatalf("status = %d %v", status, out)
	}
	if out["backend"] != "aws" {
		t.Fatalf("status backend = %v, want aws", out["backend"])
	}
}

// TestAPIStorePrefixIsFixedOnceGranted: the mid-grant window. The grant block
// is written FIRST and the variables are delivered several steps before
// `provisioned` lands, so a guard keyed on `provisioned` alone would accept a
// rename in exactly the window where vars already exist under the old prefix —
// orphaning them against a key the next pass reaps.
func TestAPIStorePrefixIsFixedOnceGranted(t *testing.T) {
	fx, token := storeFixture(t, "code-store-grant-locked")
	now := time.Now()
	putRecord(t, fx, "titogo", &objstore.Record{
		Declared: &objstore.Declared{EnvPrefix: "BLOBS", At: now, By: "alice@keymail.dev"},
		Grant:    &objstore.GrantBlock{Backend: "aws", At: now, By: "paul@keymail.dev"},
	})

	status, out := postJSON(t, storeURL(fx, "titogo"), map[string]any{"env_prefix": "OTHER"}, token)
	if status != http.StatusConflict {
		t.Fatalf("re-declare mid-grant = %d %v, want 409", status, out)
	}
	if msg := str(t, out, "error"); !strings.Contains(msg, "destroy and re-create") {
		t.Fatalf("error = %q, want the way out named", msg)
	}
	// It must not claim a bucket exists — nothing has been provisioned yet.
	if msg := str(t, out, "error"); strings.Contains(msg, "already provisioned") {
		t.Fatalf("error = %q, but this store is granted, not provisioned", msg)
	}
	if rec := storedRecord(t, fx, "titogo"); rec.Declared.EnvPrefix != "BLOBS" {
		t.Fatalf("a refused re-declare changed the prefix to %q", rec.Declared.EnvPrefix)
	}
	// The same prefix still refreshes: a re-run of `carlos store create` must
	// not turn into an error the moment an operator picks the request up.
	if status, out := postJSON(t, storeURL(fx, "titogo"), map[string]any{"env_prefix": "BLOBS"}, token); status != http.StatusOK {
		t.Fatalf("same-prefix re-declare mid-grant = %d %v, want 200", status, out)
	}
}

// TestAPIStorePrefixIsFixedOnceProvisioned: the delivered variable names are
// what a RUNNING app reads. Renaming them under a provisioned store would
// leave the app looking for variables nothing will ever write again, so the
// door refuses and says how to actually change it. Same prefix still passes:
// a re-run of `carlos store create` must not become an error the day the
// store gets provisioned.
func TestAPIStorePrefixIsFixedOnceProvisioned(t *testing.T) {
	fx, token := storeFixture(t, "code-store-locked")
	now := time.Now()
	putRecord(t, fx, "titogo", &objstore.Record{
		Declared:    &objstore.Declared{EnvPrefix: "BLOBS", At: now, By: "alice@keymail.dev"},
		Grant:       &objstore.GrantBlock{Backend: "aws", At: now, By: "paul@keymail.dev"},
		Provisioned: &objstore.Provisioned{Bucket: "carlos-bab-titogo", Region: "eu-west-1", IAMUser: "carlos-store-bab-titogo", KeyID: "AKIAEXAMPLE", At: now},
	})

	status, out := postJSON(t, storeURL(fx, "titogo"), map[string]any{"env_prefix": "OTHER"}, token)
	if status != http.StatusConflict {
		t.Fatalf("re-declare with a new prefix = %d %v, want 409", status, out)
	}
	if msg := str(t, out, "error"); !strings.Contains(msg, "destroy and re-create") {
		t.Fatalf("error = %q, want the way out named", msg)
	}
	rec := storedRecord(t, fx, "titogo")
	if rec.Declared.EnvPrefix != "BLOBS" {
		t.Fatalf("a refused re-declare changed the prefix to %q", rec.Declared.EnvPrefix)
	}

	status, out = postJSON(t, storeURL(fx, "titogo"), map[string]any{"env_prefix": "BLOBS"}, token)
	if status != http.StatusOK {
		t.Fatalf("same-prefix re-declare on a provisioned store = %d %v, want 200", status, out)
	}
	// The provisioning survives the refresh — the reply echoes the whole
	// record, not just the half this door writes.
	if got := block(t, out, "provisioned")["bucket"]; got != "carlos-bab-titogo" {
		t.Fatalf("provisioned.bucket = %v after a re-declare", got)
	}
	if rec := storedRecord(t, fx, "titogo"); rec.Provisioned == nil || rec.Provisioned.KeyID != "AKIAEXAMPLE" {
		t.Fatalf("re-declare clobbered the provisioning: %+v", rec)
	}
}

// ---- status -----------------------------------------------------------------

// TestAPIStoreStatusIs404BeforeAnyDeclaration: an app with no store answers
// 404 — but a SPEAKING one. This 404 fires only after the member gate has
// passed, so the caller is entitled to the sentence; the gate's own refusals
// (below) stay byte-identical with the stdlib's.
func TestAPIStoreStatusIs404BeforeAnyDeclaration(t *testing.T) {
	fx, token := storeFixture(t, "code-store-absent")

	status, out := getJSON(t, storeURL(fx, "titogo"), token)
	if status != http.StatusNotFound {
		t.Fatalf("status with no store = %d %v, want 404", status, out)
	}
	if msg := str(t, out, "error"); !strings.Contains(msg, "no store is declared") {
		t.Fatalf("status error = %q, want it to say no store is declared", msg)
	}
}

// TestAPIStoreStatusReportsDeliveryAndPendingFinish: the two facts a member
// with no box access cannot see any other way — which delivered variables have
// NOT arrived in the app's config, and whether a rotation is still holding the
// old key alive. missing_vars is computed against the app's real manifest, so
// a half-delivered store reads as half-delivered rather than "provisioned".
func TestAPIStoreStatusReportsDeliveryAndPendingFinish(t *testing.T) {
	fx, token := storeFixture(t, "code-store-status")
	now := time.Now()
	putRecord(t, fx, "titogo", &objstore.Record{
		Declared: &objstore.Declared{EnvPrefix: "BLOBS", At: now, By: "alice@keymail.dev"},
		Grant:    &objstore.GrantBlock{Backend: "aws", At: now, By: "paul@keymail.dev"},
		Provisioned: &objstore.Provisioned{
			Bucket: "carlos-bab-titogo", Region: "eu-west-1", Endpoint: "https://s3.example.com",
			IAMUser: "carlos-store-bab-titogo", UserARN: "arn:aws:iam::1:user/carlos-store-bab-titogo",
			KeyID: "AKIANEW", PrevKeyID: "AKIAOLD", At: now,
		},
	})
	// Only the bucket coordinate ever landed in the app's config.
	if _, err := appconfig.Apply(context.Background(), fx.rel, release.OpsAccount, "titogo",
		map[string]appconfig.Var{"BLOBS_BUCKET": {Kind: "env", Value: "carlos-bab-titogo"}}, nil); err != nil {
		t.Fatal(err)
	}

	status, out := getJSON(t, storeURL(fx, "titogo"), token)
	if status != http.StatusOK {
		t.Fatalf("status = %d %v", status, out)
	}
	prov := block(t, out, "provisioned")
	if prov["key_id"] != "AKIANEW" || prov["prev_key_id"] != "AKIAOLD" {
		t.Fatalf("provisioned = %v, want both key ids echoed (they are not secrets)", prov)
	}
	if out["pending_finish"] != true {
		t.Fatalf("pending_finish = %v, want true while a previous key is still live", out["pending_finish"])
	}
	// The endpoint name appears only because this store HAS an endpoint.
	wantNames := []string{"BLOBS_BUCKET", "BLOBS_REGION", "BLOBS_ENDPOINT", "BLOBS_ACCESS_KEY", "BLOBS_SECRET_KEY"}
	if got := strList(t, out, "env_names"); strings.Join(got, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("env_names = %v, want %v", got, wantNames)
	}
	wantMissing := []string{"BLOBS_REGION", "BLOBS_ENDPOINT", "BLOBS_ACCESS_KEY", "BLOBS_SECRET_KEY"}
	if got := strList(t, out, "missing_vars"); strings.Join(got, ",") != strings.Join(wantMissing, ",") {
		t.Fatalf("missing_vars = %v, want %v", got, wantMissing)
	}
}

// TestAPIStoreStatusOfADeclaredButUnprovisionedStore: no bucket exists yet, so
// there is nothing to be missing — an app that has merely ASKED for a store
// must not read as four undelivered variables, which is what a caller would
// chase down.
func TestAPIStoreStatusOfADeclaredButUnprovisionedStore(t *testing.T) {
	fx, token := storeFixture(t, "code-store-declared-only")
	if status, out := postJSON(t, storeURL(fx, "titogo"), map[string]any{}, token); status != http.StatusOK {
		t.Fatalf("declare = %d %v", status, out)
	}

	status, out := getJSON(t, storeURL(fx, "titogo"), token)
	if status != http.StatusOK {
		t.Fatalf("status = %d %v", status, out)
	}
	if got := strList(t, out, "missing_vars"); len(got) != 0 {
		t.Fatalf("missing_vars = %v, want empty for a store nobody has provisioned", got)
	}
	if out["pending_finish"] != false {
		t.Fatalf("pending_finish = %v, want false", out["pending_finish"])
	}
}

// ---- the gate ---------------------------------------------------------------

// TestAPIStoreGateIsByteIdentical: on BOTH doors, a token that belongs to no
// account, an account segment that doesn't exist and an app the account never
// claimed are one and the same 404 — byte-identical to http.NotFound's own
// output, so probing this API teaches a token holder nothing about which
// accounts or apps exist, and never that one has a store.
func TestAPIStoreGateIsByteIdentical(t *testing.T) {
	fx, token := storeFixture(t, "code-store-gate")
	eve := cliToken(t, fx, "eve@keymail.dev", "code-store-gate-eve")

	doors := []struct {
		name string
		call func(u, bearer string) (int, string)
	}{
		{"GET", func(u, bearer string) (int, string) { return getRaw(t, u, bearer) }},
		{"POST", func(u, bearer string) (int, string) {
			return postRaw(t, u, map[string]any{"env_prefix": "BLOBS"}, bearer)
		}},
	}
	for _, d := range doors {
		t.Run(d.name, func(t *testing.T) {
			// (a) a member of nothing, against a real account and a real app.
			statusA, bodyA := d.call(storeURL(fx, "titogo"), eve)
			// (b) a member, against an account that does not exist.
			statusB, bodyB := d.call(fx.ts.URL+"/api/cli/apps/zzzz/titogo/store", token)
			// (c) a member of the account, against an app it never claimed.
			statusC, bodyC := d.call(storeURL(fx, "ghost-app"), token)
			if statusA != http.StatusNotFound || statusB != http.StatusNotFound || statusC != http.StatusNotFound {
				t.Fatalf("%s gate = %d / %d / %d, want 404 for all three", d.name, statusA, statusB, statusC)
			}
			if bodyA != bodyB || bodyB != bodyC {
				t.Fatalf("%s refusals are not byte-identical:\n(a) %q\n(b) %q\n(c) %q", d.name, bodyA, bodyB, bodyC)
			}
			if bodyA != "404 page not found\n" {
				t.Fatalf("%s refusal body = %q, want the stdlib http.NotFound output", d.name, bodyA)
			}
		})
	}
	if rec := storedRecord(t, fx, "titogo"); rec != nil {
		t.Fatalf("a refused request wrote a record: %+v", rec)
	}
}

// TestAPIStoreNoTokenIs401: the token gate is first, before any name is
// resolved — cliUser's one 401 on both doors.
func TestAPIStoreNoTokenIs401(t *testing.T) {
	fx, _ := storeFixture(t, "code-store-notoken")

	if status, _ := getJSON(t, storeURL(fx, "titogo"), ""); status != http.StatusUnauthorized {
		t.Fatalf("status with no token = %d, want 401", status)
	}
	if status, _ := postJSON(t, storeURL(fx, "titogo"), map[string]any{}, ""); status != http.StatusUnauthorized {
		t.Fatalf("declare with no token = %d, want 401", status)
	}
}

// TestAPIStoreDeclareIsRateLimited: the shared write budget, keyed on the
// ADDRESS like every other write door here — a budget belongs to the person,
// not the terminal they typed on.
func TestAPIStoreDeclareIsRateLimited(t *testing.T) {
	fx, token := storeFixture(t, "code-store-limit")
	fx.srv.cli.write = newRateLimiter(1, time.Minute)

	if status, out := postJSON(t, storeURL(fx, "titogo"), map[string]any{}, token); status != http.StatusOK {
		t.Fatalf("first declare = %d %v", status, out)
	}
	if status, out := postJSON(t, storeURL(fx, "titogo"), map[string]any{}, token); status != http.StatusTooManyRequests {
		t.Fatalf("second declare on an exhausted budget = %d %v, want 429", status, out)
	}
}

// TestAPIStoreWithoutABucketIs503: the record IS a bucket object. A console
// with nowhere to put it — or to read it from — must say so rather than
// answer for a store it cannot see.
func TestAPIStoreWithoutABucketIs503(t *testing.T) {
	fx, token := storeFixture(t, "code-store-nobucket")
	fx.srv.cfg.Releases = nil

	if status, out := postJSON(t, storeURL(fx, "titogo"), map[string]any{}, token); status != http.StatusServiceUnavailable {
		t.Fatalf("declare with no bucket = %d %v, want 503", status, out)
	}
	if status, out := getJSON(t, storeURL(fx, "titogo"), token); status != http.StatusServiceUnavailable {
		t.Fatalf("status with no bucket = %d %v, want 503", status, out)
	}
}
