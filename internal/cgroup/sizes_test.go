package cgroup

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"testing"
)

func TestSizesTable(t *testing.T) {
	want := []Size{
		{Name: "small", Limit: Limit{MemoryMax: 256 << 20}, Shares: Shares{CPUWeight: 50, CPUQuotaPercent: 50, IOWeight: 50}},
		{Name: "standard", Limit: Limit{MemoryMax: 512 << 20}, Shares: Shares{CPUWeight: 100, CPUQuotaPercent: 100, IOWeight: 100}},
		{Name: "large", Limit: Limit{MemoryMax: 1 << 30}, Shares: Shares{CPUWeight: 100, CPUQuotaPercent: 200, IOWeight: 100}},
		{Name: "xlarge", Limit: Limit{MemoryMax: 2 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 400, IOWeight: 200}},
		{Name: "4g", Limit: Limit{MemoryMax: 4 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 800, IOWeight: 200}},
		{Name: "6g", Limit: Limit{MemoryMax: 6 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 1200, IOWeight: 200}},
		{Name: "8g", Limit: Limit{MemoryMax: 8 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 1600, IOWeight: 200}},
		{Name: "12g", Limit: Limit{MemoryMax: 12 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 2400, IOWeight: 200}},
		{Name: "16g", Limit: Limit{MemoryMax: 16 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 3200, IOWeight: 200}},
		{Name: "24g", Limit: Limit{MemoryMax: 24 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 4800, IOWeight: 200}},
		{Name: "32g", Limit: Limit{MemoryMax: 32 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 6400, IOWeight: 200}},
		{Name: "48g", Limit: Limit{MemoryMax: 48 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 9600, IOWeight: 200}},
		{Name: "96g", Limit: Limit{MemoryMax: 96 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 19200, IOWeight: 200}},
		{Name: "192g", Limit: Limit{MemoryMax: 192 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 38400, IOWeight: 200}},
	}
	if !reflect.DeepEqual(Sizes, want) {
		t.Fatalf("Sizes = %+v\nwant    %+v", Sizes, want)
	}

	// standard and large are today's tiers, number for number. The test
	// holds them equal, not the initializer (the rows are literals).
	if Sizes[1].Limit != TierDefault || Sizes[1].Shares != SharesOf(TierDefault) {
		t.Errorf("standard = %+v, want TierDefault %+v with shares %+v", Sizes[1], TierDefault, SharesOf(TierDefault))
	}
	if Sizes[2].Limit != TierChildren || Sizes[2].Shares != SharesOf(TierChildren) {
		t.Errorf("large = %+v, want TierChildren %+v with shares %+v", Sizes[2], TierChildren, SharesOf(TierChildren))
	}

	for _, w := range want {
		got, ok := SizeByName(w.Name)
		if !ok || got != w {
			t.Errorf("SizeByName(%q) = %+v, %v; want %+v, true", w.Name, got, ok, w)
		}
	}
	for _, name := range []string{"", "Large", "default", "medium"} {
		if got, ok := SizeByName(name); ok {
			t.Errorf("SizeByName(%q) = %+v, true; want not ok", name, got)
		}
	}

	if got, ok := SizeOf(TierDefault); !ok || got.Name != "standard" {
		t.Errorf("SizeOf(TierDefault) = %+v, %v; want standard", got, ok)
	}
	if got, ok := SizeOf(TierChildren); !ok || got.Name != "large" {
		t.Errorf("SizeOf(TierChildren) = %+v, %v; want large", got, ok)
	}
	if got, ok := SizeOf(Limit{MemoryMax: 3 << 30}); ok {
		t.Errorf("SizeOf(3G) = %+v, true; want not ok", got)
	}
	if got, ok := SizeOf(Limit{MemoryMax: 5 << 30}); ok {
		t.Errorf("SizeOf(5G) = %+v, true; want not ok", got)
	}

	names := SizeNames()
	if wantNames := []string{"small", "standard", "large", "xlarge", "4g", "6g", "8g", "12g", "16g", "24g", "32g", "48g", "96g", "192g"}; !reflect.DeepEqual(names, wantNames) {
		t.Errorf("SizeNames() = %q, want %q", names, wantNames)
	}
	// A caller that edits the returned slice does not edit the table.
	names[0] = "changed"
	if Sizes[0].Name != "small" || SizeNames()[0] != "small" {
		t.Errorf("SizeNames() shares storage with Sizes")
	}
}

// TestSizesTableIsLiteral pins Astra plan R1-10: plan 3 derives TierDefault,
// TierChildren and SharesOf from Sizes, so an initializer that named any of
// them would then be an initialization cycle.
func TestSizesTableIsLiteral(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "sizes.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	banned := map[string]bool{"TierDefault": true, "TierChildren": true, "SharesOf": true, "HighOf": true}
	found := false
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if name.Name != "Sizes" {
					continue
				}
				if i >= len(vs.Values) {
					t.Fatalf("Sizes has no initializer")
				}
				found = true
				ast.Inspect(vs.Values[i], func(n ast.Node) bool {
					if id, ok := n.(*ast.Ident); ok && banned[id.Name] {
						t.Errorf("Sizes initializer names %s; every row must be a literal", id.Name)
					}
					return true
				})
			}
		}
	}
	if !found {
		t.Fatalf("no `var Sizes = ...` in sizes.go")
	}
}

// TestFleetSizeBounds pins #892 S2's ten fleet rows: exact numbers, in
// order after xlarge, FleetSize true for them alone, SharedSizeOf and
// ValidSharedParentLimit holding today's small..xlarge set, and the fleet
// budget max(0, total - max(1 GiB, total/8)).
func TestFleetSizeBounds(t *testing.T) {
	fleet := []struct {
		name  string
		gib   int64
		quota int
	}{
		{"4g", 4, 800}, {"6g", 6, 1200}, {"8g", 8, 1600}, {"12g", 12, 2400}, {"16g", 16, 3200},
		{"24g", 24, 4800}, {"32g", 32, 6400}, {"48g", 48, 9600}, {"96g", 96, 19200}, {"192g", 192, 38400},
	}
	if len(Sizes) != 4+len(fleet) {
		t.Fatalf("Sizes has %d rows, want %d", len(Sizes), 4+len(fleet))
	}
	if Sizes[3].Name != "xlarge" {
		t.Fatalf("Sizes[3] = %q, want xlarge", Sizes[3].Name)
	}
	for i, f := range fleet {
		row := Sizes[4+i]
		want := Size{Name: f.name, Limit: Limit{MemoryMax: f.gib << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: f.quota, IOWeight: 200}}
		if row != want {
			t.Errorf("Sizes[%d] = %+v, want %+v", 4+i, row, want)
		}
		if f.quota != int(200*f.gib) {
			t.Errorf("%s: quota %d is not 200 per GiB", f.name, f.quota)
		}
		if !FleetSize(f.name) {
			t.Errorf("FleetSize(%q) = false", f.name)
		}
		if got, ok := SharedSizeOf(row.Limit); ok {
			t.Errorf("SharedSizeOf(%s) = %+v, true; want not ok", f.name, got)
		}
		// 4g alone is xlarge+xlarge, a parent every box takes today.
		if got := ValidSharedParentLimit(row.Limit); got != (f.name == "4g") {
			t.Errorf("ValidSharedParentLimit(%s) = %v", f.name, got)
		}
		if !ValidParentLimit(row.Limit) {
			t.Errorf("ValidParentLimit(%s) = false", f.name)
		}
	}
	for _, name := range []string{"small", "standard", "large", "xlarge", "", "3g", "4G", "medium"} {
		if FleetSize(name) {
			t.Errorf("FleetSize(%q) = true", name)
		}
	}
	for _, s := range Sizes[:4] {
		if got, ok := SharedSizeOf(s.Limit); !ok || got != s {
			t.Errorf("SharedSizeOf(%s) = %+v, %v; want the row", s.Name, got, ok)
		}
	}
	// Today's parent set, exactly: one or two of small..xlarge.
	shared := map[int64]bool{}
	for _, a := range Sizes[:4] {
		shared[a.Limit.MemoryMax] = true
		for _, b := range Sizes[:4] {
			shared[a.Limit.MemoryMax+b.Limit.MemoryMax] = true
		}
	}
	for n := range shared {
		if !ValidSharedParentLimit(Limit{MemoryMax: n}) {
			t.Errorf("ValidSharedParentLimit(%d) = false", n)
		}
	}
	for _, n := range []int64{0, 1, 5 << 30, 6 << 30, (4 << 30) + (4 << 30), 192 << 30} {
		if ValidSharedParentLimit(Limit{MemoryMax: n}) {
			t.Errorf("ValidSharedParentLimit(%d) = true", n)
		}
	}
	for _, tc := range []struct{ total, want int64 }{
		{8 << 30, 7 << 30},
		{32 << 30, 28 << 30},
		{5 << 30, 4 << 30},
		{0, 0},
		{1 << 29, 0},
		{-1, 0},
	} {
		if got := FleetMemoryBudget(tc.total); got != tc.want {
			t.Errorf("FleetMemoryBudget(%d) = %d, want %d", tc.total, got, tc.want)
		}
	}
}
