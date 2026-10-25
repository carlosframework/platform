package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// The approved copy rows this file pins (docs/superpowers/plans/
// 2026-10-24-edge-asset-cache-copy.md). EAC-1 and EAC-8 are cli.go's shared
// constants, used here by name.
const (
	eac2Text  = "ship with no asset folders, ignoring any saved in .carlos/config"
	eac9Text  = "ignoring the asset folders saved in .carlos/config, because a static site is already served from every region."
	eac20Text = "--assets and --no-assets cannot be used together. pick one."
)

// TestDeployAssetsResolution: the flag replaces the saved list, --no-assets
// declares none, the two flags together are EAC-20, the saved list answers
// when neither is given, and a static release refuses a flag (EAC-8) but only
// ignores a saved list, saying so (EAC-9).
func TestDeployAssetsResolution(t *testing.T) {
	saved := []string{"/saved/"}
	flagged := []string{"/assets/", "/img/"}
	cases := []struct {
		name       string
		flagSet    bool
		flag       []string
		noAssets   bool
		saved      []string
		kind       string
		wantPaths  []string
		wantNotice string
		wantErr    string
	}{
		{name: "flag beats saved", flagSet: true, flag: flagged, saved: saved, kind: "binary", wantPaths: flagged},
		{name: "flag with nothing saved", flagSet: true, flag: flagged, kind: "binary", wantPaths: flagged},
		{name: "no-assets beats saved", noAssets: true, saved: saved, kind: "binary"},
		{name: "both flags together", flagSet: true, flag: flagged, noAssets: true, saved: saved, kind: "binary", wantErr: eac20Text},
		{name: "both flags together on static", flagSet: true, flag: flagged, noAssets: true, kind: "static", wantErr: eac20Text},
		{name: "saved list answers", saved: saved, kind: "binary", wantPaths: saved},
		{name: "nothing anywhere", kind: "binary"},
		{name: "static refuses a flag", flagSet: true, flag: flagged, saved: saved, kind: "static", wantErr: shipAssetsStatic},
		{name: "static ignores a saved list and says so", saved: saved, kind: "static", wantNotice: eac9Text},
		{name: "static with no-assets says nothing", noAssets: true, saved: saved, kind: "static"},
		{name: "static with nothing saved says nothing", kind: "static"},
		{name: "a bad flag is the grammar's refusal", flagSet: true, flag: []string{"/"}, kind: "binary",
			wantErr: "asset path / would cache every page on the site. name the folder your build writes to, for example /assets/."},
		{name: "a bad saved list is the grammar's refusal", saved: []string{"assets"}, kind: "binary",
			wantErr: "asset path assets must start and end with /. name the folder your build writes to, for example /assets/."},
		{name: "a bad saved list does not matter when no-assets is given", noAssets: true, saved: []string{"assets"}, kind: "binary"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			paths, notice, err := deployAssets(c.flagSet, c.flag, c.noAssets, c.saved, c.kind)
			if c.wantErr != "" {
				if err == nil || err.Error() != c.wantErr {
					t.Fatalf("err = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if !reflect.DeepEqual(paths, c.wantPaths) {
				t.Fatalf("paths = %#v, want %#v", paths, c.wantPaths)
			}
			if notice != c.wantNotice {
				t.Fatalf("notice = %q, want %q", notice, c.wantNotice)
			}
		})
	}
}

// TestDeployAssetsCopyIsApproved: the flag help and the two sentences deploy
// owns are the approved rows byte for byte.
func TestDeployAssetsCopyIsApproved(t *testing.T) {
	if deployNoAssetsFlagHelp != eac2Text {
		t.Errorf("--no-assets help = %q", deployNoAssetsFlagHelp)
	}
	if deployAssetsSavedStatic != eac9Text {
		t.Errorf("saved-list notice = %q", deployAssetsSavedStatic)
	}
	if deployAssetsBoth != eac20Text {
		t.Errorf("both-flags refusal = %q", deployAssetsBoth)
	}
}

// TestDeployWithoutSavedAssetsDeclaresNone: a config written by the CLI
// before this feature has no assets key, and a deploy under it declares
// nothing, whatever the destinations around it say.
func TestDeployWithoutSavedAssetsDeclaresNone(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"flat":         `{"console":"https://console.example.com","account":"abc","app":"shop","kind":"binary","artifact":"./bin/server","target":"linux-arm64"}`,
		"destinations": `{"default":"prod","destinations":{"prod":{"console":"https://console.example.com","app":"shop","artifact":"./bin/server"}}}`,
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := loadConfig(path)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if cfg.Assets != nil {
			t.Fatalf("%s: assets = %#v, want nil", name, cfg.Assets)
		}
		paths, notice, err := deployAssets(false, nil, false, cfg.Assets, "binary")
		if paths != nil || notice != "" || err != nil {
			t.Fatalf("%s: deployAssets = %#v %q %v, want nothing", name, paths, notice, err)
		}
	}
}

// deployFixture is a stand-in console just deep enough for a deploy to reach
// its ship. It is not acceptance: it witnesses what the CLI sends, not what a
// real console does with it (the real door is internal/console's ship tests).
// It answers: one account, one instance, a release door that keeps the
// meta part, and a promote that refuses (the test is about what was shipped).
type deployFixture struct {
	mu   sync.Mutex
	meta string
	hits int
	url  string
}

func newDeployFixture(t *testing.T) *deployFixture {
	t.Helper()
	f := &deployFixture{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps", func(w http.ResponseWriter, r *http.Request) {
		f.touch()
		w.Write([]byte(`{"accounts":[{"sqid":"abc","name":"abc@example.com","apps":["shop"]}]}`))
	})
	mux.HandleFunc("GET /api/cli/apps/", func(w http.ResponseWriter, r *http.Request) {
		f.touch()
		w.Write([]byte(`{"instances":[{"host":"shop.example.com","channel":"stable","kind":"instance"}]}`))
	})
	mux.HandleFunc("POST /api/cli/apps/{acct}/{app}/releases", func(w http.ResponseWriter, r *http.Request) {
		f.touch()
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
		var in struct {
			Assets json.RawMessage `json:"assets"`
		}
		json.Unmarshal(b, &in)
		f.mu.Lock()
		f.meta = string(b)
		f.mu.Unlock()
		echo := ""
		if len(in.Assets) > 0 {
			echo = `,"assets":` + string(in.Assets)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"result":"shipped","version":"x1"`+echo+`}`)
	})
	mux.HandleFunc("POST /api/cli/apps/{acct}/{app}/promote", func(w http.ResponseWriter, r *http.Request) {
		f.touch()
		http.Error(w, `{"error":"promote is not under test"}`, http.StatusInternalServerError)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	f.url = ts.URL
	return f
}

func (f *deployFixture) touch() {
	f.mu.Lock()
	f.hits++
	f.mu.Unlock()
}

// runDeploy runs `carlos deploy -version x1 <args>` in a project whose
// .carlos/config carries the usual defaults (an artifact, kind and target)
// plus extraConfig, and returns the combined output.
func (f *deployFixture) runDeploy(t *testing.T, extraConfig string, args ...string) string {
	t.Helper()
	return f.runDeployConfig(t, `"app":"shop","kind":"binary","artifact":"./bin/server","target":"linux-arm64"`+extraConfig, args...)
}

// runDeployConfig is runDeploy with the whole config body (after the console
// and account) given, so a test can leave the deploy block out.
func (f *deployFixture) runDeployConfig(t *testing.T, body string, args ...string) string {
	t.Helper()
	bin := buildCarlos(t)
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".carlos"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `{"console":"` + f.url + `","account":"abc@example.com",` + strings.TrimPrefix(body, ",") + `}`
	if err := os.WriteFile(filepath.Join(project, ".carlos", "config"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(project, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "bin", "server"), []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(project, "site"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "site", "index.html"), []byte("<p>shop</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	credPath := filepath.Join(t.TempDir(), "credentials")
	creds := `{"version":1,"credentials":[{"console":"` + f.url + `","address":"abc@example.com","token":"tok"}]}`
	if err := os.WriteFile(credPath, []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, append([]string{"deploy", "-version", "x1"}, args...)...)
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+credPath)
	cmd.Dir = project
	out, _ := cmd.CombinedOutput() // the promote refuses on purpose
	return string(out)
}

func (f *deployFixture) shippedMeta() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.meta
}

// TestZeroArgDeployCarriesSavedAssets: a deploy sends the project's saved
// asset folders in the ship meta, --assets replaces them for the run, and
// --no-assets sends none, whether the artifact is the config's (zero-arg) or
// named on the command line. Not acceptance: the console is a stand-in that
// keeps the meta part (see deployFixture).
func TestZeroArgDeployCarriesSavedAssets(t *testing.T) {
	t.Parallel()
	const saved = `,"assets":["/assets/","/img/"]`
	for _, c := range []struct {
		name, config string
		args         []string
		want         string // the assets object the meta must carry; "" means no key at all
	}{
		{"saved list", saved, nil, `"assets":{"paths":["/assets/","/img/"]}`},
		{"flag replaces it", saved, []string{"--assets", "/static/"}, `"assets":{"paths":["/static/"]}`},
		{"no-assets sends none", saved, []string{"--no-assets"}, ""},
		{"nothing saved sends none", "", nil, ""},
		{"explicit artifact keeps the saved list", saved, []string{"./bin/server"}, `"assets":{"paths":["/assets/","/img/"]}`},
		{"explicit artifact, flag replaces it", saved, []string{"--assets", "/static/", "./bin/server"}, `"assets":{"paths":["/static/"]}`},
		{"explicit artifact, no-assets sends none", saved, []string{"--no-assets", "./bin/server"}, ""},
		{"explicit artifact, nothing saved sends none", "", []string{"./bin/server"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newDeployFixture(t)
			out := f.runDeploy(t, c.config, c.args...)
			meta := f.shippedMeta()
			if meta == "" {
				t.Fatalf("the deploy never shipped:\n%s", out)
			}
			if c.want == "" && strings.Contains(meta, "assets") {
				t.Fatalf("meta = %s, want no assets key", meta)
			}
			if c.want != "" && !strings.Contains(meta, c.want) {
				t.Fatalf("meta = %s, want it to carry %s", meta, c.want)
			}
		})
	}
}

// TestDeployRefusesBothAssetFlagsBeforeTheConsole: --assets with --no-assets
// is EAC-20 at the terminal, with the console never asked.
func TestDeployRefusesBothAssetFlagsBeforeTheConsole(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	out := f.runDeploy(t, "", "--assets", "/assets/", "--no-assets")
	if !strings.Contains(out, eac20Text) {
		t.Fatalf("output does not carry the approved refusal %q:\n%s", eac20Text, out)
	}
	f.mu.Lock()
	hits := f.hits
	f.mu.Unlock()
	if hits != 0 {
		t.Fatalf("the console was asked %d times before the refusal", hits)
	}
}

// TestDeployStaticSavedAssetsAreIgnoredAloud: a static deploy under a config
// that saves folders ships none and says EAC-9, with the site directory named
// on the command line or by the config; --assets on a static deploy is EAC-8
// and nothing is shipped. Not acceptance: the console is a stand-in (see
// deployFixture).
func TestDeployStaticSavedAssetsAreIgnoredAloud(t *testing.T) {
	t.Parallel()
	const staticSaved = `"app":"shop","kind":"static","artifact":"./site","assets":["/assets/"]`
	for name, run := range map[string]func(f *deployFixture) string{
		"explicit site": func(f *deployFixture) string {
			return f.runDeploy(t, `,"assets":["/assets/"]`, "--kind", "static", "./site")
		},
		"saved site": func(f *deployFixture) string { return f.runDeployConfig(t, staticSaved) },
		"saved, no block": func(f *deployFixture) string {
			return f.runDeployConfig(t, `"app":"shop","assets":["/assets/"]`, "--kind", "static", "./site")
		},
	} {
		f := newDeployFixture(t)
		out := run(f)
		if !strings.Contains(out, eac9Text) {
			t.Fatalf("%s: output does not carry the approved notice %q:\n%s", name, eac9Text, out)
		}
		meta := f.shippedMeta()
		if meta == "" {
			t.Fatalf("%s: the static deploy never shipped, so there is no meta to check:\n%s", name, out)
		}
		if strings.Contains(meta, "assets") {
			t.Fatalf("%s: a static deploy declared folders: %s", name, meta)
		}
	}
	g := newDeployFixture(t)
	out := g.runDeploy(t, "", "--kind", "static", "--assets", "/assets/", "./site")
	if !strings.Contains(out, shipAssetsStatic) {
		t.Fatalf("output does not carry the approved refusal %q:\n%s", shipAssetsStatic, out)
	}
	if meta := g.shippedMeta(); meta != "" {
		t.Fatalf("a refused deploy shipped: %s", meta)
	}
}

// TestDeploySavedAssetsNeedNoDeployBlock: a project whose config saves only
// the folders (no artifact) still declares them when the artifact is named on
// the command line. Not acceptance: the console is a stand-in.
func TestDeploySavedAssetsNeedNoDeployBlock(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	out := f.runDeployConfig(t, `"app":"shop","assets":["/assets/"]`, "./bin/server")
	meta := f.shippedMeta()
	if meta == "" {
		t.Fatalf("the deploy never shipped:\n%s", out)
	}
	if !strings.Contains(meta, `"assets":{"paths":["/assets/"]}`) {
		t.Fatalf("meta = %s, want the saved folders", meta)
	}
}

// TestSavedAssetsFollowTheConsolePairing: the saved list answers only for the
// console its file names, like every project default, and the nearest file
// that sets the key wins (an empty list included).
func TestSavedAssetsFollowTheConsolePairing(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config")
	t.Setenv("CARLOS_CONFIG", cfgPath)
	t.Setenv("CARLOS_DESTINATION", "")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"console":"https://console.example.com","assets":["/assets/"]}`)
	if got, err := savedAssetsFor("https://console.example.com"); err != nil || !reflect.DeepEqual(got, []string{"/assets/"}) {
		t.Fatalf("paired console = %#v, %v", got, err)
	}
	if got, err := savedAssetsFor("https://other.example.com"); err != nil || got != nil {
		t.Fatalf("another console = %#v, %v, want none", got, err)
	}
	write(`{"console":"https://console.example.com","app":"shop"}`)
	if got, err := savedAssetsFor("https://console.example.com"); err != nil || got != nil {
		t.Fatalf("no key = %#v, %v, want none", got, err)
	}
	write(`{"console":"https://console.example.com","assets":[]}`)
	if got, err := savedAssetsFor("https://console.example.com"); err != nil || len(got) != 0 {
		t.Fatalf("empty list = %#v, %v, want none", got, err)
	}
}

// TestDeployAssetsToSave: --assets is offered for saving when it declares
// something the project does not already have saved, on any kind of deploy.
func TestDeployAssetsToSave(t *testing.T) {
	saved := []string{"/assets/"}
	for _, c := range []struct {
		name    string
		flagSet bool
		paths   []string
		saved   []string
		want    bool
	}{
		{"first use of the flag", true, []string{"/assets/"}, nil, true},
		{"a different list", true, []string{"/static/"}, saved, true},
		{"the same list", true, []string{"/assets/"}, saved, false},
		{"no flag, saved list in use", false, saved, saved, false},
		{"no flag, nothing", false, nil, nil, false},
		{"flag but nothing declared", true, nil, saved, false},
	} {
		got, ok := deployAssetsToSave(c.flagSet, c.paths, c.saved)
		if ok != c.want || (ok && !reflect.DeepEqual(got, c.paths)) {
			t.Errorf("%s: = %#v, %v, want %v", c.name, got, ok, c.want)
		}
	}
}

// TestAssetsOfferSavesFromAnExplicitArtifactDeploy: the first run of
// `carlos deploy --assets /assets/ ./bin/server` at a terminal, answered y,
// writes the list into the project's .carlos/config next to what was there,
// and the next deploy reads it back. The prompt is offerSaveProjectDefaults,
// fed the entry runDeploy builds (deployAssetsToSave). Not acceptance: the
// terminal is simulated and the deploy itself is not run.
func TestAssetsOfferSavesFromAnExplicitArtifactDeploy(t *testing.T) {
	project, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CARLOS_CONFIG", "")
	t.Setenv("CARLOS_DESTINATION", "")
	t.Chdir(project)
	if err := os.MkdirAll(".carlos", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(".carlos", "config"), []byte(`{"console":"https://console.example.com","app":"shop"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	forceTerminal(t, true)
	oldIn := chooserIn
	t.Cleanup(func() { chooserIn = oldIn })
	chooserIn = strings.NewReader("y\n")
	captureStdout(t)

	saved, err := savedAssetsFor("https://console.example.com")
	if err != nil || saved != nil {
		t.Fatalf("before = %#v, %v", saved, err)
	}
	list, ok := deployAssetsToSave(true, []string{"/assets/"}, saved)
	if !ok {
		t.Fatal("the first --assets was not offered for saving")
	}
	offerSaveProjectDefaults("https://console.example.com", "abc", map[string]any{"assets": list},
		"save these as this project's deploy defaults")

	cfg, err := loadConfig(filepath.Join(".carlos", "config"))
	if err != nil || !reflect.DeepEqual(cfg.Assets, []string{"/assets/"}) || cfg.App != "shop" || cfg.Account != "abc" {
		t.Fatalf("after the offer = %+v, %v", cfg, err)
	}
	if got, err := savedAssetsFor("https://console.example.com"); err != nil || !reflect.DeepEqual(got, []string{"/assets/"}) {
		t.Fatalf("the next deploy reads %#v, %v", got, err)
	}
}
