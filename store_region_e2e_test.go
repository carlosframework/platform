package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

// regionalConsole is a real console with a memory store backend in
// eu-west-1 and eu-west-2, an approved account (so create provisions on its
// own) and its member as the deployment's store operator, served on
// 127.0.0.1. The answer is a session for that member, and the two regions'
// fakes.
func regionalConsole(t *testing.T) (*apiSession, *objstore.MemProvisioner, *objstore.MemProvisioner) {
	t.Helper()
	tmp := t.TempDir()
	rel := release.NewDirStore(filepath.Join(tmp, "store"))
	_, secPub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	cst, err := console.Open(filepath.Join(tmp, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)

	home := objstore.NewMemProvisioner("eu-west-1")
	uk := home.AddRegion("eu-west-2")
	const addr = "owner@example.com"
	srv, err = console.NewServer(console.Config{
		Origin:           ts.URL,
		Keymail:          "http://keymail.invalid",
		Registry:         filepath.Join(tmp, "registry.db"),
		Releases:         rel,
		ReleasePub:       pub,
		Key:              priv,
		AppScheme:        "http",
		SecretsPub:       secPub,
		StoreProvisioner: home,
		StoreDeployment:  objstore.Deployment{Backend: "mem", Region: "eu-west-1", BucketPrefix: "carlos-"},
		StoreOperators:   []string{addr},
	}, cst)
	if err != nil {
		t.Fatal(err)
	}
	if err := cst.AddMember(console.OpsAccountID, addr, console.RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, "shop", addr, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := objstore.PutEntitlement(context.Background(), rel, release.OpsAccount, &objstore.Entitlement{
		Applied:  &objstore.Applied{By: addr, At: time.Now().Add(-time.Minute)},
		Decision: &objstore.Decision{Approved: true, By: addr, At: time.Now()},
	}, ""); err != nil {
		t.Fatal(err)
	}
	token, _ := e2eDeviceLogin(t, ts.URL, cst, addr, "e2e@laptop")
	return &apiSession{c: newConsoleClient(ts.URL, token), console: ts.URL, address: addr}, home, uk
}

// Invariant: a regional store's bucket is always minted, and its region is
// named on every call. On an approved account create provisions a bucket
// under the deployment's prefix in the region asked for; a grant --bucket
// for it is refused by the CLI before the grant door and by the console
// when asked directly, and a create or grant naming no region is refused,
// each leaving the store as it was.
func TestStoreRegionalSequenceOnAnApprovedAccount(t *testing.T) {
	ctx := context.Background()
	sess, home, uk := regionalConsole(t)
	acct := apiAcct{Seg: "ops"}
	place := storePlace{Region: "eu-west-2", Unscanned: true}
	if err := storeCreateAndProvisionIn(ctx, sess, acct, "shop", "uk", "SHOP_S3", place, false, 0, io.Discard); err != nil {
		t.Fatalf("create: %v", err)
	}
	first, err := sess.storeGet(ctx, acct, "shop", "uk")
	if err != nil {
		t.Fatal(err)
	}
	p := first.Provisioned
	if p == nil || p.Region != "eu-west-2" || !strings.HasPrefix(p.Bucket, "carlos-") || len(home.Buckets) != 0 {
		t.Fatalf("provisioned = %+v, home buckets %v, want a minted bucket in eu-west-2", p, home.Buckets)
	}
	unchanged := func(when string) {
		t.Helper()
		res, err := sess.storeGet(ctx, acct, "shop", "uk")
		if err != nil {
			t.Fatal(err)
		}
		if res.Provisioned == nil || *res.Provisioned != *p || len(uk.Buckets) != 1 || len(home.Buckets) != 0 || len(home.Users) != 0 {
			t.Fatalf("%s changed the store: %+v, uk %v, home %v", when, res.Provisioned, uk.Buckets, home.Buckets)
		}
	}

	err = storeGrantIn(ctx, sess, acct, "shop", "uk", "shop-uploads-uk", place, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "cannot adopt a bucket") {
		t.Fatalf("grant --bucket --region eu-west-2 = %v, want a refusal", err)
	}
	unchanged("a refused grant --bucket")
	_, err = sess.storeGrantIn(ctx, acct, "shop", "uk", "shop-uploads-uk", place)
	if err == nil || !strings.Contains(err.Error(), "cannot adopt a bucket") {
		t.Fatalf("the grant door asked to adopt = %v, want a refusal", err)
	}
	unchanged("an adoption refused by the console")

	err = storeCreateAndProvisionIn(ctx, sess, acct, "shop", "uk", "SHOP_S3", storePlace{Unscanned: true}, false, 0, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "run the command again with --region eu-west-2") {
		t.Fatalf("create naming no region = %v, want a refusal naming eu-west-2", err)
	}
	unchanged("a create naming no region")
	err = storeGrantIn(ctx, sess, acct, "shop", "uk", "", storePlace{Unscanned: true}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "run the command again with --region eu-west-2") {
		t.Fatalf("grant naming no region = %v, want a refusal naming eu-west-2", err)
	}
	unchanged("a grant naming no region")
}

// Invariant: provisioning is bound to the declared region the caller
// checked, and nothing is inherited. A declaration moved between create's
// check and its provision is refused; a re-run of create naming no region
// on a declaration elsewhere stops at the declaration (Round 2 finding E);
// and nothing is made in either region.
func TestStoreProvisionRefusesAMovedDeclaration(t *testing.T) {
	ctx := context.Background()
	sess, home, uk := regionalConsole(t)
	acct := apiAcct{Seg: "ops"}
	if _, err := sess.storeCreateIn(ctx, acct, "shop", "", "SHOP_S3", storePlace{Region: "eu-west-2", Unscanned: true}); err != nil {
		t.Fatal(err)
	}
	err := storeCreateAndProvisionIn(ctx, sess, acct, "shop", "", "SHOP_S3", storePlace{Unscanned: true}, false, 0, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "run the command again with --region eu-west-2") {
		t.Fatalf("create re-run naming no region = %v, want a refusal", err)
	}
	// A second client re-declares the store at home before the first
	// provisions.
	if _, err := sess.storeCreateIn(ctx, acct, "shop", "", "SHOP_S3", storePlace{Region: "eu-west-1"}); err != nil {
		t.Fatal(err)
	}
	_, err = sess.storeProvisionIn(ctx, acct, "shop", "", storePlace{Region: "eu-west-2", Unscanned: true})
	if err == nil || !strings.Contains(err.Error(), "this store was declared in eu-west-1") {
		t.Fatalf("provision against a moved declaration = %v, want a refusal", err)
	}
	if len(home.Buckets) != 0 || len(uk.Buckets) != 0 || len(home.Users) != 0 || len(uk.Users) != 0 {
		t.Fatalf("a refused provision made something: home %v %v, uk %v %v", home.Buckets, home.Users, uk.Buckets, uk.Users)
	}
}
