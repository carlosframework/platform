package main

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
)

// TestSetPagesCLI pins instanceSetPages's wire (a PATCH carrying "pages"),
// the older-console refusal (EPC-5) and the two result lines (EPC-3, EPC-4).
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// door is tested in internal/console (TestPatchInstancePagesOffAndOn).
func TestSetPagesCLI(t *testing.T) {
	sess, got := assetsDoor(t, http.StatusOK, `{"host":"shop.example.com"}`)
	acct := apiAcct{Seg: "abc"}
	if _, err := sess.instanceSetPages(context.Background(), acct, "shop", "shop.example.com", false, "debugging"); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPatch || got.Path != "/api/cli/apps/abc/shop/instances/shop.example.com" {
		t.Fatalf("request = %s %s", got.Method, got.Path)
	}
	if got.Body != `{"pages":"off","message":"debugging"}` {
		t.Fatalf("off body = %q", got.Body)
	}
	if _, err := sess.instanceSetPages(context.Background(), acct, "shop", "shop.example.com", true); err != nil {
		t.Fatal(err)
	}
	if got.Body != `{"pages":"on"}` {
		t.Fatalf("on body = %q", got.Body)
	}

	old, _ := assetsDoor(t, http.StatusBadRequest, `{"error":"nothing to update — send addrs, probe, steering, environment, gate, or a combination"}`)
	_, err := old.instanceSetPages(context.Background(), acct, "shop", "shop.example.com", false)
	want := "this console predates `carlos instances set-pages` (deploy a console built from current main)"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	refused, _ := assetsDoor(t, http.StatusBadRequest, `{"error":"pages must be on or off."}`)
	_, err = refused.instanceSetPages(context.Background(), acct, "shop", "shop.example.com", true)
	if err == nil || err.Error() != "pages must be on or off." {
		t.Fatalf("err = %v", err)
	}

	var b bytes.Buffer
	printSetPages(&b, "shop.example.com", true)
	printSetPages(&b, "shop.example.com", false)
	wantOut := "shop.example.com will keep copies of the pages its app marks for caching. servers pick this up within a minute.\n" +
		"shop.example.com will keep no copies of its pages. servers pick this up within a minute.\n"
	if b.String() != wantOut {
		t.Fatalf("got\n%q\nwant\n%q", b.String(), wantOut)
	}
	if !strings.Contains(instancesSetPagesUsage, "set-pages --app <a>") {
		t.Fatal("usage does not name set-pages")
	}
}
