package console

// Witnesses for Paul's Plan 3 Task 13 ruling as it meets every place door:
// carlos apps place refuses an app whose established kind is rootfs, any
// target, the same target included, with RFS-3-C24, before the claim branch
// (rootfs apps Plan 4 Task 4, preflight rows 4.10 to 4.12). The refusal is
// built; these pin the edges TestPlaceRefusesARootfsKindApp does not.

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// An app already placed on a fleet, then established as rootfs, is refused
// when asked for the same fleet again: the kind check comes before any
// comparison with where the app already is, so a rootfs app has no no-op
// place either.
func TestPlaceRootfsSameTargetIsRefused(t *testing.T) {
	fx, token, reg := placeKindWorld(t, "code-rfs-place-same")
	if code, _, raw := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, `{"target":"fleet/pi"}`); code != http.StatusOK {
		t.Fatalf("place before the app has a kind = %d %s, want 200", code, raw)
	}
	putKindMarker(t, fx, release.KindRootfs)
	before := readPlaceState(t, fx, reg)
	if before.placement != "fleet/pi" {
		t.Fatalf("setup: placement = %q, want fleet/pi", before.placement)
	}
	code, _, raw := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, `{"target":"fleet/pi"}`)
	if code != http.StatusConflict || errorText(raw) != rootfsPlaceWant {
		t.Fatalf("same-target place of a rootfs app = %d %s, want 409 %q", code, raw, rootfsPlaceWant)
	}
	if after := readPlaceState(t, fx, reg); !after.equal(before) {
		t.Fatalf("a refused place wrote:\nbefore %+v\nafter  %+v", before, after)
	}
}

// On a console that keeps host claims, a rootfs app is refused before the
// claim branch is reached: with no claim engine wired, that branch would
// answer 503, and with one it would start an operation. Placing onto a fleet
// and clearing the placement are both refused with C24, and nothing is
// written.
func TestPlaceRootfsRefusesBeforeTheClaim(t *testing.T) {
	fx, token, reg := placeKindWorld(t, "code-rfs-place-claim")
	putKindMarker(t, fx, release.KindRootfs)
	fx.srv.cfg.HostClaim = true
	if fx.srv.cfg.ClaimPlacement != nil {
		t.Fatal("setup: ClaimPlacement must be nil so the claim branch would answer 503")
	}
	for _, body := range []string{`{"target":"fleet/pi"}`, `{"target":""}`} {
		before := readPlaceState(t, fx, reg)
		code, _, raw := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, body)
		if code != http.StatusConflict || errorText(raw) != rootfsPlaceWant {
			t.Fatalf("place %s with host claims on = %d %s, want 409 %q", body, code, raw, rootfsPlaceWant)
		}
		if after := readPlaceState(t, fx, reg); !after.equal(before) {
			t.Fatalf("place %s: a refused place wrote:\nbefore %+v\nafter  %+v", body, before, after)
		}
	}
}

// Both browser doors say the refusal: a 303 back to the page the form lives
// on, with C24 in the flash, and the app's placement as it was.
func TestPlaceRootfsBrowserFlash(t *testing.T) {
	fx, _, reg := placeKindWorld(t, "code-rfs-place-browser")
	putKindMarker(t, fx, release.KindRootfs)
	c := newBrowser(t)
	signUp(t, fx, c, "code-rfs-place-browser-in")
	csrf := sessionToken(t, fx, c)
	before := readPlaceState(t, fx, reg)
	want := html.EscapeString(rootfsPlaceWords)

	status, loc, _ := postForm(t, c, fx.u("/apps/shop/place"), url.Values{"csrf": {csrf}, "target": {"fleet/pi"}})
	if status != http.StatusSeeOther || !strings.HasSuffix(loc, "/apps/shop/settings/placement") {
		t.Fatalf("app place page = %d to %q, want 303 to the placement settings", status, loc)
	}
	if _, _, body := get(t, c, fx.u("/apps/shop/settings/placement")); !strings.Contains(body, want) {
		t.Fatalf("no C24 flash on the app's placement page:\n%s", body)
	}

	status, loc, _ = postForm(t, c, fx.u("/fleets/pi/place"), url.Values{"csrf": {csrf}, "app": {"shop"}})
	if status != http.StatusSeeOther || !strings.HasSuffix(loc, "/fleets/pi") {
		t.Fatalf("fleet place page = %d to %q, want 303 to the fleet page", status, loc)
	}
	if _, _, body := get(t, c, fx.u("/fleets/pi")); !strings.Contains(body, want) {
		t.Fatalf("no C24 flash on the fleet page:\n%s", body)
	}

	if after := readPlaceState(t, fx, reg); !after.equal(before) {
		t.Fatalf("a refused place wrote:\nbefore %+v\nafter  %+v", before, after)
	}
}
