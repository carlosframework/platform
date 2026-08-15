package console

// The console rent-boxes flow (accountfleet.go, Task 12): GET/POST
// /a/{sqid}/fleet/rent drives the SAME walk (provisionBoxes, boxes.go) the
// CLI API door calls — one implementation, two doors. The properties that
// matter, in the order they'd hurt if lost: GET shows the priced catalog and
// quota headroom; POST actually launches a box through the walk and lands on
// the fleet page; a non-member gets the byte-identical 404 every other
// account route gives, on both verbs; a missing or wrong CSRF token refuses
// before the walk ever runs; and an ordinary refusal (quota reached) costs
// the member nothing they typed — the page re-renders inline, not a 500 and
// not a blank redirect.

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/objstore"
)

// fleetRentFixture is a console wired for rent-boxes browser tests: a
// compute + objstore fake, the fleet-bucket prefix, an https origin (the box
// user-data's tunnel URL must be https — buildBoxUserData's own check) and a
// one-row priced catalog (seedBoxCatalog, boxes_test.go). Unlike boxFixture,
// this fixture never touches the CLI OAuth ceremony, so cfg.Origin can be
// swapped straight away — the keymail client's client_id was already
// captured off the ORIGINAL cfg.Origin at NewServer time (keymail.go), so
// browser sign-in is unaffected either way.
func fleetRentFixture(t *testing.T) (*consoleFixture, *compute.MemProvisioner, *objstore.MemProvisioner) {
	t.Helper()
	fx := newConsoleFixture(t)
	cp := compute.NewMemProvisioner()
	op := objstore.NewMemProvisioner("eu-west-1")
	fx.srv.cfg.Compute = cp
	fx.srv.cfg.StoreProvisioner = op
	fx.srv.cfg.ComputeBucketPrefix = "carlos-fleet"
	fx.srv.cfg.Origin = "https://edge.example.com"
	seedBoxCatalog(t, fx)
	return fx, cp, op
}

// TestFleetRentFormGET: the catalog's four facts, the honesty items verbatim
// from spec §6 (no shell access; single-box apps 503, nothing migrates), and
// the quota headroom all land on the page.
func TestFleetRentFormGET(t *testing.T) {
	fx, _, _ := fleetRentFixture(t)
	c := signInPaul(t, fx)

	st, _, body := get(t, c, fx.u("/fleet/rent"))
	if st != http.StatusOK {
		t.Fatalf("GET /fleet/rent = %d, want 200:\n%s", st, body)
	}
	for _, want := range []string{
		"eu-west-1", "t4g.small", "$0.0123",
		"No customer shell access.",
		"Single-box apps 503 when the box is down; nothing migrates.",
		"0 of 2 boxes in use", "2 remaining",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("rent form missing %q in:\n%s", want, body)
		}
	}
}

// TestFleetRentSubmitPOST: POST drives the SAME walk the CLI API door calls
// (asserted via the fake compute provisioner actually launching an
// instance) and redirects to the fleet's own page.
func TestFleetRentSubmitPOST(t *testing.T) {
	fx, cp, _ := fleetRentFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	st, loc, body := postForm(t, c, fx.u("/fleet/rent"), url.Values{
		"csrf": {csrf}, "fleet": {"myfleet"}, "region": {"eu-west-1"},
		"instance_type": {"t4g.small"}, "count": {"1"},
	})
	if st != http.StatusSeeOther {
		t.Fatalf("POST /fleet/rent = %d, want 303:\n%s", st, body)
	}
	if loc != fx.path("/fleets/myfleet") {
		t.Fatalf("redirect = %q, want the fleet page /a/%s/fleets/myfleet", loc, fx.sqid)
	}
	if mb := cp.Boxes["myfleet/b1"]; mb == nil {
		t.Fatalf("rent form did not drive the walk — no instance launched; have %v", cp.Boxes)
	}
	boxes, err := fx.st.ListRentedBoxes(fx.sqid)
	if err != nil || len(boxes) != 1 {
		t.Fatalf("rented boxes: %v (n=%d), want 1", err, len(boxes))
	}

	// The redirect carries a flash the fleet page renders.
	st, _, fleetBody := get(t, c, fx.u("/fleets/myfleet"))
	if st != http.StatusOK {
		t.Fatalf("GET the fleet page after renting = %d:\n%s", st, fleetBody)
	}
	if !strings.Contains(fleetBody, "Provisioned 1 box on myfleet.") {
		t.Fatalf("fleet page missing the rent flash:\n%s", fleetBody)
	}
}

// TestFleetRentNonMemberByteIdentical404: a stranger's GET and POST both
// answer the exact same 404 an unrouted URL gets — the account gate's
// standing rule, and it must hold on this door as much as any other.
func TestFleetRentNonMemberByteIdentical404(t *testing.T) {
	fx, cp, _ := fleetRentFixture(t)
	fx.setUser("bob@keymail.dev")
	stranger := newBrowser(t)
	signUp(t, fx, stranger, "code-rent-bob")

	ghostStatus, _, ghostBody := get(t, stranger, fx.ts.URL+"/definitely-not-a-page")

	getStatus, _, getBody := get(t, stranger, fx.u("/fleet/rent"))
	if getStatus != http.StatusNotFound || getStatus != ghostStatus || getBody != ghostBody {
		t.Fatalf("non-member GET /fleet/rent = %d %q, want byte-identical 404 %q", getStatus, getBody, ghostBody)
	}

	csrf := sessionToken(t, fx, stranger)
	postStatus, _, postBody := postForm(t, stranger, fx.u("/fleet/rent"), url.Values{
		"csrf": {csrf}, "fleet": {"x"}, "region": {"eu-west-1"}, "instance_type": {"t4g.small"},
	})
	if postStatus != http.StatusNotFound || postBody != ghostBody {
		t.Fatalf("non-member POST /fleet/rent = %d %q, want byte-identical 404 %q", postStatus, postBody, ghostBody)
	}
	if len(cp.Boxes) != 0 {
		t.Fatalf("non-member POST launched a box: %v", cp.Boxes)
	}
}

// TestFleetRentCSRFRefused: a missing or wrong CSRF token refuses before the
// walk ever runs — no box launched either way.
func TestFleetRentCSRFRefused(t *testing.T) {
	fx, cp, _ := fleetRentFixture(t)
	c := signInPaul(t, fx)

	// Wrong token (a replay of some other session's/stale token).
	st, _, body := postForm(t, c, fx.u("/fleet/rent"), url.Values{
		"csrf": {"not-the-session-token"}, "fleet": {"myfleet"},
		"region": {"eu-west-1"}, "instance_type": {"t4g.small"},
	})
	if st != http.StatusForbidden {
		t.Fatalf("wrong csrf = %d, want 403:\n%s", st, body)
	}

	// Missing token entirely.
	st, _, body = postForm(t, c, fx.u("/fleet/rent"), url.Values{
		"fleet": {"myfleet"}, "region": {"eu-west-1"}, "instance_type": {"t4g.small"},
	})
	if st != http.StatusForbidden {
		t.Fatalf("missing csrf = %d, want 403:\n%s", st, body)
	}

	if len(cp.Boxes) != 0 {
		t.Fatalf("a CSRF-refused POST still launched a box: %v", cp.Boxes)
	}
}

// TestFleetRentOverQuotaReRendersInline: the walk's quota refusal (413) comes
// back as an ordinary re-render of this same page — catalog, quota headroom
// and the refusal all present — never a 500, and never a bare redirect that
// loses what the member typed.
func TestFleetRentOverQuotaReRendersInline(t *testing.T) {
	fx, cp, _ := fleetRentFixture(t)
	if err := fx.st.SetBoxQuota(fx.sqid, 1); err != nil {
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	st, loc, body := postForm(t, c, fx.u("/fleet/rent"), url.Values{
		"csrf": {csrf}, "fleet": {"myfleet"}, "region": {"eu-west-1"},
		"instance_type": {"t4g.small"}, "count": {"2"},
	})
	if st != http.StatusRequestEntityTooLarge {
		t.Fatalf("over-quota POST = %d, want 413 (inline re-render, not a redirect or 500):\n%s", st, body)
	}
	if loc != "" {
		t.Fatalf("over-quota POST set a redirect Location %q, want none — an inline re-render", loc)
	}
	if !strings.Contains(body, "box quota reached") {
		t.Fatalf("over-quota re-render missing the walk's own refusal inline:\n%s", body)
	}
	// A genuine re-render, not a bare error page: the catalog and the
	// member's own input are both still there.
	if !strings.Contains(body, "t4g.small") {
		t.Fatalf("over-quota re-render lost the catalog:\n%s", body)
	}
	if !strings.Contains(body, `value="myfleet"`) {
		t.Fatalf("over-quota re-render did not echo the submitted fleet name:\n%s", body)
	}
	if len(cp.Boxes) != 0 {
		t.Fatalf("over-quota POST launched %d boxes, want 0", len(cp.Boxes))
	}
}

// TestFleetRentUnknownCatalogRowReRendersInline: a second ordinary-refusal
// shape (not quota) takes the same inline path — status 404 with a message
// (as opposed to the empty-message cross-account 404), never confused with
// the byte-identical unknown-fleet 404 above.
func TestFleetRentUnknownCatalogRowReRendersInline(t *testing.T) {
	fx, cp, _ := fleetRentFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	st, _, body := postForm(t, c, fx.u("/fleet/rent"), url.Values{
		"csrf": {csrf}, "fleet": {"myfleet"}, "region": {"us-east-1"},
		"instance_type": {"m5.large"}, "count": {"1"},
	})
	if st != http.StatusNotFound {
		t.Fatalf("unknown catalog row POST = %d, want 404 (with a message, inline)", st)
	}
	if !strings.Contains(body, "no catalog entry") {
		t.Fatalf("unknown catalog row re-render missing the walk's own message:\n%s", body)
	}
	if len(cp.Boxes) != 0 {
		t.Fatalf("unknown catalog row POST launched %d boxes, want 0", len(cp.Boxes))
	}
}

// TestFleetRentLinkedFromFleetTab: the account Fleet tab links to the rent
// flow next to BYO (spec §5's "gains a 'Rent boxes' flow next to BYO").
func TestFleetRentLinkedFromFleetTab(t *testing.T) {
	fx, _, _ := fleetRentFixture(t)
	c := signInPaul(t, fx)

	st, _, body := get(t, c, fx.u("/fleet"))
	if st != http.StatusOK {
		t.Fatalf("GET /fleet = %d:\n%s", st, body)
	}
	if !strings.Contains(body, `href="/a/ops/fleet/rent"`) {
		t.Fatalf("Fleet tab missing a link to the rent flow:\n%s", body)
	}
}
