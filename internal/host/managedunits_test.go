//go:build linux

package host

import (
	"bufio"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/managedboot"
)

// unitTree is a box's unit configuration under a scratch root, read with
// systemd's own drop-in rules (systemd.unit(5)): the unit file from the
// first layer that has it (an instance falls back to its template), then
// every *.conf from <type>.d, each dash-prefix directory, the template's
// and the unit's own .d directory in every layer; one file name is taken
// from the highest-priority layer (/etc over /run), and all are applied in
// lexical order of file name, whatever directory they came from. An empty
// assignment of a list setting resets the list.
type unitTree struct{ root string }

var unitLayers = []string{"etc/systemd/system", "run/systemd/system"}

// templateOf is foo@.service for foo@bar.service, "" for a plain unit.
func templateOf(unit string) string {
	at := strings.IndexByte(unit, '@')
	dot := strings.LastIndexByte(unit, '.')
	if at < 0 || dot < at || at+1 == dot {
		return ""
	}
	return unit[:at+1] + unit[dot:]
}

// dropInDirs is every directory name whose *.conf apply to unit.
func dropInDirs(unit string) []string {
	dot := strings.LastIndexByte(unit, '.')
	typ := unit[dot+1:]
	name := unit[:dot]
	dirs := []string{typ + ".d"}
	base := name
	if at := strings.IndexByte(name, '@'); at >= 0 {
		base = name[:at]
	}
	for i := 0; i < len(base); i++ {
		if base[i] == '-' {
			dirs = append(dirs, base[:i+1]+"."+typ+".d")
		}
	}
	if t := templateOf(unit); t != "" {
		dirs = append(dirs, t+".d")
	}
	return append(dirs, unit+".d")
}

// files is the unit file then its drop-ins, in the order systemd applies them.
func (u unitTree) files(t *testing.T, unit string) []string {
	t.Helper()
	var out []string
	for _, name := range []string{unit, templateOf(unit)} {
		if name == "" || len(out) > 0 {
			continue
		}
		for _, l := range unitLayers {
			p := filepath.Join(u.root, l, name)
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				out = append(out, p)
				break
			}
		}
	}
	byName := map[string]string{}
	for _, dir := range dropInDirs(unit) {
		for i := len(unitLayers) - 1; i >= 0; i-- { // lower priority first, overwritten by higher
			entries, _ := os.ReadDir(filepath.Join(u.root, unitLayers[i], dir))
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".conf") {
					byName[e.Name()] = filepath.Join(u.root, unitLayers[i], dir, e.Name())
				}
			}
		}
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		out = append(out, byName[n])
	}
	return out
}

// list is the effective value of a list setting key in section.
func (u unitTree) list(t *testing.T, unit, section, key string) []string {
	t.Helper()
	var vals []string
	for _, p := range u.files(t, unit) {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		cur := ""
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "[") {
				cur = line
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok || cur != section || strings.TrimSpace(k) != key {
				continue
			}
			if v = strings.TrimSpace(v); v == "" {
				vals = nil
			} else {
				vals = append(vals, strings.Fields(v)...)
			}
		}
		f.Close()
	}
	return vals
}

// conditionMet is systemd's ConditionPathExists= verdict for unit, with
// paths read under the tree's root.
func (u unitTree) conditionMet(t *testing.T, unit string) bool {
	t.Helper()
	// systemd's rule: every plain condition must hold, and if any are
	// triggering ("|" first), at least one of those must (#1981's start
	// marks are a triggering pair).
	triggering, anyTriggered := false, false
	for _, p := range u.list(t, unit, "[Unit]", "ConditionPathExists") {
		trig := strings.HasPrefix(p, "|")
		p = strings.TrimPrefix(p, "|")
		neg := strings.HasPrefix(p, "!")
		_, err := os.Stat(filepath.Join(u.root, strings.TrimPrefix(p, "!")))
		met := (err == nil) != neg
		if trig {
			triggering = true
			anyTriggered = anyTriggered || met
			continue
		}
		if !met {
			return false
		}
	}
	return !triggering || anyTriggered
}

// admissionLast reports whether conds, a unit's effective
// ConditionPathExists list, ends with the admission drop-in's two
// conditions: admitted, and not held (rule 21).
func admissionLast(conds []string) bool {
	n := len(conds)
	return n >= 2 && conds[n-2] == managedboot.AdmittedMarker && conds[n-1] == "!"+managedboot.HeldMarker
}

// managedTree lays out a managed box's unit tree: a declared named unit,
// then bootstrap's install plan over a scratch root, which gates the unit
// set it publishes first. The fake root is managed: its identity is
// answered by a stubbed loader, and its owner is the test's uid.
func managedTree(t *testing.T) (unitTree, string) {
	t.Helper()
	root := t.TempDir()
	etc := filepath.Join(root, "etc")
	stubManagedIdentity(t, root)
	writeFileT(t, filepath.Join(etc, "carlos/named-units.json"), `{"schema":1,"units":[{"host":"api.shop.example.com","app":"shop","unit":"shop-api.service"}]}`)
	if err := bootstrap(root, nil); err != nil {
		t.Fatal(err)
	}
	writeFileT(t, filepath.Join(etc, "systemd/system/shop-api.service"), "[Unit]\nDescription=shop api\n[Service]\nExecStart=/usr/bin/true\n")
	own, _ := unitNames()
	if changed, _, err := managedGateUnitsKnown(root, os.Getuid(), own, nil, nil); err != nil || changed {
		t.Fatalf("bootstrap left the gate incomplete: changed=%v %v", changed, err)
	}
	return unitTree{root: root}, etc
}

// stubManagedIdentity makes root (and only root) a managed box owned by
// the test's uid.
func stubManagedIdentity(t *testing.T, root string) {
	t.Helper()
	prev, prevUID := managedIdentityAt, managedUnitUID
	managedIdentityAt = func(r string) (managedboot.Identity, bool, error) {
		if filepath.Clean(r) == filepath.Clean(root) {
			return managedboot.Identity{Fleet: "shop", Label: "box-1"}, true, nil
		}
		return prev(r)
	}
	managedUnitUID = os.Getuid()
	t.Cleanup(func() { managedIdentityAt, managedUnitUID = prev, prevUID })
}

func writeFileT(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// instanceOf names an instance of a workload template.
func instanceOf(template string) string {
	return strings.Replace(template, "@.", "@shop.example.com.", 1)
}

func TestManagedUnitConditionTree(t *testing.T) {
	tree, etc := managedTree(t)
	run := filepath.Join(tree.root, "run/systemd/system")
	// The platform's runtime and config drop-ins, as their writers name and
	// fill them: generation, rootfs generation, worker, jit, egress allow,
	// config-sync env, capabilities.
	host := "shop.example.com"
	tier := cgroup.Limit{}
	writeFileT(t, filepath.Join(run, instancectl.GenUnitName(host, 3)+".d", instancectl.DropInName), instancectl.GenDropIn(host, 3, tier))
	writeFileT(t, filepath.Join(run, "carlos-instance-rootfs-gen@"+host+"-3.service.d", instancectl.DropInName), instancectl.RootfsGenDropIn(host, 3, tier))
	writeFileT(t, filepath.Join(run, "carlos-instance-rootfs-worker@"+host+".service.d", instancectl.DropInName), instancectl.WorkerDropIn(host, "jobs", tier))
	writeFileT(t, filepath.Join(run, "carlos-instance-rootfs@"+host+".service.d", instancectl.JITDropInName), instancectl.JITDropIn)
	writeFileT(t, filepath.Join(run, "carlos-instance@"+host+".service.d", "50-IPAddressAllow.conf"), "[Service]\nIPAddressAllow=192.0.2.1\n")
	// The gVisor templates ship with an empty ExecStart= that instance
	// control fills per start (50-carlos-gvisor.conf); without one
	// systemd's loader refuses the unit, so give them one here.
	for _, u := range []string{"carlos-instance-gvisor@.service", "carlos-demo-build-gvisor@.service"} {
		writeFileT(t, filepath.Join(run, u+".d", "50-carlos-gvisor.conf"), "[Service]\nExecStart=/bin/true\n")
	}
	writeFileT(t, filepath.Join(etc, "systemd/system/shop-api.service.d", appconfig.DropInFile), "[Service]\nEnvironmentFile=-/etc/carlos/apps/shop-api.env\n")
	writeFileT(t, filepath.Join(etc, "systemd/system/carlos-app@"+host+".service.d", caps.DropInName), "[Service]\nAmbientCapabilities=CAP_NET_BIND_SERVICE\n")
	// An earlier reset, as any drop-in sorting before ours could write: the
	// admission assignment must still be the effective last.
	writeFileT(t, filepath.Join(etc, "systemd/system/carlos-instance@.service.d/50-carlos-reset.conf"), "[Unit]\nConditionPathExists=\n")

	gated := []string{"shop-api.service", instancectl.GenUnitName(host, 3), "carlos-instance-rootfs-gen@" + host + "-3.service"}
	for _, u := range managedboot.WorkloadUnits {
		gated = append(gated, u, instanceOf(u))
	}
	for _, u := range gated {
		conds := tree.list(t, u, "[Unit]", "ConditionPathExists")
		if !admissionLast(conds) {
			t.Errorf("%s: effective ConditionPathExists %v, want the admission marker and the held marker's absence last", u, conds)
		}
		if tree.conditionMet(t, u) {
			t.Errorf("%s: condition met before admission", u)
		}
	}
	var maintenance []string
	for _, u := range managedboot.MaintenanceUnits {
		if _, err := os.Stat(filepath.Join(etc, "systemd/system", u)); err == nil {
			maintenance = append(maintenance, u)
		}
		if slices.Contains(tree.list(t, u, "[Unit]", "ConditionPathExists"), managedboot.AdmittedMarker) {
			t.Errorf("maintenance unit %s carries the admission condition", u)
		}
	}
	if len(maintenance) < 10 {
		t.Fatalf("only %d maintenance units installed: %v", len(maintenance), maintenance)
	}
	// Every unit bootstrap installs is classified one way or the other.
	entries, _ := os.ReadDir(filepath.Join(etc, "systemd/system"))
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasPrefix(n, "carlos") && !strings.HasSuffix(n, ".mount") {
			continue
		}
		if !slices.Contains(managedboot.WorkloadUnits, n) && !slices.Contains(managedboot.MaintenanceUnits, n) {
			t.Errorf("installed unit %s is neither a workload nor a maintenance unit", n)
		}
	}
	// The marker appears: every gated unit's condition is met, with no
	// reload (systemd evaluates conditions at job start).
	if err := os.MkdirAll(filepath.Join(tree.root, managedboot.RootAdmissionDir), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFileT(t, filepath.Join(tree.root, managedboot.AdmittedMarker), "")
	// The inference units carry their own condition too (the vendor key,
	// inference design §5.1): admission alone does not start them.
	inference := map[string]bool{"carlos-inference.service": true, "carlos-inference-litestream.service": true}
	for u := range inference {
		if !slices.Contains(gated, u) {
			t.Errorf("%s is not gated", u)
		}
	}
	for _, u := range gated {
		if met := tree.conditionMet(t, u); met == inference[u] {
			t.Errorf("%s: condition met=%v after admission with no vendor key", u, met)
		}
	}
	// With the key as well, every gated unit's condition is met.
	writeFileT(t, filepath.Join(tree.root, "etc/carlos-inference/vendor-key"), "")
	for _, u := range gated {
		if !tree.conditionMet(t, u) {
			t.Errorf("%s: condition unmet after admission and the vendor key", u)
		}
	}
	// Root's hold (2c-lite, rule 21): the held marker appears and every
	// gated unit's condition is unmet again, with no reload.
	writeFileT(t, filepath.Join(tree.root, managedboot.HeldMarker), "")
	for _, u := range gated {
		if tree.conditionMet(t, u) {
			t.Errorf("%s: condition met on a held box", u)
		}
	}
	if err := os.Remove(filepath.Join(tree.root, managedboot.HeldMarker)); err != nil {
		t.Fatal(err)
	}
	// None of the platform's drop-ins is named like ours, and no Go string
	// outside managedboot writes a Condition directive into a unit.
	for _, n := range []string{instancectl.DropInName, instancectl.JITDropInName, appconfig.DropInFile, caps.DropInName, "50-IPAddressAllow.conf", "60-claim-launch.conf"} {
		if n == managedboot.AdmissionDropInName || n >= managedboot.AdmissionDropInName {
			t.Errorf("platform drop-in %s does not sort before %s", n, managedboot.AdmissionDropInName)
		}
	}
	conditionWitness(t)
	if path, err := exec.LookPath("systemd-analyze"); err == nil {
		// systemd's own loader over the same tree. It evaluates paths on the
		// running host, so only which conditions a unit carries is compared.
		for _, u := range append(gated, maintenance...) {
			out, _ := exec.Command(path, "--root="+tree.root, "condition", "--unit="+u).CombinedOutput()
			has := strings.Contains(string(out), "ConditionPathExists="+managedboot.AdmittedMarker)
			if has != !slices.Contains(maintenance, u) {
				t.Errorf("systemd-analyze condition %s: carries admission=%v:\n%s", u, has, out)
			}
		}
	}
}

// conditionWitness: only managedboot's own sources put a Condition
// directive in a string, so no runtime drop-in can reset or add one.
func conditionWitness(t *testing.T) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`"[^"\n]*Condition[A-Za-z]+=`)
	err = filepath.WalkDir(filepath.Join(root, "internal"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		if filepath.Dir(p) == filepath.Join(root, "internal", "managedboot") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if loc := re.FindIndex(b); loc != nil {
			rel, _ := filepath.Rel(root, p)
			t.Errorf("%s writes a Condition directive: %s", rel, b[loc[0]:loc[1]])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestManagedControlWritable(t *testing.T) {
	tree, etc := managedTree(t)
	check := func(t *testing.T) {
		t.Helper()
		if got := tree.list(t, managedboot.ControlUnit, "[Service]", "ProtectSystem"); len(got) == 0 || got[len(got)-1] != "strict" {
			t.Fatalf("ProtectSystem %v", got)
		}
		paths := tree.list(t, managedboot.ControlUnit, "[Service]", "ReadWritePaths")
		for _, want := range []string{"/run/carlos-control", "/run/systemd/system", managedboot.RootAdmissionDir} {
			if !slices.Contains(paths, want) {
				t.Fatalf("ReadWritePaths %v lacks %s", paths, want)
			}
		}
	}
	check(t)

	// A system update reruns bootstrap's install plan: both drop-in sets
	// survive it.
	if err := bootstrap(tree.root, nil); err != nil {
		t.Fatal(err)
	}
	check(t)
	for _, u := range managedboot.WorkloadUnits {
		if _, err := os.Stat(filepath.Join(etc, "systemd/system", u+".d", managedboot.AdmissionDropInName)); err != nil {
			t.Fatalf("bootstrap lost %s's drop-in: %v", u, err)
		}
	}

	// The root pass restores a lost drop-in and reloads before anything else.
	_ = os.Remove(filepath.Join(etc, "systemd/system", managedboot.ControlUnit+".d", managedboot.ControlDropInName))
	_ = os.Remove(filepath.Join(etc, "systemd/system", "carlos-instance@.service.d", managedboot.AdmissionDropInName))
	var calls []string
	ctl := func(args ...string) (string, error) { calls = append(calls, strings.Join(args, " ")); return "", nil }
	probe := func(args ...string) (string, error) { return "active", nil }
	ensureSystemUnits(etc, filepath.Join(t.TempDir(), "lock"), ctl, probe, t.Logf)
	check(t)
	if _, err := os.Stat(filepath.Join(etc, "systemd/system/carlos-instance@.service.d", managedboot.AdmissionDropInName)); err != nil {
		t.Fatal("the root pass did not restore a workload drop-in")
	}
	if len(calls) < 2 || calls[0] != "daemon-reload" || calls[1] != "try-restart "+managedboot.ControlUnit {
		t.Fatalf("root pass calls %v: want daemon-reload then the control try-restart first", calls)
	}

	t.Run("byo gets none", func(t *testing.T) {
		root := t.TempDir()
		etc := filepath.Join(root, "etc")
		// The real loader answers a non-root-owned fake /etc as a managed box
		// with an error; a BYO box's root-owned /etc without the identity
		// file is "not managed".
		prev := managedIdentityAt
		managedIdentityAt = func(string) (managedboot.Identity, bool, error) { return managedboot.Identity{}, false, nil }
		defer func() { managedIdentityAt = prev }()
		if err := bootstrap(root, nil); err != nil {
			t.Fatal(err)
		}
		own, _ := unitNames()
		if control, err := managedGateUnits(root, own, nil, func() error { t.Fatal("byo reloaded"); return nil }); control || err != nil {
			t.Fatalf("byo: control=%v %v", control, err)
		}
		ensureSystemUnits(etc, filepath.Join(t.TempDir(), "lock"), ctl, probe, t.Logf)
		matches, _ := filepath.Glob(filepath.Join(etc, "systemd/system/*.d", "*managed*"))
		if len(matches) != 0 {
			t.Fatalf("byo box got managed drop-ins: %v", matches)
		}
	})
	t.Run("named unit before its declaration", func(t *testing.T) {
		prev := namedUnitRoot
		namedUnitRoot = tree.root
		defer func() { namedUnitRoot = prev }()
		reloads := 0
		raw := []byte(`{"schema":1,"units":[{"host":"jobs.shop.example.com","app":"shop","unit":"shop-jobs.service"}]}`)
		if err := managedNamedUnitDropIns(raw, func() error { reloads++; return nil }); err != nil {
			t.Fatal(err)
		}
		if reloads != 1 || !slices.Contains(tree.list(t, "shop-jobs.service", "[Unit]", "ConditionPathExists"), managedboot.AdmittedMarker) {
			t.Fatalf("named unit drop-in: reloads=%d", reloads)
		}
		for _, unit := range []string{"carlos-edge.service", "carlos-instance-.service", "carlos-.service"} {
			bad := []byte(`{"schema":1,"units":[{"host":"edge.shop.example.com","app":"shop","unit":"` + unit + `"}]}`)
			if err := managedNamedUnitDropIns(bad, func() error { return nil }); err == nil {
				t.Fatalf("%s was accepted as a named unit", unit)
			}
			if _, err := os.Lstat(filepath.Join(etc, "systemd/system", unit+".d")); err == nil {
				t.Fatalf("a refused named unit %s wrote its drop-in directory", unit)
			}
		}
	})
}
