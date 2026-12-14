package console

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The approved image-size rows the ship door speaks (docs/superpowers/plans/
// 2026-11-10-edge-image-resize-copy.md).
const (
	img4Size8Text = "image size 8 must be from 16 to 4096 pixels."
	img7Text      = "image sizes need an asset folder to resize from. declare the folder your images are in with --assets, for example /media/."
	img10Text     = "version v1 was already shipped with different image sizes. ship a new version to change them."
)

// metaPartSizes is metaPart with an assets block carrying sizes, the way
// `carlos ship --assets ... --image-sizes ...` sends it.
func metaPartSizes(t *testing.T, version string, paths []string, sizes []int) shipPart {
	t.Helper()
	assets := map[string]any{"paths": paths}
	if sizes != nil {
		assets["sizes"] = sizes
	}
	raw, err := json.Marshal(map[string]any{"version": version, "kind": "binary", "assets": assets})
	if err != nil {
		t.Fatal(err)
	}
	return shipPart{name: "meta", body: raw}
}

func sizesOf(v any) []int {
	m, _ := v.(map[string]any)
	raw, _ := m["sizes"].([]any)
	var out []int
	for _, n := range raw {
		f, _ := n.(float64)
		out = append(out, int(f))
	}
	return out
}

func TestAPIShipCarriesSizesIntoTheManifest(t *testing.T) {
	fx, token, u := shipAssetsFixture(t, "code-ship-sizes")
	art := shipPart{name: "linux-arm64", body: randomBytes(t, 64)}
	code, out := postShip(t, u, token, []shipPart{metaPartSizes(t, "v1", []string{"/media/"}, []int{80, 48}), art})
	if code != http.StatusCreated {
		t.Fatalf("ship = %d %v, want 201", code, out)
	}
	m, err := release.GetManifest(context.Background(), fx.rel, shipAssetsAccount, "shop", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if m.Assets == nil || !slices.Equal(m.Assets.Sizes, []int{80, 48}) {
		t.Fatalf("stored assets = %+v, want sizes [80 48]", m.Assets)
	}
}

// TestAPIShipRefusesBadSizes and TestAPIShipRefusesSizesWithoutPaths: a CLI
// that skipped its own check meets the grammar at the door, and nothing is
// stored.
func TestAPIShipRefusesBadSizes(t *testing.T) {
	fx, token, u := shipAssetsFixture(t, "code-ship-sizes-bad")
	code, out := postShip(t, u, token, []shipPart{metaPartSizes(t, "v1", []string{"/media/"}, []int{8}), {name: "linux-arm64", body: randomBytes(t, 8)}})
	if code != http.StatusBadRequest || out["error"] != img4Size8Text {
		t.Fatalf("ship with size 8 = %d %v, want 400 %q", code, out, img4Size8Text)
	}
	if _, err := release.GetManifest(context.Background(), fx.rel, shipAssetsAccount, "shop", "v1"); err == nil {
		t.Fatal("a refused ship stored a manifest")
	}
}

func TestAPIShipRefusesSizesWithoutPaths(t *testing.T) {
	fx, token, u := shipAssetsFixture(t, "code-ship-sizes-nopaths")
	code, out := postShip(t, u, token, []shipPart{metaPartSizes(t, "v1", nil, []int{48}), {name: "linux-arm64", body: randomBytes(t, 8)}})
	if code != http.StatusBadRequest || out["error"] != img7Text {
		t.Fatalf("ship with sizes and no folders = %d %v, want 400 %q", code, out, img7Text)
	}
	if _, err := release.GetManifest(context.Background(), fx.rel, shipAssetsAccount, "shop", "v1"); err == nil {
		t.Fatal("a refused ship stored a manifest")
	}
}

// TestAPIShipRefusesResizingAReship: a re-ship with other sizes, or none, is
// a different release (409, IMG-10); the same sizes in another order are the
// same declaration.
func TestAPIShipRefusesResizingAReship(t *testing.T) {
	fx, token, u := shipAssetsFixture(t, "code-ship-sizes-reship")
	art := shipPart{name: "linux-arm64", body: randomBytes(t, 64)}
	paths := []string{"/media/"}
	if code, out := postShip(t, u, token, []shipPart{metaPartSizes(t, "v1", paths, []int{48, 80}), art}); code != http.StatusCreated {
		t.Fatalf("ship = %d %v", code, out)
	}
	if code, out := postShip(t, u, token, []shipPart{metaPartSizes(t, "v1", paths, []int{80, 48}), art}); code != http.StatusOK {
		t.Fatalf("re-ship, sizes reordered = %d %v, want 200", code, out)
	}
	for name, sizes := range map[string][]int{"other sizes": {48}, "no sizes": nil} {
		if code, out := postShip(t, u, token, []shipPart{metaPartSizes(t, "v1", paths, sizes), art}); code != http.StatusConflict || out["error"] != img10Text {
			t.Fatalf("re-ship with %s = %d %v, want 409 %q", name, code, out, img10Text)
		}
	}
	m, err := release.GetManifest(context.Background(), fx.rel, shipAssetsAccount, "shop", "v1")
	if err != nil || m.Assets == nil || !slices.Equal(m.Assets.Sizes, []int{48, 80}) {
		t.Fatalf("stored assets = %+v, %v, want them unchanged", m.Assets, err)
	}
}

func TestAPIShipEchoesSizes(t *testing.T) {
	_, token, u := shipAssetsFixture(t, "code-ship-sizes-echo")
	art := shipPart{name: "linux-arm64", body: randomBytes(t, 64)}
	paths := []string{"/media/"}
	code, out := postShip(t, u, token, []shipPart{metaPartSizes(t, "v1", paths, []int{48, 80}), art})
	if code != http.StatusCreated || !slices.Equal(sizesOf(out["assets"]), []int{48, 80}) {
		t.Fatalf("ship = %d %v, want 201 echoing the sizes", code, out)
	}
	code, out = postShip(t, u, token, []shipPart{metaPartSizes(t, "v1", paths, []int{80, 48}), art})
	if code != http.StatusOK || !slices.Equal(sizesOf(out["assets"]), []int{48, 80}) {
		t.Fatalf("re-ship = %d %v, want 200 echoing the stored order", code, out)
	}
}
