package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/plans"
)

// draftFreeStorageCatalog is the #1076 draft: Free's storage is self-serve
// and scanning is required.
func draftFreeStorageCatalog(t *testing.T) *plans.Catalog {
	t.Helper()
	c, err := plans.LoadCatalog("../../deploy/billing/catalog-2026-11-15-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// selfServeArmed is storeArmed under the draft catalog, with a declared
// store, a working engine and scanning switched on for the deployment. The
// fixture's account is the ops account, which plans exempt; here it is an
// ordinary account with no plan row, so it is on the default plan, Free.
func selfServeArmed(t *testing.T, code string) (*consoleFixture, *objstore.MemProvisioner, string) {
	t.Helper()
	fx, fake, token, _ := storeArmed(t, code)
	fx.st.planExemptID = 0
	fx.srv.cfg.PlanCatalog = draftFreeStorageCatalog(t)
	fx.srv.cfg.StoreScanner = objstore.NewMemScanner()
	enableDeploymentScanning(t, fx)
	declareStore(t, fx, token)
	return fx, fake, token
}

const enforcementDenyMark = "s3:ExistingObjectTag"

func TestSelfServeStoreIsProvisionedAndScanned(t *testing.T) {
	fx, fake, token := selfServeArmed(t, "code-selfserve-happy")
	fx.srv.cfg.StoreOperators = nil // no operator anywhere in this path

	status, out := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token)
	if status != http.StatusOK {
		t.Fatalf("self-serve provision = %d %v, want 200", status, out)
	}
	if out["self_serve"] != true {
		t.Errorf("reply self_serve = %v, want true", out["self_serve"])
	}
	rec := storedRecord(t, fx, "titogo")
	if rec.Provisioned == nil || rec.Grant == nil || rec.Grant.Source != objstore.GrantSourcePlan || rec.Grant.By != "alice@keymail.dev" {
		t.Fatalf("record = %+v grant %+v, want provisioned on the plan's authority by the member", rec.Provisioned, rec.Grant)
	}
	sc := rec.Scanning
	if sc == nil || sc.Requested == nil || sc.Requested.Encrypted || sc.Enabled == nil || sc.Enforce == nil {
		t.Fatalf("scanning = %+v, want requested plaintext, enabled and enforcing", sc)
	}
	if !strings.Contains(fake.PolicyFor(objstore.UserName(fx.sqid, "titogo")), enforcementDenyMark) {
		t.Fatal("the plan's enforcement never reached the store policy")
	}
	// A re-run is a no-op that still answers 200.
	if status, out := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token); status != http.StatusOK {
		t.Fatalf("re-run = %d %v", status, out)
	}
}

// A plan that requires scanning gets no store a deployment cannot scan.
func TestSelfServeRefusedWhereScanningCannotRun(t *testing.T) {
	t.Run("no engine", func(t *testing.T) {
		fx, fake, token := selfServeArmed(t, "code-selfserve-noengine")
		fx.srv.cfg.StoreScanner = nil
		status, _ := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("provision with no engine = %d, want 503", status)
		}
		untouched(t, fake, "a self-serve provision with no engine")
	})
	t.Run("an environment store", func(t *testing.T) {
		fx, fake, token := selfServeArmed(t, "code-selfserve-env")
		status, out := postJSON(t, storeProvisionURL(fx, "titogo")+"?environment=staging", map[string]any{}, token)
		if status != http.StatusConflict || !strings.Contains(out["error"].(string), "leave out --environment") {
			t.Fatalf("self-serve environment store = %d %v, want the scan-required refusal", status, out)
		}
		untouched(t, fake, "a self-serve environment store")
	})
	t.Run("attested client-encrypted", func(t *testing.T) {
		fx, fake, token := selfServeArmed(t, "code-selfserve-encrypted")
		// Attested before the plan required scanning: the scan door
		// refuses it now.
		cat := fx.srv.cfg.PlanCatalog
		fx.srv.cfg.PlanCatalog = nil
		requestScanning(t, fx, token, true)
		fx.srv.cfg.PlanCatalog = cat
		if status, _ := postJSON(t, scanURL(fx, "titogo"), map[string]any{"encrypted": true}, token); status != http.StatusConflict {
			t.Fatalf("encrypted attestation under the plan = %d, want 409", status)
		}
		status, _ := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token)
		if status != http.StatusConflict {
			t.Fatalf("provision of an encrypted-attested store = %d, want 409", status)
		}
		untouched(t, fake, "a self-serve provision of an encrypted store")
	})
}

// Once the plan made the store, the member cannot attest it encrypted; a
// plaintext request is still fine.
func TestSelfServeStoreRefusesAnEncryptedAttestation(t *testing.T) {
	fx, _, token := selfServeArmed(t, "code-selfserve-attest")
	if status, out := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token); status != http.StatusOK {
		t.Fatalf("provision = %d %v", status, out)
	}
	if status, _ := postJSON(t, scanURL(fx, "titogo"), map[string]any{"encrypted": true}, token); status != http.StatusConflict {
		t.Fatalf("encrypted attestation on a plan-scanned store = %d, want 409", status)
	}
	if rec := storedRecord(t, fx, "titogo"); rec.Scanning.Requested.Encrypted {
		t.Fatal("the refused attestation was written")
	}
	requestScanning(t, fx, token, false)
}

// A sponsored row keeps needing an operator: sponsorship is generous caps,
// not a way round the approval queue.
func TestSelfServeIsNotForSponsoredAccounts(t *testing.T) {
	fx, fake, token := selfServeArmed(t, "code-selfserve-sponsored")
	if _, err := fx.st.SetAccountPlan(OpsAccountID, "free", nil, PlanSourceSponsored,
		&plans.Limits{StorageBytes: 1 << 40, StorageSelfServe: true}, "launch", "plans", time.Now()); err != nil {
		t.Fatal(err)
	}
	status, _ := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token)
	if status != http.StatusForbidden {
		t.Fatalf("sponsored self-serve = %d, want 403", status)
	}
	untouched(t, fake, "a sponsored account's provision")
}

// The catalog decides: a Free plan without storage_self_serve (the
// flagship's live catalog) still needs the approval.
func TestSelfServeNeedsThePlanFlag(t *testing.T) {
	fx, fake, token := selfServeArmed(t, "code-selfserve-flag")
	c, err := plans.LoadCatalog("../../deploy/billing/catalog-2026-11-14-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.PlanCatalog = c
	if status, _ := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token); status != http.StatusForbidden {
		t.Fatalf("provision under a catalog without self-serve Free = %d, want 403", status)
	}
	untouched(t, fake, "a provision the plan does not allow")
}

// A paid plan's self-serve storage is not scanned unless asked for.
func TestSelfServePaidPlanIsNotForcedToScan(t *testing.T) {
	fx, _, token := selfServeArmed(t, "code-selfserve-paid")
	fx.srv.cfg.StoreScanner = nil // a paid store needs no engine
	if _, err := fx.st.SetAccountPlan(OpsAccountID, "personal", nil, PlanSourceOperator, nil, "test", "op", time.Now()); err != nil {
		t.Fatal(err)
	}
	if status, out := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token); status != http.StatusOK {
		t.Fatalf("paid self-serve provision = %d %v", status, out)
	}
	rec := storedRecord(t, fx, "titogo")
	if rec.Grant.Source != objstore.GrantSourcePlan || rec.Scanning != nil {
		t.Fatalf("grant %+v scanning %+v, want the plan's grant and no scanning", rec.Grant, rec.Scanning)
	}
	// The attestation is the member's to make on a store no plan requires
	// scanned.
	requestScanning(t, fx, token, true)
}

// An approval is the authority, and keeps its provenance; the plan still
// decides scanning (Astra #1076 R1 finding 1). An approved Free account's
// store is scanned like a self-serve one, and cannot be attested
// encrypted afterwards; an approved paid account's is not forced.
func TestApprovedAccountKeepsTheApprovalPath(t *testing.T) {
	t.Run("free", func(t *testing.T) {
		fx, _, token := selfServeArmed(t, "code-selfserve-approved-free")
		approveStoreAccount(t, fx, "operator@keymail.dev")
		if status, out := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token); status != http.StatusOK {
			t.Fatalf("approved provision = %d %v", status, out)
		}
		rec := storedRecord(t, fx, "titogo")
		if rec.Grant.Source != objstore.GrantSourceAccountApproval || rec.Scanning == nil || rec.Scanning.Enabled == nil || rec.Scanning.Enforce == nil {
			t.Fatalf("grant %+v scanning %+v, want the approval's grant with scanning forced", rec.Grant, rec.Scanning)
		}
		if status, _ := postJSON(t, scanURL(fx, "titogo"), map[string]any{"encrypted": true}, token); status != http.StatusConflict {
			t.Fatalf("encrypted attestation on an approved Free store = %d, want 409", status)
		}
	})
	t.Run("free, approval revoked after an unscanned store", func(t *testing.T) {
		fx, _, token := selfServeArmed(t, "code-selfserve-approved-revoked")
		fx.srv.cfg.PlanCatalog = nil // made before #1076: no plan, no scanning
		approveStoreAccount(t, fx, "operator@keymail.dev")
		if status, out := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token); status != http.StatusOK {
			t.Fatalf("provision = %d %v", status, out)
		}
		fx.srv.cfg.PlanCatalog = draftFreeStorageCatalog(t)
		if err := fx.rel.Delete(context.Background(), objstore.EntitlementKey(fx.sqid)); err != nil {
			t.Fatal(err)
		}
		if status, out := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token); status != http.StatusOK {
			t.Fatalf("re-run under the plan = %d %v", status, out)
		}
		if status, _ := postJSON(t, scanURL(fx, "titogo"), map[string]any{"encrypted": true}, token); status != http.StatusConflict {
			t.Fatalf("encrypted attestation after the move to the plan = %d, want 409", status)
		}
	})
	t.Run("paid", func(t *testing.T) {
		fx, _, token := selfServeArmed(t, "code-selfserve-approved-paid")
		if _, err := fx.st.SetAccountPlan(OpsAccountID, "personal", nil, PlanSourceOperator, nil, "test", "op", time.Now()); err != nil {
			t.Fatal(err)
		}
		approveStoreAccount(t, fx, "operator@keymail.dev")
		if status, out := postJSON(t, storeProvisionURL(fx, "titogo"), map[string]any{}, token); status != http.StatusOK {
			t.Fatalf("approved provision = %d %v", status, out)
		}
		if rec := storedRecord(t, fx, "titogo"); rec.Grant.Source != objstore.GrantSourceAccountApproval || rec.Scanning != nil {
			t.Fatalf("grant %+v scanning %+v, want the approval's grant and no forced scanning", rec.Grant, rec.Scanning)
		}
	})
}

// Every environment store is refused on a plan that requires scanning, a
// repair of one made earlier included (Paul, #1086 decision 5); the
// existing store is left as it is.
func TestScanRequiredRefusesEveryEnvironmentStore(t *testing.T) {
	fx, _, token := selfServeArmed(t, "code-selfserve-env-repair")
	grantStoreIn(t, fx, token, "beta") // an operator's grant, before
	before := storedRecordIn(t, fx, "titogo", "beta")
	approveStoreAccount(t, fx, "operator@keymail.dev")
	status, out := postJSON(t, storeProvisionURL(fx, "titogo")+"?environment=beta", map[string]any{}, token)
	if status != http.StatusConflict || !strings.Contains(out["error"].(string), "leave out --environment") {
		t.Fatalf("repair of an existing environment store = %d %v, want the scan-required refusal", status, out)
	}
	if after := storedRecordIn(t, fx, "titogo", "beta"); after.Provisioned == nil || after.Provisioned.KeyID != before.Provisioned.KeyID {
		t.Fatalf("the refused repair changed the existing store: %+v", after.Provisioned)
	}
}

func storedRecordIn(t *testing.T, fx *consoleFixture, app, env string) *objstore.Record {
	t.Helper()
	rec, _, err := objstore.GetIn(context.Background(), fx.rel, fx.sqid, app, env)
	if err != nil || rec == nil {
		t.Fatalf("store record %s/%s: %v", app, env, err)
	}
	return rec
}

// Per-instance stores are environment stores, which are not scanned: on a
// plan that requires scanning, an approved account gets none, on the
// enable door, the preflight every create, seed and import runs, and the
// gate under the store lock (Paul, #1086 decision 8).
func TestScanRequiredRefusesPerInstanceStores(t *testing.T) {
	scanned := func(fx *consoleFixture) {
		fx.st.planExemptID = 0
		fx.srv.cfg.PlanCatalog = draftFreeStorageCatalog(t)
	}
	t.Run("enable door", func(t *testing.T) {
		fx, _, token, _ := privateStorageFixture(t, "code-scan-instance-enable")
		fx.srv.cfg.AppsDomain = "oncarlos.test"
		scanned(fx)
		status, _, out := rawReq(t, http.MethodPut, enableURL(fx, "bab", "titogo"), token, `{"private_storage":true}`)
		if status != http.StatusConflict || !strings.Contains(out, freeStorageCopy["store.scan_required.instance"]) {
			t.Fatalf("enable = %d %s, want the scan-required refusal", status, out)
		}
		assertNoPolicy(t, fx)
	})
	t.Run("create, seed and import preflight", func(t *testing.T) {
		fx, fake, acct := seededStoreFixture(t, "code-scan-instance-preflight")
		scanned(fx)
		w := httptest.NewRecorder()
		if _, ok := fx.srv.instanceStorePreflight(context.Background(), w, acct, "shop"); ok || w.Code != http.StatusConflict {
			t.Fatalf("preflight = %v (%d %s), want the scan-required refusal", ok, w.Code, w.Body.String())
		}
		untouched(t, fake, "a refused per-instance preflight")
	})
	t.Run("under the store lock", func(t *testing.T) {
		fx, fake, acct := seededStoreFixture(t, "code-scan-instance-locked")
		scanned(fx)
		w := httptest.NewRecorder()
		if _, ok, err := fx.srv.instanceStoreProvisionFor(context.Background(), w, acct, "shop", "canary", "alice@keymail.dev", seedA); ok || err != nil || w.Code != http.StatusConflict {
			t.Fatalf("provision = %v, %v (%d %s), want the scan-required refusal", ok, err, w.Code, w.Body.String())
		}
		untouched(t, fake, "a refused per-instance store")
		if rec, _, _ := objstore.GetIn(context.Background(), fx.rel, fx.sqid, "shop", "canary"); rec != nil {
			t.Fatalf("a refused per-instance store was declared: %+v", rec)
		}
	})
	t.Run("a paid plan still may", func(t *testing.T) {
		fx, _, acct := seededStoreFixture(t, "code-scan-instance-paid")
		scanned(fx)
		if _, err := fx.st.SetAccountPlan(OpsAccountID, "personal", nil, PlanSourceOperator, nil, "test", "op", time.Now()); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		if _, ok, err := fx.srv.instanceStoreProvisionFor(context.Background(), w, acct, "shop", "canary", "alice@keymail.dev", seedA); !ok || err != nil {
			t.Fatalf("paid provision = %v, %v (%d %s)", ok, err, w.Code, w.Body.String())
		}
	})
}
