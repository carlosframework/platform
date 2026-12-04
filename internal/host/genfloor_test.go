package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The storage generations activation floor (genfloor.go): the PROXY
// protocol guard's tests, on the generations switch and its sticky record.

// generationsFeatureLine is what a build at the floor prints for
// `version --json`.
const generationsFeatureLine = `{"version":"v9","features":["ingress-proxy-v2","replica-generations-1"]}` + "\n"

// writeHostEnvLines writes host.env under etcDir with the given lines.
func writeHostEnvLines(t *testing.T, etcDir string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(etcDir, "carlos"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "CARLOS_REGION=ie\n"
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(filepath.Join(etcDir, "carlos", "host.env"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// armGenerations sets the box's storage-generations switch in host.env.
func armGenerations(t *testing.T, etcDir, value string) {
	t.Helper()
	writeHostEnvLines(t, etcDir, "CARLOS_HA_GENERATIONS="+value)
}

// assertMarked: the sticky record is there, 0600, with its body.
func assertMarked(t *testing.T, etcDir string) {
	t.Helper()
	path := generationsFloorMarkerPath(etcDir)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		t.Fatalf("sticky record %s: %v %v", path, st, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "replica-generations-1\n" {
		t.Fatalf("sticky record body %q", b)
	}
}

// assertStageRefused: apply refused the staged candidate with the
// generations refusal, and the box is as it was.
func assertStageRefused(t *testing.T, f *applyFixture, req systemRequest, before []byte) {
	t.Helper()
	staged := filepath.Join(f.a.stagingDir(), "carlos")
	want := (&generationsFeatureRefusal{binary: staged}).Error()
	r := f.result()
	if r == nil || r.Outcome != systemOutcomeRefused || !r.matches("stable", "v2", req.PromotedAt) || !strings.Contains(r.Reason, want) {
		t.Fatalf("result = %+v, want refused with %q", r, want)
	}
	if after, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); string(after) != string(before) {
		t.Fatal("the running binary changed")
	}
	if _, err := os.Stat(systemPrevPath(f.a.optDir)); !os.IsNotExist(err) {
		t.Fatalf("carlos.prev written: %v", err)
	}
	if j, _ := readSystemJournal(f.a.optDir); j != nil {
		t.Fatalf("journal written: %+v", j)
	}
	if f.called("systemctl") {
		t.Fatalf("the refusal touched systemd: %v", f.calls)
	}
}

func TestGenerationsFeatureRefusalText(t *testing.T) {
	got := (&generationsFeatureRefusal{binary: "/opt/carlos/carlos.prev"}).Error()
	want := "this box serves region HA storage generations (CARLOS_HA_GENERATIONS is or was on); /opt/carlos/carlos.prev does not, so it cannot run here. Roll forward, or to a build at or above the first one with replica-generations-1."
	if got != want {
		t.Fatalf("refusal %q", got)
	}
}

func TestGenerationsGuardArmed(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "CARLOS_HA_GENERATIONS" {
				return v
			}
			return ""
		}
	}
	file := func(v string, err error) func() (func(string) string, error) {
		return func() (func(string) string, error) { return env(v), err }
	}
	marked := func(m bool, err error) func() (bool, error) { return func() (bool, error) { return m, err } }
	for _, tc := range []struct {
		name     string
		getenv   func(string) string
		read     func() (func(string) string, error)
		marked   func() (bool, error)
		want     bool
		recorded bool
	}{
		{"nothing", nil, nil, nil, false, false},
		{"never on", env(""), file("", nil), marked(false, nil), false, false},
		{"0", env("0"), file("0", nil), marked(false, nil), false, false},
		{"off", env("off"), file(" off ", nil), marked(false, nil), false, false},
		{"on in the environment", env("on"), file("", nil), marked(false, nil), true, true},
		{"fast on disk", env(""), file("fast", nil), marked(false, nil), true, true},
		// Fail closed: a value the activator reads as off still arms.
		{"a mistyped value", env("yes"), file("", nil), marked(false, nil), true, true},
		{"host.env unreadable", env(""), file("", errors.New("permission denied")), marked(false, nil), true, false},
		// Sticky: the switch was removed, the record stays.
		{"switch removed, record there", env(""), file("", nil), marked(true, nil), true, false},
		{"record unreadable", env(""), file("", nil), marked(false, errors.New("permission denied")), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorded := false
			record := func() error { recorded = true; return errors.New("read-only") }
			if got := generationsGuardArmed(tc.getenv, tc.read, tc.marked, record); got != tc.want {
				t.Fatalf("armed = %v, want %v", got, tc.want)
			}
			if recorded != tc.recorded {
				t.Fatalf("recorded = %v, want %v", recorded, tc.recorded)
			}
		})
	}
}

func TestRecordGenerationsFloor(t *testing.T) {
	etc := t.TempDir()
	// No <etc>/carlos: nothing is created.
	if err := recordGenerationsFloor(etc); err == nil {
		t.Fatal("recorded without <etc>/carlos")
	}
	if _, err := os.Lstat(filepath.Join(etc, "carlos")); !os.IsNotExist(err) {
		t.Fatalf("<etc>/carlos created: %v", err)
	}
	os.MkdirAll(filepath.Join(etc, "carlos"), 0o755)
	if err := recordGenerationsFloor(etc); err != nil {
		t.Fatal(err)
	}
	assertMarked(t, etc)
	// Again: left as it is.
	if err := recordGenerationsFloor(etc); err != nil {
		t.Fatal(err)
	}
	// A symlink at the path is left alone and counts.
	other := t.TempDir()
	os.MkdirAll(filepath.Join(other, "carlos"), 0o755)
	target := filepath.Join(other, "elsewhere")
	if err := os.Symlink(target, generationsFloorMarkerPath(other)); err != nil {
		t.Fatal(err)
	}
	if err := recordGenerationsFloor(other); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("the symlink was followed: %v", err)
	}
	if m, err := generationsFloorMarked(generationsFloorMarkerPath(other)); !m || err != nil {
		t.Fatalf("marked = %v, %v", m, err)
	}
}

// TestNoteGenerationsSwitch: the adopt pass records the sticky record when
// the switch is on, nothing otherwise, and logs a failure.
func TestNoteGenerationsSwitch(t *testing.T) {
	var logged []string
	logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	etc := t.TempDir()
	os.MkdirAll(filepath.Join(etc, "carlos"), 0o755)
	noteGenerationsSwitch(etc, envOf(map[string]string{"CARLOS_HA_GENERATIONS": "0"}), logf)
	if m, _ := generationsFloorMarked(generationsFloorMarkerPath(etc)); m || len(logged) != 0 {
		t.Fatalf("switch off: marked %v, logged %q", m, logged)
	}
	noteGenerationsSwitch(etc, envOf(map[string]string{"CARLOS_HA_GENERATIONS": "on"}), logf)
	assertMarked(t, etc)
	missing := filepath.Join(t.TempDir(), "absent")
	noteGenerationsSwitch(missing, envOf(map[string]string{"CARLOS_HA_GENERATIONS": "fast"}), logf)
	if len(logged) != 1 || !strings.HasPrefix(logged[0], "ALERT: storage generations floor: cannot record "+generationsFloorMarkerPath(missing)+": ") {
		t.Fatalf("logged %q", logged)
	}
}

// TestStageRefusesBinaryWithoutGenerationsFeature: with the switch on,
// apply (and so a fixed box's rollback to an older release, which arrives
// as an apply) refuses a candidate that does not report
// replica-generations-1, including one from the PROXY protocol era that
// reports only ingress-proxy-v2, and keeps the running binary. Seeing the
// switch, the guard records the sticky record.
func TestStageRefusesBinaryWithoutGenerationsFeature(t *testing.T) {
	for name, answer := range map[string]func(string) (string, bool){
		"no features list": noFeatures,
		"PROXY protocol only": func(string) (string, bool) {
			return `{"version":"v2","features":["ingress-proxy-v2"]}`, true
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, req := applyHappy(t)
			armGenerations(t, f.a.etcDir, "on")
			answerVersionJSON(f, answer)
			before, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
			if err := f.a.Run(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			assertStageRefused(t, f, req, before)
			if !f.called("run carlos version --json") {
				t.Fatalf("the candidate was not asked: %v", f.calls)
			}
			assertMarked(t, f.a.etcDir)
		})
	}
}

// TestStageAllowsBinaryWithGenerationsFeature: a candidate at the floor
// installs on a box with the switch on.
func TestStageAllowsBinaryWithGenerationsFeature(t *testing.T) {
	f, req := applyHappy(t)
	armGenerations(t, f.a.etcDir, "fast")
	staged := filepath.Join(f.a.stagingDir(), "carlos")
	answerVersionJSON(f, func(name string) (string, bool) { return generationsFeatureLine, name == staged })
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || !r.matches("stable", "v2", req.PromotedAt) {
		t.Fatalf("result = %+v", r)
	}
}

// TestStageWithBothGuardsNamesTheMissingFeature: a box armed for PROXY
// protocol and generations needs both, and the refusal names the one the
// candidate lacks.
func TestStageWithBothGuardsNamesTheMissingFeature(t *testing.T) {
	for _, tc := range []struct {
		features string
		want     func(string) error
	}{
		{`["replica-generations-1"]`, func(b string) error { return &proxyFeatureRefusal{binary: b} }},
		{`["ingress-proxy-v2"]`, func(b string) error { return &generationsFeatureRefusal{binary: b} }},
	} {
		t.Run(tc.features, func(t *testing.T) {
			f, _ := applyHappy(t)
			writeHostEnvLines(t, f.a.etcDir, "CARLOS_INGRESS_PROXY_SOURCES=10.0.1.5", "CARLOS_HA_GENERATIONS=on")
			answerVersionJSON(f, func(string) (string, bool) { return `{"features":` + tc.features + `}`, true })
			if err := f.a.Run(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			want := tc.want(filepath.Join(f.a.stagingDir(), "carlos")).Error()
			if r := f.result(); r == nil || r.Outcome != systemOutcomeRefused || !strings.Contains(r.Reason, want) {
				t.Fatalf("result = %+v, want %q", r, want)
			}
		})
	}
}

// TestGenerationsFloorIsSticky: once a root pass has seen the switch on,
// removing it from host.env does not lift the floor; the same candidate
// is still refused.
func TestGenerationsFloorIsSticky(t *testing.T) {
	t.Run("recorded by the adopt pass", func(t *testing.T) {
		f, req := applyHappy(t)
		armGenerations(t, f.a.etcDir, "on")
		noteGenerationsSwitch(f.a.etcDir, envOf(map[string]string{"CARLOS_HA_GENERATIONS": "on"}), t.Logf)
		writeHostEnvLines(t, f.a.etcDir) // the switch removed
		answerVersionJSON(f, noFeatures)
		before, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
		if err := f.a.Run(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		assertStageRefused(t, f, req, before)
	})
	t.Run("recorded by the guard", func(t *testing.T) {
		f, _ := applyHappy(t)
		armGenerations(t, f.a.etcDir, "on")
		if !f.a.generationsArmedHere() {
			t.Fatal("not armed with the switch on")
		}
		armGenerations(t, f.a.etcDir, "0") // the switch turned off
		if !f.a.generationsArmedHere() {
			t.Fatal("the switch's removal lifted the floor")
		}
		answerVersionJSON(f, noFeatures)
		if err := f.a.requireFeatures(context.Background(), systemBinaryPath(f.a.optDir)); !errors.As(err, new(*generationsFeatureRefusal)) {
			t.Fatalf("requireFeatures = %v", err)
		}
	})
}

// TestGenerationsFloorNeverOnUnaffected: a box that never had the switch
// on (unset, 0 or off) installs as it always has: nothing is asked for
// --json and nothing is recorded.
func TestGenerationsFloorNeverOnUnaffected(t *testing.T) {
	for _, lines := range [][]string{nil, {"CARLOS_HA_GENERATIONS=0"}, {"CARLOS_HA_GENERATIONS=off"}, {"CARLOS_HA_GENERATIONS="}} {
		t.Run(strings.Join(lines, ","), func(t *testing.T) {
			f, req := applyHappy(t)
			writeHostEnvLines(t, f.a.etcDir, lines...)
			answerVersionJSON(f, noFeatures)
			if err := f.a.Run(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || !r.matches("stable", "v2", req.PromotedAt) {
				t.Fatalf("result = %+v", r)
			}
			if strings.Contains(strings.Join(f.calls, "\n"), "--json") {
				t.Fatalf("an unarmed box asked for features: %v", f.calls)
			}
			if m, _ := generationsFloorMarked(generationsFloorMarkerPath(f.a.etcDir)); m {
				t.Fatal("a sticky record was written")
			}
		})
	}
}

// recoveryOnGenerationsBox is recoveryOnArmedBox with the generations
// switch on instead of PROXY protocol: v2 on disk, carlos.prev v1, the
// journal open.
func recoveryOnGenerationsBox(t *testing.T) *applyFixture {
	t.Helper()
	f, _ := applyHappy(t)
	os.WriteFile(systemPrevPath(f.a.optDir), []byte("#!/bin/sh\necho carlos v1\n"), 0o755)
	os.WriteFile(systemBinaryPath(f.a.optDir), []byte("#!/bin/sh\necho carlos v2\n"), 0o755)
	writeJSONDurable(filepath.Join(systemRootDir(f.a.optDir), "journal.json"),
		systemJournal{Phase: systemPhaseInstalled, Target: "v2", PrevBuild: "v1", StartedAt: f.now}, 0o600)
	f.edgeStartedThisBoot = false
	armGenerations(t, f.a.etcDir, "on")
	return f
}

// TestRecoveryRefusesPrevWithoutGenerationsFeature: `apply --recover` by
// the current binary refuses to restore a carlos.prev without
// replica-generations-1, exits non-zero, and keeps the current binary and
// the journal; with the feature it restores as before.
func TestRecoveryRefusesPrevWithoutGenerationsFeature(t *testing.T) {
	f := recoveryOnGenerationsBox(t)
	answerVersionJSON(f, func(string) (string, bool) { return `{"features":["ingress-proxy-v2"]}`, true })
	journal, _ := os.ReadFile(filepath.Join(systemRootDir(f.a.optDir), "journal.json"))
	err := f.a.Run(context.Background(), true)
	var refusal *generationsFeatureRefusal
	if !errors.As(err, &refusal) || refusal.binary != systemPrevPath(f.a.optDir) {
		t.Fatalf("recovery: %v", err)
	}
	if bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); !strings.Contains(string(bin), "carlos v2") {
		t.Fatal("the current binary was replaced")
	}
	if after, _ := os.ReadFile(filepath.Join(systemRootDir(f.a.optDir), "journal.json")); string(after) != string(journal) {
		t.Fatal("the journal changed")
	}
	if f.called("systemctl") {
		t.Fatalf("the refusal touched systemd: %v", f.calls)
	}

	f = recoveryOnGenerationsBox(t)
	answerVersionJSON(f, func(string) (string, bool) { return generationsFeatureLine, true })
	if err := f.a.Run(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); !strings.Contains(string(bin), "carlos v1") {
		t.Fatal("carlos.prev not restored")
	}
}

// TestRestoreRefusesACopyUnderGenerations: the restore copy carries
// carlos.prev's verdict under the generations guard too; a copy that is
// not that carlos.prev byte for byte is refused before its rename.
func TestRestoreRefusesACopyUnderGenerations(t *testing.T) {
	f := recoveryOnGenerationsBox(t)
	answerVersionJSON(f, func(string) (string, bool) { return generationsFeatureLine, true })
	restore := systemBinaryPath(f.a.optDir) + ".restore"
	f.a.beforeSwap = func() {
		if err := os.WriteFile(restore, []byte("#!/bin/sh\necho carlos v0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	err := f.a.Run(context.Background(), true)
	var refusal *generationsFeatureRefusal
	if !errors.As(err, &refusal) || refusal.binary != restore {
		t.Fatalf("recovery: %v", err)
	}
	if bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); !strings.Contains(string(bin), "carlos v2") {
		t.Fatal("the copy was renamed in")
	}
}

func TestGenerationsAllowsPrevVerb(t *testing.T) {
	prev := "/opt/carlos/carlos.prev"
	for _, tc := range []struct {
		name  string
		args  []string
		armed bool
		out   string
		err   error
		want  int
		ran   bool
	}{
		{"not armed", []string{prev}, false, "carlos v0.38.0\n", nil, 0, false},
		{"armed, feature", []string{prev}, true, generationsFeatureLine, nil, 0, true},
		{"armed, PROXY protocol only", []string{prev}, true, proxyFeatureLine, nil, 1, true},
		{"armed, no features", []string{prev}, true, "carlos v0.38.0\n", nil, 1, true},
		{"armed, run fails", []string{prev}, true, "", errors.New("exit status 2"), 1, true},
		{"no path", nil, true, generationsFeatureLine, nil, 2, false},
		{"another path", []string{"/tmp/carlos"}, false, generationsFeatureLine, nil, 2, false},
		{"two paths", []string{prev, prev}, false, generationsFeatureLine, nil, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran := false
			run := func(_ context.Context, binary string, args ...string) ([]byte, error) {
				ran = true
				if binary != prev || strings.Join(args, " ") != "version --json" {
					t.Fatalf("ran %s %v", binary, args)
				}
				return []byte(tc.out), tc.err
			}
			var logged []string
			logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
			sandbox := func(path string) error { return nil }
			if got := generationsAllowsPrev(context.Background(), tc.args, prev, func() bool { return tc.armed }, sandbox, run, logf); got != tc.want {
				t.Fatalf("exit %d, want %d", got, tc.want)
			}
			if ran != tc.ran {
				t.Fatalf("ran %v, want %v", ran, tc.ran)
			}
			if tc.want == 1 && (len(logged) != 1 || logged[0] != (&generationsFeatureRefusal{binary: prev}).Error()) {
				t.Fatalf("logged %q", logged)
			}
			if tc.want == 2 && (len(logged) != 1 || logged[0] != "usage: carlos system generations-allows-prev "+prev) {
				t.Fatalf("logged %q", logged)
			}
		})
	}
}

// generationsRecoveryGate is the recovery unit's generations floor gate.
const generationsRecoveryGate = " && /opt/carlos/carlos system generations-allows-prev /opt/carlos/carlos.prev"

// TestRecoverUnitGatesPrevOnGenerations: the recovery unit runs carlos.prev
// only when the current binary's generations-allows-prev passes it,
// straight after the PROXY protocol gate, and runs the current binary's
// recovery when it fails.
func TestRecoverUnitGatesPrevOnGenerations(t *testing.T) {
	command := recoverUnitCommand(t)
	proxy := strings.Index(command, proxyRecoveryGate)
	gate := strings.Index(command, generationsRecoveryGate)
	then := strings.Index(command, "; then exec /opt/carlos/carlos.prev system apply --recover; fi;")
	if strings.Count(command, generationsRecoveryGate) != 1 || proxy < 0 || gate != proxy+len(proxyRecoveryGate) || gate+len(generationsRecoveryGate) != then || strings.ContainsAny(command, "%$") {
		t.Fatalf("the recovery unit does not gate carlos.prev on generations-allows-prev: %s", command)
	}
	for _, tc := range []struct {
		gate string // the stub's answer to generations-allows-prev
		want string
	}{
		{"exit 0", "prev"},
		{"exit 1", "current"},
		{"exit 2", "current"},
	} {
		t.Run(tc.gate, func(t *testing.T) {
			root := t.TempDir()
			current, prev := filepath.Join(root, "current"), filepath.Join(root, "prev")
			receipt := filepath.Join(root, "receipt")
			body := "#!/bin/sh\ncase \"$1 $2\" in\n'system generations-allows-prev') " + tc.gate + ";;\n'system apply') echo current > '" + receipt + "';;\n*) exit 0;;\nesac\n"
			os.WriteFile(current, []byte(body), 0o755)
			os.WriteFile(prev, []byte("#!/bin/sh\ncase \"$1 $2\" in\n'system apply') echo prev > '"+receipt+"';;\n*) exit 0;;\nesac\n"), 0o755)
			cmd := strings.ReplaceAll(command, "/opt/carlos/carlos.prev", prev)
			cmd = strings.ReplaceAll(cmd, "/opt/carlos/carlos", current)
			for _, p := range []string{"/opt/carlos/system/guard/carlos", "/var/lib/carlos-claims/authority/exec/census.json", "/opt/carlos/system/guard/moves", "/data/.moves/floor.min-release", "/data/.moves/floor.json", "/opt/carlos/moves-floor.min-release", "/data/.moves/seeds-floor.min-release", "/data/.moves/seeds-floor.json", "/opt/carlos/seeds-floor.min-release"} {
				cmd = strings.ReplaceAll(cmd, p, filepath.Join(root, "absent", filepath.Base(p)))
			}
			journal := filepath.Join(root, "journal")
			os.WriteFile(journal, nil, 0o600)
			cmd = strings.ReplaceAll(cmd, "/opt/carlos/system/router/journal.json", journal)
			if out, err := exec.Command("/bin/sh", "-c", cmd).CombinedOutput(); err != nil {
				t.Fatalf("recovery: %v %s", err, out)
			}
			if b, _ := os.ReadFile(receipt); string(b) != tc.want+"\n" {
				t.Fatalf("recovery ran %q, want %s", b, tc.want)
			}
		})
	}
}

// TestGuardExecRecoveryPassesOverPrevBelowGenerations: guard-exec's choice
// of carlos.prev carries the generations guard: an armed box runs the
// current binary's recovery when carlos.prev lacks the feature.
func TestGuardExecRecoveryPassesOverPrevBelowGenerations(t *testing.T) {
	for _, tc := range []struct {
		out, want string
	}{
		{proxyFeatureLine, "current"},
		{generationsFeatureLine, "prev"},
	} {
		opt := t.TempDir()
		os.MkdirAll(systemRootDir(opt), 0o755)
		writeJSONDurable(filepath.Join(systemRootDir(opt), "journal.json"), systemJournal{Phase: systemPhaseInstalled, Target: "v2", PrevBuild: "v1"}, 0o600)
		var ran string
		b := guardExecRouterBox{
			opt:       opt,
			rootMoves: func() (rootFloorIdentity, bool, error) { return rootFloorIdentity{}, false, nil },
			journal: func(opt string) (bool, error) {
				_, err := os.Stat(filepath.Join(systemRootDir(opt), "journal.json"))
				return err == nil, nil
			},
			withFloor: func(context.Context, string, rootFloorIdentity, bool, func(context.Context, string) error, func(string) error) error {
				t.Fatal("no moves floor here")
				return nil
			},
			prevAllowed: func(ctx context.Context, prev string) error {
				return generationsPrevAllowed(ctx, prev, func() bool { return true }, func(context.Context, string, ...string) ([]byte, error) {
					return []byte(tc.out), nil
				})
			},
			exec: func(path string, args []string) error { ran = path; return nil },
			logf: t.Logf,
		}
		if err := guardExecRouter(context.Background(), "recover", b); err != nil {
			t.Fatal(err)
		}
		want := systemBinaryPath(opt)
		if tc.want == "prev" {
			want = systemPrevPath(opt)
		}
		if ran != want {
			t.Fatalf("%s: ran %s, want %s", tc.want, ran, want)
		}
	}
}
