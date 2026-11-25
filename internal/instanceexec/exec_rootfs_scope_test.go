package instanceexec

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// #1419: a rootfs start narrows netlink before anything of the tenant's
// runs, and a scope that cannot be installed refuses the start.
func TestRootfsStartScopesNetlinkFirst(t *testing.T) {
	var order []string
	err := rootfsStart(func() error { order = append(order, "scope"); return nil }, func() error { order = append(order, "launch"); return nil })
	if err != nil || len(order) != 2 || order[0] != "scope" || order[1] != "launch" {
		t.Fatalf("order %v, err %v", order, err)
	}

	launched := false
	err = rootfsStart(func() error { return errors.New("seccomp: EINVAL") }, func() error { launched = true; return nil })
	if launched {
		t.Error("the tenant launched without its netlink scope")
	}
	if !errors.Is(err, errRootfsLaunchRefused) {
		t.Errorf("err = %v, want a rootfs launch refusal", err)
	}
}

// The rootfs units pass --netlink-scope (#1419 review, Fable P2-1): this
// carlos takes it with --rootfs only.
func TestNetlinkScopeFlag(t *testing.T) {
	if c, err := parseExecArgs([]string{"--rootfs", "--netlink-scope", "run", "shop.example.com:1"}); err != nil || !c.rootfs {
		t.Errorf("--rootfs --netlink-scope: %+v, %v", c, err)
	}
	if _, err := parseExecArgs([]string{"--netlink-scope", "run", "shop.example.com:1"}); err == nil {
		t.Error("--netlink-scope was taken without --rootfs")
	}
}

// Fable P2-1/P2-2: every rootfs launch goes through rootfsStart with
// ScopeNetlinkRoute as its scope. execRootfsLaunch is called only inside
// a function literal passed to rootfsStart(ScopeNetlinkRoute, ...), so a
// refactor that launches a rootfs tenant without the scope fails here.
func TestEveryRootfsLaunchIsScoped(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		var stack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			// Every use of the name, not only direct calls: a value
			// (launch := execRootfsLaunch) would escape a call-only guard
			// (Fable R2 P3-b). The declaration's own name is not a use.
			id, ok := n.(*ast.Ident)
			if !ok || id.Name != "execRootfsLaunch" {
				return true
			}
			if fd, ok := stack[len(stack)-2].(*ast.FuncDecl); ok && fd.Name == id {
				return true
			}
			calls++
			call, isCall := stack[len(stack)-2].(*ast.CallExpr)
			if !isCall || call.Fun != ast.Expr(id) || !insideScopedStart(stack) {
				t.Errorf("%s uses execRootfsLaunch other than as a call inside rootfsStart(ScopeNetlinkRoute, func ...)", file)
			}
			return true
		})
	}
	if calls == 0 {
		t.Error("found no call of execRootfsLaunch; the guard is looking in the wrong place")
	}
}

// insideScopedStart reports whether the innermost function literal on
// stack is an argument of rootfsStart(ScopeNetlinkRoute, ...).
func insideScopedStart(stack []ast.Node) bool {
	for i := len(stack) - 1; i > 0; i-- {
		lit, ok := stack[i].(*ast.FuncLit)
		if !ok {
			continue
		}
		call, ok := stack[i-1].(*ast.CallExpr)
		if !ok {
			return false
		}
		fn, ok := call.Fun.(*ast.Ident)
		if !ok || fn.Name != "rootfsStart" || len(call.Args) != 2 || call.Args[1] != ast.Expr(lit) {
			return false
		}
		scope, ok := call.Args[0].(*ast.Ident)
		return ok && scope.Name == "ScopeNetlinkRoute"
	}
	return false
}
