package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// epc1Text is the approved copy row EPC-1.
const epc1Text = "pages must be on or off."

// TestPatchInstancePagesOffAndOn: "off" stores false, "on" clears the field,
// anything else is EPC-1 with nothing written and nothing announced, and the
// audit line names the field.
func TestPatchInstancePagesOffAndOn(t *testing.T) {
	fx, token := assetsFixture(t, "code-pages-patch")
	const host = "shop.example.com"
	putAssetRecord(t, fx, host, "0123456789abcdef")
	pu := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/instances/" + host
	key := provision.RecordKey(shipAssetsAccount, assetsApp, host)

	before := serial(t, fx)
	status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"pages":"off"}`)
	if status != http.StatusOK {
		t.Fatalf("patch pages off = %d %s", status, out)
	}
	var echoed provision.Record
	if err := json.Unmarshal([]byte(out), &echoed); err != nil {
		t.Fatal(err)
	}
	if echoed.Pages == nil || *echoed.Pages {
		t.Fatalf("echoed pages = %v, want false", echoed.Pages)
	}
	if rec := assetRecord(t, fx, host); rec.Pages == nil || *rec.Pages || rec.PagesOn() {
		t.Fatalf("stored pages = %v, want false", rec.Pages)
	}
	if got := serial(t, fx); got != before+1 {
		t.Fatalf("serial after off = %d, want one bump past %d", got, before)
	}
	details := assetEventDetails(t, fx, "instance-update")
	if len(details) == 0 || details[0] != "updated instance shop.example.com (pages) (cli)" {
		t.Fatalf("instance-update details = %q, want the newest to name pages", details)
	}

	status, _, out = rawReq(t, http.MethodPatch, pu, token, `{"pages":"on"}`)
	if status != http.StatusOK {
		t.Fatalf("patch pages on = %d %s", status, out)
	}
	if rec := assetRecord(t, fx, host); rec.Pages != nil || !rec.PagesOn() {
		t.Fatalf("stored pages after on = %v, want absent", rec.Pages)
	}
	raw, _, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"pages"`) {
		t.Fatalf("an on record still carries the key: %s", raw)
	}

	for _, bad := range []string{`"maybe"`, `""`, `"ON"`, `"true"`} {
		before := serial(t, fx)
		status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"pages":`+bad+`}`)
		var body map[string]string
		_ = json.Unmarshal([]byte(out), &body)
		if status != http.StatusBadRequest || body["error"] != epc1Text {
			t.Fatalf("patch pages %s = %d %s, want 400 %q", bad, status, out, epc1Text)
		}
		after, _, err := fx.rel.Get(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(raw) {
			t.Fatalf("a refused patch %s wrote:\n%s\nwas\n%s", bad, after, raw)
		}
		if got := serial(t, fx); got != before {
			t.Fatalf("a refused patch %s bumped the serial", bad)
		}
	}
}
