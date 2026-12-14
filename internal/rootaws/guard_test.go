package rootaws

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// allowedConstruction is one construction in the root binary's graph that
// the rules below catch and that may stay: n hits of what, inside fn
// (a function, "T.Method", or "var name"), in file.
type allowedConstruction struct {
	file, fn, what string
	n              int
	reason         string
}

// boundedClientAllowlist names each construction that builds an AWS config
// or client some other way, and why it may. Anything else in the root
// binary's graph must get its config from this package's loaders or set
// BoundedHTTPClient. An entry that matches nothing, or a different number of
// hits, fails the test.
var boundedClientAllowlist = []allowedConstruction{
	// Its own 2 s connect, header and body-read bounds that no defaults
	// mode can replace (timedClient, boundBody), one attempt per call.
	{"internal/grouprollaws/config.go", "New", "config.LoadDefaultConfig", 1, "own bounds: 2 s connect, header and body read"},
	{"internal/grouprollaws/config.go", "New", "config.WithHTTPClient", 1, "own bounds: 2 s connect, header and body read"},
	// The same adapter's config: timedClient when none was given, then
	// frozen so no defaults mode rewrites it, with boundBodyOption on
	// every client.
	{"internal/grouprollaws/group.go", "newAdapter", "aws.Config.HTTPClient set", 2, "own bounds: 2 s connect, header and body read"},
	// A wrap around the S3 client's own HTTP client, which S3ClientFor
	// bounded; only the console passes one (console.TimeS3HTTP).
	{"internal/objstore/aws.go", "NewAWSProvisionerTimed", "s3.Options.HTTPClient set", 1, "wraps the bounded client; console-only"},
	// The same for the IAM client, loaded through rootaws just above it;
	// only the console passes one (console.TimeIAMHTTP, #1653).
	{"internal/objstore/aws.go", "NewAWSProvisionerTimed", "iam.Options.HTTPClient set", 1, "wraps the bounded client; console-only"},
	// NewStagingMirrorAt: the test constructor against a local S3
	// (leasetest); production uses NewStagingMirror over rootaws.
	{"internal/lease/staging.go", "NewStagingMirrorAt", "s3.Options literal without rootaws.BoundedHTTPClient()", 1, "test-only constructor NewStagingMirrorAt"},
	// The instance's own metadata address and nothing else, over a client
	// that takes no proxy from the environment, as BoundedHTTPClient would.
	// 5 s bounds each whole exchange, body read included (noProxy).
	{"internal/ops/plainprobe.go", "boxRole", "imds.Options literal sets HTTPClient", 1, "own bound: 5 s for the whole exchange"},
	// litestream's own S3 client, vendored unchanged from v0.5.14 for the
	// #1443 backports. The root binary linked these same lines from the
	// module cache before; its transport has its own bounds (30 s dial,
	// 10 s TLS handshake, 24 h overall). Bounding it is separate work.
	{"third_party/litestream/s3/replica_client.go", "ReplicaClient.Init", "config.WithHTTPClient", 1, "upstream litestream S3 client, vendored unchanged"},
	{"third_party/litestream/s3/replica_client.go", "ReplicaClient.Init", "config.LoadDefaultConfig", 1, "upstream litestream S3 client, vendored unchanged"},
	{"third_party/litestream/s3/replica_client.go", "ReplicaClient.findBucketRegion", "config.LoadDefaultConfig", 1, "upstream litestream S3 client, vendored unchanged"},
}

// The rules, over every non-test Go file of every module package the root
// binary links (linux, amd64 and arm64), outside this package, read with
// type information so an import alias, a dot import or a method value
// cannot hide a construction:
//   - no use of the SDK config package's LoadDefaultConfig or
//     WithHTTPClient, called or taken as a value;
//   - no aws.Config composite literal with fields unless it sets
//     HTTPClient to rootaws.BoundedHTTPClient(), and no zero aws.Config
//     to fill in field by field: no empty literal (except as a value
//     returned, which is a zero value beside an error), no `var c
//     aws.Config` without a value, no new(aws.Config);
//   - no service Options composite literal (github.com/aws/aws-sdk-go-v2/
//     service/...) unless it sets HTTPClient to rootaws.BoundedHTTPClient(),
//     and no zero service Options the same ways as aws.Config;
//   - no assignment to, and no literal setting, the HTTPClient field of any
//     SDK struct (aws.Config, a service's Options in an option callback,
//     config.LoadOptions, ...) other than to rootaws.BoundedHTTPClient().
//
// Clients built FROM a loaded config or from another client's Options()
// carry its HTTP client, so they need no rule. A config or Options held as
// a struct field and left zero is not caught. Outside the scan, because the
// root binary does not link them: cmd/moveprobe (a diagnostic tool),
// internal/mail/sessend.go (the console's SES sender), the console's own
// packages, and test files.
func TestAWSClientsAreBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("type-checks the root binary's packages")
	}
	root := moduleRoot(t)
	byArch, files := rootBinaryFiles(t, root)
	if len(files) < 100 {
		t.Fatalf("listed only %d root-binary files; the scan would prove nothing", len(files))
	}
	hits := scanRootBinary(t, root, byArch, files)

	type key struct{ file, fn, what string }
	got := map[key][]string{}
	for rel, hs := range hits {
		for _, h := range hs {
			k := key{rel, h.fn, h.what}
			got[k] = append(got[k], fmt.Sprintf("%s:%d: %s: %s", rel, h.line, h.fn, h.what))
		}
	}
	allowed := map[key]allowedConstruction{}
	for _, a := range boundedClientAllowlist {
		allowed[key{a.file, a.fn, a.what}] = a
	}
	var bad []string
	for k, where := range got {
		if a, ok := allowed[k]; ok && a.n == len(where) {
			continue
		}
		bad = append(bad, where...)
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("%s: an AWS client without rootaws's bounded transport (load the config with rootaws, or set HTTPClient: rootaws.BoundedHTTPClient())", b)
	}
	for k, a := range allowed {
		if n := len(got[k]); n != a.n {
			t.Errorf("allowlisted %s: %s: %s %d time(s), found %d: correct or drop the entry", a.file, a.fn, a.what, a.n, n)
		}
	}
}

// Each fixture file holds constructions the scan must catch, each named
// with its function, and ones it must let through.
var awsGuardFixtures = map[string]struct {
	src  string
	want []string
}{
	"sdkloader.go": {`
func Load(ctx context.Context) {
	cfgpkg.LoadDefaultConfig(ctx)
	cfgpkg.WithHTTPClient(nil)
	load := cfgpkg.LoadDefaultConfig
	_ = load
}
`, []string{"Load: config.LoadDefaultConfig", "Load: config.LoadDefaultConfig", "Load: config.WithHTTPClient"}},
	"literals.go": {`
func Literals() (aws.Config, error) {
	_ = aws.Config{Region: "r"}
	_ = s3.Options{Region: "r"}
	_ = s3.Options{HTTPClient: nil}
	_ = s3.Options{HTTPClient: rootaws.BoundedHTTPClient()}
	_ = &s3.Options{HTTPClient: rootaws.BoundedHTTPClient()}
	_ = cfgpkg.LoadOptions{HTTPClient: &http.Client{}}
	_ = aws.Config{Region: "r", HTTPClient: rootaws.BoundedHTTPClient()}
	return aws.Config{}, nil
}
`, []string{"Literals: aws.Config literal", "Literals: config.LoadOptions literal sets HTTPClient",
		"Literals: s3.Options literal without rootaws.BoundedHTTPClient()", "Literals: s3.Options literal without rootaws.BoundedHTTPClient()"}},
	// #1143: a loaded config whose client is then replaced.
	"assigned.go": {`
func Assigned(ctx context.Context) *s3.Client {
	cfg, _ := rootaws.LoadDefaultConfig(ctx)
	cfg.Region = "r"
	cfg.HTTPClient = &http.Client{}
	return s3.NewFromConfig(cfg)
}

func AssignedBounded(ctx context.Context) *s3.Client {
	cfg, _ := rootaws.LoadDefaultConfig(ctx)
	cfg.HTTPClient = rootaws.BoundedHTTPClient()
	return s3.NewFromConfig(cfg)
}
`, []string{"Assigned: aws.Config.HTTPClient set"}},
	// #1143: a zero config filled in field by field, three ways.
	"zero.go": {`
func ZeroVar() *s3.Client {
	var cfg aws.Config
	cfg.Region = "r"
	cfg.Credentials = credentials.NewStaticCredentialsProvider("A", "S", "")
	return s3.NewFromConfig(cfg)
}

func ZeroLiteral() *s3.Client {
	cfg := aws.Config{}
	cfg.Region = "r"
	return s3.NewFromConfig(cfg)
}

func ZeroNew() *s3.Client {
	cfg := new(aws.Config)
	cfg.Region = "r"
	return s3.NewFromConfig(*cfg)
}

func ZeroOptions() *s3.Client {
	var o s3.Options
	o.Region = "r"
	return s3.New(o)
}

func NotZero(ctx context.Context) *s3.Client {
	var p *aws.Config
	_ = p
	cfg, _ := rootaws.LoadDefaultConfig(ctx)
	cfg.Region = "r"
	return s3.NewFromConfig(cfg)
}
`, []string{"ZeroLiteral: zero aws.Config", "ZeroNew: zero aws.Config", "ZeroOptions: zero s3.Options", "ZeroVar: zero aws.Config"}},
	// #1143: option callbacks that swap the client.
	"callbacks.go": {`
func Callback(ctx context.Context) *s3.Client {
	cfg, _ := rootaws.LoadDefaultConfig(ctx, func(o *cfgpkg.LoadOptions) error {
		o.HTTPClient = &http.Client{}
		return nil
	})
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.HTTPClient = &http.Client{}
	})
}

func CallbackBounded(ctx context.Context) *s3.Client {
	cfg, _ := rootaws.LoadDefaultConfig(ctx)
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.HTTPClient = rootaws.BoundedHTTPClient()
		o.UsePathStyle = true
	})
}
`, []string{"Callback: config.LoadOptions.HTTPClient set", "Callback: s3.Options.HTTPClient set"}},
	"pkgvar.go": {`
var zeroAtPackageLevel aws.Config
`, []string{"var zeroAtPackageLevel: zero aws.Config"}},
}

// The scan catches each form and lets the bounded ones through. The
// fixtures are a package that exists only in an overlay.
func TestUnboundedAWSClientsScan(t *testing.T) {
	root := moduleRoot(t)
	dir := filepath.Join(root, "internal", "rootaws", "zzawsguardfixture")
	overlay := map[string][]byte{}
	for name, f := range awsGuardFixtures {
		overlay[filepath.Join(dir, name)] = []byte(fixtureFile(f.src))
	}
	pkgs := loadTyped(t, root, "amd64", overlay, "./internal/rootaws/zzawsguardfixture")
	got := map[string][]string{}
	for _, pkg := range pkgs {
		for _, f := range pkg.Syntax {
			name := filepath.Base(pkg.Fset.File(f.Pos()).Name())
			for _, h := range unboundedAWSClients(pkg.Fset, pkg.TypesInfo, f) {
				got[name] = append(got[name], h.fn+": "+h.what)
			}
		}
	}
	for name, f := range awsGuardFixtures {
		want := append([]string(nil), f.want...)
		sort.Strings(want)
		sort.Strings(got[name])
		if fmt.Sprint(got[name]) != fmt.Sprint(want) {
			t.Errorf("%s: caught %q, want %q", name, got[name], want)
		}
	}
}

// fixtureFile is a fixture's source in the fixture package, with every
// import it might use kept in use.
func fixtureFile(src string) string {
	return `package zzawsguardfixture

import (
	"context"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	cfgpkg "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	s3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/rootaws"
)

var (
	_ context.Context
	_ http.Client
	_ = aws.String
	_ = cfgpkg.WithRegion
	_ = credentials.NewStaticCredentialsProvider
	_ = s3.New
	_ = rootaws.BoundedHTTPClient
)
` + src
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

var rootBinaryArchs = []string{"amd64", "arm64"}

// rootBinaryFiles lists the module packages the root binary links on
// linux/amd64 and linux/arm64, with their non-test Go files relative to
// root (byArch: arch -> import path -> files), and every such file of
// either architecture (files).
func rootBinaryFiles(t *testing.T, root string) (byArch map[string]map[string][]string, files []string) {
	t.Helper()
	byArch = map[string]map[string][]string{}
	set := map[string]bool{}
	for _, arch := range rootBinaryArchs {
		cmd := exec.Command("go", "list", "-deps", "-f", `{{if not .Standard}}{{.ImportPath}}|{{.Dir}}|{{join .GoFiles ","}}{{end}}`, ".")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list (linux/%s): %v: %s", arch, err, stderr.String())
		}
		pkgs := map[string][]string{}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			parts := strings.SplitN(line, "|", 3)
			if len(parts) != 3 {
				continue
			}
			path, dir, names := parts[0], parts[1], parts[2]
			rel, err := filepath.Rel(root, dir)
			if dir == "" || err != nil || strings.HasPrefix(rel, "..") {
				continue // the standard library and other modules
			}
			for _, n := range strings.Split(names, ",") {
				if n != "" {
					f := filepath.ToSlash(filepath.Join(rel, n))
					pkgs[path] = append(pkgs[path], f)
					set[f] = true
				}
			}
		}
		byArch[arch] = pkgs
	}
	for f := range set {
		files = append(files, f)
	}
	sort.Strings(files)
	return byArch, files
}

// scanRootBinary type-checks every root-binary file outside this package
// once, under amd64 and then, for any file only arm64 compiles, under
// arm64, and returns the scan's hits by file.
func scanRootBinary(t *testing.T, root string, byArch map[string]map[string][]string, files []string) map[string][]awsHit {
	t.Helper()
	want := map[string]bool{}
	for _, f := range files {
		if !strings.HasPrefix(f, "internal/rootaws/") {
			want[f] = true
		}
	}
	hits := map[string][]awsHit{}
	done := map[string]bool{}
	for _, arch := range rootBinaryArchs {
		var paths []string
		for path, fs := range byArch[arch] {
			for _, f := range fs {
				if want[f] && !done[f] {
					paths = append(paths, path)
					break
				}
			}
		}
		if len(paths) == 0 {
			continue
		}
		sort.Strings(paths)
		for _, pkg := range loadTyped(t, root, arch, nil, paths...) {
			for _, f := range pkg.Syntax {
				rel, err := filepath.Rel(root, pkg.Fset.File(f.Pos()).Name())
				if err != nil {
					t.Fatal(err)
				}
				rel = filepath.ToSlash(rel)
				if !want[rel] || done[rel] {
					continue
				}
				done[rel] = true
				if hs := unboundedAWSClients(pkg.Fset, pkg.TypesInfo, f); len(hs) > 0 {
					hits[rel] = hs
				}
			}
		}
	}
	for f := range want {
		if !done[f] {
			t.Errorf("%s: in the root binary but never type-checked", f)
		}
	}
	return hits
}

// loadTyped loads patterns with syntax and type information for
// linux/arch, and fails the test on any load or type error.
func loadTyped(t *testing.T, root, arch string, overlay map[string][]byte, patterns ...string) []*packages.Package {
	t.Helper()
	cfg := &packages.Config{Dir: root, Overlay: overlay,
		Env:  append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0"),
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		t.Fatalf("load (linux/%s): %v", arch, err)
	}
	var errs []string
	for _, p := range pkgs {
		for _, e := range p.Errors {
			errs = append(errs, e.Error())
		}
	}
	if len(errs) > 0 || len(pkgs) == 0 {
		t.Fatalf("load (linux/%s) of %d package(s): %s", arch, len(pkgs), strings.Join(errs, "; "))
	}
	return pkgs
}

const (
	sdkPath     = "github.com/aws/aws-sdk-go-v2/"
	rootawsPath = "github.com/carlosframework/platform/internal/rootaws"
)

// awsHit is one construction the rules forbid: its line, the function (or
// package-level var) holding it, and what it is.
type awsHit struct {
	line     int
	fn, what string
}

// unboundedAWSClients reports each construction in f the rules forbid.
func unboundedAWSClients(fset *token.FileSet, info *types.Info, f *ast.File) []awsHit {
	var hits []awsHit
	var stack []ast.Node
	hit := func(n ast.Node, what string) {
		hits = append(hits, awsHit{line: fset.Position(n.Pos()).Line, fn: enclosing(stack), what: what})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		var parent ast.Node
		if len(stack) > 0 {
			parent = stack[len(stack)-1]
		}
		stack = append(stack, n)
		switch n := n.(type) {
		case *ast.Ident:
			// A call or a func value (load := config.LoadDefaultConfig).
			if fn, ok := info.Uses[n].(*types.Func); ok && fn.Pkg() != nil && fn.Pkg().Path() == sdkPath+"config" &&
				(fn.Name() == "LoadDefaultConfig" || fn.Name() == "WithHTTPClient") {
				hit(n, "config."+fn.Name())
			}
		case *ast.CompositeLit:
			named := namedStruct(info.TypeOf(n))
			switch {
			case named == nil:
			case isAWSConfig(named):
				if len(n.Elts) > 0 {
					if !setsBoundedClient(info, n) {
						hit(n, "aws.Config literal")
					}
				} else if _, ok := parent.(*ast.ReturnStmt); !ok {
					// An empty aws.Config{} returned is a zero value beside
					// an error; anywhere else it is a config to fill in.
					hit(n, "zero aws.Config")
				}
			case isServiceOptions(named):
				if !setsBoundedClient(info, n) {
					hit(n, typeName(named)+" literal without rootaws.BoundedHTTPClient()")
				}
			case isSDK(named):
				for _, e := range n.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok && keyName(kv) == "HTTPClient" && !isBoundedCall(info, kv.Value) {
						hit(n, typeName(named)+" literal sets HTTPClient")
					}
				}
			}
		case *ast.ValueSpec:
			if n.Type != nil && len(n.Values) == 0 {
				// A nil pointer is not a config; a value is a zero one.
				if _, ptr := info.TypeOf(n.Type).(*types.Pointer); ptr {
					break
				}
				if named := namedStruct(info.TypeOf(n.Type)); named != nil && isConfigType(named) {
					hit(n, "zero "+typeName(named))
				}
			}
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok && len(n.Args) == 1 {
				if _, builtin := info.Uses[id].(*types.Builtin); builtin && id.Name == "new" {
					if named := namedStruct(info.TypeOf(n.Args[0])); named != nil && isConfigType(named) {
						hit(n, "zero "+typeName(named))
					}
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				s := info.Selections[sel]
				if s == nil || s.Kind() != types.FieldVal || s.Obj().Name() != "HTTPClient" || s.Obj().Pkg() == nil ||
					!strings.HasPrefix(s.Obj().Pkg().Path(), sdkPath) {
					continue
				}
				if len(n.Rhs) == len(n.Lhs) && isBoundedCall(info, n.Rhs[i]) {
					continue
				}
				recv := "?"
				if named := namedStruct(s.Recv()); named != nil {
					recv = typeName(named)
				}
				hit(sel, recv+".HTTPClient set")
			}
		}
		return true
	})
	return hits
}

// enclosing names the function declaration (or package-level var) on the
// stack: "F", "T.M", or "var v".
func enclosing(stack []ast.Node) string {
	for _, n := range stack {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if n.Recv != nil && len(n.Recv.List) == 1 {
				r := n.Recv.List[0].Type
				if s, ok := r.(*ast.StarExpr); ok {
					r = s.X
				}
				if ix, ok := r.(*ast.IndexExpr); ok {
					r = ix.X
				}
				if id, ok := r.(*ast.Ident); ok {
					return id.Name + "." + n.Name.Name
				}
			}
			return n.Name.Name
		case *ast.ValueSpec:
			if len(n.Names) > 0 {
				return "var " + n.Names[0].Name
			}
		}
	}
	return "package"
}

// namedStruct is t (or what it points to) as a named struct type, or nil.
func namedStruct(t types.Type) *types.Named {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return nil
	}
	if _, ok := n.Underlying().(*types.Struct); !ok {
		return nil
	}
	return n
}

func isSDK(n *types.Named) bool {
	return n.Obj().Pkg() != nil && strings.HasPrefix(n.Obj().Pkg().Path(), sdkPath)
}

func isAWSConfig(n *types.Named) bool {
	return n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == sdkPath+"aws" && n.Obj().Name() == "Config"
}

func isServiceOptions(n *types.Named) bool {
	return n.Obj().Pkg() != nil && strings.HasPrefix(n.Obj().Pkg().Path(), sdkPath+"service/") && n.Obj().Name() == "Options"
}

// isConfigType is a struct an AWS client is built from: aws.Config or a
// service's Options.
func isConfigType(n *types.Named) bool { return isAWSConfig(n) || isServiceOptions(n) }

// typeName is "s3.Options", "aws.Config": the package's name and the type's.
func typeName(n *types.Named) string { return n.Obj().Pkg().Name() + "." + n.Obj().Name() }

func keyName(kv *ast.KeyValueExpr) string {
	if id, ok := kv.Key.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func setsBoundedClient(info *types.Info, lit *ast.CompositeLit) bool {
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok && keyName(kv) == "HTTPClient" {
			return isBoundedCall(info, kv.Value)
		}
	}
	return false
}

// isBoundedCall is a call of rootaws.BoundedHTTPClient().
func isBoundedCall(info *types.Info, e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	var id *ast.Ident
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		id = f.Sel
	case *ast.Ident:
		id = f
	default:
		return false
	}
	fn, ok := info.Uses[id].(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == rootawsPath && fn.Name() == "BoundedHTTPClient"
}
