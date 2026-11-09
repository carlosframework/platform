package activator

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Count references, not just calls: taking cmd.Start as a renamed method value
// must trigger the same review as calling cmd.Start directly.
func sandboxSpawnReferences(file *ast.File) map[string]int {
	out := map[string]int{}
	imports := map[string]string{}
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		name := path
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = path
	}

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		owner := "<package>"
		var node ast.Node = decl
		if ok {
			owner, node = fn.Name.Name, fn.Body
		}
		ast.Inspect(node, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			name := sel.Sel.Name
			rawProcess := false
			if pkg, ok := sel.X.(*ast.Ident); ok {
				rawProcess = imports[pkg.Name] == "os" && name == "StartProcess" || imports[pkg.Name] == "syscall" && (name == "Exec" || name == "ForkExec")
			}

			if rawProcess || name == "Start" || name == "Run" || name == "Output" || name == "CombinedOutput" || name == "StartGated" || strings.HasPrefix(name, "StartChild") || (strings.HasPrefix(name, "spawnInCgroup") || name == "spawnUnitFrom" || name == "spawnChildFrom" || name == "spawnRootfs" || name == "spawnSuccessor" || name == "spawnPlannedRelease") {
				out[owner+":"+name]++
			}
			return true
		})
	}
	return out
}

func sandboxSystemctlViolations(file *ast.File) []string {
	var bad []string
	for _, imp := range file.Imports {
		if imp.Name != nil && imp.Name.Name == "." {
			bad = append(bad, "dot import")
		}
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		var gate token.Pos
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name == "sandboxLaunch" {
				gate = call.Pos()
			}
			arg := 0
			switch sel.Sel.Name {
			case "Command":
			case "CommandContext":
				arg = 1
			default:
				return true
			}
			if len(call.Args) <= arg+1 {
				return true
			}
			program, ok := call.Args[arg].(*ast.BasicLit)
			if !ok || program.Value != `"systemctl"` {
				return true
			}
			verb, constant := call.Args[arg+1].(*ast.BasicLit)
			if constant {
				switch verb.Value {
				case `"show"`, `"stop"`, `"reset-failed"`, `"daemon-reload"`, `"list-units"`:
					return true
				}
			}
			if gate == token.NoPos || gate > call.Pos() {
				bad = append(bad, fn.Name.Name+": ungated systemctl launch")
			}
			return true
		})
	}
	return bad
}

var sandboxSpawnInventory = map[string]int{
	"backend_exec.go:StartWorkerStaged:spawnInCgroupGated":  1,
	"backend_exec.go:seedChild:spawnInCgroupAtTier":         1,
	"backend_exec.go:spawnChildFrom:spawnInCgroupAtTier":    1,
	"backend_exec.go:spawnInCgroup:spawnInCgroupGated":      1,
	"backend_exec.go:spawnInCgroupGated:Start":              1,
	"backend_exec.go:spawnInCgroupGated:StartGated":         2,
	"backend_exec.go:startChildAt:spawnChildFrom":           1,
	"backend_exec.go:startSidecarChildFrom:spawnInCgroupAt": 1,
	"backend_exec.go:startSidecarUnitFrom:Start":            1,
	"backend_exec.go:startUnitAt:spawnUnitFrom":             1,
	"backend_unit.go:Start:Start":                           1,
	"backend_unit.go:StartGen:Start":                        1,
	"backend_unit.go:systemctl:CombinedOutput":              1,
	"claimwake.go:startAdmitted:Start":                      1,
	"containment.go:spawnInCgroupAt:spawnInCgroupAtTier":    1,
	"containment.go:spawnInCgroupAtTier:StartChildGated":    1,
	"containment.go:spawnInCgroupAtTier:spawnInCgroupGated": 1,
	"containment.go:startRole:Start":                        1,
	"control.go:systemctlControlGroup:Output":               1,
	"control.go:systemctlUnitMainExit:Output":               1,
	"control.go:systemctlUnitState:Output":                  1,
	"control.go:systemctlUnitsListed:Output":                1,
	"genbackend.go:StartStaged:spawnChildFrom":              2,
	"genbackend.go:StartStaged:spawnUnitFrom":               1,
	"genservice.go:startGen:Start":                          1,
	"hafiles.go:startFiles:Run":                             1,
	"rootfs.go:startRootfs:spawnRootfs":                     1,
	"rootfs.go:startStagedRootfs:spawnRootfs":               1,
	"swap.go:swapOverlap:spawnSuccessor":                    1,
	"wakeplan.go:spawnPlanned:spawnPlannedRelease":          1,
}

func TestSandboxSpawnGuard(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if bad := sandboxSystemctlViolations(file); len(bad) != 0 {
			t.Fatalf("%s: %v", path, bad)
		}
		for site, n := range sandboxSpawnReferences(file) {
			seen[path+":"+site] = n
		}
	}
	var changes []string
	for site, n := range seen {
		if sandboxSpawnInventory[site] != n {
			changes = append(changes, fmt.Sprintf("%q: %d,", site, n))
		}
	}
	for site := range sandboxSpawnInventory {
		if _, ok := seen[site]; !ok {
			changes = append(changes, "removed: "+site)
		}
	}
	sort.Strings(changes)
	if len(changes) != 0 {
		t.Fatalf("spawn inventory changed; review the sandbox gate before accepting:\n%s", strings.Join(changes, "\n"))
	}
	for _, fixture := range []string{
		`package activator; import proc "os"; func escape(){ launch:=proc.StartProcess; _,_=launch("tenant",nil,nil) }`,
		`package activator; import sys "syscall"; func escape(){ launch:=sys.ForkExec; _,_=launch("tenant",nil,nil) }`,
		`package activator; import sys "syscall"; func escape(){ launch:=sys.Exec; _=launch("tenant",nil,nil) }`,

		`package activator; import renamed "os/exec"; func escape(){ c:=renamed.Command("tenant"); fire:=c.Start; _=fire() }`,
		`package activator; import "os/exec"; func escape(){ exec.Command("systemctl","start","carlos-app@demo.service").Run() }`,
		`package activator; import "os/exec"; func escape(){ c:=exec.Command("tenant"); out:=c.CombinedOutput; _,_=out() }`,
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "renamed.go", fixture, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(sandboxSpawnReferences(f)) == 0 {
			t.Fatal("renamed spawn escaped inventory")
		}
	}
	for _, verb := range []string{"start", "restart"} {
		fixture := `package activator; import "os/exec"; func systemctlUnitState(){ exec.Command("systemctl","` + verb + `","carlos-app@demo.service").Output() }`
		f, err := parser.ParseFile(token.NewFileSet(), "changed-helper.go", fixture, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(sandboxSystemctlViolations(f)) == 0 {
			t.Fatal("read-only helper exemption allowed tenant launch")
		}
	}
	// These are the actual direct launch primitives. The other inventoried
	// sites delegate to them or to root's checked control protocol.
	for path, owner := range map[string][]string{
		"backend_exec.go": {"spawnInCgroupGated"},
		"containment.go":  {"spawnInCgroupAtTier"},
		"backend_unit.go": {"systemctl", "Start"},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range owner {
			gated := false
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Name.Name != name {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if ok {
						if s, ok := call.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "sandboxLaunch" {
							gated = true
						}
					}
					return true
				})
			}
			if !gated {
				t.Errorf("%s:%s has no sandbox gate", path, name)
			}
		}
	}
}
