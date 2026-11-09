package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

func TestExecSandboxResolverCallers(t *testing.T) {
	forced := os.Getenv("CARLOS_RESOLVER_TEST_CHILD") == "1"
	env := map[string]string{"CARLOS_DEMO_BOX": "1", "CARLOS_DEMO_ACCOUNT": "demo", "CARLOS_DEMO_FLEET": "demo", "CARLOS_DEMO_DOMAIN": "demo.example"}
	for _, configured := range []string{"auto", "systemd", "gvisor"} {
		env["CARLOS_EXEC_SANDBOX"] = configured
		get := func(k string) string { return env[k] }
		want := execsandbox.EffectiveSystemd
		if configured == "gvisor" || configured == "auto" && forced {
			want = execsandbox.EffectiveGVisor
		}
		_, agent, err := execSandboxConfig(get)
		if err != nil || agent != want {
			t.Fatalf("agent %s: %s %v", configured, agent, err)
		}
		control := instancectl.SandboxSettingsFromEnvironment(get)
		if control.Err != nil || control.Effective != want {
			t.Fatalf("control %s: %+v", configured, control)
		}
		read := func() (func(string) string, error) { return get, nil }
		a := systemApplier{sandboxEnvironment: read}
		floor, err := a.sandboxMode()
		if err != nil || floor != want {
			t.Fatalf("floor %s: %s %v", configured, floor, err)
		}
		required, err := runscRequired(get)
		if err != nil || required != (want == execsandbox.EffectiveGVisor) {
			t.Fatalf("installer %s: %v %v", configured, required, err)
		}
		// An absent prev is allowed only when no awareness floor applies.
		err = sandboxAllowsPrev(read, filepath.Join(t.TempDir(), "absent-prev"))
		if (err != nil) != (want == execsandbox.EffectiveGVisor) {
			t.Fatalf("recovery gate %s: %v", configured, err)
		}
		b := []byte("unaware candidate")
		_, err = verifiedSandboxCandidate(bytes.NewReader(b), int64(len(b)), fmt.Sprintf("%x", sha256.Sum256(b)), floor)
		if (err != nil) != (want == execsandbox.EffectiveGVisor) {
			t.Fatalf("candidate %s: %v", configured, err)
		}
	}
	if forced {
		return
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// Bind the tested decision helpers to their production callers.
	for _, binding := range []struct{ file, caller, callee string }{
		{"internal/host/agent.go", "runAgent", "execSandboxConfig"},
		{"internal/host/claimstop_run.go", "RunInstanceControl", "execSandboxConfig"},
		{"internal/host/execsandbox.go", "execSandboxConfig", "Configure"},
		{"internal/instancectl/sandbox.go", "SandboxSettingsFromEnvironment", "Configure"},
		{"internal/execsandbox/config.go", "Configure", "ResolveFromEnv"},
		{"internal/host/execsandboxfloor.go", "sandboxMode", "ResolveFromEnv"},
		{"internal/host/execsandboxfloor.go", "RunSystemExecSandboxAllowsPrev", "sandboxAllowsPrev"},
		{"internal/host/execsandboxfloor.go", "sandboxAllowsPrev", "sandboxAllows"},
		{"internal/host/execsandboxfloor.go", "sandboxAllows", "sandboxMode"},
		{"internal/host/runscensure.go", "ensureRunsc", "runscRequired"},
		{"internal/host/runscensure.go", "runscRequired", "ResolveFromEnv"},
	} {
		tree, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, binding.file), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, decl := range tree.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != binding.caller {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch f := call.Fun.(type) {
				case *ast.Ident:
					name = f.Name
				case *ast.SelectorExpr:
					name = f.Sel.Name
				}
				if name == binding.callee {
					found = true
				}
				return true
			})
		}
		if !found {
			t.Fatalf("%s: %s no longer calls %s", binding.file, binding.caller, binding.callee)
		}
	}
	if testing.Short() {
		t.Log("short mode: skipping nested resolver go test")
		return
	}
	// Rebuild only the test dependency through the resolver's private rollout
	// argument. Neither the shipped constant nor the checkout is edited.
	config := filepath.Join(root, "internal/execsandbox/config.go")
	raw, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	hook := []byte("resolveFromEnv(getenv, AutoDemoGVisor)")
	if bytes.Count(raw, hook) != 1 {
		t.Fatal("private resolver test hook changed")
	}
	dir := t.TempDir()
	replacement := filepath.Join(dir, "config.go")
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(replacement, bytes.Replace(raw, hook, []byte("resolveFromEnv(getenv, true)"), 1), 0600); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"Replace": map[string]string{config: replacement}})
	if err := os.WriteFile(overlay, data, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), "go", "test", "-overlay", overlay, "./internal/host", "-short", "-run", "^TestExecSandboxResolverCallers$", "-count=1")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CARLOS_RESOLVER_TEST_CHILD=1", "GOFLAGS=-buildvcs=false")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("auto-demo enabled caller guard: %v\n%s", err, out)
	}
}
