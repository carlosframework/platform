package rootaws

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// boundedClientAllowlist names the root-graph files that build an AWS config
// or client some other way, and why each may. A file here is exempt from
// every rule below; anything else in the root binary's graph must get its
// config from this package's loaders or set BoundedHTTPClient.
var boundedClientAllowlist = map[string]string{
	// Its own 2 s connect, header and body-read bounds that no defaults
	// mode can replace (timedClient, boundBody), one attempt per call.
	"internal/grouprollaws/config.go": "own bounds: 2 s connect, header and body read",
	// A literal config for the root fence writer's assumed role; its only
	// caller (hostfencepass.go) wraps every pass in a 2 min deadline.
	"internal/hostfence/writer.go": "caller's 2 min pass deadline",
	// The non-group path loads with the SDK directly for non-root callers
	// (carlos host-env), a one-shot command; the group path uses rootaws.
	"internal/hostenv/awsssm.go": "one-shot command; group path is bounded",
	// NewStagingMirrorAt: the test constructor against a local S3
	// (leasetest); production uses NewStagingMirror over rootaws.
	"internal/lease/staging.go": "test-only constructor NewStagingMirrorAt",
}

// The rules, over every non-test Go file of every module package the root
// binary links (linux, amd64 and arm64), outside this package:
//   - no use of the SDK config package's LoadDefaultConfig or
//     WithHTTPClient, called or taken as a value;
//   - no aws.Config composite literal with fields (an empty one is a zero
//     value returned beside an error);
//   - no service Options composite literal (github.com/aws/aws-sdk-go-v2/
//     service/...) unless it sets HTTPClient to rootaws.BoundedHTTPClient().
//
// Clients built FROM a loaded config or from another client's Options()
// carry its HTTP client, so they need no rule. Outside the scan, because
// the root binary does not link them: cmd/moveprobe (a diagnostic tool),
// internal/mail/sessend.go (the console's SES sender), the console's own
// packages, and test files.
func TestAWSClientsAreBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("lists the root binary's packages with go list")
	}
	root := moduleRoot(t)
	files := rootBinaryFiles(t, root)
	if len(files) < 100 {
		t.Fatalf("listed only %d root-binary files; the scan would prove nothing", len(files))
	}
	var bad []string
	seen := map[string]bool{}
	for _, rel := range files {
		if strings.HasPrefix(rel, "internal/rootaws/") {
			continue
		}
		hits := unboundedAWSClients(t, filepath.Join(root, rel))
		if _, ok := boundedClientAllowlist[rel]; ok {
			seen[rel] = len(hits) > 0
			continue
		}
		for _, h := range hits {
			bad = append(bad, rel+":"+h)
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("%s: an AWS client without rootaws's bounded transport (load the config with rootaws, or set HTTPClient: rootaws.BoundedHTTPClient())", b)
	}
	for rel := range boundedClientAllowlist {
		if !seen[rel] {
			t.Errorf("%s is allowlisted but builds nothing the rules catch (or left the root binary): drop it from the allowlist", rel)
		}
	}
}

// The scan itself catches each shape, and lets the bounded ones through.
func TestUnboundedAWSClientsScan(t *testing.T) {
	src := `package x
import (
	"github.com/aws/aws-sdk-go-v2/aws"
	cfgpkg "github.com/aws/aws-sdk-go-v2/config"
	s3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/rootaws"
)
func f() {
	cfgpkg.LoadDefaultConfig(nil)
	cfgpkg.WithHTTPClient(nil)
	_ = aws.Config{Region: "r"}
	_ = aws.Config{}
	load := cfgpkg.LoadDefaultConfig
	_ = load
	_ = s3.Options{Region: "r"}
	_ = s3.Options{HTTPClient: nil}
	_ = s3.Options{HTTPClient: rootaws.BoundedHTTPClient()}
	_ = &s3.Options{HTTPClient: rootaws.BoundedHTTPClient()}
}
`
	path := filepath.Join(t.TempDir(), "x.go")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	got := unboundedAWSClients(t, path)
	if len(got) != 6 {
		t.Fatalf("caught %d, want 6: %v", len(got), got)
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test")
		}
		dir = parent
	}
}

// rootBinaryFiles is every non-test Go file, relative to root, of every
// module package the root binary links on linux/amd64 or linux/arm64.
func rootBinaryFiles(t *testing.T, root string) []string {
	t.Helper()
	set := map[string]bool{}
	for _, arch := range []string{"amd64", "arm64"} {
		cmd := exec.Command("go", "list", "-deps", "-f", `{{if not .Standard}}{{.Dir}}|{{join .GoFiles ","}}{{end}}`, ".")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list (linux/%s): %v: %s", arch, err, stderr.String())
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			dir, names, _ := strings.Cut(line, "|")
			rel, err := filepath.Rel(root, dir)
			if dir == "" || err != nil || strings.HasPrefix(rel, "..") {
				continue // the standard library and other modules
			}
			for _, n := range strings.Split(names, ",") {
				if n != "" {
					set[filepath.ToSlash(filepath.Join(rel, n))] = true
				}
			}
		}
	}
	files := make([]string, 0, len(set))
	for f := range set {
		files = append(files, f)
	}
	sort.Strings(files)
	return files
}

// unboundedAWSClients reports, as line:what, each construction in the file
// the rules forbid.
func unboundedAWSClients(t *testing.T, path string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	names := map[string]string{} // local import name -> path
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		name := p[strings.LastIndex(p, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		names[name] = p
	}
	pkgOf := func(e ast.Expr) (pkg, sel string) {
		s, ok := e.(*ast.SelectorExpr)
		if !ok {
			return "", ""
		}
		id, ok := s.X.(*ast.Ident)
		if !ok {
			return "", ""
		}
		return names[id.Name], s.Sel.Name
	}
	const sdk = "github.com/aws/aws-sdk-go-v2/"
	var hits []string
	hit := func(n ast.Node, what string) {
		hits = append(hits, fmt.Sprintf("%d: %s", fset.Position(n.Pos()).Line, what))
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			// A call or a func value (load := config.LoadDefaultConfig).
			if pkg, sel := pkgOf(n); pkg == sdk+"config" && (sel == "LoadDefaultConfig" || sel == "WithHTTPClient") {
				hit(n, "config."+sel)
			}
		case *ast.CompositeLit:
			pkg, sel := pkgOf(n.Type)
			switch {
			case pkg == sdk+"aws" && sel == "Config" && len(n.Elts) > 0:
				// An empty aws.Config{} is a zero value returned beside an
				// error; it configures nothing.
				hit(n, "aws.Config literal")
			case strings.HasPrefix(pkg, sdk+"service/") && sel == "Options" && !setsBoundedClient(n, names):
				hit(n, pkg[len(sdk):]+".Options literal without rootaws.BoundedHTTPClient()")
			}
		}
		return true
	})
	return hits
}

func setsBoundedClient(lit *ast.CompositeLit, names map[string]string) bool {
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if k, ok := kv.Key.(*ast.Ident); !ok || k.Name != "HTTPClient" {
			continue
		}
		call, ok := kv.Value.(*ast.CallExpr)
		if !ok || len(call.Args) != 0 {
			return false
		}
		s, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		id, ok := s.X.(*ast.Ident)
		return ok && names[id.Name] == "github.com/carlosframework/platform/internal/rootaws" && s.Sel.Name == "BoundedHTTPClient"
	}
	return false
}
