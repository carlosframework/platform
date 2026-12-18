package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// carlos store create/grant --region (objstore/region.go on the console).
// The CLI must never let a console that does not know about regions act on
// a region: such a console ignores the field and makes the bucket in its
// own region.

// regionConsole is a stub console: status and grant replies built by the
// test, every request recorded.
type regionConsole struct {
	mu       sync.Mutex
	requests []string // "METHOD path body"
	status   map[string]any
	grant    map[string]any
	declare  map[string]any
}

func (c *regionConsole) serve(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.requests = append(c.requests, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
		c.mu.Unlock()
		var out map[string]any
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/store"):
			out = c.status
		case strings.HasSuffix(r.URL.Path, "/store/grant"):
			out = c.grant
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/store"):
			out = c.declare
		}
		if out == nil {
			http.Error(w, `{"error":"unexpected request"}`, http.StatusTeapot)
			return
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func (c *regionConsole) posted(suffix string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.requests {
		if f := strings.Fields(r); f[0] == http.MethodPost && strings.HasSuffix(f[1], suffix) {
			return true
		}
	}
	return false
}

func storeReplyIn(region string, regions []string, provisionedRegion string) map[string]any {
	out := map[string]any{
		"app": "shop", "environment": "uk", "backend": "aws",
		"declared":  map[string]any{"env_prefix": "SHOP_S3", "at": "2026-12-17T12:00:00Z", "by": "a@example.com", "region": region},
		"env_names": []string{"SHOP_S3_BUCKET"}, "missing_vars": []string{},
	}
	if regions != nil {
		out["store_regions"] = regions
		out["region"] = region
	}
	if provisionedRegion != "" {
		out["provisioned"] = map[string]any{"bucket": "carlos-bab-shop-uk", "region": provisionedRegion, "iam_user": "u", "key_id": "k"}
	}
	return out
}

// A console that does not send store_regions is older than regional
// stores: a grant with --region is refused after the status read, and the
// grant door is never called.
func TestStoreGrantRegionRefusesAnOlderConsole(t *testing.T) {
	c := &regionConsole{status: storeReplyIn("", nil, ""), grant: storeReplyIn("", nil, "eu-west-1")}
	ts := c.serve(t)
	var out bytes.Buffer
	err := storeGrantIn(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "uk", "", storePlace{Region: "eu-west-2", Unscanned: true}, &out)
	if err == nil || !strings.Contains(err.Error(), "older than regional object storage") {
		t.Fatalf("grant against an older console = %v", err)
	}
	if c.posted("/store/grant") {
		t.Fatal("the grant door was called on a console that would ignore the region")
	}
}

// A region the console does not make stores in is refused client-side,
// naming the ones it does, before the grant door.
func TestStoreGrantRegionRefusesAnUnlistedRegion(t *testing.T) {
	c := &regionConsole{status: storeReplyIn("", []string{"eu-west-1"}, ""), grant: storeReplyIn("", []string{"eu-west-1"}, "eu-west-1")}
	ts := c.serve(t)
	err := storeGrantIn(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "uk", "", storePlace{Region: "eu-west-2", Unscanned: true}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "it makes them in eu-west-1") {
		t.Fatalf("grant in an unlisted region = %v", err)
	}
	if c.posted("/store/grant") {
		t.Fatal("the grant door was called for an unlisted region")
	}
}

// A store already granted in a region the deployment no longer lists is
// still served there: a grant re-run naming it reaches the grant door,
// while a first grant there is refused client-side.
func TestStoreGrantReRunsInAnUnlistedRegion(t *testing.T) {
	granted := storeReplyIn("eu-west-2", []string{"eu-west-1"}, "eu-west-2")
	granted["grant"] = map[string]any{"bucket": "carlos-bab-shop-uk", "region": "eu-west-2", "by": "op@example.com", "at": "2026-12-17T12:00:00Z"}
	c := &regionConsole{status: granted, grant: granted}
	ts := c.serve(t)
	if err := storeGrantIn(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "uk", "", storePlace{Region: "eu-west-2"}, io.Discard); err != nil {
		t.Fatalf("grant re-run in an unlisted region: %v", err)
	}
	if !c.posted("/store/grant") {
		t.Fatal("the grant re-run never reached the grant door")
	}
	fresh := &regionConsole{status: storeReplyIn("eu-west-2", []string{"eu-west-1"}, ""), grant: granted}
	ts = fresh.serve(t)
	err := storeGrantIn(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "uk", "", storePlace{Region: "eu-west-2", Unscanned: true}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "it makes them in eu-west-1") || fresh.posted("/store/grant") {
		t.Fatalf("first grant in an unlisted region = %v, want refused before the grant door", err)
	}
}

// The happy path: the grant carries the region, and a reply whose bucket
// is somewhere else is reported, not printed as a success.
func TestStoreGrantRegionSendsAndChecksTheRegion(t *testing.T) {
	regions := []string{"eu-west-1", "eu-west-2"}
	c := &regionConsole{status: storeReplyIn("", regions, ""), grant: storeReplyIn("eu-west-2", regions, "eu-west-2")}
	ts := c.serve(t)
	var out bytes.Buffer
	if err := storeGrantIn(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "uk", "", storePlace{Region: "eu-west-2", Unscanned: true}, &out); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if !strings.Contains(out.String(), "in eu-west-2") {
		t.Fatalf("output = %q, want the region named", out.String())
	}
	found := false
	for _, r := range c.requests {
		if strings.Contains(r, "/store/grant") && strings.Contains(r, `"region":"eu-west-2"`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("requests = %v, want the region in the grant body", c.requests)
	}

	c.grant = storeReplyIn("eu-west-2", regions, "eu-west-1")
	err := storeGrantIn(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "uk", "", storePlace{Region: "eu-west-2", Unscanned: true}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "in eu-west-1, not eu-west-2") {
		t.Fatalf("a bucket made elsewhere = %v, want it reported", err)
	}
}

// Without --region the grant reads nothing first and sends no region: the
// verb is exactly what it was.
func TestStoreGrantWithoutRegionIsUnchanged(t *testing.T) {
	c := &regionConsole{grant: storeReplyIn("", nil, "eu-west-1")}
	ts := c.serve(t)
	if err := storeGrantIn(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "uk", "", storePlace{}, io.Discard); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if len(c.requests) != 1 || strings.Contains(c.requests[0], "region") || !strings.HasSuffix(c.requests[0], " {}") {
		t.Fatalf("requests = %v, want one bare grant", c.requests)
	}
}

// Create with --region: an older console's declaration reply stops the
// verb before the provision door, and so does a reply that recorded
// another region.
func TestStoreCreateRegionRefusesBeforeProvisioning(t *testing.T) {
	for name, reply := range map[string]map[string]any{
		"older console":   storeReplyIn("", nil, ""),
		"another region":  storeReplyIn("eu-west-1", []string{"eu-west-1", "eu-west-2"}, ""),
		"unlisted region": storeReplyIn("", []string{"eu-west-1"}, ""),
	} {
		reply["self_serve"] = true // would provision next
		c := &regionConsole{declare: reply}
		ts := c.serve(t)
		err := storeCreateAndProvisionIn(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "uk", "SHOP_S3", storePlace{Region: "eu-west-2", Unscanned: true}, false, 0, io.Discard)
		if err == nil {
			t.Fatalf("%s: create succeeded", name)
		}
		if c.posted("/store/provision") {
			t.Fatalf("%s: the provision door was called", name)
		}
	}
}

// Invariant: an explicitly requested location fails closed. --region given
// empty or blank (an unset shell variable) is refused, not read as the
// default; --region left out is no choice.
func TestStoreRegionFlagValid(t *testing.T) {
	for _, ok := range []string{"eu-west-2", " us-east-1 ", "ap-southeast-4", "us-gov-west-1"} {
		if err := storeRegionFlagValid(ok, true); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", " ", "EU-WEST-2", "eu_west_2", "uk", "eu-west", "eu-west-2;rm"} {
		if err := storeRegionFlagValid(bad, true); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := storeRegionFlagValid("", false); err != nil {
		t.Errorf("--region left out refused: %v", err)
	}
}

// Invariant: an explicitly requested bucket fails closed. --bucket given
// empty or blank is refused before any session, not read as a mint.
func TestStoreBucketFlagValid(t *testing.T) {
	for _, bad := range []string{"", "  "} {
		if err := storeBucketFlagValid(bad, true); err == nil {
			t.Errorf("--bucket %q accepted", bad)
		}
	}
	if err := storeBucketFlagValid("", false); err != nil {
		t.Errorf("--bucket left out refused: %v", err)
	}
	if err := storeBucketFlagValid("shop-uploads", true); err != nil {
		t.Errorf("--bucket shop-uploads refused: %v", err)
	}
}

// Invariant: a regional store's bucket is always minted. grant --bucket
// with --region naming another region than the deployment's own is refused
// after the status read, and the grant door is never called; with the
// deployment's own region it is asked as before.
func TestStoreGrantRefusesRegionalAdoption(t *testing.T) {
	regions := []string{"eu-west-1", "eu-west-2"}
	c := &regionConsole{status: storeReplyIn("eu-west-2", regions, ""), grant: storeReplyIn("eu-west-2", regions, "eu-west-2")}
	ts := c.serve(t)
	err := storeGrantIn(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "uk", "shop-uploads-uk", storePlace{Region: "eu-west-2", Unscanned: true}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "cannot adopt a bucket") {
		t.Fatalf("regional adoption = %v, want refused", err)
	}
	if c.posted("/store/grant") {
		t.Fatal("the grant door was called for a regional adoption")
	}
	c.grant = storeReplyIn("", regions, "eu-west-1")
	if err := storeGrantIn(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "uk", "shop-uploads", storePlace{Region: "eu-west-1"}, io.Discard); err != nil {
		t.Fatalf("adoption at home: %v", err)
	}
	if !c.posted("/store/grant") {
		t.Fatal("adoption at home never reached the grant door")
	}
}

func TestPrintStoreStatusNamesTheDeclaredRegion(t *testing.T) {
	var res apiStoreReply
	if err := json.Unmarshal([]byte(`{"app":"shop","declared":{"env_prefix":"SHOP_S3","at":"2026-12-17T12:00:00Z","by":"a@example.com","region":"eu-west-2"},"entitlement":{"decision":{"approved":true}}}`), &res); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printStoreStatus(&out, res)
	if !strings.Contains(out.String(), "declared: prefix SHOP_S3, region eu-west-2") {
		t.Fatalf("status = %q", out.String())
	}
}
