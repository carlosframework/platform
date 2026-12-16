package console

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// metaPartJIT is the meta part `carlos ship --jit` sends for kind.
func metaPartJIT(t *testing.T, version, kind string, jit bool) shipPart {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"version": version, "kind": kind, "jit": jit})
	if err != nil {
		t.Fatal(err)
	}
	return shipPart{name: "meta", body: raw}
}

func TestAPIShipBinaryJITIsRecorded(t *testing.T) {
	fx := newConsoleFixture(t)
	liftShipBudget(fx)
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-jit")
	u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/releases"
	art := shipPart{name: "linux-arm64", body: randomBytes(t, 64)}

	code, out := postShip(t, u, token, []shipPart{metaPartJIT(t, "jit1", "binary", true), art})
	if code != http.StatusCreated || out["jit"] != true {
		t.Fatalf("ship = %d %v, want 201 echoing jit", code, out)
	}
	m, err := release.GetManifest(context.Background(), fx.rel, fx.sqid, "kass", "jit1")
	if err != nil || !m.JIT {
		t.Fatalf("stored manifest = %+v, %v, want jit", m, err)
	}
	if code, out = postShip(t, u, token, []shipPart{metaPartJIT(t, "jit1", "binary", true), art}); code != http.StatusOK || out["jit"] != true {
		t.Fatalf("identical re-ship = %d %v, want 200 echoing jit", code, out)
	}
	// Without jit the answer names none, as before.
	code, out = postShip(t, u, token, []shipPart{metaPart(t, "jit2", "binary"), {name: "linux-arm64", body: randomBytes(t, 64)}})
	if _, present := out["jit"]; code != http.StatusCreated || present {
		t.Fatalf("ship without jit = %d %v", code, out)
	}
}

func TestAPIShipStaticJITRefused(t *testing.T) {
	fx := newConsoleFixture(t)
	liftShipBudget(fx)
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-jit-static")
	u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/releases"
	code, out := postShip(t, u, token, []shipPart{metaPartJIT(t, "jit3", "static", true), {name: "site.tar.gz", body: randomBytes(t, 64)}})
	wantRefusal(t, "static with jit", code, out, http.StatusBadRequest, "jit belongs to binary and rootfs releases only")
	if _, err := release.GetManifest(context.Background(), fx.rel, fx.sqid, "kass", "jit3"); err == nil {
		t.Fatal("a refused ship stored a manifest")
	}
}

func TestAPIShipBinaryReshipWithDifferentJITConflicts(t *testing.T) {
	fx := newConsoleFixture(t)
	liftShipBudget(fx)
	token := cliToken(t, fx, "paul@keymail.dev", "code-ship-jit-reship")
	u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/releases"
	art := shipPart{name: "linux-arm64", body: randomBytes(t, 64)}
	want := "version jit1 was already shipped with a different jit setting. versions are immutable, so ship under a new version"

	if code, out := postShip(t, u, token, []shipPart{metaPart(t, "jit1", "binary"), art}); code != http.StatusCreated {
		t.Fatalf("ship = %d %v", code, out)
	}
	code, out := postShip(t, u, token, []shipPart{metaPartJIT(t, "jit1", "binary", true), art})
	wantRefusal(t, "adding jit", code, out, http.StatusConflict, want)

	if code, out := postShip(t, u, token, []shipPart{metaPartJIT(t, "jit2", "binary", true), art}); code != http.StatusCreated {
		t.Fatalf("ship jit2 = %d %v", code, out)
	}
	code, out = postShip(t, u, token, []shipPart{metaPart(t, "jit2", "binary"), art})
	wantRefusal(t, "dropping jit", code, out, http.StatusConflict, "version jit2 was already shipped with a different jit setting. versions are immutable, so ship under a new version")
	if m, err := release.GetManifest(context.Background(), fx.rel, fx.sqid, "kass", "jit1"); err != nil || m.JIT {
		t.Fatalf("jit1 = %+v, %v, want the first ship's setting kept", m, err)
	}
}
