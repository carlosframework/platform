package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// String fields cannot encode the region vocabulary in their Go types. This
// lint checks scalar comparisons, call arguments and map keys at recognizable
// record/engine boundaries. Runtime witnesses cover local variable aliases.
func plan13Expr(e ast.Node) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, token.NewFileSet(), e)
	return b.String()
}
func plan13Placement(s string) bool {
	if strings.Contains(s, "PlacementRegion(") {
		return true
	}
	return s == "to" || s == "from" || s == "rec.Region" || s == "record.Region" || s == "recRegion" || s == "mv.To" || s == "mv.From" || s == "m.To" || s == "m.From" || strings.HasSuffix(s, ".Move.To") || strings.HasSuffix(s, ".Move.From")
}
func plan13Engine(s string) bool {
	if strings.Contains(s, ".Intent[") && (strings.HasSuffix(s, `["to"]`) || strings.HasSuffix(s, `["region"]`)) {
		return true
	}
	if strings.HasSuffix(s, ".Region()") || strings.HasSuffix(s, ".Touched.Regions") || strings.HasSuffix(s, ".QuietAfter") {
		return true
	}
	switch s {
	case "actor.Region", "src.Region", "dst.Region", "b.Region", "engine.Region", "e.Region", "r.Holder.Region", "in.SourceRegion", "in.TargetRegion", "s.Region", "a.Region", "o.Region", "m.Region", "t.Region", "fence.Region", "verified.Region", "regions":
		return true
	}
	return false
}
func plan13Operand(e ast.Expr, classify func(string) bool) bool {
	if classify(plan13Expr(e)) {
		return true
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return plan13Operand(x.X, classify)
	case *ast.CallExpr:
		switch plan13Expr(x.Fun) {
		case "park.SameRegion", "regionname.SameRegion", "SameRegion", "park.PlacementMatches", "PlacementMatches", "park.QuietUntil", "QuietUntil":
			return false
		}
		for _, arg := range x.Args {
			if plan13Operand(arg, classify) {
				return true
			}
		}
	}
	return false
}
func plan13MixedRegion(x *ast.BinaryExpr) bool {
	if x.Op != token.EQL && x.Op != token.NEQ {
		return false
	}
	return plan13Operand(x.X, plan13Placement) && plan13Operand(x.Y, plan13Engine) || plan13Operand(x.Y, plan13Placement) && plan13Operand(x.X, plan13Engine)
}
func plan13MixedRegionNode(n ast.Node) bool {
	switch x := n.(type) {
	case *ast.BinaryExpr:
		return plan13MixedRegion(x)
	case *ast.IndexExpr:
		return plan13Operand(x.X, plan13Engine) && plan13Operand(x.Index, plan13Placement)
	case *ast.CallExpr:
		name := plan13Expr(x.Fun)
		switch name {
		case "park.SameRegion", "regionname.SameRegion", "SameRegion", "park.PlacementMatches", "PlacementMatches", "park.QuietUntil", "QuietUntil":
			return false
		}
		placement, engine := false, false
		for _, arg := range x.Args {
			placement = placement || plan13Operand(arg, plan13Placement)
			engine = engine || plan13Operand(arg, plan13Engine)
		}
		return placement && engine
	}
	return false
}

func TestPlan13NoDirectPlacementEngineComparison(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if plan13MixedRegionNode(n) {
				t.Errorf("%s: placement and engine regions need the shared rule: %s", fset.Position(n.Pos()), plan13Expr(n))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPlan13RegionComparisonLintWitness(t *testing.T) {
	for _, expr := range []string{`rec.Region != src.Region`, `rec.Move.To == c.Op.Intent["to"]`, `in.SourceRegion == mv.From`, `park.PlacementRegion(rec.Region) != src.Region`, `rec.Move.To == s.Region`, `m.From == m.Region`, `rec.Region == fence.Region()`, `to == c.Op.Intent["to"]`, `canonical(rec.Region) == canonical(actor.Region)`} {
		e, err := parser.ParseExpr(expr)
		if err != nil {
			t.Fatal(err)
		}
		if !plan13MixedRegion(e.(*ast.BinaryExpr)) {
			t.Fatal("missed", expr)
		}
	}
	for _, expr := range []string{`rec.Region != cfg.Region`, `rec.Move.To == rec.Region`, `receipt.Region != box.Region`, `canonical(rec.Region) != canonical(cfg.Region)`} {
		e, err := parser.ParseExpr(expr)
		if err != nil {
			t.Fatal(err)
		}
		if plan13MixedRegion(e.(*ast.BinaryExpr)) {
			t.Fatal("false positive", expr)
		}
	}
}

func TestPlan13RegionCallAndMapLintWitness(t *testing.T) {
	for _, expr := range []string{
		`containsString(c.Touched.Regions, rec.Move.To)`,
		`slices.Contains(c.Touched.Regions, rec.Move.To)`,
		`strings.EqualFold(rec.Region, actor.Region)`,
		`same(rec.Move.From, verified.Region())`,
		`same(canonical(rec.Move.From), canonical(verified.Region()))`,
		`c.QuietAfter[rec.Move.To]`,
		`c.QuietAfter[canonical(rec.Move.To)]`,
		`regions[rec.Region]`,
		`slices.Contains(c.Touched.Regions, park.PlacementRegion(rec.Move.To))`,
		`c.QuietAfter[park.PlacementRegion(rec.Move.To)]`,
	} {
		e, err := parser.ParseExpr(expr)
		if err != nil {
			t.Fatal(err)
		}
		if !plan13MixedRegionNode(e) {
			t.Fatal("missed", expr)
		}
	}
	for _, expr := range []string{
		`containsString(c.Touched.Boxes, box)`,
		`strings.EqualFold(rec.Region, cfg.Region)`,
		`park.PlacementMatches(home, rec.Region, actor.Region)`,
		`park.SameRegion(home, park.PlacementRegion(rec.Region), actor.Region)`,
		`park.QuietUntil(c.QuietAfter, home, park.PlacementRegion(rec.Move.To))`,
		`fleet.targets[rec.Region]`,
	} {
		e, err := parser.ParseExpr(expr)
		if err != nil {
			t.Fatal(err)
		}
		if plan13MixedRegionNode(e) {
			t.Fatal("false positive", expr)
		}
	}
}
