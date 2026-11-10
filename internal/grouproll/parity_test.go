//go:build linux || darwin

package grouproll

import (
	"bufio"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The parity ledger (spec §10.4): every test of the Python roll, held and
// probe suites (testdata/python-tests.txt, frozen at the port's merge, with
// the floor branch's held tests marked held-floor) has a row in
// testdata/parity-ledger.tsv naming the Go tests that cover it, or a reason
// it does not apply that cites a deviation of spec §7 (V1-V11) or a
// controller ruling. Every Go test a row names must exist.

// ledgerPackages are the directories a ledger row's Go test may live in,
// by the prefix it is named with ("" is this package).
var ledgerPackages = map[string]string{
	"":             ".",
	"grouprollaws": "../grouprollaws",
	"main":         "../..",
	"release":      "../release",
}

// pythonSuites are python-tests.txt's sources read from this branch.
var pythonSuites = map[string]string{
	"roll":  "../../scripts/region_group_roll_test.py",
	"held":  "../../scripts/region_group_held_test.py",
	"probe": "../../scripts/region_group_probe_test.py",
}

var (
	ledgerReason = regexp.MustCompile(`^(V([1-9]|1[01]): |ruling: )`)
	goTestFunc   = regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]*)\(\w+ \*testing\.T\) \{`)
	pyClass      = regexp.MustCompile(`^class (\w+)`)
	pyTest       = regexp.MustCompile(`^    def (test_\w+)\(`)
	pyTableRow   = regexp.MustCompile(`^\s+\("(\w+)", `)
)

type ledgerRow struct {
	source, python, status, note string
	goTests                      []string
	line                         int
}

func readTSV(t *testing.T, path string, columns int) [][]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rows [][]string
	s := bufio.NewScanner(f)
	for n := 1; s.Scan(); n++ {
		fields := strings.Split(s.Text(), "\t")
		if len(fields) != columns {
			t.Fatalf("%s:%d: %d fields, want %d", path, n, len(fields), columns)
		}
		rows = append(rows, fields)
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

// goTests lists the top-level Go tests declared in dir's test files.
func goTests(t *testing.T, dir string) map[string]bool {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no test files in %s: %v", dir, err)
	}
	out := map[string]bool{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range goTestFunc.FindAllSubmatch(b, -1) {
			out[string(m[1])] = true
		}
	}
	return out
}

// pythonTestNames is scripts/grouproll-golden/python_tests.py's reading of
// one suite: Class.test_name for each test method, and the roll suite's
// classify table rows as ClassifyTests.test_table_<row>.
func pythonTestNames(body string) []string {
	var out []string
	class, table := "", false
	for _, line := range strings.Split(body, "\n") {
		switch {
		case strings.HasPrefix(line, "CLASSIFY_ROWS = ["):
			table = true
		case table && strings.HasPrefix(line, "]"):
			table = false
		case table:
			if m := pyTableRow.FindStringSubmatch(line); m != nil {
				out = append(out, "ClassifyTests.test_table_"+m[1])
			}
		}
		if m := pyClass.FindStringSubmatch(line); m != nil {
			class = m[1]
		} else if strings.HasPrefix(line, "def ") {
			class = ""
		} else if m := pyTest.FindStringSubmatch(line); m != nil && class != "" {
			out = append(out, class+"."+m[1])
		}
	}
	return out
}

func TestParityLedgerComplete(t *testing.T) {
	listed := map[[2]string]bool{}
	for _, f := range readTSV(t, filepath.Join("testdata", "python-tests.txt"), 2) {
		key := [2]string{f[0], f[1]}
		if listed[key] {
			t.Errorf("python-tests.txt lists %s %s twice", f[0], f[1])
		}
		listed[key] = true
	}

	// While the Python suites exist, they hold no test the list lacks.
	for source, path := range pythonSuites {
		body, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		names := pythonTestNames(string(body))
		if len(names) == 0 {
			t.Fatalf("%s: no tests found", path)
		}
		for _, name := range names {
			if !listed[[2]string{source, name}] {
				t.Errorf("%s holds %s, which python-tests.txt lacks: add it and its ledger row", path, name)
			}
		}
	}

	tests := map[string]map[string]bool{}
	for prefix, dir := range ledgerPackages {
		tests[prefix] = goTests(t, dir)
	}
	rows := readTSV(t, filepath.Join("testdata", "parity-ledger.tsv"), 5)
	if strings.Join(rows[0], "\t") != "source\tpython\tstatus\tgo\tnote" {
		t.Fatalf("ledger header %v", rows[0])
	}
	seen := map[[2]string]bool{}
	counts := map[string]int{}
	for i, f := range rows[1:] {
		r := ledgerRow{source: f[0], python: f[1], status: f[2], note: f[4], goTests: strings.Fields(f[3]), line: i + 2}
		key := [2]string{r.source, r.python}
		switch {
		case !listed[key]:
			t.Errorf("ledger:%d: %s %s is not in python-tests.txt", r.line, r.source, r.python)
		case seen[key]:
			t.Errorf("ledger:%d: %s %s has a second row", r.line, r.source, r.python)
		}
		seen[key] = true
		counts[r.status]++
		switch r.status {
		case "ported":
			if len(r.goTests) == 0 {
				t.Errorf("ledger:%d: %s is ported but names no Go test", r.line, r.python)
			}
		case "does-not-apply":
			if len(r.goTests) != 0 || !ledgerReason.MatchString(r.note) {
				t.Errorf("ledger:%d: %s does not apply: it needs a reason citing V1-V11 or a ruling, and no Go test", r.line, r.python)
			}
		default:
			t.Errorf("ledger:%d: status %q", r.line, r.status)
		}
		for _, name := range r.goTests {
			prefix, test, ok := strings.Cut(name, ".")
			if !ok {
				prefix, test = "", name
			}
			test, _, _ = strings.Cut(test, "/")
			if tests[prefix] == nil || !tests[prefix][test] {
				t.Errorf("ledger:%d: %s names %s, which does not exist", r.line, r.python, name)
			}
		}
	}
	for key := range listed {
		if !seen[key] {
			t.Errorf("python-tests.txt's %s %s has no ledger row", key[0], key[1])
		}
	}
	t.Logf("%d Python tests: %v", len(listed), counts)
}

// Ledger gaps: Python tests no earlier task ported.

// test_fixtures_contain_no_live_identifiers: the copied live fixtures hold
// only placeholder identifiers and documentation addresses.
func TestFixturesContainNoLiveIdentifiers(t *testing.T) {
	forbidden := []string{"640012953448", "carlos-dev", "oncarlos.com", "172.31.", "fe80::"}
	instances := map[string]bool{"i-0123456789abcdef0": true, "i-0fedcba9876543210": true,
		"i-11111111111111111": true, "i-22222222222222222": true}
	boxes := map[string]bool{"g-00000000000000000000": true, "g-11111111111111111111": true}
	instance := regexp.MustCompile(`\bi-[0-9a-f]{8,17}\b`)
	box := regexp.MustCompile(`\bg-[0-9a-f]{20}\b`)
	address := regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
	files := 0
	err := filepath.WalkDir(filepath.Join("testdata", "live"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files++
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		body := d.Name() + string(b)
		for _, v := range forbidden {
			if strings.Contains(body, v) {
				t.Errorf("%s holds %q", path, v)
			}
		}
		for _, v := range instance.FindAllString(body, -1) {
			if !instances[v] {
				t.Errorf("%s holds instance %s", path, v)
			}
		}
		for _, v := range box.FindAllString(body, -1) {
			if !boxes[v] {
				t.Errorf("%s holds box %s", path, v)
			}
		}
		for _, v := range address.FindAllString(body, -1) {
			if !strings.HasPrefix(v, "192.0.2.") && !strings.HasPrefix(v, "198.51.100.") && !strings.HasPrefix(v, "203.0.113.") {
				t.Errorf("%s holds address %s", path, v)
			}
		}
		return nil
	})
	if err != nil || files == 0 {
		t.Fatalf("walked %d fixtures: %v", files, err)
	}
}

// test_fake_status_preserves_live_permit_shape: the fake's status keeps
// the live permit section's fields through permit, apply and revoke.
func TestFakeStatusPreservesLivePermitShape(t *testing.T) {
	f := newFake(t, 2)
	f.states[fakeIID], f.tg[fakeIID] = "Standby", "unused"
	f.minimum, f.desired = 1, 1
	permit := map[string]any{"v": int64(1), "transaction": "example", "action": "apply",
		"expires": f.now.Unix() + 3600, "old_sha256": oldSHA, "new_sha256": newSHA, "phase": "mutation",
		"allow_rollback": true}
	want := sortedKeys(liveStatus(t)["permit"].(map[string]any))
	for _, verb := range []string{"permit", "apply", "revoke"} {
		a := BoxArgs{}
		if verb == "permit" {
			a.Permit = permit
		}
		if _, err := f.Run(bg, fakeIID, verb, a, nil); err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		r, err := f.Run(bg, fakeIID, "status", BoxArgs{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := sortedKeys(r.Value.(map[string]any)["permit"].(map[string]any))
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("after %s the permit fields are %v, want %v", verb, got, want)
		}
	}
}

// test_remote_shell_preserves_permit_bytes: the framed permit command,
// run by /bin/sh against fixture executables only (an id that answers 0
// and a carlos that echoes its stdin), hands the box the permit's exact
// bytes. No root verb or /opt file is touched.
func TestRemoteShellPreservesPermitBytes(t *testing.T) {
	root := t.TempDir()
	must(t, os.WriteFile(filepath.Join(root, "id"), []byte("#!/bin/sh\nprintf '0\\n'\n"), 0o700))
	binary := filepath.Join(root, "carlos")
	must(t, os.WriteFile(binary, []byte("#!/bin/sh\ncat\n"), 0o700))
	permit := map[string]any{"transaction": "example", "old_sha256": oldSHA, "new_sha256": newSHA}
	command, err := RemoteCommand("permit", BoxArgs{Permit: permit}, "nonce")
	must(t, err)
	// The command ends with the script as one shlex.quote word.
	i := strings.Index(command, " /bin/sh -c '")
	if i < 0 || !strings.HasSuffix(command, "'") {
		t.Fatalf("command %q", command)
	}
	quoted := command[i+len(" /bin/sh -c '") : len(command)-1]
	script := strings.ReplaceAll(quoted, `'"'"'`, `'`)
	script = strings.ReplaceAll(script, carlosBinary, shellQuote(binary))
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Env = []string{"PATH=" + root + ":/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	body, err := pythonEncoded(permit)
	must(t, err)
	if !strings.Contains(string(out), string(body)) || !strings.Contains(string(out), "nonce:END:0") {
		t.Fatalf("output %q lacks the permit %s or the frame", out, body)
	}
}
