package host

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

func TestFixedAdmissionNoHibernateEntryPoints(t *testing.T) {
	// Exercise the shared startup check and pin its wiring at each entry.
	// Running root bootstrap or install-channel would mutate the host.
	for _, entry := range []struct{ file, name string }{
		{"agent.go", "RunAgent"}, {"agent.go", "runAgent"},
		{"bootstrap.go", "RunBootstrap"}, {"installchannel.go", "RunSystemInstallChannel"},
	} {
		t.Run(entry.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), entry.file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			wired := false
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Name.Name != entry.name {
					continue
				}
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					name, ok := call.Fun.(*ast.Ident)
					if !ok || name.Name != "loadGroupConfiguration" || len(call.Args) != 1 {
						return true
					}
					arg, ok := call.Args[0].(*ast.SelectorExpr)
					if ok {
						pkg, ok := arg.X.(*ast.Ident)
						wired = ok && pkg.Name == "os" && arg.Sel.Name == "Getenv"
					}
					return true
				})
			}
			// Managed fleets 2b-2: RunAgent makes its managed/BYO decision
			// first (decideAgentStartup, before any fatal group preflight).
			// For a BYO box that decision runs this same startup check on the
			// same environment and the production marker, which the subtests
			// below exercise through decideAgentStartup itself.
			if entry.name == "RunAgent" && !wired {
				wired = callsDecideAgentStartup(t, fn(t, file, entry.name)) && byoDecisionRunsStartupCheck(t)
			}
			// runAgent's BYO startup check is agentAdmissionAtStart's
			// (managedagent.go, split out for the code-health ratchet):
			// runAgent calls it, and it runs the check on os.Getenv.
			if entry.name == "runAgent" && !wired {
				wired = callsIdent(fn(t, file, entry.name), "agentAdmissionAtStart") && admissionAtStartRunsStartupCheck(t)
			}
			if !wired {
				t.Fatal("entry no longer uses the tested startup check")
			}
			for _, missing := range []string{"region", "bucket", "both"} {
				t.Run(missing, func(t *testing.T) {
					env := map[string]string{"CARLOS_GROUP_ADMISSION": "1", "CARLOS_REGION_HA": "true", "CARLOS_CHANGE_INDEX": "read", "CARLOS_HIBERNATE_BUCKET": "data", "CARLOS_HIBERNATE_REGION": "eu-west-1"}
					if missing != "bucket" {
						delete(env, "CARLOS_HIBERNATE_REGION")
					}
					if missing != "region" {
						delete(env, "CARLOS_HIBERNATE_BUCKET")
					}
					get := func(k string) string { return env[k] }
					cfg, err := loadGroupConfigurationAt(get, filepath.Join(t.TempDir(), "absent.json"))
					if cfg != nil || err != nil {
						t.Fatalf("fixed startup refused: config=%v err=%v", cfg, err)
					}
					if a := newFixedAdmission(get, admissionHealth()); a == nil || a.group {
						t.Fatal("fixed admission changed")
					}
					if entry.name == "RunAgent" {
						// The entry's decision on a BYO box: the same fixed
						// startup, no managed join, no refusal.
						st, err := decideAgentStartup(context.Background(), t.TempDir(), filepath.Join(t.TempDir(), "absent.json"), get, nil, t.Logf)
						if err != nil || st.groupBoot != nil || st.join != nil {
							t.Fatalf("BYO entry decision changed: %+v %v", st, err)
						}
					}
					env["CARLOS_BOX_REFERENCE"] = "group"
					if validateGroupSwitches(get) == nil {
						t.Fatal("group accepted missing hibernation configuration")
					}
					env["CARLOS_HIBERNATE_BUCKET"], env["CARLOS_HIBERNATE_REGION"] = "data", "eu-west-1"
					if err := validateGroupSwitches(get); err != nil {
						t.Fatalf("complete group switches refused: %v", err)
					}
				})
			}
		})
	}
}

// fn is the named function declaration in file.
func fn(t *testing.T, file *ast.File, name string) *ast.FuncDecl {
	t.Helper()
	for _, decl := range file.Decls {
		if f, ok := decl.(*ast.FuncDecl); ok && f.Name.Name == name {
			return f
		}
	}
	t.Fatalf("no func %s", name)
	return nil
}

// callsDecideAgentStartup: the entry decides on the production marker and
// the process environment.
func callsDecideAgentStartup(t *testing.T, f *ast.FuncDecl) bool {
	t.Helper()
	found := false
	ast.Inspect(f.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if name, ok := call.Fun.(*ast.Ident); !ok || name.Name != "decideAgentStartup" || len(call.Args) != 6 {
			return true
		}
		marker, ok1 := call.Args[2].(*ast.SelectorExpr)
		getenv, ok2 := call.Args[3].(*ast.SelectorExpr)
		if ok1 && ok2 && marker.Sel.Name == "GroupConfigPath" && getenv.Sel.Name == "Getenv" {
			if pkg, ok := getenv.X.(*ast.Ident); ok && pkg.Name == "os" {
				found = true
			}
		}
		return true
	})
	return found
}

// callsIdent reports whether f's body calls the plain function name.
func callsIdent(f *ast.FuncDecl, name string) bool {
	found := false
	ast.Inspect(f.Body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
				found = true
			}
		}
		return true
	})
	return found
}

// admissionAtStartRunsStartupCheck: agentAdmissionAtStart runs the tested
// startup check, loadGroupConfiguration(os.Getenv), as runAgent did.
func admissionAtStartRunsStartupCheck(t *testing.T) bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "managedagent.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	ast.Inspect(fn(t, file, "agentAdmissionAtStart").Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "loadGroupConfiguration" && len(call.Args) == 1 {
			if arg, ok := call.Args[0].(*ast.SelectorExpr); ok {
				pkg, ok := arg.X.(*ast.Ident)
				found = found || ok && pkg.Name == "os" && arg.Sel.Name == "Getenv"
			}
		}
		return true
	})
	return found
}

// byoDecisionRunsStartupCheck: decideAgentStartup's BYO branch runs the
// tested startup check on its own environment and marker, and returns its
// error to the entry (which is fatal there, as before).
func byoDecisionRunsStartupCheck(t *testing.T) bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "managedstartup.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	ast.Inspect(fn(t, file, "decideAgentStartup").Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "loadGroupConfigurationAt" && len(call.Args) == 2 {
			a, ok1 := call.Args[0].(*ast.Ident)
			b, ok2 := call.Args[1].(*ast.Ident)
			found = found || ok1 && ok2 && a.Name == "getenv" && b.Name == "marker"
		}
		return true
	})
	return found
}
