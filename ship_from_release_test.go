package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestShipFromReleaseRefusesOtherFlags(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--app", "shop", "--label", "x"}, "--from-release ships the release's own settings, so it cannot be combined with --label"},
		{[]string{"--app", "shop", "./bin"}, "--from-release ships the files in its directory, so it takes no file arguments"},
		{[]string{"--app", "shop", "--version", "v13"}, shipFromReleasePair},
		{[]string{"--app", "shop", "--stateless"}, shipFromReleasePair},
		{[]string{"--app", "shop", "--version", "v13", "--stateless=false"}, shipFromReleasePair},
		{[]string{"--app", "shop", "--version", "", "--stateless"}, shipFromReleasePair},
	} {
		cmd := exec.Command(sharedCarlos(t), append([]string{"ship", "--from-release", dir}, tc.args...)...)
		cmd.Dir = t.TempDir()
		cmd.Env = carlosTestEnv(t)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil || !strings.Contains(stderr.String(), tc.want) {
			t.Fatalf("carlos ship --from-release %v: err %v stderr %q, want %q", tc.args, err, stderr.String(), tc.want)
		}
	}
}

func TestCompareShippedArtifacts(t *testing.T) {
	sha := strings.Repeat("a", 64)
	want := map[string]release.Artifact{"linux-arm64": {File: "linux-arm64", SHA256: sha, Size: 10}}
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"identical", `{"artifacts":{"linux-arm64":{"sha256":"` + sha + `","size":10}}}`, true},
		{"different sha", `{"artifacts":{"linux-arm64":{"sha256":"` + strings.Repeat("b", 64) + `","size":10}}}`, false},
		{"different size", `{"artifacts":{"linux-arm64":{"sha256":"` + sha + `","size":11}}}`, false},
		{"extra key", `{"artifacts":{"linux-arm64":{"sha256":"` + sha + `","size":10},"linux-amd64":{"sha256":"` + sha + `","size":10}}}`, false},
		{"missing key", `{"artifacts":{}}`, false},
		{"old console", `{"result":"shipped","version":"v12"}`, false},
	} {
		err := compareShippedArtifacts(want, []byte(tc.body))
		if (err == nil) != tc.ok {
			t.Fatalf("%s: err = %v, want ok %v", tc.name, err, tc.ok)
		}
		if err != nil && !strings.Contains(err.Error(), "do not promote this version") {
			t.Fatalf("%s: err = %v, want the do-not-promote sentence", tc.name, err)
		}
	}
}

func TestLoadReleaseDirRefusesUnsafeNames(t *testing.T) {
	// ../x exists beside dir and matches the manifest, so only the name
	// check stands between the manifest and a file outside dir.
	root := t.TempDir()
	dir := filepath.Join(root, "release")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := []byte("outside")
	if err := os.WriteFile(filepath.Join(root, "x"), outside, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(outside)
	manifest := `{"schema":1,"app":"shop","version":"v12","kind":"binary","artifacts":{"linux-arm64":{"file":"../x","sha256":"` +
		hex.EncodeToString(sum[:]) + `","size":` + strconv.Itoa(len(outside)) + `}}}`
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := loadReleaseDir(dir)
	if err == nil || !strings.Contains(err.Error(), `names a file "../x" that cannot be read safely`) {
		t.Fatalf("loadReleaseDir of a manifest naming ../x = %v, want the unsafe-name refusal", err)
	}
}

// manifest.json. is manifest.json on Windows. It is refused before any
// file is read, even here, where it is a separate file whose bytes match.
func TestLoadReleaseDirRefusesWindowsAliases(t *testing.T) {
	dir := t.TempDir()
	alias := []byte("an alias of the manifest")
	if err := os.WriteFile(filepath.Join(dir, "manifest.json."), alias, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(alias)
	manifest := `{"schema":1,"app":"shop","version":"v12","kind":"binary","artifacts":{"linux-arm64":{"file":"manifest.json.","sha256":"` +
		hex.EncodeToString(sum[:]) + `","size":` + strconv.Itoa(len(alias)) + `}}}`
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := loadReleaseDir(dir)
	if err == nil || !strings.Contains(err.Error(), `names a file "manifest.json." that cannot be read safely`) {
		t.Fatalf("loadReleaseDir of a manifest naming manifest.json. = %v, want the unsafe-name refusal", err)
	}
}

func TestCheckFromReleaseAnswerAssets(t *testing.T) {
	sha := strings.Repeat("a", 64)
	m := &release.Manifest{
		Version: "v12", Kind: "binary", Assets: &release.Assets{Paths: []string{"/assets/", "/img/"}},
		Artifacts: map[string]release.Artifact{"linux-arm64": {File: "linux-arm64", SHA256: sha, Size: 10}},
	}
	arts := `"artifacts":{"linux-arm64":{"sha256":"` + sha + `","size":10}}`
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"same folders", `{"version":"v12",` + arts + `,"assets":{"paths":["/img/","/assets/"]}}`, true},
		{"no assets echoed", `{"version":"v12",` + arts + `}`, false},
		{"other folders", `{"version":"v12",` + arts + `,"assets":{"paths":["/assets/"]}}`, false},
	} {
		_, err := checkFromReleaseAnswer(m, []byte(tc.body))
		if (err == nil) != tc.ok {
			t.Fatalf("%s: err = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

func TestLoadReleaseDirNeedsAManifest(t *testing.T) {
	dir := t.TempDir()
	_, _, err := loadReleaseDir(dir)
	if err == nil || err.Error() != dir+" has no manifest.json. run carlos releases pull first" {
		t.Fatalf("loadReleaseDir of an empty dir = %v", err)
	}
}

func TestStatelessRelease(t *testing.T) {
	src := release.Manifest{Version: "v12", Kind: "binary", Swap: "hold", Label: "fixing modals"}
	got, err := statelessRelease(&src, "v12-stateless")
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "v12-stateless" || !got.Stateless || got.Swap != "hold" || got.Label != "fixing modals" {
		t.Fatalf("got %+v, want v12's settings under the new version, stateless", got)
	}
	if src.Version != "v12" || src.Stateless {
		t.Fatalf("the source manifest changed: %+v", src)
	}
	for name, tc := range map[string]struct {
		m       release.Manifest
		version string
		want    string
	}{
		"the same version":  {release.Manifest{Version: "v12", Kind: "binary"}, "v12", "v12 is this release's own version"},
		"already stateless": {release.Manifest{Version: "v12", Kind: "binary", Stateless: true}, "v13", "v12 is already stateless"},
		"a static site":     {release.Manifest{Version: "v12", Kind: "static"}, "v13", release.ErrStatelessKind.Error()},
		"a bad version":     {release.Manifest{Version: "v12", Kind: "binary"}, "../v13", "invalid version"},
	} {
		if _, err := statelessRelease(&tc.m, tc.version); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
