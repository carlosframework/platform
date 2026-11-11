//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/grouproll"
	"github.com/carlosframework/platform/internal/grouprollaws"
)

// groupHarness replaces every outside effect of runSystemGroup: identity,
// the box marker, the terminal, isolation and the provider constructor,
// and records the order the steps ran in.
type groupHarness struct {
	t              *testing.T
	stdout, stderr bytes.Buffer
	steps          []string
	config         string
}

func newGroupHarness(t *testing.T) *groupHarness {
	h := &groupHarness{t: t}
	dir := t.TempDir()
	h.config = filepath.Join(dir, "group.json")
	cfg := `{"deployment":"example","account":"000000000000","region":"eu-west-1","group":"example-group",` +
		`"hook":"example-launch","group_arn":"arn:aws:autoscaling:eu-west-1:000000000000:autoScalingGroup:example:autoScalingGroupName/example-group",` +
		`"target_groups":["arn:aws:elasticloadbalancing:eu-west-1:000000000000:targetgroup/example-8/8888888888888888",` +
		`"arn:aws:elasticloadbalancing:eu-west-1:000000000000:targetgroup/example-4/4444444444444444"],` +
		`"bucket":"example-deployment","document":"AWS-StartNonInteractiveCommand","state_dir":"/state",` +
		`"profile":"example","min_release":"v0.34.0"}`
	if err := os.WriteFile(h.config, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	old := groupEnv
	t.Cleanup(func() { groupEnv = old })
	groupEnv = groupEnvironment{
		stdout: &h.stdout, stderr: &h.stderr,
		geteuid:  func() int { return 1000 },
		hostEnv:  filepath.Join(dir, "absent-host.env"),
		username: func() string { return "operator" },
		terminal: func() bool { return false },
		getenv: func(k string) string {
			if k == "HOME" {
				return filepath.Join(dir, "home")
			}
			return ""
		},
		sharedFiles: func() grouprollaws.SharedFiles {
			h.steps = append(h.steps, "shared-files")
			return grouprollaws.SharedFiles{Config: []string{"/c"}, Credentials: []string{"/k"}}
		},
		isolate: func(profile string) error {
			h.steps = append(h.steps, "isolate "+profile)
			return nil
		},
		provider: func(ctx context.Context, c grouproll.Config, f grouprollaws.SharedFiles) (groupProvider, error) {
			h.steps = append(h.steps, "provider")
			return nil, grouproll.Refusal{Key: "api"}
		},
	}
	return h
}

func (h *groupHarness) run(verb string, args ...string) int {
	return runSystemGroup(verb, args)
}

func (h *groupHarness) refused(key string, args ...string) string {
	return grouproll.Text("refused", "reason", grouproll.Text(key, args...)) + "\n"
}

// TestCLIRefusesRootBoxWindows: root, a carlos box, positional arguments
// and a missing --config are refused before anything else runs, each
// with its text on stderr and exit 1.
func TestCLIRefusesRootBoxWindows(t *testing.T) {
	plan := []string{"--config", "", "--member", "i-0123456789abcdef0", "--to-sha256", strings.Repeat("b", 64)}
	t.Run("root", func(t *testing.T) {
		h := newGroupHarness(t)
		groupEnv.geteuid = func() int { return 0 }
		if rc := h.run("plan"); rc != 1 || h.stderr.String() != h.refused("root_refused") || len(h.steps) != 0 {
			t.Fatalf("rc %d stderr %q steps %v", rc, h.stderr.String(), h.steps)
		}
	})
	t.Run("host.env", func(t *testing.T) {
		h := newGroupHarness(t)
		if err := os.WriteFile(groupEnv.hostEnv, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if rc := h.run("status", "--config", h.config, "--transaction", "t"); rc != 1 ||
			h.stderr.String() != h.refused("on_box") || len(h.steps) != 0 {
			t.Fatalf("rc %d stderr %q steps %v", rc, h.stderr.String(), h.steps)
		}
	})
	t.Run("carlos user", func(t *testing.T) {
		h := newGroupHarness(t)
		groupEnv.username = func() string { return "carlos" }
		if rc := h.run("plan"); rc != 1 || h.stderr.String() != h.refused("on_box") {
			t.Fatalf("rc %d stderr %q", rc, h.stderr.String())
		}
	})
	t.Run("positional", func(t *testing.T) {
		h := newGroupHarness(t)
		if rc := h.run("plan", "--config", h.config, "i-0123456789abcdef0"); rc != 1 ||
			h.stderr.String() != h.refused("usage_positional", "arg", "i-0123456789abcdef0") || len(h.steps) != 0 {
			t.Fatalf("rc %d stderr %q", rc, h.stderr.String())
		}
	})
	t.Run("no config", func(t *testing.T) {
		// Left out: argparse's usage error (Astra r1 P3).
		h := newGroupHarness(t)
		if rc := h.run("plan", plan[2:]...); rc != 2 || !strings.Contains(h.stderr.String(), "-config") ||
			strings.Contains(h.stderr.String(), grouproll.Text("refused", "reason", "")) || len(h.steps) != 0 {
			t.Fatalf("rc %d stderr %q", rc, h.stderr.String())
		}
		// Given empty: refused, as before.
		h = newGroupHarness(t)
		if rc := h.run("plan", append([]string{"--config", ""}, plan[2:]...)...); rc != 1 ||
			h.stderr.String() != h.refused("config_required") || len(h.steps) != 0 {
			t.Fatalf("empty: rc %d stderr %q", rc, h.stderr.String())
		}
	})
	t.Run("attended", func(t *testing.T) {
		h := newGroupHarness(t)
		args := append([]string{}, plan...)
		args[1] = h.config
		if rc := h.run("plan", args...); rc != 1 || h.stderr.String() != h.refused("attended_required") || len(h.steps) != 0 {
			t.Fatalf("rc %d stderr %q", rc, h.stderr.String())
		}
		h = newGroupHarness(t)
		if rc := h.run("plan", append(args, "--attended-by", "  ")...); rc != 1 || h.stderr.String() != h.refused("attended_required") {
			t.Fatalf("blank: rc %d stderr %q", rc, h.stderr.String())
		}
	})
	t.Run("unknown flag", func(t *testing.T) {
		h := newGroupHarness(t)
		if rc := h.run("plan", "--zz"); rc != 2 || h.stdout.Len() != 0 || len(h.steps) != 0 {
			t.Fatalf("rc %d stderr %q", rc, h.stderr.String())
		}
	})
	t.Run("help", func(t *testing.T) {
		h := newGroupHarness(t)
		if rc := h.run("plan", "-h"); rc != 0 || !strings.HasPrefix(h.stdout.String(), grouproll.Text("plan")+"\n") ||
			!strings.Contains(h.stdout.String(), grouproll.Text("sha")) || len(h.steps) != 0 {
			t.Fatalf("rc %d stdout %q", rc, h.stdout.String())
		}
	})
}

// The order of work: refusals, flags, the state directory and shared
// files, isolation with the config's profile, then the provider. The
// provider's refusal reaches stderr as the script's main printed it.
func TestCLIPlanOrder(t *testing.T) {
	h := newGroupHarness(t)
	state := filepath.Join(groupEnv.getenv("HOME"), ".local", "state", "carlos", "group")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	rc := h.run("plan", "--config", h.config, "--attended-by", "op", "--member", "i-0123456789abcdef0",
		"--to-sha256", strings.Repeat("b", 64))
	// The state directory's ancestors on a test machine may be group
	// writable; either refusal comes after the shared files and isolation.
	want := []string{"shared-files", "isolate example"}
	if rc != 1 || len(h.steps) < 2 || !reflect.DeepEqual(h.steps[:2], want) {
		t.Fatalf("rc %d steps %v stderr %q", rc, h.steps, h.stderr.String())
	}
	if len(h.steps) == 3 && h.steps[2] == "provider" {
		if h.stderr.String() != h.refused("api") {
			t.Fatalf("stderr %q", h.stderr.String())
		}
	} else if !strings.HasPrefix(h.stderr.String(), grouproll.Text("refused", "reason", "")) {
		t.Fatalf("stderr %q", h.stderr.String())
	}
	// A config that does not validate is refused before isolation.
	h = newGroupHarness(t)
	if err := os.WriteFile(h.config, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := h.run("status", "--config", h.config, "--attended-by", "op", "--transaction", "t"); rc != 1 ||
		h.stderr.String() != h.refused("config_invalid") || !reflect.DeepEqual(h.steps, []string{"shared-files"}) {
		t.Fatalf("rc %d stderr %q steps %v", rc, h.stderr.String(), h.steps)
	}
}

// Status never builds a provider and never isolates into one: it reads
// the journal alone.
func TestCLIStatusBuildsNoProvider(t *testing.T) {
	h := newGroupHarness(t)
	rc := h.run("status", "--config", h.config, "--attended-by", "op", "--transaction", "absent")
	if rc != 1 || !strings.HasPrefix(h.stderr.String(), grouproll.Text("refused", "reason", "")) {
		t.Fatalf("rc %d stderr %q", rc, h.stderr.String())
	}
	for _, s := range h.steps {
		if s == "provider" {
			t.Fatalf("status built a provider: %v", h.steps)
		}
	}
}

// No console session is ever opened: nothing reachable from
// runSystemGroup in package main reaches the console session or client
// constructors, and the engine packages import no console code.
func TestCLIGroupNeverOpensAConsole(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string][]*ast.FuncDecl{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				funcs[fd.Name.Name] = append(funcs[fd.Name.Name], fd)
			}
		}
	}
	forbidden := map[string]bool{"resolveMode": true, "newConsoleClient": true,
		"requireDeployAPISession": true, "requireAPISession": true}
	for name := range forbidden {
		if len(funcs[name]) == 0 {
			t.Fatalf("%s is gone: update this test's list of console constructors", name)
		}
	}
	seen := map[string]bool{}
	var path []string
	var walk func(name string)
	walk = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		if forbidden[name] {
			t.Fatalf("runSystemGroup reaches %s: %s", name, strings.Join(append(path, name), " -> "))
		}
		path = append(path, name)
		for _, fd := range funcs[name] {
			ast.Inspect(fd, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && len(funcs[id.Name]) > 0 {
					walk(id.Name)
				}
				return true
			})
		}
		path = path[:len(path)-1]
	}
	walk("runSystemGroup")
	if !seen["runSystemGroup"] || len(funcs["runSystemGroup"]) == 0 {
		t.Fatal("runSystemGroup not found")
	}
	// The engine and adapter packages import nothing that opens a console.
	for _, dir := range []string{"internal/grouproll", "internal/grouprollaws"} {
		names, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, name := range names {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				if p := strings.Trim(imp.Path.Value, `"`); strings.Contains(p, "/internal/console") ||
					strings.Contains(p, "/internal/cliauth") {
					t.Errorf("%s imports %s", name, p)
				}
			}
		}
	}
}

// Ctrl-C ends the verb with the shell's interrupt status and no text.
func TestCLIGroupInterrupted(t *testing.T) {
	if groupExitCode(context.Canceled) != 130 || groupExitCode(grouproll.Refusal{Key: "api"}) != 1 {
		t.Fatal("exit codes")
	}
}

// The roll leaves: each refuses a missing or malformed argument before
// anything runs (argparse's required arguments; the script main's chosen
// transaction check, before config or state), and with its arguments
// reaches the provider after the shared files and isolation.
func TestCLIGroupLeaves(t *testing.T) {
	member, sha := []string{"--member", "i-0123456789abcdef0"}, []string{"--to-sha256", strings.Repeat("b", 64)}
	tx := []string{"--transaction", "t-1"}
	join := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	refusals := []struct {
		verb string
		args []string
		key  string
	}{
		{"roll", sha, "usage"},
		{"roll", member, "usage"},
		{"plan", member, "usage"},
		{"rollback", tx, "usage"},
		{"rollback", member, "usage"},
		{"resume", nil, "usage"},
		{"return", nil, "usage"},
		{"abandon", nil, "usage"},
		{"close-lost", nil, "usage"},
		{"roll", join(member, sha, []string{"--transaction", ""}), "record"},
		{"roll", join(member, sha, []string{"--transaction", "probe-x"}), "record"},
		{"roll", join(member, sha, []string{"--transaction", "../escape"}), "record"},
		{"roll", join(member, sha, []string{"--transaction", strings.Repeat("x", 81)}), "record"},
		// replace, remove and cancel-drain (DepartArgvTests.test_transaction_ids).
		{"replace", nil, "usage"},
		{"remove", tx, "usage"},
		{"replace", join(member, []string{"--transaction", "-leading"}), "record"},
		{"replace", join(member, []string{"--transaction=probe-x"}), "record"},
		{"remove", join(member, []string{"--transaction", ""}), "record"},
		{"cancel-drain", tx, "usage"},
		{"cancel-drain", member, "usage"},
	}
	for _, c := range refusals {
		h := newGroupHarness(t)
		args := append([]string{"--config", h.config, "--attended-by", "op"}, c.args...)
		rc := h.run(c.verb, args...)
		if c.key == "usage" {
			// A required flag left out: the verb's usage, status 2.
			if rc != 2 || !strings.Contains(h.stderr.String(), "-member") && !strings.Contains(h.stderr.String(), "-transaction") ||
				strings.Contains(h.stderr.String(), grouproll.Text("refused", "reason", "")) || len(h.steps) != 0 {
				t.Errorf("%s %v: rc %d stderr %q steps %v", c.verb, c.args, rc, h.stderr.String(), h.steps)
			}
			continue
		}
		if rc != 1 || h.stderr.String() != h.refused(c.key) || len(h.steps) != 0 {
			t.Errorf("%s %v: rc %d stderr %q steps %v", c.verb, c.args, rc, h.stderr.String(), h.steps)
		}
	}
	// A required flag given empty is still refused, as the script refused it.
	for _, c := range []struct {
		verb string
		args []string
		key  string
	}{
		{"plan", join([]string{"--member", ""}, sha), "config_invalid"},
		{"plan", join(member, []string{"--to-sha256", ""}), "config_invalid"},
		{"resume", []string{"--transaction", ""}, "record"},
	} {
		h := newGroupHarness(t)
		args := append([]string{"--config", h.config, "--attended-by", "op"}, c.args...)
		if rc := h.run(c.verb, args...); rc != 1 || h.stderr.String() != h.refused(c.key) || len(h.steps) != 0 {
			t.Errorf("%s %v: rc %d stderr %q steps %v", c.verb, c.args, rc, h.stderr.String(), h.steps)
		}
	}
	// The bare verb (the operator's first try) prints its usage.
	if h := newGroupHarness(t); h.run("plan") != 2 || !strings.Contains(h.stderr.String(), grouproll.Text("plan")) {
		t.Errorf("bare plan: stderr %q", h.stderr.String())
	}
	state := func(h *groupHarness) {
		if err := os.MkdirAll(filepath.Join(groupEnv.getenv("HOME"), ".local", "state", "carlos", "group"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for verb, args := range map[string][]string{
		"roll": join(member, sha), "resume": tx, "rollback": join(member, tx),
		"return": tx, "abandon": tx, "close-lost": tx,
		"replace": member, "remove": join(member, tx), "cancel-drain": join(member, tx),
	} {
		h := newGroupHarness(t)
		state(h)
		rc := h.run(verb, append([]string{"--config", h.config, "--attended-by", "op"}, args...)...)
		want := []string{"shared-files", "isolate example"}
		if rc != 1 || len(h.steps) < 2 || !reflect.DeepEqual(h.steps[:2], want) {
			t.Errorf("%s: rc %d steps %v stderr %q", verb, rc, h.steps, h.stderr.String())
			continue
		}
		// The state directory's ancestors on a test machine may be group
		// writable; otherwise the provider is built and refuses.
		if len(h.steps) == 3 && h.stderr.String() != h.refused("api") {
			t.Errorf("%s: stderr %q", verb, h.stderr.String())
		}
	}
	h := newGroupHarness(t)
	if rc := h.run("roll", "-h"); rc != 0 || !strings.Contains(h.stdout.String(), grouproll.Text("roll")) ||
		!strings.Contains(h.stdout.String(), "-transaction") || !strings.Contains(h.stdout.String(), "-to-sha256") {
		t.Fatalf("help: rc %d %q", rc, h.stdout.String())
	}
	for verb, key := range map[string]string{"replace": "replace", "remove": "remove", "cancel-drain": "cancel_drain"} {
		h := newGroupHarness(t)
		out := ""
		if rc := h.run(verb, "-h"); rc == 0 {
			out = h.stdout.String()
		}
		if !strings.Contains(out, grouproll.Text(key)) || !strings.Contains(out, "-member") ||
			!strings.Contains(out, "-transaction") || strings.Contains(out, "-to-sha256") {
			t.Errorf("%s help: %q", verb, out)
		}
	}
	h = newGroupHarness(t)
	if rc := h.run("replace", "-h"); rc != 0 || !strings.Contains(h.stdout.String(), grouproll.Text("depart_transaction")) {
		t.Fatalf("replace help: %q", h.stdout.String())
	}
}

// test_tty_operator_identity_is_recorded: with no --attended-by, the
// attending person is SUDO_USER, else the login name.
func TestCLIAttendedByFallback(t *testing.T) {
	newGroupHarness(t)
	env := map[string]string{"SUDO_USER": "example-operator"}
	groupEnv.getenv = func(k string) string { return env[k] }
	if got := attendedBy(""); got != "example-operator" {
		t.Fatalf("SUDO_USER: %q", got)
	}
	env = map[string]string{}
	if got := attendedBy(""); got != "operator" {
		t.Fatalf("login: %q", got)
	}
	if got := attendedBy("named"); got != "named" {
		t.Fatalf("flag: %q", got)
	}
}

// The probe leaves (region_group_probe_test.py's argv checks and
// test_probe_root_and_attendance_required): root and an unattended run
// are refused first; probe start needs --member and the others
// --transaction (refused before any state, config or provider); with
// their arguments every leaf but status reaches the provider after the
// shared files and isolation, and status builds none. Help names each
// leaf's approved text; the branch alone prints the probe's help.
func TestCLIProbeLeaves(t *testing.T) {
	h := newGroupHarness(t)
	groupEnv.geteuid = func() int { return 0 }
	if rc := h.run("probe start", "--config", h.config, "--member", "i-0123456789abcdef0"); rc != 1 ||
		h.stderr.String() != h.refused("root_refused") || len(h.steps) != 0 {
		t.Fatalf("root: rc %d stderr %q", rc, h.stderr.String())
	}
	h = newGroupHarness(t)
	if rc := h.run("probe start", "--config", h.config, "--member", "i-0123456789abcdef0"); rc != 1 ||
		h.stderr.String() != h.refused("attended_required") || len(h.steps) != 0 {
		t.Fatalf("attended: rc %d stderr %q", rc, h.stderr.String())
	}
	refusals := []struct {
		verb string
		args []string
		key  string
	}{
		{"probe start", nil, "usage"},
		{"probe start", []string{"--transaction", "t"}, ""},
		{"probe resume", nil, "usage"},
		{"probe status", nil, "usage"},
		{"probe abandon", nil, "usage"},
		{"probe close-lost", nil, "usage"},
		{"probe resume", []string{"--member", "i-0123456789abcdef0"}, ""},
	}
	for _, c := range refusals {
		h := newGroupHarness(t)
		args := append([]string{"--config", h.config, "--attended-by", "op"}, c.args...)
		rc := h.run(c.verb, args...)
		if c.key == "" || c.key == "usage" {
			// A flag the leaf does not take, or a required one left out, is a usage error.
			if rc != 2 || len(h.steps) != 0 {
				t.Errorf("%s %v: rc %d stderr %q", c.verb, c.args, rc, h.stderr.String())
			}
			continue
		}
		if rc != 1 || h.stderr.String() != h.refused(c.key) || len(h.steps) != 0 {
			t.Errorf("%s %v: rc %d stderr %q steps %v", c.verb, c.args, rc, h.stderr.String(), h.steps)
		}
	}
	for verb, args := range map[string][]string{
		"probe start": {"--member", "i-0123456789abcdef0"}, "probe resume": {"--transaction", "probe-t"},
		"probe abandon": {"--transaction", "probe-t"}, "probe close-lost": {"--transaction", "probe-t"},
	} {
		h := newGroupHarness(t)
		if err := os.MkdirAll(filepath.Join(groupEnv.getenv("HOME"), ".local", "state", "carlos", "group"), 0o700); err != nil {
			t.Fatal(err)
		}
		rc := h.run(verb, append([]string{"--config", h.config, "--attended-by", "op"}, args...)...)
		want := []string{"shared-files", "isolate example"}
		if rc != 1 || len(h.steps) < 2 || !reflect.DeepEqual(h.steps[:2], want) {
			t.Errorf("%s: rc %d steps %v stderr %q", verb, rc, h.steps, h.stderr.String())
			continue
		}
		if len(h.steps) == 3 && h.stderr.String() != h.refused("api") {
			t.Errorf("%s: stderr %q", verb, h.stderr.String())
		}
	}
	h = newGroupHarness(t)
	if rc := h.run("probe status", "--config", h.config, "--attended-by", "op", "--transaction", "absent"); rc != 1 {
		t.Fatalf("status: rc %d", rc)
	}
	for _, s := range h.steps {
		if s == "provider" {
			t.Fatalf("probe status built a provider: %v", h.steps)
		}
	}
	for verb, key := range map[string]string{"probe start": "probe_probe", "probe resume": "resume",
		"probe status": "status", "probe abandon": "abandon", "probe close-lost": "close-lost"} {
		h := newGroupHarness(t)
		out := ""
		if rc := h.run(verb, "-h"); rc == 0 {
			out = h.stdout.String()
		}
		flag := "-transaction"
		if verb == "probe start" {
			flag = "-member"
		}
		if !strings.HasPrefix(out, grouproll.Text(key)+"\n") || !strings.Contains(out, flag) ||
			strings.Contains(out, "-to-sha256") {
			t.Errorf("%s help: %q", verb, out)
		}
	}
	h = newGroupHarness(t)
	if rc := h.run("probe"); rc != 2 || h.stderr.String() != grouproll.Text("help_probe")+"\n" || len(h.steps) != 0 {
		t.Fatalf("branch: rc %d stderr %q", rc, h.stderr.String())
	}
	h = newGroupHarness(t)
	if rc := h.run("probe", "-h"); rc != 0 || h.stdout.String() != grouproll.Text("help_probe")+"\n" {
		t.Fatalf("branch help: rc %d stdout %q", rc, h.stdout.String())
	}
	h = newGroupHarness(t)
	groupEnv.geteuid = func() int { return 0 }
	if rc := h.run("probe"); rc != 1 || h.stderr.String() != h.refused("root_refused") {
		t.Fatalf("branch as root: rc %d stderr %q", rc, h.stderr.String())
	}
}

// Bare carlos system group, its -h and an unknown verb print the group's
// help (every verb with its line), on any machine.
func TestCLIGroupHelp(t *testing.T) {
	h := newGroupHarness(t)
	if rc := h.run("", "-h"); rc != 0 || h.stderr.Len() != 0 {
		t.Fatalf("-h: rc %d stderr %q", rc, h.stderr.String())
	}
	out := h.stdout.String()
	if !strings.HasPrefix(out, grouproll.Text("help_group")+"\n\n") {
		t.Fatalf("-h: %q", out)
	}
	for _, v := range groupVerbsHelp {
		if !strings.Contains(out, "  "+v.verb+" ") || !strings.Contains(out, grouproll.Text(v.key)+"\n") {
			t.Errorf("-h lacks %s: %q", v.verb, out)
		}
	}
	for _, args := range [][]string{nil, {"zz-unknown"}} {
		h = newGroupHarness(t)
		if rc := h.run("", args...); rc != 2 || h.stdout.Len() != 0 || h.stderr.String() != out || len(h.steps) != 0 {
			t.Errorf("%v: rc %d stderr %q", args, rc, h.stderr.String())
		}
	}
	if !strings.Contains(out, "  role <region> <default|legacy>\n") {
		t.Errorf("-h lacks role: %q", out)
	}
	// Every registered child is in the help.
	for _, c := range systemGroupCommand().Children {
		if !strings.Contains(out, "  "+c.Name+" ") {
			t.Errorf("-h lacks registered %s", c.Name)
		}
	}
	// Help reads and changes nothing, so it prints as root too: the CLI
	// golden does not depend on the machine.
	h = newGroupHarness(t)
	groupEnv.geteuid = func() int { return 0 }
	if rc := h.run("", "-h"); rc != 0 || h.stdout.String() != out {
		t.Fatalf("as root: rc %d stdout %q stderr %q", rc, h.stdout.String(), h.stderr.String())
	}
}

// The registry routes system group probe's five leaves.
func TestCLIProbeRegistry(t *testing.T) {
	var probe *clireg.Node
	for _, n := range systemGroupCommand().Children {
		if n.Name == "probe" {
			probe = n
		}
	}
	if probe == nil || probe.Fallback == nil || probe.Golden.Skip == "" {
		t.Fatalf("probe branch %+v", probe)
	}
	var names []string
	for _, n := range probe.Children {
		if n.Run == nil || n.Audience != clireg.Operator || n.Golden.Skip == "" {
			t.Errorf("leaf %+v", n)
		}
		names = append(names, n.Name)
	}
	if want := []string{"start", "resume", "status", "abandon", "close-lost"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("leaves %v", names)
	}
}
