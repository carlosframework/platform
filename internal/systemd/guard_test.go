package systemd

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// unboundedSystemctlAllowlist names root-graph files that may still run
// systemctl or journalctl some other way, and why. Empty: every call goes
// through this package. A file added here must say what bounds its call.
var unboundedSystemctlAllowlist = map[string]string{}

// remoteScripts names the root-graph files that build a systemctl command
// line for ANOTHER box's shell, and the text that shows it. Neither rule
// below matches them, because no local exec runs the string; the entry
// keeps the exception named and narrow: the test checks the file still
// holds that text and still has no hit.
var remoteScripts = map[string]string{
	// The edge-stop step of a group roll, sent to the member box over SSM
	// (NonInteractiveCommands) and bounded there by /usr/bin/timeout.
	"internal/grouproll/box.go": "/usr/bin/systemctl stop carlos-edge.service; ",
}

// TestSystemctlCallsAreBounded: no non-test Go file of a module package the
// root binary links (linux, amd64 and arm64), outside this package, runs
// systemctl or journalctl other than through Command. Two rules, over the
// file's string constants with simple constant folding (literals, "+"
// concatenation, const and string variables of the same package or
// function, and fmt.Sprintf's format):
//
//   - a program name: a string that is exactly "systemctl" or "journalctl"
//     or a path ending in /systemctl or /journalctl, wherever it appears
//     (exec.Command's name, a seam's first argument, a constant,
//     "system"+"ctl");
//   - a local shell: a call anywhere in the file (a function, a method, a
//     function literal, a package var initializer, init) whose arguments
//     name a shell (sh, bash, dash, by name or path) followed by an
//     argument that holds systemctl or journalctl as a word ("sh", "-c",
//     "systemctl restart x"; the same string in a variable;
//     fmt.Sprintf("systemctl %s", u)).
//
// A sentence that only mentions a program ("run systemctl restart
// carlos-edge" in a message) is neither and passes. What the folding
// cannot see (a string built by another function, a constant from another
// package handed to a shell) is outside the guard; review holds it.
func TestSystemctlCallsAreBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("lists the root binary's packages with go list")
	}
	root := moduleRoot(t)
	files := rootBinaryFiles(t, root)
	if len(files) < 100 {
		t.Fatalf("listed only %d root-binary files; the scan would prove nothing", len(files))
	}
	byDir := map[string][]string{}
	for _, rel := range files {
		byDir[filepath.Dir(rel)] = append(byDir[filepath.Dir(rel)], rel)
	}
	var bad []string
	seen := map[string]bool{}
	scanned := map[string]bool{}
	for dir, rels := range byDir {
		if dir == "internal/systemd" {
			continue
		}
		paths := make([]string, len(rels))
		for i, rel := range rels {
			paths[i] = filepath.Join(root, rel)
		}
		for i, hits := range unboundedRuns(t, paths) {
			rel := rels[i]
			scanned[rel] = true
			if _, ok := unboundedSystemctlAllowlist[rel]; ok {
				seen[rel] = len(hits) > 0
				continue
			}
			for _, h := range hits {
				bad = append(bad, rel+":"+h)
			}
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("%s: run it through internal/systemd.Command, which bounds it", b)
	}
	for rel := range unboundedSystemctlAllowlist {
		if !seen[rel] {
			t.Errorf("%s is allowlisted but runs neither program (or left the root binary): drop it from the allowlist", rel)
		}
	}
	for rel, text := range remoteScripts {
		body, err := os.ReadFile(filepath.Join(root, rel))
		if !scanned[rel] || err != nil || !strings.Contains(string(body), strconv.Quote(text)) {
			t.Errorf("%s: its remote systemctl script %q is gone or left the root binary: drop it from remoteScripts", rel, text)
		}
	}
}

// The scan catches each shape a local run has taken or could take, and
// lets messages and a remote script through.
func TestUnboundedRunsScan(t *testing.T) {
	src := `package x
import (
	"context"
	"fmt"
	"log"
	"os/exec"
)
const bin = "/usr/bin/systemctl"
const prog = "system" + "ctl"
const restartEdge = "systemctl restart carlos-edge.service"
var pkgScript = "journalctl -u carlos-edge.service"
var run func(context.Context, ...string) (string, error)
var query = func() error { return exec.Command("sh", "-c", "systemctl show carlos-edge.service").Run() } // 13 local shell in a package-level func literal
var edgeRestart = "systemctl restart carlos-edge.service"
var bounce = func() error { return exec.Command("bash", "-c", edgeRestart).Run() } // 14 local shell, package-level literal through a var
var atInit = exec.Command("dash", "-c", "journalctl -u carlos-edge.service") // 15 local shell in a package var initializer
func init() { exec.Command("sh", "-c", "systemctl daemon-reload") } // 16 local shell in init
func f(ctx context.Context, unit string) {
	exec.Command("systemctl", "show")                         // 1 program name
	exec.CommandContext(ctx, "journalctl", "-u", "x")         // 2 program name
	exec.Command(bin)                                         // 3 at the const (line 8)
	run(ctx, "journalctl", "--no-pager")                      // 4 program name
	exec.Command("/bin/journalctl")                           // 5 program name
	exec.Command(prog)                                        // 6 at the folded const (line 9)
	exec.Command("sh", "-c", "systemctl restart carlos-edge") // 7 local shell
	script := "systemctl stop " + unit
	exec.Command("/bin/bash", "-c", script)                   // 8 local shell via a variable
	exec.Command("sh", "-c", restartEdge)                     // 9 local shell via a const
	exec.Command("dash", "-c", fmt.Sprintf("systemctl %s", unit)) // 10 local shell via Sprintf
	run(ctx, "unshare", "-m", "sh", "-c", pkgScript)          // 11 local shell via a package var
	exec.Command("sh", "-c", "echo "+"systemctl")             // 12 local shell, folded

	_ = "run systemctl restart carlos-edge"
	_ = fmt.Errorf("systemctl show %s: failed", unit)
	log.Printf("systemctl %s: %v", unit, nil)
	exec.Command("sh", "-c", "echo hello")
	exec.Command("nft", "list", "ruleset")
	remote := "/usr/bin/systemctl stop carlos-edge.service; "
	send(remote)
	_ = "systemd-journald"
}
func send(string) {}
`
	path := filepath.Join(t.TempDir(), "x.go")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	got := unboundedRuns(t, []string{path})[0]
	if len(got) != 16 {
		t.Fatalf("caught %d, want 16:\n%s", len(got), strings.Join(got, "\n"))
	}
}

var (
	shells   = map[string]bool{"sh": true, "bash": true, "dash": true}
	progWord = regexp.MustCompile(`(^|[^A-Za-z0-9_.@-])(systemctl|journalctl)($|[^A-Za-z0-9_.@-])`)
)

func programName(v string) bool {
	for _, p := range []string{"systemctl", "journalctl"} {
		if v == p || strings.HasSuffix(v, "/"+p) {
			return true
		}
	}
	return false
}

func shellName(v string) bool {
	return shells[v] || shells[v[strings.LastIndex(v, "/")+1:]] && strings.HasPrefix(v, "/")
}

// unboundedRuns scans one package's files together (so package constants
// and variables resolve across them) and reports, per file, each hit as
// line: what.
func unboundedRuns(t *testing.T, paths []string) [][]string {
	t.Helper()
	fset := token.NewFileSet()
	files := make([]*ast.File, len(paths))
	pkgVals := map[string][]ast.Expr{} // package const and var initializers by name
	for i, path := range paths {
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		files[i] = f
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && (g.Tok == token.CONST || g.Tok == token.VAR) {
				for _, spec := range g.Specs {
					vs := spec.(*ast.ValueSpec)
					for j, n := range vs.Names {
						if j < len(vs.Values) {
							pkgVals[n.Name] = append(pkgVals[n.Name], vs.Values[j])
						}
					}
				}
			}
		}
	}
	out := make([][]string, len(files))
	for i, f := range files {
		imports := map[*ast.BasicLit]bool{}
		for _, imp := range f.Imports {
			imports[imp.Path] = true
		}
		var hits []string
		hit := func(n ast.Node, what string) {
			hits = append(hits, fmt.Sprintf("%d: %s", fset.Position(n.Pos()).Line, what))
		}
		// Program names: every literal, and every "+" whose operands fold
		// to constants (its own operands are then not checked again).
		folded := map[ast.Node]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BinaryExpr:
				if folded[n] || n.Op != token.ADD {
					return true
				}
				if v, ok := constString(n, pkgVals, 0); ok {
					markFolded(n, folded)
					if programName(v) {
						hit(n, strconv.Quote(v))
					}
					return false
				}
			case *ast.BasicLit:
				if v, err := strconv.Unquote(n.Value); n.Kind == token.STRING && !imports[n] && err == nil && programName(v) {
					hit(n, strconv.Quote(v))
				}
			}
			return true
		})
		// Local shells, in one traversal of the whole file: every call,
		// wherever it is (a function, a method, a function literal, a
		// package var initializer, init), with every string binding the
		// file and its package make (const, var, := and =), joined without
		// regard to scope. A name bound in two places resolves to both, so
		// the union can only find more.
		vals := map[string][]ast.Expr{}
		for k, v := range pkgVals {
			vals[k] = v
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if len(n.Lhs) == len(n.Rhs) {
					for j, l := range n.Lhs {
						if id, ok := l.(*ast.Ident); ok {
							vals[id.Name] = append(vals[id.Name], n.Rhs[j])
						}
					}
				}
			case *ast.ValueSpec:
				// Package-level specs are in pkgVals already.
				for j, id := range n.Names {
					if j < len(n.Values) && !slices.Contains(pkgVals[id.Name], n.Values[j]) {
						vals[id.Name] = append(vals[id.Name], n.Values[j])
					}
				}
			}
			return true
		})
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			shell := false
			for _, a := range call.Args {
				for _, v := range texts(a, vals, 0) {
					if shell && progWord.MatchString(v) {
						hit(a, "a local shell runs "+strconv.Quote(v))
						return true
					}
					if shellName(v) {
						shell = true
					}
				}
			}
			return true
		})
		out[i] = hits
	}
	return out
}

func markFolded(n ast.Node, folded map[ast.Node]bool) {
	ast.Inspect(n, func(m ast.Node) bool {
		if m != nil {
			folded[m] = true
		}
		return true
	})
}

// constString folds e to one constant string: a literal, a parenthesis, a
// "+" of constants, or a name whose only package-level value is one.
func constString(e ast.Expr, pkg map[string][]ast.Expr, depth int) (string, bool) {
	if depth > 8 {
		return "", false
	}
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(e.Value)
		return v, err == nil
	case *ast.ParenExpr:
		return constString(e.X, pkg, depth+1)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		a, ok := constString(e.X, pkg, depth+1)
		if !ok {
			return "", false
		}
		b, ok := constString(e.Y, pkg, depth+1)
		return a + b, ok
	case *ast.Ident:
		if vs := pkg[e.Name]; len(vs) == 1 {
			return constString(vs[0], pkg, depth+1)
		}
	}
	return "", false
}

// texts is every string e may hold, as far as folding sees: the constant
// parts of a "+" (each operand's texts, and their joins), every value a
// name was given in the function or the package, and fmt.Sprintf's format.
func texts(e ast.Expr, vals map[string][]ast.Expr, depth int) []string {
	if depth > 8 {
		return nil
	}
	switch e := e.(type) {
	case *ast.BasicLit:
		if v, err := strconv.Unquote(e.Value); e.Kind == token.STRING && err == nil {
			return []string{v}
		}
	case *ast.ParenExpr:
		return texts(e.X, vals, depth+1)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			l, r := texts(e.X, vals, depth+1), texts(e.Y, vals, depth+1)
			out := append(append([]string{}, l...), r...)
			for _, a := range l {
				for _, b := range r {
					out = append(out, a+b)
				}
			}
			return out
		}
	case *ast.Ident:
		var out []string
		for _, v := range vals[e.Name] {
			out = append(out, texts(v, vals, depth+1)...)
		}
		return out
	case *ast.CallExpr:
		if s, ok := e.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Sprintf" && len(e.Args) > 0 {
			if id, ok := s.X.(*ast.Ident); ok && id.Name == "fmt" {
				return texts(e.Args[0], vals, depth+1)
			}
		}
	}
	return nil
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
// module package the root binary links on linux/amd64 or linux/arm64 (as
// internal/rootaws's guard lists them).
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
