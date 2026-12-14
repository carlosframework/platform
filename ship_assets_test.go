package main

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The approved copy rows this file pins (docs/superpowers/plans/
// 2026-10-24-edge-asset-cache-copy.md).
const (
	eac4Text  = "asset path / would cache every page on the site. name the folder your build writes to, for example /assets/."
	eac8Text  = "a static site is already served from every region, so it has no asset folders to declare. leave --assets off."
	eac22Text = "this console is older than --assets and stored the release without your asset folders, so nothing would be kept near your visitors. nothing was promoted. update the console, then ship again under a new version."
)

// TestAssetPathsFlag: the flag is repeatable and keeps the order given, and
// Set never validates (the grammar runs once, over the whole list).
func TestAssetPathsFlag(t *testing.T) {
	var f assetPathsFlag
	for _, v := range []string{"/assets/", "/img/", "/"} {
		if err := f.Set(v); err != nil {
			t.Fatalf("Set(%q) = %v, want no validation at Set", v, err)
		}
	}
	if got := []string(f); len(got) != 3 || got[0] != "/assets/" || got[1] != "/img/" || got[2] != "/" {
		t.Fatalf("flag = %q", got)
	}
	if f.String() != "/assets/,/img/,/" {
		t.Fatalf("String() = %q", f.String())
	}
	var unset assetPathsFlag
	if unset != nil || unset.String() != "" {
		t.Fatalf("an unset flag = %#v %q, want nil", unset, unset.String())
	}
}

// TestShipDirectModeEmbedsAssets: direct-mode `carlos ship --assets` writes
// the declared folders into the manifest in the order given, and a ship
// without the flag writes no "assets" key at all, so its bytes are what the
// verb wrote before the flag existed.
func TestShipDirectModeEmbedsAssets(t *testing.T) {
	clearDeploymentEnv(t)
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)
	bin := filepath.Join(t.TempDir(), "shop")
	if err := os.WriteFile(bin, []byte("binary bytes"), 0o755); err != nil {
		t.Fatal(err)
	}

	captureStdout(t)
	runShip([]string{"-app", "shop", "-account-id", "abc", "-version", "abc1234", "-target", "linux-arm64",
		"--assets", "/assets/", "--assets", "/img/", bin})
	runShip([]string{"-app", "shop", "-account-id", "abc", "-version", "def5678", "-target", "linux-arm64", bin})

	ctx := context.Background()
	store := release.NewDirStore(dir)
	m, err := release.GetManifest(ctx, store, "abc", "shop", "abc1234")
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if m.Assets == nil || len(m.Assets.Paths) != 2 || m.Assets.Paths[0] != "/assets/" || m.Assets.Paths[1] != "/img/" {
		t.Fatalf("assets = %+v, want [/assets/ /img/]", m.Assets)
	}
	raw, _, err := store.Get(ctx, release.ManifestKey("abc", "shop", "def5678"))
	if err != nil {
		t.Fatalf("read the flagless manifest: %v", err)
	}
	if strings.Contains(string(raw), "assets") {
		t.Fatalf("a ship with no --assets grew a key:\n%s", raw)
	}
}

// TestShipRefusesBadAssetsBeforeUpload: a bad folder, or any folder on a
// static release, is refused at the terminal with the approved sentence, and
// nothing reaches the bucket.
func TestShipRefusesBadAssetsBeforeUpload(t *testing.T) {
	run, bucket := versioningCLI(t)
	site := t.TempDir()
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("<p>shop</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"slash alone", []string{"ship", "-app", "shop", "-account-id", "abc", "-version", "abc1234", "--assets", "/", versioningArtifact(t, "build one")}, eac4Text},
		{"static", []string{"ship", "-app", "shop", "-account-id", "abc", "-version", "abc1234", "-kind", "static", "--assets", "/assets/", site}, eac8Text},
	}
	for _, c := range cases {
		out, err := run(c.args...)
		if err == nil {
			t.Fatalf("%s: ship succeeded:\n%s", c.name, out)
		}
		if !strings.Contains(out, c.want) {
			t.Fatalf("%s: refusal does not carry the approved text %q:\n%s", c.name, c.want, out)
		}
	}
	// Every file in the bucket, so an unreadable bucket fails the test rather
	// than passing as empty.
	var stored []string
	if err := filepath.WalkDir(bucket, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			stored = append(stored, p)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the bucket: %v", err)
	}
	if len(stored) != 0 {
		t.Fatalf("a refused ship uploaded %q", stored)
	}
}

// TestCheckAssetsEcho: checked only when folders were sent; an answer without
// them, or with other folders, is EAC-22; the console's order does not matter.
func TestCheckAssetsEcho(t *testing.T) {
	sent := []string{"/assets/", "/img/"}
	if err := checkAssetsEcho(nil, nil, nil); err != nil {
		t.Errorf("nothing sent: %v", err)
	}
	if err := checkAssetsEcho(sent, nil, &release.Assets{Paths: []string{"/img/", "/assets/"}}); err != nil {
		t.Errorf("echoed: %v", err)
	}
	for _, echoed := range []*release.Assets{nil, {}, {Paths: []string{"/assets/"}}} {
		if err := checkAssetsEcho(sent, nil, echoed); err == nil || err.Error() != eac22Text {
			t.Errorf("echo %+v passed or said %v", echoed, err)
		}
	}
}

// TestAPISessionShipCarriesAssetsInMeta: API mode sends the folders in the
// meta part, refuses an answer that does not echo them, and sends no key when
// none were given.
func TestAPISessionShipCarriesAssetsInMeta(t *testing.T) {
	var meta string
	echo := `,"assets":{"paths":["/assets/","/img/"]}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Fatal(err)
		}
		p, err := mr.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		meta = string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"result":"shipped","version":"1.2.3"`+echo+`}`)
	}))
	defer ts.Close()
	file := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ship := func(s *apiSession) error {
		_, err := s.ship(context.Background(), apiAcct{Seg: "abc"}, "shop", "1.2.3", "binary", "", "",
			map[string]string{"linux-arm64": file}, nil, false)
		return err
	}
	s := newTestSession(ts.URL)
	s.shipAssets = []string{"/assets/", "/img/"}
	if err := ship(s); err != nil {
		t.Fatalf("ship: %v", err)
	}
	if !strings.Contains(meta, `"assets":{"paths":["/assets/","/img/"]}`) {
		t.Fatalf("meta = %s, want assets.paths", meta)
	}
	echo = ""
	if err := ship(s); err == nil || err.Error() != eac22Text {
		t.Fatalf("an answer without the echo: %v", err)
	}
	s.shipAssets = nil
	if err := ship(s); err != nil {
		t.Fatalf("a ship with no folders needs no echo: %v", err)
	}
	if strings.Contains(meta, "assets") {
		t.Fatalf("a ship with no folders sent some: %s", meta)
	}
}

// directAssetGenRE is the asset generation's shape: 16 lowercase hex.
var directAssetGenRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

// putDirectAssetRecord writes an instance record of acct/shop straight to
// the bucket, the shape a record created before asset generations existed
// has when gen is empty.
func putDirectAssetRecord(t *testing.T, st release.Store, acct, host, gen string) {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: "shop", Account: acct,
		Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(), AssetGen: gen}
	if err := provision.CreateRecord(context.Background(), st, rec); err != nil {
		t.Fatal(err)
	}
}

func directAssetGen(t *testing.T, st release.Store, acct, host string) string {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), st, acct, "shop", host)
	if err != nil {
		t.Fatalf("record %s: %v", host, err)
	}
	return rec.AssetGen
}

// TestShipDirectModeBackfillsAssetGens: direct-mode `carlos ship --assets`
// runs the console ship door's backfill. A release declaring no folders mints
// nothing; one declaring folders gives every record without a generation its
// own and keeps one already drawn (edge asset cache design §6).
func TestShipDirectModeBackfillsAssetGens(t *testing.T) {
	clearDeploymentEnv(t)
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)
	st := release.NewDirStore(dir)
	putDirectAssetRecord(t, st, "abc", "shop.example.com", "")
	putDirectAssetRecord(t, st, "abc", "shop-2.example.com", "")
	putDirectAssetRecord(t, st, "abc", "shop-3.example.com", "0123456789abcdef")
	bin := filepath.Join(t.TempDir(), "shop")
	if err := os.WriteFile(bin, []byte("binary bytes"), 0o755); err != nil {
		t.Fatal(err)
	}

	captureStdout(t)
	runShip([]string{"-app", "shop", "-account-id", "abc", "-version", "abc1234", "-target", "linux-arm64", bin})
	if got := directAssetGen(t, st, "abc", "shop.example.com"); got != "" {
		t.Fatalf("a release declaring no folders minted %q", got)
	}
	runShip([]string{"-app", "shop", "-account-id", "abc", "-version", "def5678", "-target", "linux-arm64", "--assets", "/assets/", bin})
	a, b := directAssetGen(t, st, "abc", "shop.example.com"), directAssetGen(t, st, "abc", "shop-2.example.com")
	if !directAssetGenRE.MatchString(a) || !directAssetGenRE.MatchString(b) || a == b {
		t.Fatalf("minted generations %q and %q, want two distinct ones", a, b)
	}
	if got := directAssetGen(t, st, "abc", "shop-3.example.com"); got != "0123456789abcdef" {
		t.Fatalf("a record with a generation got %q", got)
	}
}

// TestShipDirectModeReportsAPartlyFailedBackfill: a record the backfill
// cannot mint (here one that does not decode) fails the ship after the
// release is stored, naming the record; once it is readable, shipping again
// with --assets finishes the backfill and keeps the generation drawn the
// first time. Real binary, real bucket.
func TestShipDirectModeReportsAPartlyFailedBackfill(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	run, bucket := versioningCLI(t)
	st := release.NewDirStore(bucket)
	ctx := context.Background()
	putDirectAssetRecord(t, st, "abc", "shop.example.com", "")
	bad := provision.RecordKey("abc", "shop", "shop-2.example.com")
	if _, err := st.Put(ctx, bad, []byte(`{"schema":1,"host":`), ""); err != nil {
		t.Fatal(err)
	}

	out, err := run("ship", "-app", "shop", "-account-id", "abc", "-version", "abc1234", "--assets", "/assets/", versioningArtifact(t, "build one"))
	if err == nil {
		t.Fatalf("a ship with a failed backfill succeeded:\n%s", out)
	}
	if !strings.Contains(out, "shop-2.example.com") || strings.Contains(out, "for shop.example.com") {
		t.Fatalf("the failure does not name shop-2.example.com alone:\n%s", out)
	}
	if _, err := release.GetManifest(ctx, st, "abc", "shop", "abc1234"); err != nil {
		t.Fatalf("the release was not stored before the backfill: %v", err)
	}
	first := directAssetGen(t, st, "abc", "shop.example.com")
	if !directAssetGenRE.MatchString(first) {
		t.Fatalf("the readable record was not minted: %q", first)
	}

	if err := st.Delete(ctx, bad); err != nil {
		t.Fatal(err)
	}
	putDirectAssetRecord(t, st, "abc", "shop-2.example.com", "")
	if out, err := run("ship", "-app", "shop", "-account-id", "abc", "-version", "abc5678", "--assets", "/assets/", versioningArtifact(t, "build two")); err != nil {
		t.Fatalf("the retry: %v\n%s", err, out)
	}
	if got := directAssetGen(t, st, "abc", "shop-2.example.com"); !directAssetGenRE.MatchString(got) {
		t.Fatalf("the retry did not mint the repaired record: %q", got)
	}
	if got := directAssetGen(t, st, "abc", "shop.example.com"); got != first {
		t.Fatalf("the retry replaced a minted generation: %q -> %q", first, got)
	}
}
