package host

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// unitSections reads an embedded unit as section -> directives, comments
// and blank lines dropped, in file order.
func unitSections(t *testing.T, name string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	cur := ""
	for _, line := range strings.Split(readUnit(t, name), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "["):
			cur = line
		default:
			out[cur] = append(out[cur], line)
		}
	}
	return out
}

// values is every value of key in directives, in order.
func values(directives []string, key string) []string {
	var out []string
	for _, d := range directives {
		if v, ok := strings.CutPrefix(d, key+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

// mailerHardening is the mailer's hardening block, NoNewPrivileges= through
// SystemCallArchitectures=, line for line (carlos-mailer.service:44-64).
func mailerHardening(t *testing.T) []string {
	t.Helper()
	svc := unitDirectives(t, "carlos-mailer.service")
	start := slices.Index(svc, "NoNewPrivileges=yes")
	end := slices.Index(svc, "SystemCallArchitectures=native")
	if start < 0 || end < start {
		t.Fatalf("the mailer's hardening block moved: %v", svc)
	}
	block := svc[start : end+1]
	if len(block) != 21 {
		t.Fatalf("the mailer's hardening block is %d lines, want 21: %v", len(block), block)
	}
	return block
}

// The unset list of spec §5.1, exactly: the mailer's CARLOS_* names. The
// AWS_* environment stays, because the store's credentials are the box's.
var inferenceUnset = []string{"CARLOS_SECRETS_KEY", "CARLOS_RELEASE_KEY", "CARLOS_TUNNEL_TOKEN", "CARLOS_SERVICE_TOKEN",
	"CARLOS_SIDECAR_TOKEN", "CARLOS_DNSIMPLE_TOKEN", "CARLOS_ALERT_WEBHOOK", "CARLOS_ADMIN_TOKEN", "CARLOS_INSTANCE_KEY"}

const inferenceVendorKeyCondition = "/etc/carlos-inference/vendor-key"

// Both inference units, directive for directive (spec §5.1, §5.4; plan 3
// Task 5): the gateway's own user, the narrowed /etc/carlos, IMDS left
// reachable, the resource numbers, and the replicator's differences.
func TestInferenceUnitShape(t *testing.T) {
	hardening := mailerHardening(t)
	common := map[string]string{
		"EnvironmentFile":      "-/etc/carlos/host.env",
		"User":                 "carlos-inference",
		"Group":                "carlos-inference",
		"SupplementaryGroups":  "carlos",
		"RuntimeDirectoryMode": "0700",
		"ReadWritePaths":       "/var/lib/carlos-inference",
		"TemporaryFileSystem":  "/etc/carlos:ro",
		"BindReadOnlyPaths":    "-/etc/carlos/credentials",
		"TimeoutStopSec":       "35",
		"Restart":              "always",
	}
	cases := []struct {
		unit, description string
		service           map[string]string
		env               []string
		absent            []string
	}{
		{
			unit:        inferenceUnitName,
			description: "carlos inference gateway",
			service: map[string]string{
				"ExecStart":         "/opt/carlos/carlos inference serve",
				"RestartSec":        "5",
				"RuntimeDirectory":  "carlos-inference",
				"InaccessiblePaths": "-/data -/run/carlos -/run/carlos-control -/run/carlos-mailer -/etc/carlos-mailer -/run/carlos-pusher -/etc/carlos-pusher -/run/carlos-image",
				"MemoryHigh":        "384M",
				"MemoryMax":         "512M",
				"OOMScoreAdjust":    "0",
			},
			env:    []string{"GOMEMLIMIT=352MiB"},
			absent: []string{"ExecStop", "RestartSteps", "RestartMaxDelaySec"},
		},
		{
			unit:        inferenceReplicatorUnitName,
			description: "carlos inference replicator (inference.db to the deployment bucket)",
			service: map[string]string{
				"ExecStart":          "/opt/carlos/carlos inference replicate",
				"ExecStop":           "/opt/carlos/carlos inference replicate -flush",
				"RestartSec":         "2",
				"RestartSteps":       "5",
				"RestartMaxDelaySec": "60",
				"RuntimeDirectory":   "carlos-inference-litestream",
				"InaccessiblePaths":  "-/data -/run/carlos -/run/carlos-control -/run/carlos-mailer -/etc/carlos-mailer -/run/carlos-pusher -/etc/carlos-pusher -/run/carlos-image -/etc/carlos-inference -/run/carlos-inference",
				"MemoryMax":          "256M",
			},
			env:    []string{"LOG_LEVEL=warn", "GOMEMLIMIT=192MiB"},
			absent: []string{"MemoryHigh", "OOMScoreAdjust"},
		},
	}
	for _, c := range cases {
		t.Run(c.unit, func(t *testing.T) {
			s := unitSections(t, c.unit)
			unit := s["[Unit]"]
			for key, want := range map[string]string{
				"Description":         c.description,
				"After":               "network-online.target",
				"ConditionPathExists": inferenceVendorKeyCondition,
			} {
				if got := values(unit, key); !slices.Equal(got, []string{want}) {
					t.Errorf("[Unit] %s = %q, want exactly %q", key, got, want)
				}
			}
			// The gateway also wants its replicator (TestInferenceReplicatorFollowsTheGateway).
			wants := []string{"network-online.target"}
			if c.unit == inferenceUnitName {
				wants = append(wants, inferenceReplicatorUnitName)
			}
			if got := values(unit, "Wants"); !slices.Equal(got, wants) {
				t.Errorf("[Unit] Wants = %q, want exactly %q", got, wants)
			}
			svc := s["[Service]"]
			want := map[string]string{}
			for k, v := range common {
				want[k] = v
			}
			for k, v := range c.service {
				want[k] = v
			}
			for key, v := range want {
				if got := values(svc, key); !slices.Equal(got, []string{v}) {
					t.Errorf("[Service] %s = %q, want exactly %q", key, got, v)
				}
			}
			if got := values(svc, "Environment"); !slices.Equal(got, c.env) {
				t.Errorf("[Service] Environment = %q, want %q", got, c.env)
			}
			for _, key := range c.absent {
				if got := values(svc, key); len(got) != 0 {
					t.Errorf("[Service] carries %s=%q; it must not", key, got)
				}
			}
			// The mailer's hardening block, line for line and in order.
			i := slices.Index(svc, hardening[0])
			if i < 0 || i+len(hardening) > len(svc) || !slices.Equal(svc[i:i+len(hardening)], hardening) {
				t.Errorf("[Service] lacks the mailer's hardening block line for line; got %v", svc)
			}
			// UnsetEnvironment equals the constraint's list as a set, and
			// keeps every AWS_ name (the store's credentials) and the
			// release public key.
			unset := values(svc, "UnsetEnvironment")
			if len(unset) != 1 {
				t.Fatalf("UnsetEnvironment lines %q, want one", unset)
			}
			got := strings.Fields(unset[0])
			slices.Sort(got)
			wantUnset := slices.Clone(inferenceUnset)
			slices.Sort(wantUnset)
			if !slices.Equal(got, wantUnset) {
				t.Errorf("UnsetEnvironment = %v, want %v", got, wantUnset)
			}
			for _, n := range got {
				if strings.HasPrefix(n, "AWS_") || n == "CARLOS_RELEASE_PUBKEY" {
					t.Errorf("UnsetEnvironment strips %s, which the gateway needs", n)
				}
			}
			// IMDS is not denied (spec §5.1 "Bucket access").
			for _, d := range svc {
				if strings.HasPrefix(d, "IPAddressDeny=") || strings.Contains(d, "AWS_EC2_METADATA_DISABLED") {
					t.Errorf("%q denies IMDS; the gateway reaches the bucket through the instance role", d)
				}
			}
			if got := s["[Install]"]; !slices.Equal(got, []string{"WantedBy=multi-user.target"}) {
				t.Errorf("[Install] = %q", got)
			}
		})
	}
}

// Every CARLOS_* credential the mailer strips is stripped from both
// inference units too: a name added to the mailer's line and forgotten
// here would reach the gateway.
func TestInferenceUnsetCoversMailerSecrets(t *testing.T) {
	var mailer []string
	for _, v := range values(unitDirectives(t, "carlos-mailer.service"), "UnsetEnvironment") {
		for _, n := range strings.Fields(v) {
			if strings.HasPrefix(n, "CARLOS_") {
				mailer = append(mailer, n)
			}
		}
	}
	if len(mailer) == 0 {
		t.Fatal("the mailer unsets no CARLOS_ names; the fixture moved")
	}
	for _, unit := range []string{inferenceUnitName, inferenceReplicatorUnitName} {
		unset := map[string]bool{}
		for _, v := range values(unitDirectives(t, unit), "UnsetEnvironment") {
			for _, n := range strings.Fields(v) {
				unset[n] = true
			}
		}
		for _, n := range mailer {
			if !unset[n] {
				t.Errorf("%s does not unset %s, which the mailer does", unit, n)
			}
		}
	}
}

// P1-1: one `systemctl stop` of both stops the gateway first and the
// replicator after it has exited, and the replicator's stop ships the
// final WAL (replicate -flush) before litestream gets SIGTERM.
func TestInferenceStopOrder(t *testing.T) {
	gw := unitSections(t, inferenceUnitName)
	rep := unitSections(t, inferenceReplicatorUnitName)
	fields := func(dirs []string, key string) []string {
		var out []string
		for _, v := range values(dirs, key) {
			out = append(out, strings.Fields(v)...)
		}
		return out
	}
	if !slices.Contains(fields(rep["[Unit]"], "Before"), inferenceUnitName) {
		t.Errorf("the replicator is not ordered Before=%s: %v", inferenceUnitName, rep["[Unit]"])
	}
	if slices.Contains(fields(rep["[Unit]"], "After"), inferenceUnitName) {
		t.Errorf("the replicator is ordered After= the gateway, so a joint stop would stop it first: %v", rep["[Unit]"])
	}
	// Wants= is the one exception (TestInferenceReplicatorFollowsTheGateway):
	// it starts the replicator with the gateway and orders nothing.
	for _, key := range []string{"Before", "After", "Requires", "BindsTo", "PartOf", "Requisite"} {
		if slices.Contains(fields(gw["[Unit]"], key), inferenceReplicatorUnitName) {
			t.Errorf("the gateway names the replicator in %s= (an ordering cycle or a coupling the design does not have)", key)
		}
	}
	if got := values(rep["[Service]"], "ExecStop"); !slices.Equal(got, []string{"/opt/carlos/carlos inference replicate -flush"}) {
		t.Errorf("replicator ExecStop = %q, want exactly the -flush line", got)
	}
}

// Fable final P2-2: the replicator never outlives a gateway stop. Once it
// has exec'd litestream nothing re-checks the gate, so an operator who
// stops only the gateway, swaps inference.db and starts it again would
// otherwise have the old replicator ship the unconfirmed file. PartOf=
// stops and restarts the replicator with the gateway (after it, by the
// Before= ordering, so the flush still sees the final write_seq), and
// replicate re-checks the gate when it starts again. The gateway's
// Wants= starts the replicator with it, so a stop of the gateway alone
// followed by a start does not leave the database unreplicated.
func TestInferenceReplicatorFollowsTheGateway(t *testing.T) {
	gw := unitSections(t, inferenceUnitName)
	rep := unitSections(t, inferenceReplicatorUnitName)
	if got := values(rep["[Unit]"], "PartOf"); !slices.Equal(got, []string{inferenceUnitName}) {
		t.Errorf("replicator PartOf = %q, want exactly %q", got, inferenceUnitName)
	}
	if !slices.Contains(values(gw["[Unit]"], "Wants"), inferenceReplicatorUnitName) {
		t.Errorf("the gateway does not Wants= the replicator: %v", gw["[Unit]"])
	}
	// Neither pulls the other in harder than that: a replicator that
	// required the gateway would start it on a box nobody armed, and the
	// other way round a replicator failure would stop the gateway.
	for _, key := range []string{"Requires", "BindsTo", "Requisite", "Wants"} {
		if slices.Contains(values(rep["[Unit]"], key), inferenceUnitName) {
			t.Errorf("the replicator names the gateway in %s=", key)
		}
	}
}

// Every service a live bootstrap or a platform update starts carries a
// ConditionPathExists=, which is what makes starting it fleet-wide safe:
// a box the operator has not armed records a skipped condition, not a
// failure and not a listening process.
func TestArmedServicesCarryACondition(t *testing.T) {
	n := 0
	for _, u := range armedUnits(enabledUnits) {
		if !strings.HasSuffix(u, ".service") {
			continue
		}
		n++
		if len(values(unitDirectives(t, u), "ConditionPathExists")) == 0 {
			t.Errorf("%s is armed (started) but carries no ConditionPathExists=", u)
		}
	}
	if n < 3 {
		t.Errorf("only %d armed services; want at least the relay and both inference units", n)
	}
}

// Both inference units are enabled and started by name, never by suffix:
// the edge and every other service stay start-by-hand.
func TestEnabledUnitsArmInference(t *testing.T) {
	armed := armedUnits(enabledUnits)
	for _, u := range []string{inferenceUnitName, inferenceReplicatorUnitName} {
		if !slices.Contains(enabledUnits, u) {
			t.Errorf("%s is not enabled", u)
		}
		if !slices.Contains(armed, u) {
			t.Errorf("%s is enabled but not started", u)
		}
		if !slices.Contains(conditionArmed, u) {
			t.Errorf("%s is not in the named condition-armed set", u)
		}
		if !slices.Contains(currentBootstrapPlan().Armed, u) {
			t.Errorf("plan.json's armed list lacks %s", u)
		}
	}
	for _, u := range armed {
		if strings.HasSuffix(u, ".service") && !slices.Contains(conditionArmed, u) {
			t.Errorf("%s is started but is not a named condition-armed service", u)
		}
	}
	if got := armedUnits([]string{"carlos-edge.service", "carlos-future.service"}); len(got) != 0 {
		t.Errorf("services outside the named set were armed: %v", got)
	}
}

// The tmpfiles lines that create the inference directories and keep their
// owners on every boot and every apply (spec §5.1), and the sysusers line
// that makes their group resolve before tmpfiles runs.
func TestTmpfilesInferenceLines(t *testing.T) {
	root := t.TempDir()
	if err := bootstrap(root, nil); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	tf, err := os.ReadFile(filepath.Join(root, "etc", "tmpfiles.d", "carlos.conf"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(tf), "\n")
	for _, want := range []string{
		"d /etc/carlos-inference 0750 root carlos-inference -",
		"d /var/lib/carlos-inference 0700 carlos-inference carlos-inference -",
	} {
		if n := slices.Index(lines, want); n < 0 {
			t.Errorf("tmpfiles conf lacks %q", want)
		}
	}
	for _, l := range lines {
		if strings.Contains(l, "carlos-inference") && !strings.HasPrefix(l, "d /etc/carlos-inference ") && !strings.HasPrefix(l, "d /var/lib/carlos-inference ") {
			t.Errorf("unexpected inference tmpfiles line %q", l)
		}
	}
	su, err := os.ReadFile(filepath.Join(root, "etc", "sysusers.d", "carlos.conf"))
	if err != nil {
		t.Fatal(err)
	}
	user := "u carlos-inference - \"CARLOS inference gateway\" - /usr/sbin/nologin"
	sl := strings.Split(string(su), "\n")
	i := slices.Index(sl, user)
	if i < 0 {
		t.Fatalf("sysusers conf %q lacks %q", su, user)
	}
	// The u line creates the user and its group; nothing earlier in the
	// sysusers file may name the group (a g or m line would create a group
	// of that name first, and the u line would then not own it).
	for _, l := range sl[:i] {
		if strings.Contains(l, "carlos-inference") {
			t.Errorf("sysusers line %q names carlos-inference before its u line", l)
		}
	}
}

// A live bootstrap creates the gateway's user with the same guarded
// useradd as the mailer's, after it (the pusher's sits between them) and
// before the sockets group and any chown.
func TestPrivilegedPlanAddsInferenceUser(t *testing.T) {
	plan := privilegedPlan(nil)
	want := []string{"useradd", "--system", "--user-group", "--no-create-home", "--shell", "/usr/sbin/nologin", "carlos-inference"}
	i := slices.IndexFunc(plan, func(a []string) bool { return slices.Equal(a, want) })
	mailer := slices.IndexFunc(plan, func(a []string) bool { return a[0] == "useradd" && a[len(a)-1] == mailerUser })
	group := slices.IndexFunc(plan, func(a []string) bool { return a[0] == "groupadd" })
	if i < 0 || mailer < 0 || group < 0 || i < mailer || i > group {
		t.Fatalf("the inference useradd is step %d, want after the mailer's (%d) and before the sockets group (%d): %v", i, mailer, group, plan)
	}
	for _, a := range plan[:i] {
		if a[0] != "useradd" {
			t.Fatalf("step %v runs before the inference useradd: %v", a, plan)
		}
	}
	if plan[i][len(plan[i])-1] != inferenceUser {
		t.Fatalf("the existence guard cannot see the subject: %v", plan[i])
	}
	// The gateway's directories are not under /data or /run/carlos, so no
	// chown in the plan reaches them and hands them to carlos.
	for _, step := range plan {
		for _, a := range step {
			if strings.Contains(a, "carlos-inference") && step[0] != "useradd" {
				t.Errorf("privilegedPlan touches an inference path: %v", step)
			}
		}
	}
}

// A staging root gets both directories with the modes the tmpfiles lines
// promise.
func TestBootstrapStagesInferenceDirs(t *testing.T) {
	root := t.TempDir()
	if err := bootstrap(root, nil); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	for _, c := range []struct {
		path string
		mode os.FileMode
	}{
		{"etc/carlos-inference", 0o750},
		{"var/lib/carlos-inference", 0o700},
	} {
		fi, err := os.Stat(filepath.Join(root, c.path))
		if err != nil {
			t.Errorf("%s: %v", c.path, err)
			continue
		}
		if !fi.IsDir() || fi.Mode().Perm() != c.mode || fi.Mode()&(os.ModeSetgid|os.ModeSetuid|os.ModeSticky) != 0 {
			t.Errorf("%s mode %v, want dir %o", c.path, fi.Mode(), c.mode)
		}
	}
}
