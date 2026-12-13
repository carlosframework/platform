package console

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/release"
)

var updateSealVectors = flag.Bool("update-seal-vectors", false, "rewrite testdata/configseal_vectors.json from the browser sealing script")

const (
	configValueCasesPath = "testdata/configvalue_cases.json"
	configSealVectorPath = "testdata/configseal_vectors.json"
)

type configValueCase struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	Repeat   int    `json:"repeat,omitempty"`
	Suffix   string `json:"suffix,omitempty"`
	ValueB64 string `json:"value_b64,omitempty"`
	Secret   bool   `json:"secret"`
	Go       string `json:"go"`
	JS       string `json:"js"`
}

func (c configValueCase) value(t *testing.T) string {
	if c.ValueB64 != "" {
		raw, err := base64.StdEncoding.DecodeString(c.ValueB64)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		return string(raw)
	}
	v := c.Value
	if c.Repeat > 0 {
		v = strings.Repeat(v, c.Repeat)
	}
	return v + c.Suffix
}

func loadConfigValueCases(t *testing.T) []configValueCase {
	t.Helper()
	raw, err := os.ReadFile(configValueCasesPath)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []configValueCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	return file.Cases
}

// goValueVerdict is the rule both doors apply to a value before it is
// stored: appconfig.ValidVarValue, and an empty secret refused.
func goValueVerdict(v string, secret bool) string {
	if appconfig.ValidVarValue(v) != nil || (secret && v == "") {
		return "refuse"
	}
	return "ok"
}

func TestConfigValueCasesGo(t *testing.T) {
	cases := loadConfigValueCases(t)
	seen := map[string]bool{}
	for _, c := range cases {
		if seen[c.Name] {
			t.Errorf("duplicate case name %q", c.Name)
		}
		seen[c.Name] = true
		v := c.value(t)
		if got := goValueVerdict(v, c.Secret); got != c.Go {
			t.Errorf("%s: Go says %s, table says %s", c.Name, got, c.Go)
		}
		switch c.JS {
		case "skip":
			// Only a value a browser cannot type may skip the JS side.
			if utf8.ValidString(v) {
				t.Errorf("%s: skipped for JS but is valid UTF-8", c.Name)
			}
		case c.Go:
		default:
			t.Errorf("%s: table's js %q disagrees with its go %q", c.Name, c.JS, c.Go)
		}
	}
	// The table must keep covering the edges the spec names.
	for _, name := range []string{"empty ordinary", "empty secret", "single quote", "double quote", "backslash", "newline", "carriage return", "NUL", "tab", "emoji", "64 KiB", "200 KiB", "non-UTF-8"} {
		if !seen[name] {
			t.Errorf("case table lost %q", name)
		}
	}
}

func nodeOrSkip(t *testing.T) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no installed node for browser sealing checks")
	}
	return node
}

func runConfigSeal(t *testing.T, stdin []byte, env []string, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), nodeOrSkip(t), append([]string{"testdata/configseal_run.mjs"}, args...)...)
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("configseal_run.mjs %s: %v\n%s", strings.Join(args, " "), err, stderr.Bytes())
	}
	return out
}

func TestConfigValueCasesJS(t *testing.T) {
	cases := loadConfigValueCases(t)
	var got []struct{ Name, JS string }
	if err := json.Unmarshal(runConfigSeal(t, nil, nil, "predicate", configValueCasesPath), &got); err != nil {
		t.Fatal(err)
	}
	js := map[string]string{}
	for _, g := range got {
		js[g.Name] = g.JS
	}
	for _, c := range cases {
		if c.JS == "skip" {
			continue
		}
		if js[c.Name] != c.JS || js[c.Name] != goValueVerdict(c.value(t), c.Secret) {
			t.Errorf("%s: script says %q, table says js %q go %q", c.Name, js[c.Name], c.JS, c.Go)
		}
	}
}

type sealVector struct {
	Version   string `json:"version"`
	Account   string `json:"account,omitempty"`
	App       string `json:"app,omitempty"`
	Plaintext string `json:"plaintext"`
	Envelope  string `json:"envelope,omitempty"`
}

type sealVectorFile struct {
	About              string       `json:"about"`
	TestOnlyPrivateKey string       `json:"test_only_private_key_never_deploy"`
	PublicKey          string       `json:"public_key"`
	Vectors            []sealVector `json:"vectors"`
}

var (
	sealRight  = appconfig.Binding{Account: "bab", App: "shop"}
	sealWrongs = []appconfig.Binding{{Account: "bdn", App: "shop"}, {Account: "bab", App: "blog"}, {Account: "babs", App: "hop"}}
)

// checkBrowserEnvelope opens env with Go exactly as a box would and checks
// the wire layout byte for byte.
func checkBrowserEnvelope(t *testing.T, privB64 string, v sealVector) {
	t.Helper()
	priv, err := appconfig.ParsePrivateKey(privB64, "test key")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(v.Envelope)
	if err != nil {
		t.Fatalf("%q: not standard padded base64: %v", v.Plaintext, err)
	}
	prefix := ""
	if v.Version == "2" {
		prefix = "CSB2"
	}
	if want := len(prefix) + 65 + 12 + len(v.Plaintext) + 16; len(raw) != want {
		t.Errorf("%q v%s: %d bytes, want %d", v.Plaintext, v.Version, len(raw), want)
	}
	if !bytes.HasPrefix(raw, []byte(prefix)) || raw[len(prefix)] != 0x04 {
		t.Errorf("%q v%s: layout starts %x", v.Plaintext, v.Version, raw[:min(len(raw), 8)])
	}
	if err := appconfig.CheckEnvelope(v.Envelope); err != nil {
		t.Errorf("%q v%s: CheckEnvelope: %v", v.Plaintext, v.Version, err)
	}
	if got := appconfig.EnvelopeBound(v.Envelope); got != (v.Version == "2") {
		t.Errorf("%q v%s: EnvelopeBound = %v", v.Plaintext, v.Version, got)
	}
	pt, err := appconfigtest.Open(t, priv, sealRight, v.Envelope)
	if err != nil || string(pt) != v.Plaintext {
		t.Errorf("%q v%s: Open = %q, %v", v.Plaintext, v.Version, pt, err)
	}
	for _, b := range sealWrongs {
		pt, err := appconfigtest.Open(t, priv, b, v.Envelope)
		if v.Version == "1" {
			// v1 carries no binding and opens under any config.
			if err != nil || string(pt) != v.Plaintext {
				t.Errorf("%q v1 under %v: Open = %q, %v", v.Plaintext, b, pt, err)
			}
		} else if err == nil {
			t.Errorf("%q v2 opened under the wrong binding %v", v.Plaintext, b)
		}
	}
	// The other key never opens it.
	other, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	otherPriv, _ := appconfig.ParsePrivateKey(other, "other")
	if _, err := appconfigtest.Open(t, otherPriv, sealRight, v.Envelope); err == nil {
		t.Errorf("%q v%s opened with another key", v.Plaintext, v.Version)
	}
}

func TestBrowserSealOpensWithGo(t *testing.T) {
	for _, b := range append([]appconfig.Binding{sealRight}, sealWrongs...) {
		if !release.ValidAccount(b.Account) || !release.ValidApp(b.App) {
			t.Fatalf("binding %v is not valid, so a refusal would not prove the AAD", b)
		}
	}
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	var items []sealVector
	for _, ver := range []string{"1", "2"} {
		for _, pt := range []string{"hunter2", "key \U0001F511 café 漢字 a\tb\rc", strings.Repeat("x", 64<<10)} {
			it := sealVector{Version: ver, Plaintext: pt}
			if ver == "2" {
				it.Account, it.App = sealRight.Account, sealRight.App
			}
			items = append(items, it)
		}
	}
	in, _ := json.Marshal(map[string]any{"pub": pub, "items": items})
	var envs []string
	if err := json.Unmarshal(runConfigSeal(t, in, nil, "seal"), &envs); err != nil {
		t.Fatal(err)
	}
	if len(envs) != len(items) {
		t.Fatalf("%d envelopes for %d items", len(envs), len(items))
	}
	seen := map[string]bool{}
	for i := range items {
		items[i].Envelope = envs[i]
		checkBrowserEnvelope(t, priv, items[i])
		eph := envs[i][:min(len(envs[i]), 96)]
		if seen[eph] {
			t.Errorf("item %d reused an ephemeral key and nonce", i)
		}
		seen[eph] = true
	}

	if *updateSealVectors {
		// Short plaintexts keep the committed file small.
		var vecs []sealVector
		for _, it := range items {
			if len(it.Plaintext) < 1024 {
				vecs = append(vecs, it)
			}
		}
		out, err := json.MarshalIndent(sealVectorFile{
			About:              "Envelopes sealed by configseal.js under node WebCrypto, opened by Go in TestBrowserSealFixturesOpen. The key below is a throwaway TEST-ONLY key minted by the test; it protects nothing. Regenerate: go test ./internal/console -run TestBrowserSealOpensWithGo -update-seal-vectors",
			TestOnlyPrivateKey: priv,
			PublicKey:          pub,
			Vectors:            vecs,
		}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(configSealVectorPath, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", configSealVectorPath)
	}
}

func TestBrowserSealFixturesOpen(t *testing.T) {
	raw, err := os.ReadFile(configSealVectorPath)
	if err != nil {
		t.Fatal(err)
	}
	var f sealVectorFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	versions := map[string]int{}
	for _, v := range f.Vectors {
		versions[v.Version]++
		checkBrowserEnvelope(t, f.TestOnlyPrivateKey, v)
	}
	if versions["1"] == 0 || versions["2"] == 0 {
		t.Fatalf("vectors must cover v1 and v2, have %v", versions)
	}
}

// TestBrowserSealForm drives the script's form wiring in a fake DOM: the
// posted fields carry envelopes and never the plaintext, refusals block the
// submit, and the envelopes it writes open with Go.
func TestBrowserSealForm(t *testing.T) {
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Plaintext, V1, V2 string }
	if err := json.Unmarshal(runConfigSeal(t, nil, []string{"SEAL_PUB=" + pub}, "dom"), &got); err != nil {
		t.Fatal(err)
	}
	checkBrowserEnvelope(t, priv, sealVector{Version: "1", Plaintext: got.Plaintext, Envelope: got.V1})
	checkBrowserEnvelope(t, priv, sealVector{Version: "2", Plaintext: got.Plaintext, Envelope: got.V2})
}

func TestConfigSealScriptEmbeds(t *testing.T) {
	src, err := os.ReadFile("configseal.js")
	if err != nil {
		t.Fatal(err)
	}
	if string(configSealJS) != string(src) || configSealSource != string(src) {
		t.Fatal("embedded script differs from configseal.js")
	}
	// Inlined in a <script> element: nothing in it may end or confuse one.
	lower := strings.ToLower(configSealSource)
	for _, bad := range []string{"</script", "<!--", "<script"} {
		if strings.Contains(lower, bad) {
			t.Errorf("configseal.js contains %q", bad)
		}
	}
	for _, r := range configSealSource {
		if r == '—' || r == '–' {
			t.Error("configseal.js has an em or en dash")
			break
		}
	}
}

// TestConfigSealChromium runs the embedded script in a real browser, where
// requestSubmit is suppressed while a submit event is still firing: a
// first-click Remove or Discard and a normal save each post exactly once, and
// a save posts envelopes and no plaintext.
func TestConfigSealChromium(t *testing.T) {
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no installed headless browser")
	}
	node := nodeOrSkip(t)
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	page := `<!doctype html><meta charset="utf-8"><title>seal</title>
<form method="post" action="/post?s={{.Scene}}" data-seal-pub="` + pub + `" data-seal-version="2" data-account="bab" data-app="shop">
<input id="r1" name="set.default.API_KEY" data-secret-input disabled>
<span data-seal-error="r1" hidden></span>
<input type="hidden" data-envelope-for="r1" name="envelope.default.API_KEY">
<input id="an" name="add.default.name"><input id="av" name="add.default.value">
<input type="checkbox" id="as" name="add.default.secret" value="1" data-secret-toggle data-secret-for="av" data-name-from="an" disabled>
<input type="hidden" data-envelope-for="av" name="add.default.envelope">
<span data-seal-error="av" hidden></span>
<button name="op" value="save">Save</button>
<button name="op" value="remove" data-seal-skip>Remove</button>
<button name="op" value="discard" data-seal-skip>Discard</button>
</form>
<script>{{.Script}}</script>`
	tmpl := template.Must(template.New("p").Parse(page))

	var mu sync.Mutex
	posts := map[string][]url.Values{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := tmpl.Execute(w, map[string]any{"Scene": r.URL.Query().Get("s"), "Script": configSealJS}); err != nil {
			t.Error(err)
		}
	})
	mux.HandleFunc("POST /post", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		mu.Lock()
		posts[r.URL.Query().Get("s")] = append(posts[r.URL.Query().Get("s")], r.PostForm)
		mu.Unlock()
		http.Redirect(w, r, "/posted", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /posted", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("posted")) })
	ts := httptest.NewServer(mux) // 127.0.0.1
	defer ts.Close()

	const secret, added = "s3cret-value", "postgres://user:pw@db/x"
	fill := map[string]string{"r1": secret, "an": "DB_URL", "av": added}
	type scene struct {
		URL   string            `json:"url"`
		Fill  map[string]string `json:"fill"`
		Tick  []string          `json:"tick"`
		Click string            `json:"click"`
	}
	scenes := []scene{
		{ts.URL + "/page?s=remove", fill, []string{"as"}, "remove"},
		{ts.URL + "/page?s=discard", fill, nil, "discard"},
		{ts.URL + "/page?s=save", fill, []string{"as"}, "save"},
	}
	payload, _ := json.Marshal(scenes)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/configseal_browser.mjs", chromium, t.TempDir(), string(payload))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser: %v\n%s", err, out)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, s := range []string{"remove", "discard", "save"} {
		got := posts[s]
		if len(got) != 1 {
			t.Fatalf("%s: %d posts, want exactly 1: %v", s, len(got), got)
		}
		f := got[0]
		if f.Get("op") != s {
			t.Errorf("%s: op = %q", s, f.Get("op"))
		}
		for k, vs := range f {
			for _, v := range vs {
				if strings.Contains(v, secret) || (s == "save" && strings.Contains(v, added)) {
					t.Errorf("%s: field %s carries plaintext", s, k)
				}
			}
		}
		if _, ok := f["set.default.API_KEY"]; ok {
			t.Errorf("%s: the plaintext field was posted", s)
		}
	}
	save := posts["save"][0]
	if _, ok := save["add.default.value"]; ok {
		t.Error("save: the add row's plaintext field was posted")
	}
	if save.Get("add.default.secret") != "1" {
		t.Errorf("save: Secret box = %q, want 1", save.Get("add.default.secret"))
	}
	for _, k := range []string{"envelope.default.API_KEY", "add.default.envelope"} {
		want := secret
		if k == "add.default.envelope" {
			want = added
		}
		checkBrowserEnvelope(t, priv, sealVector{Version: "2", Account: "bab", App: "shop", Plaintext: want, Envelope: save.Get(k)})
	}
}
