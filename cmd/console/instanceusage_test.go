package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/carlosframework/platform/internal/console"
)

// CONSOLE_INSTANCE_USAGE reaches console.Config.InstanceUsage through
// applyInstanceUsageSwitch: exactly "true" turns it on, anything else
// leaves it off.
func TestApplyInstanceUsageSwitchSetsTheConfigField(t *testing.T) {
	for _, tc := range []struct {
		val  string
		want bool
	}{
		{"true", true}, {"", false}, {"1", false}, {"on", false}, {"TRUE", false}, {" true", false}, {"false", false},
	} {
		cfg := console.Config{InstanceUsage: !tc.want}
		applyInstanceUsageSwitch(&cfg, func(k string) string {
			if k != "CONSOLE_INSTANCE_USAGE" {
				t.Fatalf("read %q, want only CONSOLE_INSTANCE_USAGE", k)
			}
			return tc.val
		})
		if cfg.InstanceUsage != tc.want {
			t.Errorf("CONSOLE_INSTANCE_USAGE=%q: InstanceUsage = %v, want %v", tc.val, cfg.InstanceUsage, tc.want)
		}
	}
}

// serve() calls applyInstanceUsageSwitch(&X, os.Getenv) once, before
// console.NewServer(X, ...): the moves switch's wiring check.
func TestServeAppliesTheInstanceUsageSwitchFromTheEnvironment(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var serve *ast.FuncDecl
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "serve" {
			serve = fn
		}
	}
	if serve == nil {
		t.Fatal("no serve() in main.go")
	}
	var applies, news []*ast.CallExpr
	ast.Inspect(serve.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			if fun.Name == "applyInstanceUsageSwitch" {
				applies = append(applies, call)
			}
		case *ast.SelectorExpr:
			if isIdent(fun.X, "console") && fun.Sel.Name == "NewServer" {
				news = append(news, call)
			}
		}
		return true
	})
	if len(applies) != 1 || len(news) != 1 {
		t.Fatalf("serve() has %d applyInstanceUsageSwitch calls and %d console.NewServer calls, want one of each", len(applies), len(news))
	}
	apply, ns := applies[0], news[0]
	if len(apply.Args) != 2 || len(ns.Args) < 1 {
		t.Fatal("applyInstanceUsageSwitch wants (&cfg, os.Getenv) and console.NewServer wants (cfg, store)")
	}
	if sel, ok := apply.Args[1].(*ast.SelectorExpr); !ok || !isIdent(sel.X, "os") || sel.Sel.Name != "Getenv" {
		t.Fatal("applyInstanceUsageSwitch is not given os.Getenv")
	}
	addr, ok := apply.Args[0].(*ast.UnaryExpr)
	if !ok || addr.Op != token.AND {
		t.Fatal("applyInstanceUsageSwitch's first argument is not &X")
	}
	if x, ok := addr.X.(*ast.Ident); !ok || !isIdent(ns.Args[0], x.Name) {
		t.Fatal("console.NewServer is not handed the config applyInstanceUsageSwitch changed")
	}
	if apply.Pos() >= ns.Pos() {
		t.Fatal("applyInstanceUsageSwitch runs after console.NewServer")
	}
}
