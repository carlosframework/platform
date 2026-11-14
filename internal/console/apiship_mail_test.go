package console

import (
	"context"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// TestAPIShipStoresAndEchoesMail: the ship door accepts the mail declaration
// (`carlos ship --mail submit`), stores it on the manifest and echoes it on
// both the fresh and the identical re-ship answer, exactly as it does
// stateless; it refuses any other value, a re-ship that changes the
// declaration, and a rootfs release that carries one. A ship without it
// echoes no mail key.
func TestAPIShipStoresAndEchoesMail(t *testing.T) {
	f := rootfsShipFixture(t)
	art := shipPart{name: "linux-arm64", body: randomBytes(t, 256)}
	declared := map[string]any{"version": "v1", "kind": "binary", "mail": release.MailSubmit}

	for i, want := range []int{http.StatusCreated, http.StatusOK} {
		status, out := postShip(t, f.url("shop"), f.token, []shipPart{metaOf(t, declared), art})
		if status != want || out["mail"] != release.MailSubmit {
			t.Fatalf("ship %d = %d %v, want %d echoing mail submit", i, status, out, want)
		}
	}
	m, err := release.GetManifest(context.Background(), f.fx.rel, "bab", "shop", "v1")
	if err != nil || m.Mail != release.MailSubmit {
		t.Fatalf("stored manifest = %+v, %v, want mail submit", m, err)
	}

	undeclared := map[string]any{"version": "v1", "kind": "binary"}
	if status, out := postShip(t, f.url("shop"), f.token, []shipPart{metaOf(t, undeclared), art}); status != http.StatusConflict {
		t.Fatalf("re-ship dropping the declaration = %d %v, want 409", status, out)
	}

	undeclared["version"] = "v2"
	status, out := postShip(t, f.url("shop"), f.token, []shipPart{metaOf(t, undeclared), {name: "linux-arm64", body: randomBytes(t, 256)}})
	if status != http.StatusCreated {
		t.Fatalf("undeclared ship = %d %v", status, out)
	}
	if _, present := out["mail"]; present {
		t.Fatalf("an undeclared ship echoes mail: %v", out)
	}

	bad := map[string]any{"version": "v3", "kind": "binary", "mail": "smtp"}
	if status, out := postShip(t, f.url("shop"), f.token, []shipPart{metaOf(t, bad), art}); status != http.StatusBadRequest {
		t.Fatalf("mail smtp = %d %v, want 400", status, out)
	}
	if _, err := release.GetManifest(context.Background(), f.fx.rel, "bab", "shop", "v3"); err == nil {
		t.Fatal("a refused ship stored a manifest")
	}
}

func TestAPIShipRefusesMailOnRootfs(t *testing.T) {
	f := rootfsShipFixture(t)
	img := randomBytes(t, 4096)
	fields := rootfsFields("0.1.0-1", len(img), false)
	fields["mail"] = release.MailSubmit
	status, out := postShip(t, f.url("shop"), f.token, []shipPart{metaOf(t, fields), {name: "rootfs-linux-arm64", body: img}})
	if status != http.StatusBadRequest {
		t.Fatalf("rootfs with mail = %d %v, want 400", status, out)
	}
	f.assertNothingWritten(t, "shop")
	f.assertScratchEmpty(t)
}
