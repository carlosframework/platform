package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The approved image-size rows this file pins (docs/superpowers/plans/
// 2026-11-10-edge-image-resize-copy.md), written out independently of the
// code so a rewording fails a test.
const (
	img4Text  = "image size %d must be from 16 to 4096 pixels."
	img6Text  = "image size %s is not a whole number. write sizes in pixels with commas between, for example 48,80,112,160."
	img7Text  = "image sizes need an asset folder to resize from. declare the folder your images are in with --assets, for example /media/."
	img8Text  = "--image-sizes and --no-image-sizes cannot be used together. pick one."
	img9Text  = "ignoring the image sizes saved in .carlos/config, because a static site has no asset folders to resize from."
	img11Text = "this console is older than --image-sizes and stored the release without your image sizes, so pages could not ask for resized images without a signed URL. nothing was promoted. update the console, then ship again under a new version."
)

// TestImageSizesFlag: comma-separated whole numbers, repeatable, kept in the
// order given; anything that is not a whole number is IMG-6 at Set; the
// grammar runs later, over the whole list.
func TestImageSizesFlag(t *testing.T) {
	var f imageSizesFlag
	for _, v := range []string{"48,80", " 112 ", "8"} {
		if err := f.Set(v); err != nil {
			t.Fatalf("Set(%q) = %v", v, err)
		}
	}
	if !slices.Equal([]int(f), []int{48, 80, 112, 8}) || f.String() != "48,80,112,8" {
		t.Fatalf("flag = %v %q", []int(f), f.String())
	}
	for _, bad := range []string{"4a", "+80", "1.5", "-3", "48,,80", "48 80"} {
		var g imageSizesFlag
		err := g.Set(bad)
		if err == nil || !strings.HasPrefix(err.Error(), "image size ") || !strings.HasSuffix(err.Error(), " is not a whole number. write sizes in pixels with commas between, for example 48,80,112,160.") {
			t.Errorf("Set(%q) = %v, want IMG-6", bad, err)
		}
	}
	var g imageSizesFlag
	if err := g.Set("4a"); err == nil || err.Error() != fmt.Sprintf(img6Text, "4a") {
		t.Errorf("Set(4a) = %v", err)
	}
	var empty imageSizesFlag
	if err := empty.Set(""); err != nil || empty == nil || len(empty) != 0 {
		t.Errorf(`Set("") = %v %#v, want a present but empty list`, err, empty)
	}
	var unset imageSizesFlag
	if unset != nil || unset.String() != "" {
		t.Fatalf("an unset flag = %#v", unset)
	}
}

func TestCheckShipAssetsWithSizes(t *testing.T) {
	cases := []struct {
		kind  string
		paths []string
		sizes []int
		want  string
	}{
		{"binary", nil, nil, ""},
		{"binary", []string{"/media/"}, []int{48, 80}, ""},
		{"binary", nil, []int{48}, img7Text},
		{"binary", []string{"/media/"}, []int{8}, fmt.Sprintf(img4Text, 8)},
		{"static", nil, []int{48}, img7Text},
		{"static", []string{"/media/"}, []int{48}, eac8Text},
	}
	for _, c := range cases {
		err := checkShipAssets(c.kind, c.paths, c.sizes)
		if (err == nil) != (c.want == "") || (err != nil && err.Error() != c.want) {
			t.Errorf("checkShipAssets(%s, %v, %v) = %v, want %q", c.kind, c.paths, c.sizes, err, c.want)
		}
	}
}

// TestShipDirectModeEmbedsSizes: direct-mode `carlos ship --image-sizes`
// writes the sizes into the manifest's assets block in the order given, and
// a ship with folders only writes no sizes key.
func TestShipDirectModeEmbedsSizes(t *testing.T) {
	clearDeploymentEnv(t)
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)
	bin := filepath.Join(t.TempDir(), "shop")
	if err := os.WriteFile(bin, []byte("binary bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	captureStdout(t)
	runShip([]string{"-app", "shop", "-account-id", "abc", "-version", "abc1234", "-target", "linux-arm64",
		"--assets", "/media/", "--image-sizes", "80,48", bin})
	runShip([]string{"-app", "shop", "-account-id", "abc", "-version", "def5678", "-target", "linux-arm64",
		"--assets", "/media/", bin})

	ctx := context.Background()
	store := release.NewDirStore(dir)
	m, err := release.GetManifest(ctx, store, "abc", "shop", "abc1234")
	if err != nil {
		t.Fatal(err)
	}
	if m.Assets == nil || !slices.Equal(m.Assets.Sizes, []int{80, 48}) {
		t.Fatalf("assets = %+v, want sizes [80 48]", m.Assets)
	}
	raw, _, err := store.Get(ctx, release.ManifestKey("abc", "shop", "def5678"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "sizes") {
		t.Fatalf("a ship with no --image-sizes grew a key:\n%s", raw)
	}
}

// TestShipRefusesBadSizesBeforeUpload: sizes with no folders, a size out of
// range and a size that is not a number are refused at the terminal with the
// approved sentence, and nothing reaches the bucket.
func TestShipRefusesBadSizesBeforeUpload(t *testing.T) {
	run, bucket := versioningCLI(t)
	base := []string{"ship", "-app", "shop", "-account-id", "abc", "-version", "abc1234"}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no folders", append(slices.Clone(base), "--image-sizes", "48", versioningArtifact(t, "one")), img7Text},
		{"too small", append(slices.Clone(base), "--assets", "/media/", "--image-sizes", "8", versioningArtifact(t, "two")), fmt.Sprintf(img4Text, 8)},
		{"not a number", append(slices.Clone(base), "--assets", "/media/", "--image-sizes", "4a", versioningArtifact(t, "three")), fmt.Sprintf(img6Text, "4a")},
	}
	for _, c := range cases {
		out, err := run(c.args...)
		if err == nil {
			t.Fatalf("%s: ship succeeded:\n%s", c.name, out)
		}
		if !strings.Contains(out, c.want) {
			t.Fatalf("%s: refusal does not carry %q:\n%s", c.name, c.want, out)
		}
	}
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
		t.Fatal(err)
	}
	if len(stored) != 0 {
		t.Fatalf("a refused ship uploaded %q", stored)
	}
}

// TestOlderConsoleWithoutSizesEchoIsRefused: an answer that echoes the
// folders but not the sizes is IMG-11; the order of the sizes does not
// matter; no sizes sent needs no sizes echoed.
func TestOlderConsoleWithoutSizesEchoIsRefused(t *testing.T) {
	paths := []string{"/media/"}
	sizes := []int{48, 80}
	if err := checkAssetsEcho(paths, sizes, &release.Assets{Paths: paths, Sizes: []int{80, 48}}); err != nil {
		t.Errorf("echoed: %v", err)
	}
	if err := checkAssetsEcho(paths, nil, &release.Assets{Paths: paths}); err != nil {
		t.Errorf("no sizes sent: %v", err)
	}
	for _, echoed := range []*release.Assets{{Paths: paths}, {Paths: paths, Sizes: []int{48}}} {
		if err := checkAssetsEcho(paths, sizes, echoed); err == nil || err.Error() != img11Text {
			t.Errorf("echo %+v: %v, want IMG-11", echoed, err)
		}
	}
	// Folders missing from the echo is still the folders' sentence first.
	if err := checkAssetsEcho(paths, sizes, nil); err == nil || err.Error() != eac22Text {
		t.Errorf("no echo at all: %v, want EAC-22", err)
	}
}

// TestAPISessionShipCarriesSizesInMeta: API mode sends the sizes inside the
// meta part's assets block and refuses an answer that drops them.
func TestAPISessionShipCarriesSizesInMeta(t *testing.T) {
	var meta string
	echo := `,"assets":{"paths":["/media/"],"sizes":[48,80]}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			return
		}
		p, err := mr.NextPart()
		if err != nil {
			t.Error(err)
			return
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
	s.shipAssets, s.shipImageSizes = []string{"/media/"}, []int{48, 80}
	if err := ship(s); err != nil {
		t.Fatalf("ship: %v", err)
	}
	if !strings.Contains(meta, `"assets":{"paths":["/media/"],"sizes":[48,80]}`) {
		t.Fatalf("meta = %s, want assets.sizes", meta)
	}
	echo = `,"assets":{"paths":["/media/"]}`
	if err := ship(s); err == nil || err.Error() != img11Text {
		t.Fatalf("an answer without the sizes: %v, want IMG-11", err)
	}
	s.shipImageSizes = nil
	if err := ship(s); err != nil {
		t.Fatalf("no sizes sent: %v", err)
	}
	if strings.Contains(meta, "sizes") {
		t.Fatalf("a ship with no sizes sent some: %s", meta)
	}
}

// TestAPISessionShipRootfsCarriesSizes: ship --rootfs sends the sizes the
// way the binary path does and checks their echo.
func TestAPISessionShipRootfsCarriesSizes(t *testing.T) {
	image := []byte("squashfs image bytes")
	answer := map[string]any{"result": "shipped", "version": "0.1.0-1", "artifacts": map[string]any{},
		"assets": map[string]any{"paths": []string{"/media/"}}}
	ts, parts := rootfsTestConsole(t, http.StatusCreated, answer)
	s := newTestSession(ts.URL)
	s.shipAssets, s.shipImageSizes = []string{"/media/"}, []int{48}
	_, err := s.shipRootfs(context.Background(), apiAcct{Seg: "acct"}, "shop", "0.1.0-1", rootfsTestBuilt(t, image, false), false, "", "")
	if err == nil || err.Error() != img11Text {
		t.Fatalf("an answer without the sizes: %v, want IMG-11", err)
	}
	var m struct {
		Assets *release.Assets `json:"assets"`
	}
	if len(*parts) == 0 {
		t.Fatal("no parts sent")
	}
	if err := json.Unmarshal((*parts)[0].body, &m); err != nil {
		t.Fatal(err)
	}
	if m.Assets == nil || !slices.Equal(m.Assets.Sizes, []int{48}) {
		t.Fatalf("meta assets %+v, want sizes [48]", m.Assets)
	}
}

// TestFromReleaseChecksTheSizesEcho: a copied release's sizes get the
// IMG-11 check as its folders get EAC-22.
func TestFromReleaseChecksTheSizesEcho(t *testing.T) {
	m := &release.Manifest{Assets: &release.Assets{Paths: []string{"/media/"}, Sizes: []int{48}}}
	body := []byte(`{"version":"1","assets":{"paths":["/media/"]}}`)
	if _, err := checkFromReleaseAnswer(m, body); err == nil || err.Error() != img11Text {
		t.Fatalf("checkFromReleaseAnswer: %v, want IMG-11", err)
	}
}

func TestDeployImageSizesResolution(t *testing.T) {
	saved := []int{48}
	flagged := []int{80, 112}
	paths := []string{"/media/"}
	cases := []struct {
		name       string
		flagSet    bool
		flag       []int
		none       bool
		saved      []int
		kind       string
		paths      []string
		wantSizes  []int
		wantNotice string
		wantErr    string
	}{
		{name: "flag beats saved", flagSet: true, flag: flagged, saved: saved, kind: "binary", paths: paths, wantSizes: flagged},
		{name: "none beats saved", none: true, saved: saved, kind: "binary", paths: paths},
		{name: "both flags together", flagSet: true, flag: flagged, none: true, kind: "binary", paths: paths, wantErr: img8Text},
		{name: "saved answers", saved: saved, kind: "binary", paths: paths, wantSizes: saved},
		{name: "nothing anywhere", kind: "binary", paths: paths},
		{name: "static drops saved and says so", saved: saved, kind: "static", wantNotice: img9Text},
		{name: "flag with no folders", flagSet: true, flag: flagged, kind: "binary", wantErr: img7Text},
		{name: "saved with no folders", saved: saved, kind: "binary", wantErr: img7Text},
		{name: "a bad flag is the grammar's refusal", flagSet: true, flag: []int{8}, kind: "binary", paths: paths, wantErr: fmt.Sprintf(img4Text, 8)},
		{name: "a bad saved list does not matter with none", none: true, saved: []int{8}, kind: "binary", paths: paths},
	}
	for _, c := range cases {
		sizes, notice, err := deployImageSizes(c.flagSet, c.flag, c.none, c.saved, c.kind, c.paths)
		if c.wantErr != "" {
			if err == nil || err.Error() != c.wantErr {
				t.Errorf("%s: err = %v, want %q", c.name, err, c.wantErr)
			}
			continue
		}
		if err != nil || !slices.Equal(sizes, c.wantSizes) || notice != c.wantNotice {
			t.Errorf("%s: = %v %q %v, want %v %q", c.name, sizes, notice, err, c.wantSizes, c.wantNotice)
		}
	}
	if _, ok := deployImageSizesToSave(true, flagged, saved); !ok {
		t.Error("a new --image-sizes list is not offered for saving")
	}
	if _, ok := deployImageSizesToSave(true, saved, saved); ok {
		t.Error("the saved list is offered again")
	}
	if _, ok := deployImageSizesToSave(false, saved, nil); ok {
		t.Error("a list from the config is offered for saving")
	}
}

// TestConfigLoadsImageSizes: imageSizes is read flat and from a destination
// block, which replaces the top level's.
func TestConfigLoadsImageSizes(t *testing.T) {
	useTempCredentials(t)
	write := func(body string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "config")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cfg, err := loadConfig(write(`{"console":"https://console.example.com","imageSizes":[48,80]}`))
	if err != nil || !reflect.DeepEqual(cfg.ImageSizes, []int{48, 80}) {
		t.Fatalf("flat = %#v, %v", cfg.ImageSizes, err)
	}
	blocks := write(`{"console":"https://console.example.com","imageSizes":[48],"destinations":{"prod":{"imageSizes":[80]},"plain":{"app":"shop"}}}`)
	for dest, want := range map[string][]int{"prod": {80}, "plain": {48}} {
		t.Setenv("CARLOS_DESTINATION", dest)
		cfg, err := loadConfig(blocks)
		if err != nil || !reflect.DeepEqual(cfg.ImageSizes, want) {
			t.Fatalf("destination %s = %#v, %v, want %#v", dest, cfg.ImageSizes, err, want)
		}
	}
	t.Setenv("CARLOS_DESTINATION", "")
	if _, err := loadConfig(write(`{"imageSizes":"48"}`)); err == nil {
		t.Fatal("a string where the list belongs was accepted")
	}
}

// TestConfigRewritesPreserveImageSizes: the other rewrites keep the saved
// sizes, and writeConfigKeys writes a list loadConfig reads back.
func TestConfigRewritesPreserveImageSizes(t *testing.T) {
	useTempCredentials(t)
	path := filepath.Join(t.TempDir(), ".carlos", "config")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"console":"https://console.example.com","imageSizes":[48,80]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveConfigAccount(path, "https://console.example.com", "abc", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeConfigKeys(path, map[string]any{"app": "shop"}, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil || !reflect.DeepEqual(cfg.ImageSizes, []int{48, 80}) || cfg.App != "shop" {
		t.Fatalf("after rewrites = %+v, %v", cfg, err)
	}
	if err := writeConfigKeys(path, map[string]any{"imageSizes": []int{112}}, 0o755); err != nil {
		t.Fatal(err)
	}
	if cfg, err = loadConfig(path); err != nil || !reflect.DeepEqual(cfg.ImageSizes, []int{112}) {
		t.Fatalf("after writing sizes = %+v, %v", cfg, err)
	}
}

// TestZeroArgDeployCarriesSavedImageSizes: the saved imageSizes ride in the
// deploy's meta beside the saved folders, a flag replaces them, and
// --no-image-sizes sends none. Real binary, fake console.
func TestZeroArgDeployCarriesSavedImageSizes(t *testing.T) {
	t.Parallel()
	const saved = `,"assets":["/media/"],"imageSizes":[48,80]`
	for _, c := range []struct {
		name, config string
		args         []string
		want         string // the assets object the meta must carry
		noSizes      bool
	}{
		{"saved sizes", saved, nil, `"assets":{"paths":["/media/"],"sizes":[48,80]}`, false},
		{"flag replaces them", saved, []string{"--image-sizes", "112"}, `"assets":{"paths":["/media/"],"sizes":[112]}`, false},
		{"no-image-sizes sends none", saved, []string{"--no-image-sizes"}, `"assets":{"paths":["/media/"]}`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			out := f.runDeploy(t, c.config, c.args...)
			meta := f.shippedMeta()
			if meta == "" {
				t.Fatalf("the deploy never shipped:\n%s", out)
			}
			if !strings.Contains(meta, c.want) || (c.noSizes && strings.Contains(meta, "sizes")) {
				t.Fatalf("meta = %s, want it to carry %s", meta, c.want)
			}
		})
	}
}

func TestDeployRefusesBothImageSizeFlagsBeforeTheConsole(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	out := f.runDeploy(t, "", "--image-sizes", "48", "--no-image-sizes")
	if !strings.Contains(out, img8Text) {
		t.Fatalf("output does not carry the approved refusal %q:\n%s", img8Text, out)
	}
	f.mu.Lock()
	hits := f.hits
	f.mu.Unlock()
	if hits != 0 {
		t.Fatalf("the console was asked %d times before the refusal", hits)
	}
}
