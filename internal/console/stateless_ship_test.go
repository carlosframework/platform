package console

import (
	"context"
	"github.com/carlosframework/platform/internal/release"
	"net/http"
	"testing"
)

func TestStatelessShipRootfs(t *testing.T) {
	for _, hibernate := range []bool{false, true} {
		t.Run(map[bool]string{false: "resident", true: "hibernate"}[hibernate], func(t *testing.T) {
			f := rootfsShipFixture(t)
			img := randomBytes(t, 4096)
			fields := rootfsFields("0.1.0-1", len(img), hibernate)
			fields["stateless"] = true
			parts := []shipPart{metaOf(t, fields), {name: "rootfs-linux-arm64", body: img}}
			for i, want := range []int{http.StatusCreated, http.StatusOK} {
				status, out := postShip(t, f.url("shop"), f.token, parts)
				if status != want || out["stateless"] != true {
					t.Fatalf("ship %d: %d %v", i, status, out)
				}
			}
			m, err := release.GetManifest(context.Background(), f.fx.rel, "bab", "shop", "0.1.0-1")
			if err != nil || !m.Stateless {
				t.Fatalf("stored manifest: %v %v", m, err)
			}
			delete(fields, "stateless")
			parts[0] = metaOf(t, fields)
			if status, out := postShip(t, f.url("shop"), f.token, parts); status != http.StatusConflict || out["error"] != release.ErrStorageDeclarationConflict.Error() {
				t.Fatalf("storage change: %d %v", status, out)
			}
			f.assertScratchEmpty(t)
		})
	}
}

func TestStatelessShipBinaryAndStatic(t *testing.T) {
	for _, kind := range []string{"binary", "static"} {
		t.Run(kind, func(t *testing.T) {
			f := rootfsShipFixture(t)
			fields := map[string]any{"version": "v1", "kind": kind, "stateless": true}
			payload := randomBytes(t, 1024)
			part := "linux-arm64"
			if kind == "static" {
				part = "site.tar.gz"
			}
			parts := []shipPart{metaOf(t, fields), {name: part, body: payload}}
			status, out := postShip(t, f.url("shop"), f.token, parts)
			if kind == "static" {
				if status != http.StatusBadRequest {
					t.Fatalf("static: %d %v", status, out)
				}
				f.assertNothingWritten(t, "shop")
				return
			}
			if status != http.StatusCreated || out["stateless"] != true {
				t.Fatalf("binary: %d %v", status, out)
			}
			if status, out = postShip(t, f.url("shop"), f.token, parts); status != http.StatusOK || out["stateless"] != true {
				t.Fatalf("re-ship: %d %v", status, out)
			}
			delete(fields, "stateless")
			parts[0] = metaOf(t, fields)
			if status, out = postShip(t, f.url("shop"), f.token, parts); status != http.StatusConflict || out["error"] != release.ErrStorageDeclarationConflict.Error() {
				t.Fatalf("storage change: %d %v", status, out)
			}
		})
	}
}
