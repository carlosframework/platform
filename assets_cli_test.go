package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// assetsDoor is a stand-in console for the CLI verbs: it records the last
// request and answers with the given status and body. Not acceptance: the
// real doors are tested in internal/console.
func assetsDoor(t *testing.T, status int, reply string) (*apiSession, *struct{ Method, Path, Body string }) {
	t.Helper()
	got := &struct{ Method, Path, Body string }{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Method, got.Path = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		got.Body = string(b)
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	t.Cleanup(ts.Close)
	return newTestSession(ts.URL), got
}

// TestInstanceSetAssetsPatches pins instanceSetAssets's wire contract: a
// PATCH to the instance door carrying "assets" as the word "on" or "off",
// always sent, since the verb has no leave-it-alone spelling.
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// doors are tested in internal/console.
func TestInstanceSetAssetsPatches(t *testing.T) {
	sess, got := assetsDoor(t, http.StatusOK, `{"host":"shop.example.com"}`)
	acct := apiAcct{Seg: "abc"}
	rec, err := sess.instanceSetAssets(context.Background(), acct, "shop", "shop.example.com", false)
	if err != nil {
		t.Fatalf("instanceSetAssets: %v", err)
	}
	if rec.Host != "shop.example.com" {
		t.Fatalf("rec = %+v", rec)
	}
	if got.Method != http.MethodPatch || got.Path != "/api/cli/apps/abc/shop/instances/shop.example.com" {
		t.Fatalf("request = %s %s", got.Method, got.Path)
	}
	if got.Body != `{"assets":"off"}` {
		t.Fatalf("off body = %q", got.Body)
	}
	if _, err := sess.instanceSetAssets(context.Background(), acct, "shop", "shop.example.com", true); err != nil {
		t.Fatal(err)
	}
	if got.Body != `{"assets":"on"}` {
		t.Fatalf("on body = %q", got.Body)
	}
}

// TestInstanceSetAssetsOlderConsole: a console that predates the field
// answers 400 "nothing to update" for a body of only "assets"; the verb says
// the console is older instead of passing that on.
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// doors are tested in internal/console.
func TestInstanceSetAssetsOlderConsole(t *testing.T) {
	sess, _ := assetsDoor(t, http.StatusBadRequest, `{"error":"nothing to update — send addrs, probe, steering, environment, gate, or a combination"}`)
	_, err := sess.instanceSetAssets(context.Background(), apiAcct{Seg: "abc"}, "shop", "shop.example.com", false)
	if err == nil || !strings.Contains(err.Error(), "predates") {
		t.Fatalf("err = %v, want the console-predates form", err)
	}
}

// TestInstanceSetAssetsSurfacesRefusalVerbatim: any other refusal reaches the
// caller as the door worded it.
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// doors are tested in internal/console.
func TestInstanceSetAssetsSurfacesRefusalVerbatim(t *testing.T) {
	sess, _ := assetsDoor(t, http.StatusBadRequest, `{"error":"assets must be on or off."}`)
	_, err := sess.instanceSetAssets(context.Background(), apiAcct{Seg: "abc"}, "shop", "shop.example.com", true)
	if err == nil || err.Error() != "assets must be on or off." {
		t.Fatalf("err = %v", err)
	}
}

// TestSetAssetsResultPrintsBothSentences pins EAC-10 and EAC-11 as a person
// reads them.
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// doors are tested in internal/console.
func TestSetAssetsResultPrintsBothSentences(t *testing.T) {
	var b bytes.Buffer
	printSetAssets(&b, "shop.example.com", true)
	printSetAssets(&b, "shop.example.com", false)
	want := "shop.example.com will keep copies of the asset folders its release declares. servers pick this up within a minute.\n" +
		"shop.example.com will keep no copies of its asset files, so every request for them reaches the app. servers pick this up within a minute.\n"
	if b.String() != want {
		t.Fatalf("got\n%q\nwant\n%q", b.String(), want)
	}
}

const purgeDoneReply = `{"instances":[{"host":"a.shop.example.com","gen":"0123456789abcdef","ok":true},{"host":"b.shop.example.com","gen":"fedcba9876543210","ok":true},{"host":"c.shop.example.com","gen":"1111111111111111","ok":true}],"complete":true}`
const purgePartialReply = `{"instances":[{"host":"a.shop.example.com","gen":"0123456789abcdef","ok":true},{"host":"b.shop.example.com","ok":false,"error":"could not update the instance record"},{"host":"c.shop.example.com","gen":"1111111111111111","ok":true}],"complete":false}`

// TestAssetsPurgePrintsComplete pins the wire (POST to the purge door) and
// EAC-12.
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// doors are tested in internal/console.
func TestAssetsPurgePrintsComplete(t *testing.T) {
	sess, got := assetsDoor(t, http.StatusOK, purgeDoneReply)
	res, err := sess.assetsPurge(context.Background(), apiAcct{Seg: "abc"}, "shop")
	if err != nil {
		t.Fatalf("assetsPurge: %v", err)
	}
	if got.Method != http.MethodPost || got.Path != "/api/cli/apps/abc/shop/assets/purge" {
		t.Fatalf("request = %s %s", got.Method, got.Path)
	}
	var b bytes.Buffer
	if !printAssetsPurge(&b, "shop", res) {
		t.Fatal("printAssetsPurge reported incomplete for a complete purge")
	}
	want := "purged the saved asset files of shop on 3 instances. servers drop the old copies within a minute.\n"
	if b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
}

// TestAssetsPurgePrintsPartial: a purge that stopped part way names the
// instance that did not change and says to run it again (EAC-13).
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// doors are tested in internal/console.
func TestAssetsPurgePrintsPartial(t *testing.T) {
	sess, _ := assetsDoor(t, http.StatusOK, purgePartialReply)
	res, err := sess.assetsPurge(context.Background(), apiAcct{Seg: "abc"}, "shop")
	if err != nil {
		t.Fatalf("assetsPurge: %v", err)
	}
	var b bytes.Buffer
	if printAssetsPurge(&b, "shop", res) {
		t.Fatal("printAssetsPurge reported complete for a partial purge")
	}
	want := "the purge of shop changed 2 of 3 instances and left these unchanged: b.shop.example.com. run carlos assets purge --app shop again to finish it.\n"
	if b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
}

// TestAssetsPurgeOlderConsole: a 404 from the purge door is the mux of a
// console that has no such route, or an unknown app; the message says both,
// the form the restart verb uses.
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// doors are tested in internal/console.
func TestAssetsPurgeOlderConsole(t *testing.T) {
	sess, _ := assetsDoor(t, http.StatusNotFound, "404 page not found\n")
	_, err := sess.assetsPurge(context.Background(), apiAcct{Seg: "abc"}, "shop")
	if err == nil || !strings.Contains(err.Error(), "this console predates `carlos assets`") {
		t.Fatalf("err = %v, want the console-predates form", err)
	}
	if !strings.Contains(err.Error(), "check --account and --app") {
		t.Fatalf("err = %v, want the membership reading kept", err)
	}
	if _, err := sess.assetsStatus(context.Background(), apiAcct{Seg: "abc"}, "shop"); err == nil || !strings.Contains(err.Error(), "predates `carlos assets`") {
		t.Fatalf("status err = %v", err)
	}
}

const statusReply = `{"instances":[` +
	`{"host":"a.shop.example.com","paths":["/assets/","/_app/immutable/"],"assets":"on","gen":"0123456789abcdef","published_gen":"0123456789abcdef","published_at":"2026-10-24T10:00:00Z"},` +
	`{"host":"b.shop.example.com","paths":[],"assets":"off","gen":"fedcba9876543210"}` +
	`],"truncated":false}`

// TestAssetsStatusPrintsTheBound pins the status wire (GET) and EAC-14: the
// column heads, a row per instance, and the bound sentence after them.
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// doors are tested in internal/console.
func TestAssetsStatusPrintsTheBound(t *testing.T) {
	sess, got := assetsDoor(t, http.StatusOK, statusReply)
	st, err := sess.assetsStatus(context.Background(), apiAcct{Seg: "abc"}, "shop")
	if err != nil {
		t.Fatalf("assetsStatus: %v", err)
	}
	if got.Method != http.MethodGet || got.Path != "/api/cli/apps/abc/shop/assets" {
		t.Fatalf("request = %s %s", got.Method, got.Path)
	}
	var b bytes.Buffer
	printAssetsStatus(&b, "shop", st)
	out := b.String()
	for _, want := range []string{"HOST", "FOLDERS", "ASSETS", "GENERATION", "PUBLISHED GENERATION", "PUBLISHED AT",
		"a.shop.example.com", "/assets/,/_app/immutable/", "0123456789abcdef", "2026-10-24T10:00:00Z",
		"b.shop.example.com", "off", "fedcba9876543210"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output lacks %q:\n%s", want, out)
		}
	}
	const bound = "\n\na purge is done once the published generation matches the generation. servers that can reach the platform pick up a new generation within a minute. a server that cannot stops serving the app's saved asset files within an hour.\n"
	if !strings.HasSuffix(out, bound) {
		t.Errorf("status output does not end with the bound sentence:\n%s", out)
	}
	if !strings.HasPrefix(out, "HOST") {
		t.Errorf("status output does not start with the heads:\n%s", out)
	}
	// The first body row sits between the heads and the bound.
	if strings.Index(out, "a.shop.example.com") < strings.Index(out, "PUBLISHED AT") {
		t.Errorf("rows come before the heads:\n%s", out)
	}
}

// TestAssetsStatusDecodesTheWire keeps the JSON field names the status door
// writes (internal/console assetStatusView) in step with the client's.
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// doors are tested in internal/console.
func TestAssetsStatusDecodesTheWire(t *testing.T) {
	var st apiAssetsStatus
	if err := json.Unmarshal([]byte(statusReply), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Instances) != 2 || st.Instances[0].PublishedGen != "0123456789abcdef" ||
		st.Instances[0].PublishedAt != "2026-10-24T10:00:00Z" || st.Instances[1].Assets != "off" ||
		len(st.Instances[0].Paths) != 2 {
		t.Fatalf("decoded = %+v", st)
	}
}

// TestAssetsVerbsSendTheMessage: a reason given to purge or set-assets rides
// in the request body under "message", where the doors read it.
//
// Not acceptance: the console is a stand-in that records the request; the
// real doors' audit rows are asserted in internal/console
// (TestPurgeRecordsTheMessage, TestAPIInstanceUpdateRecordsTheMessage).
func TestAssetsVerbsSendTheMessage(t *testing.T) {
	sess, got := assetsDoor(t, http.StatusOK, purgeDoneReply)
	if _, err := sess.assetsPurge(context.Background(), apiAcct{Seg: "abc"}, "shop", "after the logo change"); err != nil {
		t.Fatal(err)
	}
	if got.Body != `{"message":"after the logo change"}` {
		t.Fatalf("purge body = %q", got.Body)
	}
	if _, err := sess.instanceSetAssets(context.Background(), apiAcct{Seg: "abc"}, "shop", "shop.example.com", false, "debugging"); err != nil {
		t.Fatal(err)
	}
	if got.Body != `{"assets":"off","message":"debugging"}` {
		t.Fatalf("set-assets body = %q", got.Body)
	}
}

// TestAssetsStatusTruncatedSaysSo: when the door reports it stopped listing,
// the table keeps its heads and rows, EAC-25 replaces the sentence that says
// a purge is done once generations match (matching generations in a partial
// list prove nothing about the app), and <n> is the number listed.
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// door's cap is tested in internal/console.
func TestAssetsStatusTruncatedSaysSo(t *testing.T) {
	reply := strings.Replace(statusReply, `"truncated":false`, `"truncated":true`, 1)
	sess, _ := assetsDoor(t, http.StatusOK, reply)
	st, err := sess.assetsStatus(context.Background(), apiAcct{Seg: "abc"}, "shop")
	if err != nil {
		t.Fatalf("assetsStatus: %v", err)
	}
	if !st.Truncated {
		t.Fatal("truncated did not decode")
	}
	var b bytes.Buffer
	printAssetsStatus(&b, "shop", st)
	out := b.String()
	const want = "\n\nthe list stops at 2 instances, so it may not show every instance of shop. a purge is only known to be done once every instance is listed.\n"
	if !strings.HasSuffix(out, want) {
		t.Errorf("output does not end with EAC-25:\n%s", out)
	}
	if strings.Contains(out, "a purge is done once") || strings.Contains(out, "within an hour") {
		t.Errorf("a truncated list still carries the bound sentence:\n%s", out)
	}
	for _, h := range []string{"HOST", "FOLDERS", "PUBLISHED AT", "a.shop.example.com", "b.shop.example.com"} {
		if !strings.Contains(out, h) {
			t.Errorf("output lacks %q:\n%s", h, out)
		}
	}
}

// TestAssetsStatusPrintsUnknownApartFromNothing: an instance the door marks
// published_unknown (it could not read the edges files) shows EAC-26 in the
// FOLDERS, PUBLISHED GENERATION and PUBLISHED AT columns, while its own
// columns (ASSETS, GENERATION) still come from the record; an instance whose
// home publishes nothing still shows "-". This console predates the image
// columns (it sends neither field), so they read unknown too. The bound sentence is unchanged.
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// door's unknown state is tested in internal/console
// (TestStatusShowsUnknownWhenTheEdgesFileCannotBeRead).
func TestAssetsStatusPrintsUnknownApartFromNothing(t *testing.T) {
	const reply = `{"instances":[` +
		`{"host":"a.shop.example.com","paths":[],"assets":"on","gen":"0123456789abcdef","published_unknown":true},` +
		`{"host":"b.shop.example.com","paths":[],"assets":"off","gen":"fedcba9876543210"}` +
		`],"truncated":false}`
	sess, _ := assetsDoor(t, http.StatusOK, reply)
	st, err := sess.assetsStatus(context.Background(), apiAcct{Seg: "abc"}, "shop")
	if err != nil {
		t.Fatalf("assetsStatus: %v", err)
	}
	var b bytes.Buffer
	printAssetsStatus(&b, "shop", st)
	out := b.String()
	rows := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 && strings.HasSuffix(f[0], ".shop.example.com") {
			rows[f[0]] = f[1:]
		}
	}
	if got, want := rows["a.shop.example.com"], []string{"unknown", "on", "0123456789abcdef", "unknown", "unknown", "unknown", "unknown"}; !slices.Equal(got, want) {
		t.Errorf("a.shop.example.com row = %q, want %q\n%s", got, want, out)
	}
	if got, want := rows["b.shop.example.com"], []string{"-", "off", "fedcba9876543210", "-", "-", "unknown", "unknown"}; !slices.Equal(got, want) {
		t.Errorf("b.shop.example.com row = %q, want %q\n%s", got, want, out)
	}
	if !strings.HasSuffix(out, "a server that cannot stops serving the app's saved asset files within an hour.\n") {
		t.Errorf("status output does not end with the bound sentence:\n%s", out)
	}
}

// TestAssetsStatusPrintsSizesAndKeys pins IMG-25: each instance's declared
// image sizes and the key ids it holds, "-" and "no key" for none, unknown
// when the console could not tell.
//
// Not acceptance: the console is a stand-in that returns canned JSON; the real
// door is tested in internal/console (TestAssetsStatusShowsSizesAndKeys).
func TestAssetsStatusPrintsSizesAndKeys(t *testing.T) {
	const reply = `{"instances":[` +
		`{"host":"a.shop.example.com","gen":"01","assets":"on","sizes":[48,112],"image_kids":["abcdefgh","ijklmnop"]},` +
		`{"host":"b.shop.example.com","gen":"02","assets":"on","sizes":[],"image_kids":[]},` +
		`{"host":"c.shop.example.com","gen":"03","assets":"on","sizes":null,"image_kids":["abcdefgh"]}` +
		`],"truncated":false}`
	sess, _ := assetsDoor(t, http.StatusOK, reply)
	st, err := sess.assetsStatus(context.Background(), apiAcct{Seg: "abc"}, "shop")
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	printAssetsStatus(&b, "shop", st)
	lines := strings.Split(b.String(), "\n")
	for i, want := range []string{"SIZES KEYS", "48,112 abcdefgh,ijklmnop", "- no key", "unknown abcdefgh"} {
		if got := strings.Join(strings.Fields(lines[i]), " "); !strings.HasSuffix(got, " "+want) {
			t.Errorf("line %d = %q, want it to end %q", i, got, want)
		}
	}
}
