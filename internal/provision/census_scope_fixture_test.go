package provision

// The census's scope (C2) on a fixture module shaped like the platform: a
// root binary at the module root, a console binary in cmd/console, root's
// units embedded by internal/host, an arm64-only file and embed, and
// files built only for other systems.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func scopeFiles() map[string]string {
	return map[string]string{
		"go.mod": "module fixture/root\n\ngo 1.24\n",
		"main.go": `package main

import (
	"os"

	"fixture/root/internal/host"
)

func main() {
	host.Setup()
	if len(os.Args) > 1 {
		host.RunAdopt()
	}
}
`,
		"cmd/console/main.go":                      "package main\n\nimport \"fixture/root/internal/console\"\n\nfunc main() { console.Serve() }\n",
		"internal/host/units/carlos-adopt.service": "[Service]\nExecStart=/opt/carlos/carlos adopt\n",
		"internal/host/units/carlos-edge.service":  "[Service]\nUser=carlos\nExecStart=/opt/carlos/carlos agent\n",
		"internal/host/host.go": `package host

import (
	"embed"
	"os"

	"fixture/root/internal/helper"
	_ "fixture/root/internal/initpkg"
)

//go:embed units/*.service
var units embed.FS

func Setup() { _ = units }

func RunAdopt() {
	readConfig()
	helper.Load()
}

func readConfig() { os.ReadFile("/data/config") }

func agentRead() { os.ReadFile("/data/agent") }

var _ = initValue()

func initValue() int { return 1 }
`,
		"internal/host/history.go":      "package host\n\nimport \"fixture/root/internal/safefile\"\n\nfunc readHistory() { safefile.ReadFile(\"/data/history\") }\n",
		"internal/host/arch_arm64.go":   "package host\n\nimport (\n\t_ \"embed\"\n\t\"os\"\n)\n\n//go:embed arm64.txt\nvar armData string\n\nfunc init() {\n\tos.ReadFile(\"/data/arm\")\n\t_ = armData\n}\n",
		"internal/host/arm64.txt":       "arm\n",
		"internal/host/other_darwin.go": "package host\n\nimport \"os\"\n\nfunc darwinOnly() { os.ReadFile(\"/data/darwin\") }\n",
		"internal/host/run.sh":          "cat /data/host\n",
		"internal/initpkg/init.go":      "package initpkg\n\nimport \"os\"\n\nvar v = varRead()\n\nfunc varRead() int {\n\tos.ReadFile(\"/data/var\")\n\treturn 1\n}\n",
		"internal/helper/helper.go":     "package helper\n\nimport \"os\"\n\nfunc Load() { os.ReadFile(\"/data/helper\") }\n",
		"internal/safefile/safefile.go": "package safefile\n\nimport \"os\"\n\nfunc ReadFile(p string) ([]byte, error) { return os.ReadFile(p) }\n",
		"internal/console/console.go": `package console

import (
	_ "embed"
	"os"
)

//go:embed templates/page.html
var page string

func Serve() { consoleRead() }

func consoleRead() {
	os.ReadFile("/data/console")
	_ = page
}
`,
		"internal/console/templates/page.html": "<p>hello</p>\n",
		"scripts/tool.sh":                      "cat /data/tool\n",
		"infra/modules/box/main.tf":            "resource \"null\" \"x\" {}\n",
	}
}

func scopeTree(t *testing.T) string {
	t.Helper()
	t.Setenv("GOFLAGS", "-buildvcs=false")
	root := t.TempDir()
	writeTree(t, root, scopeFiles())
	return root
}

func scopedTree(t *testing.T, root string) rootReadScan {
	t.Helper()
	got, err := rootReadScoped(root)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// editFile replaces old with new in one file of a fixture tree.
func editFile(t *testing.T, root, file, old, new string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(file))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), old) {
		t.Fatalf("%s has no %q", file, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCensusScopedScan(t *testing.T) {
	root := scopeTree(t)
	got := scopedTree(t, root)
	for _, k := range []string{
		"internal/host/host.go:readConfig", "internal/host/host.go:agentRead",
		"internal/initpkg/init.go:varRead", "internal/helper/helper.go:Load", "internal/safefile/safefile.go:ReadFile",
		"internal/host/arch_arm64.go:init", "internal/host/arm64.txt:external",
		"internal/host/units/carlos-edge.service:external", "internal/host/units/carlos-adopt.service:external",
		"internal/host/run.sh:external", "infra/modules/box/main.tf:external",
	} {
		if !rootReadScanned(got, k) {
			t.Errorf("%s not scanned", k)
		}
	}
	for _, k := range []string{
		"internal/console/console.go:consoleRead", "internal/console/templates/page.html:external",
		"cmd/console/main.go:main", "internal/host/other_darwin.go:darwinOnly", "scripts/tool.sh:external",
	} {
		if rootReadScanned(got, k) {
			t.Errorf("%s scanned, but the root binary does not hold it", k)
		}
	}
	if !got.Outside["internal/console/console.go:consoleRead"] || got.Outside["internal/host/host.go:readConfig"] {
		t.Errorf("outside: %v", got.Outside)
	}
	var dirs []string
	for d := range got.Coverage {
		dirs = append(dirs, d)
	}
	if joined := strings.Join(sortedStrings(dirs), " "); joined != ". infra/modules/box internal/helper internal/host internal/host/units internal/initpkg internal/safefile" {
		t.Errorf("envelopes: %s", joined)
	}
	if errs, err := checkRootScopeIsBinary(root, got); err != nil || len(errs) != 0 {
		t.Fatalf("guard: %v %v", errs, err)
	}
}

// The guard fails when a package or an embed of the root binary has no
// place in the census.
func TestCensusScopeGuard(t *testing.T) {
	root := scopeTree(t)
	got := scopedTree(t, root)
	missing := got
	missing.Coverage = cloneMap(got.Coverage)
	delete(missing.Coverage, "internal/safefile")
	if errs, _ := checkRootScopeIsBinary(root, missing); !containsPrefix(errs, "the root binary (linux/amd64) links internal/safefile") {
		t.Errorf("a package with no envelope: %v", errs)
	}
	unprinted := got
	unprinted.Entries = nil
	for _, e := range got.Entries {
		if e.File != "internal/host/arm64.txt" {
			unprinted.Entries = append(unprinted.Entries, e)
		}
	}
	if errs, _ := checkRootScopeIsBinary(root, unprinted); !containsPrefix(errs, "internal/host embeds internal/host/arm64.txt (linux/arm64)") {
		t.Errorf("an arm64 embed with no unit: %v", errs)
	}
	extra := got
	extra.Entries = append(append([]rootReadEntry(nil), got.Entries...), rootReadEntry{"internal/console/console.go", "consoleRead", "file:ReadFile@1", strings.Repeat("a", 64)})
	if errs, _ := checkRootScopeIsBinary(root, extra); !containsPrefix(errs, "census Go units in internal/console") {
		t.Errorf("a unit outside the binary: %v", errs)
	}
}

const readConfigUnit = "internal/host/host.go:readConfig"

// A package the root binary stops linking, still in the tree, has left the
// census's scope: an approval, written like a removal, that holds while it
// stays out; a hand row re-admits a unit that comes back.
func TestCensusLeftPackageIsAnApproval(t *testing.T) {
	root := scopeTree(t)
	inv, seal := inventoryOf(scopedTree(t, root), "internal/helper/helper.go:Load")
	editFile(t, root, "internal/host/host.go", "\t\"fixture/root/internal/helper\"\n", "")
	editFile(t, root, "internal/host/host.go", "\thelper.Load()\n", "")
	got := scopedTree(t, root)
	classes := classesOf(classifyRootReads(got, inv, seal))
	if classes["internal/helper/helper.go:Load"] != censusLeft || classes["internal/helper"] != censusLeft || classes["internal/host"] != censusEnvelope {
		t.Fatalf("classes %v", classes)
	}
	if censusNewDisposition(censusLeft) {
		t.Fatal("left keeps its disposition")
	}
	p, err := proposeRootReads(got, inv, seal, "drop-helper", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"@removed\tinternal/helper/helper.go\tLoad\tH3\tcensus-ruling-drop-helper;left;basis=", "@coverage\tinternal/helper\tleft\n"} {
		if !strings.Contains(p.Overlay, want) {
			t.Fatalf("overlay lacks %q:\n%s", want, p.Overlay)
		}
	}
	if !strings.Contains(p.Card, "Left the census's scope") {
		t.Fatalf("card:\n%s", p.Card)
	}
	after := cloneRootReadInventory(inv)
	if err := loadRootReadInventory(writeOverlay(t, p.Overlay), &after, true); err != nil {
		t.Fatal(err)
	}
	if errs := censusDiscrepancies(got, after, p.Seal); len(errs) != 0 || p.Seal != seal {
		t.Fatalf("after the overlay: %v", errs)
	}

	// Linked again with no row: a new unit and an unpinned envelope.
	editFile(t, root, "internal/host/host.go", "\t_ \"fixture/root/internal/initpkg\"\n", "\t\"fixture/root/internal/helper\"\n\t_ \"fixture/root/internal/initpkg\"\n")
	editFile(t, root, "internal/host/host.go", "\treadConfig()\n", "\treadConfig()\n\thelper.Load()\n")
	back := scopedTree(t, root)
	if classes := classesOf(classifyRootReads(back, after, p.Seal)); classes["internal/helper/helper.go:Load"] != censusNew {
		t.Fatalf("back in scope: %v", classes)
	}
	// A hand row re-admits it: unchanged, the row alone, its freeze holds.
	row := inv.Entries["internal/helper/helper.go:Load"]
	readmit := strings.Join([]string{row.File, row.Unit, row.Class, row.Task, row.Basis, row.Kinds, row.Digest}, "\t") +
		"\n@coverage\tinternal/helper\t" + back.Coverage["internal/helper"] + "\n@coverage\tinternal/host\t" + back.Coverage["internal/host"] + "\n"
	again := cloneRootReadInventory(after)
	if err := loadRootReadInventory(writeOverlay(t, readmit), &again, true); err != nil {
		t.Fatal(err)
	}
	if errs := censusDiscrepancies(back, again, p.Seal); len(errs) != 0 {
		t.Fatalf("re-admitted: %v", errs)
	}
	for name, body := range map[string]string{"in the base": "@coverage\tinternal/helper\tleft\n", "unknown": "@coverage\tinternal/never\tleft\n"} {
		inv, _ := inventoryOf(back)
		if err := loadRootReadInventory(writeOverlay(t, body), &inv, name != "in the base"); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

// J4 narrowed (C2): a surviving row in the census's scope keeps its caller
// and witness checks; a row out of scope is reported and not checked.
func TestPlan14J4ChecksRowsInScope(t *testing.T) {
	row := func(file, unit string) classifiedRootRead {
		return classifiedRootRead{rootReadEntry: rootReadEntry{File: file, Unit: unit}, Class: "authority", Task: "A,J4"}
	}
	in, out := row("internal/host/a.go", "Root"), row("internal/console/b.go", "Door")
	rows := map[string]classifiedRootRead{"internal/host/a.go:Root": in, "internal/console/b.go:Door": out}
	inScope := func(key string) bool { return key == "internal/host/a.go:Root" }
	failures, report := checkInputRows(rows, map[string]string{}, map[string]bool{}, inScope)
	if !containsPrefix(failures, "internal/host/a.go:Root: no production caller") || !containsPrefix(failures, "family A missing") {
		t.Fatalf("a row in scope escaped its checks: %v", failures)
	}
	if containsPrefix(failures, "internal/console/b.go:Door") {
		t.Fatalf("a row out of scope was checked: %v", failures)
	}
	if !containsPrefix(report, "left-scope\tinternal/console/b.go\tDoor") || !containsPrefix(report, "enabled\tinternal/host/a.go\tRoot") {
		t.Fatalf("report: %v", report)
	}
}
