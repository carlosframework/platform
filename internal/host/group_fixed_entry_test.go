package host

import (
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
