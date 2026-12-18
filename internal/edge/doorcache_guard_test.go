package edge

// Every shared edge cache, one rule (one-platform P15, Paul 2026-12-17):
// door-originated traffic never reads or populates any shared edge cache.
//
// TestEverySharedCacheAsksDoorOriginated scans the package's own code (not
// tests) for every call of a cache primitive, a call that reads a stored
// response for reuse or begins storing one:
//
//   - the response LRU: <x>.cache.GetFor, GetForRoute or Put, inside an
//     Edge method;
//   - the asset store, which holds the asset catch's entries (local and
//     far) and the image sources and variants: <x>.store.Get with one
//     argument, and <x>.store.Reserve;
//   - the asset and image flights, whose waiters are answered from another
//     request's fill: <x>.flight.join;
//   - the page index: <x>.Lookup with four arguments and <x>.Begin with two.
//
// Every call must be listed in sharedCacheSites, by function and primitive,
// numbered in source order, with its gate: the function that refuses door
// traffic before the call is reached. A new call fails until it is named.
// The test checks that each gate calls doorOriginated or lruBypassed
// itself. It does NOT prove that the gate runs before the call on every
// path: that is what the reason beside each site claims, and a reviewer
// reads it. Nor does it see a cache reached some other way (a primitive
// spelled differently, a store held in a variable of another name, another
// package): a new cache must add its primitive here.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// cacheGates are the functions that refuse door traffic for a cache. Each
// must call doorOriginated or lruBypassed itself.
var cacheGates = map[string]bool{
	"Edge.ServeHTTP":            true, // cacheable asks lruBypassed
	"Edge.maybeStore":           true, // asks lruBypassed before Put
	"Cache.GetFor":              true, // a miss for a bypassed request
	"Cache.GetForRoute":         true, // the same
	"pageReadable":              true, // asks doorOriginated
	"Edge.serveAssetLocal":      true, // asks lruBypassed first
	"Edge.farAssetCatch":        true, // asks doorOriginated
	"Edge.serveAssetFillForHop": true, // asks lruBypassed first
	"Edge.serveImageLocal":      true, // asks lruBypassed before serveImage
}

// sharedCacheSites names every primitive call: its gates (one per way the
// call is reached, comma-separated), and why they come first.
var sharedCacheSites = map[string]struct{ gate, why string }{
	// The response LRU.
	"Edge.ServeHTTP lru.GetForRoute#1": {"Edge.ServeHTTP, Cache.GetForRoute", "inside if cacheable, which has !lruBypassed(r); GetForRoute misses a bypassed request itself"},
	"Edge.maybeStore lru.Put#1":        {"Edge.maybeStore", "maybeStore returns on lruBypassed(rec.request) before Put"},
	// The page cache.
	"Edge.servePage page.Lookup#1": {"pageReadable", "inside if pageReadable(r) ok, false for doorOriginated"},
	"Edge.servePage page.Begin#1":  {"pageReadable", "inside if pageStorable(r), which ends in pageReadable"},
	// The local asset catch.
	"Edge.serveAssetLocal store.Get#1":   {"Edge.serveAssetLocal", "after its first statement, return false on lruBypassed"},
	"Edge.serveAssetLocal flight.join#1": {"Edge.serveAssetLocal", "the same"},
	// The home side of a far edge's fill.
	"Edge.serveAssetFillForHop store.Get#1":   {"Edge.serveAssetFillForHop", "after its return false on lruBypassed"},
	"Edge.serveAssetFillForHop flight.join#1": {"Edge.serveAssetFillForHop", "the same"},
	// The far asset catch.
	"Edge.serveAssetFar store.Get#1":   {"Edge.farAssetCatch", "serveAssetFar returns false when farAssetCatch does, and farAssetCatch refuses doorOriginated"},
	"Edge.serveAssetFar flight.join#1": {"Edge.farAssetCatch", "the same"},
	// Every asset fill (fillFromApp, fillFromHome, both through runAssetFill).
	"assetFillWriter.WriteHeader store.Reserve#1": {"Edge.serveAssetLocal, Edge.serveAssetFillForHop, Edge.farAssetCatch, Edge.serveImageLocal",
		"the writer is made only by runAssetFill, for fillFromApp (serveAssetLocal, serveAssetFillForHop, leadSourceFill under serveImageLocal) and fillFromHome (serveAssetFar)"},
	"assetFillWriter.finish store.Get#1": {"Edge.serveAssetLocal, Edge.serveAssetFillForHop, Edge.farAssetCatch, Edge.serveImageLocal", "the same writer"},
	// Image variants and sources: reached only through serveImageLocal's
	// call of serveImage, after its notFound on lruBypassed.
	"Edge.serveImage store.Get#1":           {"Edge.serveImageLocal", "serveImage is called only by serveImageLocal"},
	"Edge.serveImage flight.join#1":         {"Edge.serveImageLocal", "the same"},
	"Edge.makeImage store.Get#1":            {"Edge.serveImageLocal", "makeImage is called only by serveImage"},
	"Edge.makeImage store.Get#2":            {"Edge.serveImageLocal", "the same"},
	"exchangeImageJob store.Reserve#1":      {"Edge.serveImageLocal", "called by runImageJob, called only by makeImage"},
	"Edge.acquireSourceLocal store.Get#1":   {"Edge.serveImageLocal", "the acquire closure serveImageLocal hands serveImage"},
	"Edge.acquireSourceLocal flight.join#1": {"Edge.serveImageLocal", "the same"},
	"Edge.leadSourceFill store.Get#1":       {"Edge.serveImageLocal", "called only by acquireSourceLocal"},
}

func cachePrimitiveOf(call *ast.CallExpr, fn string) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	inner := ""
	switch x := sel.X.(type) {
	case *ast.SelectorExpr:
		inner = x.Sel.Name
	case *ast.Ident:
		inner = x.Name
	}
	m := sel.Sel.Name
	switch {
	case inner == "cache" && (m == "GetFor" || m == "GetForRoute" || m == "Put") && strings.HasPrefix(fn, "Edge."):
		return "lru." + m
	case inner == "store" && m == "Get" && len(call.Args) == 1:
		return "store.Get"
	case inner == "store" && m == "Reserve":
		return "store.Reserve"
	case inner == "flight" && m == "join":
		return "flight.join"
	case m == "Lookup" && len(call.Args) == 4:
		return "page.Lookup"
	case m == "Begin" && len(call.Args) == 2:
		return "page.Begin"
	}
	return ""
}

func cacheFuncName(fn *ast.FuncDecl) string {
	name := fn.Name.Name
	if fn.Recv != nil && len(fn.Recv.List) == 1 {
		typ := fn.Recv.List[0].Type
		if st, ok := typ.(*ast.StarExpr); ok {
			typ = st.X
		}
		if id, ok := typ.(*ast.Ident); ok {
			name = id.Name + "." + name
		}
	}
	return name
}

func TestEverySharedCacheAsksDoorOriginated(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	askers := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fn := cacheFuncName(fd)
			n := map[string]int{}
			ast.Inspect(fd.Body, func(nd ast.Node) bool {
				call, ok := nd.(*ast.CallExpr)
				if !ok {
					return true
				}
				if id, ok := call.Fun.(*ast.Ident); ok && (id.Name == "doorOriginated" || id.Name == "lruBypassed") {
					askers[fn] = true
				}
				if p := cachePrimitiveOf(call, fn); p != "" {
					n[p]++
					found[fmt.Sprintf("%s %s#%d", fn, p, n[p])] = true
				}
				return true
			})
		}
	}
	var missing []string
	for site := range found {
		if _, ok := sharedCacheSites[site]; !ok {
			missing = append(missing, site)
		}
	}
	sort.Strings(missing)
	for _, site := range missing {
		t.Errorf("%s reads or fills a shared cache and is not in sharedCacheSites: name it with the gate that refuses door traffic first", site)
	}
	for site, s := range sharedCacheSites {
		if !found[site] {
			t.Errorf("sharedCacheSites names %s, which the package no longer has", site)
		}
		for _, g := range strings.Split(s.gate, ", ") {
			if !cacheGates[g] {
				t.Errorf("%s: gate %s is not in cacheGates", site, g)
			}
		}
	}
	for gate := range cacheGates {
		if !askers[gate] {
			t.Errorf("gate %s no longer calls doorOriginated or lruBypassed", gate)
		}
	}
}
