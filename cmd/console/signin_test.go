package main

import (
	"context"
	"database/sql"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/carlosframework/platform/internal/console"
)

// TestSigninStartSignin: serve calls startSignin(st, srv, startClaimWorker)
// once, before the listener opens, and startSignin makes the sign-in keys
// (InitSigninSecret) before it starts either sign-in worker.
func TestSigninStartSignin(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	body := func(name string) *ast.BlockStmt {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == name && fd.Recv == nil {
				return fd.Body
			}
		}
		t.Fatalf("main.go has no func %s", name)
		return nil
	}
	callName := func(c *ast.CallExpr) string {
		switch fn := c.Fun.(type) {
		case *ast.Ident:
			return fn.Name
		case *ast.SelectorExpr:
			if x, ok := fn.X.(*ast.Ident); ok {
				return x.Name + "." + fn.Sel.Name
			}
		}
		return ""
	}
	var calls int
	var signinAt, listenAt token.Pos
	ast.Inspect(body("serve"), func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch callName(c) {
		case "startSignin":
			calls++
			signinAt = c.Pos()
			var args []string
			for _, a := range c.Args {
				if id, ok := a.(*ast.Ident); ok {
					args = append(args, id.Name)
				}
			}
			if !slices.Equal(args, []string{"st", "srv", "startClaimWorker"}) {
				t.Errorf("serve calls startSignin(%v), want (st, srv, startClaimWorker)", args)
			}
		case "net.Listen":
			listenAt = c.Pos()
		}
		return true
	})
	if calls != 1 {
		t.Fatalf("serve calls startSignin %d times, want once", calls)
	}
	if listenAt == token.NoPos || signinAt > listenAt {
		t.Error("serve calls startSignin after it opens the listener")
	}
	var workers []string
	ast.Inspect(body("startSignin"), func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && callName(c) == "startClaimWorker" && len(c.Args) == 1 {
			if lit, ok := c.Args[0].(*ast.BasicLit); ok {
				s, _ := strconv.Unquote(lit.Value)
				workers = append(workers, s)
			}
		}
		return true
	})
	slices.Sort(workers)
	if want := []string{"SigninAttemptSweep", "SigninDrain", "SigninFinish", "SigninRenew", "SigninRevocationSweep"}; !slices.Equal(workers, want) {
		t.Errorf("startSignin starts %q, want %q", workers, want)
	}

	// The helper itself: the keys exist before the first worker starts.
	path := filepath.Join(t.TempDir(), "console.db")
	st, err := console.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	keyed := func() bool {
		var n int
		if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM signin_secret`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	if keyed() {
		t.Fatal("console.Open made the sign-in keys")
	}
	var started []string
	startSignin(st, nil, func(name string) {
		if !keyed() {
			t.Errorf("%s started before the sign-in keys were made", name)
		}
		started = append(started, name)
	})
	if len(started) != 5 {
		t.Fatalf("startSignin started %v", started)
	}
}
