package edge

import (
	"crypto/tls"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPublicServersCloseIdleConnections: :80 and :443 close a connection
// that sits idle, keep the slow-header bound, and set no Read/WriteTimeout
// (they would cut uploads, held streams and WebSockets). The idle bound
// stays under the region NLB's 350 s TCP idle timeout.
func TestPublicServersCloseIdleConnections(t *testing.T) {
	e := &Edge{}
	h := http.NotFoundHandler()
	httpsSrv, httpSrv := e.publicServers(h, h, &tls.Config{}, "", "")
	for name, srv := range map[string]*http.Server{"https": httpsSrv, "http": httpSrv} {
		if srv.IdleTimeout != publicIdleTimeout || srv.ReadHeaderTimeout != 10*time.Second {
			t.Errorf("%s: IdleTimeout %v ReadHeaderTimeout %v, want %v and 10s", name, srv.IdleTimeout, srv.ReadHeaderTimeout, publicIdleTimeout)
		}
		if srv.ReadTimeout != 0 || srv.WriteTimeout != 0 {
			t.Errorf("%s: ReadTimeout %v WriteTimeout %v, want neither", name, srv.ReadTimeout, srv.WriteTimeout)
		}
	}
	if publicIdleTimeout <= 0 || publicIdleTimeout >= 350*time.Second {
		t.Fatalf("publicIdleTimeout %v must be positive and under the NLB's 350 s", publicIdleTimeout)
	}
}

// TestEveryEdgeServerSetsIdleTimeout reads the package's source: every
// http.Server literal sets IdleTimeout and ReadHeaderTimeout and neither
// ReadTimeout nor WriteTimeout, so a listener added later (or the dev,
// devbox and door servers, built inline) cannot quietly hold idle
// connections forever. The one exception is purge.go's control listener,
// a per-instance unix socket that only the box's own processes can dial,
// which is not public and is left as it was.
func TestEveryEdgeServerSetsIdleTimeout(t *testing.T) {
	exempt := map[string]bool{"purge.go": true}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	found := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || exempt[name] {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			sel, ok := lit.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Server" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "http" {
				return true
			}
			found++
			keys := map[string]bool{}
			for _, el := range lit.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if id, ok := kv.Key.(*ast.Ident); ok {
						keys[id.Name] = true
					}
				}
			}
			at := fset.Position(lit.Pos())
			if !keys["IdleTimeout"] || !keys["ReadHeaderTimeout"] {
				t.Errorf("%s: http.Server without IdleTimeout and ReadHeaderTimeout", at)
			}
			if keys["ReadTimeout"] || keys["WriteTimeout"] {
				t.Errorf("%s: http.Server sets ReadTimeout or WriteTimeout, which cut long streams", at)
			}
			return true
		})
	}
	if found < 5 {
		t.Fatalf("found %d http.Server literals, want at least 5 (:80, :443, dev, devbox, door); has the scan stopped matching?", found)
	}
}
