package docsite

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The "Resizing images" page ships a signing recipe in Go and in JavaScript
// (edge image resize plan 2, Task 8). Each is run here, as a reader would
// paste it, against the signer's own test vectors, so a recipe that drifts
// from internal/imageurl fails the build rather than a reader's app.

const imageVectorsPath = "../imageurl/testdata/sign-vectors.json"

type imageVector struct {
	Key, Options, Source, Query, S string
}

// want is the URL a recipe must give for v. The source goes out in Go's
// EscapedPath form, the one the edge's decoded-path signing expects.
func (v imageVector) want() string {
	u := "/.carlos/img/" + v.Options + ",s=" + v.S + (&url.URL{Path: v.Source}).EscapedPath()
	if v.Query != "" {
		u += "?" + v.Query
	}
	return u
}

func imageVectors(t *testing.T) []imageVector {
	t.Helper()
	raw, err := os.ReadFile(imageVectorsPath)
	if err != nil {
		t.Fatal(err)
	}
	var vs []imageVector
	if err := json.Unmarshal(raw, &vs); err != nil {
		t.Fatal(err)
	}
	if len(vs) == 0 {
		t.Fatal("no vectors")
	}
	return vs
}

// imagesFence is the images page's one fence in lang.
func imagesFence(t *testing.T, lang string) string {
	t.Helper()
	site, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range site.Pages() {
		if p.Slug != "images" {
			continue
		}
		var bodies []string
		for _, f := range p.Fences {
			if f.Lang == lang {
				bodies = append(bodies, f.Body)
			}
		}
		if len(bodies) != 1 {
			t.Fatalf("images.md has %d %s fences, want the one recipe", len(bodies), lang)
		}
		return bodies[0]
	}
	t.Fatal("no images page")
	return ""
}

// checkRecipe compares a recipe's output, one URL a line in vector order,
// with the vectors.
func checkRecipe(t *testing.T, out []byte, vs []imageVector) {
	t.Helper()
	got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(got) != len(vs) {
		t.Fatalf("recipe printed %d lines for %d vectors:\n%s", len(got), len(vs), out)
	}
	for i, v := range vs {
		if got[i] != v.want() {
			t.Errorf("vector %d (%s %s): got %s, want %s", i, v.Options, v.Source, got[i], v.want())
		}
	}
}

// The Go recipe is the fence's code, with its own imports, in a module of
// its own beside a main that feeds it the vectors.
func TestImagesGoRecipeMatchesVectors(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not on PATH")
	}
	vs := imageVectors(t)
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":    "module recipe\n\ngo 1.22\n",
		"recipe.go": "package main\n\n" + imagesFence(t, "go"),
		"main.go": `package main

import (
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	var vs []struct{ Key, Options, Source, Query string }
	raw, err := os.ReadFile(os.Args[1])
	if err == nil {
		err = json.Unmarshal(raw, &vs)
	}
	if err != nil {
		panic(err)
	}
	for _, v := range vs {
		u, err := signImageURL(v.Key, v.Options, v.Source, v.Query)
		if err != nil {
			panic(err)
		}
		fmt.Println(u)
	}
	if _, err := signImageURL("no-dot", "w=80", "/media/a.jpg", ""); err == nil {
		panic("a key with no dot was accepted")
	}
}
`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	vectors, err := filepath.Abs(imageVectorsPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gobin, "run", ".", vectors)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "GOPROXY=off")
	out, err := cmd.Output()
	if err != nil {
		var stderr []byte
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = ee.Stderr
		}
		t.Fatalf("go run: %v\n%s", err, stderr)
	}
	checkRecipe(t, out, vs)
}

// The JavaScript recipe is the fence's code, run by node as an ES module
// with a few lines after it that feed it the vectors.
func TestImagesJSRecipeMatchesVectors(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	vs := imageVectors(t)
	raw, err := json.Marshal(vs)
	if err != nil {
		t.Fatal(err)
	}
	script := imagesFence(t, "js") + `
const vectors = ` + string(raw) + `;
for (const v of vectors) {
  console.log(signImageURL(v.Key, v.Options, v.Source, v.Query));
}
let refused = false;
try { signImageURL("no-dot", "w=80", "/media/a.jpg", ""); } catch { refused = true; }
if (!refused) throw new Error("a key with no dot was accepted");
`
	path := filepath.Join(t.TempDir(), "recipe.mjs")
	if err := os.WriteFile(path, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, path).Output()
	if err != nil {
		var stderr []byte
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = ee.Stderr
		}
		t.Fatalf("node: %v\n%s", err, stderr)
	}
	checkRecipe(t, out, vs)
}
