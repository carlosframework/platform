package lease_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Everything at the snapshot level begins at 1. The start rule passes over a
// file there that doesn't (PlanStart), before the hidden-files check sees the
// listing, so one that a release could write might leave work out unsaid.
func TestEverySnapshotWrittenBeginsAtOne(t *testing.T) {
	written := 0
	for _, root := range []string{"../../third_party/litestream", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok || len(c.Args) != 5 {
					return true
				}
				if s, ok := c.Fun.(*ast.SelectorExpr); !ok || s.Sel.Name != "WriteLTXFile" {
					return true
				}
				level := c.Args[1]
				if s, ok := level.(*ast.SelectorExpr); ok {
					level = s.Sel
				}
				if id, ok := level.(*ast.Ident); !ok || id.Name != "SnapshotLevel" {
					return true
				}
				written++
				if min, ok := c.Args[2].(*ast.BasicLit); !ok || min.Value != "1" {
					t.Errorf("%s writes a snapshot that may not begin at 1", path)
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if written < 3 { // litestream's daily one and a start's, at least
		t.Errorf("found %d places that write a snapshot", written)
	}
}

// One that somebody put there by hand is neither copied nor begun with.
func TestPlanStartPassesOverAPartialSnapshot(t *testing.T) {
	day := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for name, partial := range map[string]ltxSpec{"above the whole one": {9, 5, 35}, "below it": {9, 5, 25}} {
		m := newGenBucket()
		put := func(f ltxSpec, made time.Time) {
			m.Put(gsBucket, ltxKey(replicagen.Root, f.level, f.min, f.max), ltxAt(t, f.min, f.max, made))
		}
		put(ltxSpec{0, 1, 40}, day)
		put(ltxSpec{9, 1, 30}, day)
		put(partial, day.Add(2*time.Hour))
		p, err := lease.PlanStart(t.Context(), m, gsBucket, gsLoc, lease.Head{}, false, 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(p.Files) != 2 || p.Files[0].Level != 9 || p.Files[0].Min != 1 || p.Files[1].Level != 0 {
			t.Errorf("%s: %+v", name, p.Files)
		}
	}
}
