package console

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"testing"
)

// rastrilloVersion is static/rastrillo/VERSION, or static/fiesta/2.1.0/VERSION
// in the same format: the tag and commit the design system files were copied
// from, and one line per file.
type rastrilloVersion struct {
	Tag, Commit string
	Files       []rastrilloFile
}

// rastrilloFile is one copied file: its name here, its path in the Rastrillo
// repository at the tag, and the SHA-256 of its bytes.
type rastrilloFile struct{ Name, Source, SHA256 string }

// parseRastrilloVersion reads the VERSION format: blank lines and lines that
// start with # are skipped; the rest are "tag <tag>", "commit <sha>" and
// "file <name> <source> <sha256>".
func parseRastrilloVersion(r io.Reader) (rastrilloVersion, error) {
	var v rastrilloVersion
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		switch {
		case f[0] == "tag" && len(f) == 2:
			v.Tag = f[1]
		case f[0] == "commit" && len(f) == 2:
			v.Commit = f[1]
		case f[0] == "file" && len(f) == 4:
			v.Files = append(v.Files, rastrilloFile{Name: f[1], Source: f[2], SHA256: f[3]})
		default:
			return v, fmt.Errorf("VERSION line %d: %q is not tag, commit or file", n, line)
		}
	}
	if err := sc.Err(); err != nil {
		return v, err
	}
	if v.Tag == "" || v.Commit == "" || len(v.Files) == 0 {
		return v, fmt.Errorf("VERSION needs a tag, a commit and at least one file")
	}
	return v, nil
}

// readVendorVersion parses the VERSION file of a directory of copied design
// system files under static/ (static/rastrillo, static/fiesta/2.1.0).
func readVendorVersion(t *testing.T, dir string) rastrilloVersion {
	t.Helper()
	f, err := staticFS.Open(dir + "/VERSION")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	v, err := parseRastrilloVersion(f)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestParseRastrilloVersionRejectsJunk(t *testing.T) {
	for name, in := range map[string]string{
		"unknown word": "tag v1\ncommit abc\nfile a b c\nbogus line\n",
		"short file":   "tag v1\ncommit abc\nfile a b\n",
		"no files":     "tag v1\ncommit abc\n",
		"no tag":       "commit abc\nfile a b c\n",
	} {
		if _, err := parseRastrilloVersion(strings.NewReader(in)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

// TestRastrilloCopiesMatchVersion pins the copies to VERSION: change one byte
// of any file and this fails. Not acceptance: it reads the embedded files.
func TestRastrilloCopiesMatchVersion(t *testing.T) {
	assertVendorCopiesMatchVersion(t, "static/rastrillo", "v0.30.2")
}

// TestFiestaCopiesMatchVersion holds the operator shell's Fiesta files to
// their VERSION the same way.
func TestFiestaCopiesMatchVersion(t *testing.T) {
	v := assertVendorCopiesMatchVersion(t, "static/fiesta/2.1.0", "v2.1.0")
	if v.Commit != "e0cd659909c3d4031e852b5311a50c8c4c81b78a" {
		t.Errorf("commit = %q, want v2.1.0's e0cd659", v.Commit)
	}
}

// assertVendorCopiesMatchVersion checks dir's VERSION names tag, lists
// exactly the files beside it, and gives each one's SHA-256.
func assertVendorCopiesMatchVersion(t *testing.T, dir, tag string) rastrilloVersion {
	t.Helper()
	v := readVendorVersion(t, dir)
	if v.Tag != tag {
		t.Errorf("%s: tag = %q, want %s", dir, v.Tag, tag)
	}
	entries, err := staticFS.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var onDisk, listed []string
	for _, e := range entries {
		if e.Name() != "VERSION" {
			onDisk = append(onDisk, e.Name())
		}
	}
	for _, f := range v.Files {
		listed = append(listed, f.Name)
		b, err := staticFS.ReadFile(dir + "/" + f.Name)
		if err != nil {
			t.Errorf("%s: %v", f.Name, err)
			continue
		}
		sum := sha256.Sum256(b)
		if got := hex.EncodeToString(sum[:]); got != f.SHA256 {
			t.Errorf("%s: sha256 %s, VERSION says %s (copies are never edited by hand)", f.Name, got, f.SHA256)
		}
	}
	sort.Strings(onDisk)
	sort.Strings(listed)
	if strings.Join(onDisk, " ") != strings.Join(listed, " ") {
		t.Errorf("files in %s (%v) differ from the VERSION list (%v)", dir, onDisk, listed)
	}
	return v
}

// TestRastrilloCopiesMatchTheTag compares each copy with the Rastrillo
// repository at the tag. It needs a checkout, so RASTRILLO_REPO names one.
func TestRastrilloCopiesMatchTheTag(t *testing.T) {
	assertVendorCopiesMatchTheTag(t, "RASTRILLO_REPO", "static/rastrillo")
}

// TestFiestaCopiesMatchTheTag does the same for the Fiesta files, against
// the checkout FIESTA_REPO names.
func TestFiestaCopiesMatchTheTag(t *testing.T) {
	assertVendorCopiesMatchTheTag(t, "FIESTA_REPO", "static/fiesta/2.1.0")
}

func assertVendorCopiesMatchTheTag(t *testing.T, env, dir string) {
	t.Helper()
	repo := os.Getenv(env)
	if repo == "" {
		t.Skip(env + " is not set")
	}
	v := readVendorVersion(t, dir)
	git := func(args ...string) []byte {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	if got := strings.TrimSpace(string(git("rev-list", "-n1", v.Tag))); got != v.Commit {
		t.Errorf("%s is commit %s, VERSION says %s", v.Tag, got, v.Commit)
	}
	for _, f := range v.Files {
		want := git("show", v.Tag+":"+f.Source)
		got, err := staticFS.ReadFile(dir + "/" + f.Name)
		if err != nil {
			t.Errorf("%s: %v", f.Name, err)
			continue
		}
		if string(got) != string(want) {
			t.Errorf("%s differs from %s:%s", f.Name, v.Tag, f.Source)
		}
	}
}

func staticGet(t *testing.T, c *http.Client, fx *consoleFixture, path string) (*http.Response, string) {
	t.Helper()
	return perfGet(t, c, fx.ts.URL+path)
}

func TestStaticAssetsAreServedWithLongCache(t *testing.T) {
	fx := newConsoleFixture(t)
	c := newBrowser(t)
	for name, ctype := range map[string]string{
		"rastrillo/tokens.css":                    "text/css; charset=utf-8",
		"rastrillo/shell.js":                      "text/javascript; charset=utf-8",
		"rastrillo/LICENSE":                       "text/plain; charset=utf-8",
		"carloku/mark.svg":                        "image/svg+xml",
		"carloku/SchibstedGrotesk-Variable.woff2": "font/woff2",
	} {
		want, err := staticFS.ReadFile("static/" + name)
		if err != nil {
			t.Fatal(err)
		}
		resp, body := staticGet(t, c, fx, assetURL(name))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", assetURL(name), resp.StatusCode)
		}
		if got := resp.Header.Get("Content-Type"); got != ctype {
			t.Errorf("%s: Content-Type %q, want %q", name, got, ctype)
		}
		if got := resp.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
			t.Errorf("%s: Cache-Control %q, want the immutable long cache", name, got)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options %q, want nosniff", name, got)
		}
		if body != string(want) {
			t.Errorf("%s: body is not the embedded file's bytes", name)
		}
	}
	// A signed-out browser is the case above; HEAD gets the headers, no body.
	req, err := http.NewRequest(http.MethodHead, fx.ts.URL+assetURL("rastrillo/tokens.css"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || len(b) != 0 {
		t.Errorf("HEAD = %d with %d body bytes, want 200 and none", resp.StatusCode, len(b))
	}
	if got := resp.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("HEAD Cache-Control %q", got)
	}
}

func TestStaticStaleHashServesCurrentWithoutLongCache(t *testing.T) {
	fx := newConsoleFixture(t)
	want, err := staticFS.ReadFile("static/rastrillo/tokens.css")
	if err != nil {
		t.Fatal(err)
	}
	resp, body := staticGet(t, newBrowser(t), fx, "/static/000000000000/rastrillo/tokens.css")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stale hash = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control %q, want no-cache", got)
	}
	if body != string(want) {
		t.Error("a stale hash did not serve the current bytes")
	}
}

const missingRouteBody = "404 page not found\n"

// TestStaticUnknownFileIs404 covers the lookup's own 404: paths the mux leaves
// alone and hands to handleStatic, which finds nothing in the embedded set.
// Directories, VERSION below a file, source files and encoded dots all miss.
func TestStaticUnknownFileIs404(t *testing.T) {
	fx := newConsoleFixture(t)
	h := assets["rastrillo/tokens.css"].Hash
	c := newBrowser(t)
	for _, p := range []string{
		"/static/" + h + "/rastrillo/nope.css",
		"/static/" + h + "/rastrillo/VERSION/x",
		"/static/" + h + "/server.go",
		"/static/" + h + "/assets.go",
		"/static/" + h + "/rastrillo/",
		"/static/" + h + "/rastrillo",
		"/static/" + h + "/",
		"/static/" + h + "/%2e%2e/server.go",
		"/static/" + h + "/..%2fserver.go",
		"/static/" + h + "/rastrillo/..%2fserver.go",
		"/static/" + h + "/rastrillo\\tokens.css",
		"/static/" + h + "/rastrillo/tokens.css/",
		"/static/" + h + "/rastrillo/Tokens.css",
	} {
		resp, body := staticGet(t, c, fx, p)
		if resp.StatusCode != http.StatusNotFound || body != missingRouteBody {
			t.Errorf("GET %s = %d %.60q, want the missing-route 404", p, resp.StatusCode, body)
		}
	}
}

// followStatic walks the mux's redirect chain from path one hop at a time,
// asserting each hop is a redirect to a clean rooted path, and returns the
// hops and the final response.
func followStatic(t *testing.T, fx *consoleFixture, c *http.Client, path string) (hops []string, final *http.Response, body string) {
	t.Helper()
	for range 6 {
		resp, b := staticGet(t, c, fx, path)
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			loc := resp.Header.Get("Location")
			if !strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") || strings.Contains(loc, "..") {
				t.Fatalf("GET %s redirects to %q, which is not a clean rooted path", path, loc)
			}
			hops = append(hops, fmt.Sprintf("%d %s", resp.StatusCode, loc))
			path = loc
		default:
			return hops, resp, b
		}
	}
	t.Fatalf("redirect chain from %s did not end: %v", path, hops)
	return
}

// TestStaticPathIsCanonicalisedByTheMux follows the ServeMux's redirect chain
// one hop at a time, apart from the lookup's own 404 above. The mux cleans the
// path, adds the slash the {file...} wildcard needs, and only then reaches
// handleStatic, which finds no such file. No hop serves a file. A path that
// climbs out of /static/ is cleaned to a path outside it, which the console
// answers as it would anywhere else.
func TestStaticPathIsCanonicalisedByTheMux(t *testing.T) {
	fx := newConsoleFixture(t)
	h := assets["rastrillo/tokens.css"].Hash
	c := newBrowser(t)
	for _, tc := range []struct {
		path string
		hops []string
	}{
		// Dot segments are cleaned away before the lookup.
		{"/static/" + h + "/../server.go", []string{"307 /static/server.go/"}},
		// A path with the hash and no file takes the slash the wildcard needs.
		{"/static/server.go", []string{"307 /static/server.go/"}},
		// Climbing out of /static/ ends at the console's root 404, not a file.
		{"/static/" + h + "/rastrillo/../../../server.go", []string{"307 /server.go"}},
	} {
		hops, resp, body := followStatic(t, fx, c, tc.path)
		if strings.Join(hops, "; ") != strings.Join(tc.hops, "; ") {
			t.Errorf("GET %s hops %v, want %v", tc.path, hops, tc.hops)
		}
		// The first two chains end at /static/server.go/: {hash} is "server.go",
		// {file...} is empty, and handleStatic answers the missing-route 404.
		if resp.StatusCode != http.StatusNotFound || body != missingRouteBody {
			t.Errorf("GET %s ends in %d %.60q, want the missing-route 404", tc.path, resp.StatusCode, body)
		}
	}
	// Doubled slashes clean to the real asset path: the one file the chain may
	// end on is an embedded one, served with the same bytes as the direct URL.
	hops, resp, body := followStatic(t, fx, c, "/static/"+h+"//rastrillo/tokens.css")
	if len(hops) != 1 || resp.StatusCode != http.StatusOK || body != string(assets["rastrillo/tokens.css"].Body) {
		t.Errorf("doubled slash: hops %v, status %d; want one redirect to the embedded file", hops, resp.StatusCode)
	}
}

func TestAssetURLPanicsOnUnknownName(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("assetURL of an unknown name did not panic")
		}
		if got, want := fmt.Sprint(r), "console: unknown asset nope.css"; got != want {
			t.Errorf("panic %q, want %q", got, want)
		}
	}()
	assetURL("nope.css")
}

func TestAssetURLCarriesTheContentHash(t *testing.T) {
	b, err := staticFS.ReadFile("static/rastrillo/tokens.css")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	want := "/static/" + hex.EncodeToString(sum[:])[:12] + "/rastrillo/tokens.css"
	if got := assetURL("rastrillo/tokens.css"); got != want {
		t.Errorf("assetURL = %q, want %q", got, want)
	}
	if _, ok := assets["ops.css"]; !ok {
		t.Error("ops.css is not in the asset set")
	}
}

func TestStaticIsNotMeasured(t *testing.T) {
	fx := newConsoleFixture(t)
	resp, _ := staticGet(t, newBrowser(t), fx, assetURL("rastrillo/tokens.css"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET asset = %d, want 200", resp.StatusCode)
	}
	if st := resp.Header.Values("Server-Timing"); len(st) != 0 {
		t.Errorf("an asset carries Server-Timing %q, want none", st)
	}
	for _, g := range fx.srv.PerfGroups() {
		if strings.Contains(g.Screen, "/static/") {
			t.Errorf("a static asset was measured: group %+v", g)
		}
	}
}

func TestFiestaInlineThemeMatchesVersion(t *testing.T) {
	b, err := staticFS.ReadFile("static/fiesta/VERSION")
	if err != nil {
		t.Fatal(err)
	}
	var pin map[string]string
	if err := json.Unmarshal(b, &pin); err != nil {
		t.Fatal(err)
	}
	theme, err := tmplFS.ReadFile("templates/fiesta.html")
	if err != nil {
		t.Fatal(err)
	}
	license, err := staticFS.ReadFile("static/fiesta/LICENSE")
	if err != nil {
		t.Fatal(err)
	}
	source := strings.TrimSuffix(strings.TrimPrefix(string(theme), "{{define \"fiesta_day\"}}\n"), "\n{{end}}\n")
	for key, content := range map[string][]byte{
		"template_sha256": theme,
		"source_sha256":   []byte(source),
		"license_sha256":  license,
	} {
		sum := sha256.Sum256(content)
		if got := hex.EncodeToString(sum[:]); got != pin[key] {
			t.Errorf("%s: got %s, VERSION records %s", key, got, pin[key])
		}
	}
}
