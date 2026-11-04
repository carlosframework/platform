package host

import (
	"context"
	"fmt"
	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/groupadmission"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func readyGroupAdmission(t *testing.T) *fixedAdmission {
	t.Helper()
	a := newFixedAdmission(admissionEnv, admissionHealth())
	a.group = true
	a.launch = &groupadmission.Launch{Group: "g", Hook: "h", Instance: "i"}
	a.completer = groupCompleteFunc(func(context.Context, groupadmission.Launch) error { return nil })
	a.readers = func() edgesfile.ReaderSnapshot {
		return edgesfile.ReaderSnapshot{Complete: true, CheckedAt: time.Now().Add(-time.Second), Self: "self", KnownReaders: []string{}}
	}
	a.readerSelf = "self"
	_ = a.applyRole(boxroles.Serve, true)
	a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true})
	return a
}
func TestGroupAdmissionLifecycle(t *testing.T) {
	a := readyGroupAdmission(t)
	started := make(chan struct{})
	a.setLifecycle(admissionLife{started: started})
	calls := 0
	a.completer = groupCompleteFunc(func(context.Context, groupadmission.Launch) error {
		calls++
		if a.state.Admitted() {
			t.Fatal("early ack")
		}
		return nil
	})
	a.tick(t.Context())
	if calls != 0 {
		t.Fatal("fake Started")
	}
	close(started)
	a.tick(t.Context())
	if calls != 1 || !a.startAllowed() {
		t.Fatal("not admitted", calls, a.state.Facts())
	}
	a.tick(t.Context())
	if calls != 1 {
		t.Fatal("duplicate completion")
	}
	for _, role := range []boxroles.Role{boxroles.Drain, boxroles.Platform} {
		if a.applyRole(role, true) == nil {
			t.Fatal("group role", role)
		}
	}
	t.Run("nil launch", func(t *testing.T) {
		b := readyGroupAdmission(t)
		b.observe(groupadmission.Facts{TerminationStarted: true})
		b.launch = nil
		b.tick(t.Context())
		if b.state.Admitted() {
			t.Fatal("nil launch admitted")
		}
	})
	t.Run("close in flight", func(t *testing.T) {
		b := readyGroupAdmission(t)
		b.observe(groupadmission.Facts{TerminationStarted: true})
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		b.completer = groupCompleteFunc(func(context.Context, groupadmission.Launch) error { close(entered); <-release; return nil })
		go func() { b.tick(t.Context()); close(done) }()
		<-entered
		closed := make(chan struct{})
		go func() { b.Close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("host mutex held across cloud call")
		}
		close(release)
		<-done
		b.tick(t.Context())
		if b.startAllowed() || b.state.Admitted() {
			t.Fatal("shutdown reopened")
		}
	})
}
func TestGroupAdmissionNoHibernate(t *testing.T) {
	if validateGroupSwitches(func(k string) string {
		if k == "CARLOS_BOX_REFERENCE" {
			return "group"
		}
		return admissionEnv(k)
	}) == nil {
		t.Fatal("missing hibernate accepted")
	}
}
func TestGroupBootOrder(t *testing.T) {
	b, err := os.ReadFile("../../infra/modules/region-host/group-init.sh.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	assertGroupClockOrder(t, string(b))
	last := -1
	for _, s := range []string{"# disable unattended updates", "# harden metadata", "# configure chrony", "# fetch verified bootstrap", "# write immutable group configuration", "# install dormant hairpin", "# bootstrap and install channel", "# start guarded agent"} {
		n := strings.Index(string(b), s)
		if n <= last {
			t.Fatalf("missing or unordered stage %s", s)
		}
		last = n
	}
}
func TestGroupInitNoAutoRestart(t *testing.T) {
	b, err := os.ReadFile("../../infra/modules/region-host/group-init.sh.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	assertGroupClockOrder(t, s)
	for _, needle := range []string{"systemctl enable nftables.service", "/etc/nftables.conf", "Requires=nftables.service", "After=nftables.service"} {
		if !strings.Contains(s, needle) {
			t.Fatal("metadata gate must survive reboot", needle)
		}
	}
	drop, err := os.ReadFile("units/carlos-edge-group.conf")
	if err != nil {
		t.Fatal(err)
	}
	if string(drop) != groupUnitProtection {
		t.Fatal("group drop-in source differs")
	}

	for _, needle := range []string{"apt-daily.timer", "apt-daily-upgrade.timer", "apt-daily.service", "apt-daily-upgrade.service", "unattended-upgrades.service", "APT::Periodic::Enable \"0\"", "Unattended-Upgrade::Automatic-Reboot \"false\"", "$nrconf{restart} = 'l'", "Restart=no"} {
		if !strings.Contains(s, needle) {
			t.Fatal(needle)
		}
	}
	if strings.Index(s, "systemctl mask") > strings.Index(s, "apt-get -y -q install") {
		t.Fatal("packages before masks")
	}
}

func TestGroupAdmissionFactsAndReceipt(t *testing.T) {
	for _, missing := range []string{"env", "reconcile", "publication", "consumer", "health", "readers", "none"} {
		t.Run(missing, func(t *testing.T) {
			a := readyGroupAdmission(t)
			a.state = groupadmission.State{}
			facts := groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true}
			switch missing {
			case "env":
				facts.EnvLoaded = false
			case "reconcile":
				facts.Reconciled = false
			case "publication":
				facts.RolePublished = false
			case "consumer":
				facts.TerminationStarted = false
			case "health":
				a.health.SetActivator(func() time.Time { return time.Time{} })
			case "readers":
				a.knownReaders = []string{"missing-fixed"}
			}
			calls := 0
			c := groupLaunchFixture(t, func(context.Context, groupadmission.Launch) error { calls++; return nil })
			launch := c.binding.launch()
			a.launch = &launch
			a.completer = c
			a.observe(facts)
			a.tick(t.Context())
			want := 0
			if missing == "none" {
				want = 1
			}
			if calls != want || a.state.Admitted() != (want == 1) {
				t.Fatalf("calls %d want %d admitted %t", calls, want, a.state.Admitted())
			}
			if missing == "none" {
				// A new process may suppress only the original completion. Publication
				// and every other local startup fact must recur before it opens.
				b := readyGroupAdmission(t)
				b.launch = &launch
				b.completer = c
				b.state = groupadmission.State{}
				b.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, TerminationStarted: true})
				b.tick(t.Context())
				if b.state.Admitted() || calls != 1 {
					t.Fatal("receipt bypassed publication")
				}
				b.EdgesPublished(boxroles.Booting, false, false)
				b.tick(t.Context())
				if !b.state.Admitted() || calls != 1 {
					t.Fatal("original receipt not reused")
				}
			}
		})
	}
	t.Run("post call health", func(t *testing.T) {
		a := readyGroupAdmission(t)
		a.observe(groupadmission.Facts{TerminationStarted: true})
		a.completer = groupCompleteFunc(func(context.Context, groupadmission.Launch) error {
			a.health.SetActivator(func() time.Time { return time.Time{} })
			return nil
		})
		a.tick(t.Context())
		if a.state.Admitted() {
			t.Fatal("opened after health dropped")
		}
	})
}

func assertGroupClockOrder(t *testing.T, s string) {
	t.Helper()
	last := -1
	for _, command := range []string{
		"apt-get -y -q install", "install -o root -g root -m 0644 /var/lib/carlos-group-boot/chrony.conf",
		"systemctl restart chrony.service", "['chronyc', '-n', 'sources']", "chronyc waitsync 20 2", "response = aws('ssm'",
	} {
		n := strings.Index(s, command)
		if n <= last {
			t.Fatalf("missing or unordered command %s", command)
		}
		last = n
	}
}

func TestGroupBootQueueBinding(t *testing.T) {
	raw, err := os.ReadFile("../../infra/modules/region-host/group-init.sh.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	start, end := strings.Index(s, "values = {"), strings.Index(s, "obj = json.loads")
	if start < 0 || end <= start {
		t.Fatal("missing boot parameter validation")
	}
	for _, queue := range []string{"rendered-group-queue", "fixed-queue"} {
		t.Run(queue, func(t *testing.T) {
			setup := "E = {'CARLOS_TERMINATION_QUEUE_URL': 'rendered-group-queue'}\nnames = ['object', 'hash', 'queue']\nparams = [{'Name': 'queue', 'Value': " + strconv.Quote(queue) + "}]\n"
			cmd := exec.Command("python3", "-c", setup+s[start:end])
			out, err := cmd.CombinedOutput()
			if queue == "rendered-group-queue" && err != nil {
				t.Fatalf("matching queue refused: %v %s", err, out)
			}
			if queue != "rendered-group-queue" && (err == nil || !strings.Contains(string(out), "group_boot_queue")) {
				t.Fatalf("foreign queue accepted: %v %s", err, out)
			}
		})
	}
}

func TestGroupMarkerFixedMode(t *testing.T) {
	for _, mode := range []string{"absent", "present", "dangling", "parent-loop"} {
		for _, group := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/group=%t", mode, group), func(t *testing.T) {
				dir := t.TempDir()
				marker := filepath.Join(dir, "group.json")
				switch mode {
				case "present":
					if err := os.WriteFile(marker, []byte("{}"), 0644); err != nil {
						t.Fatal(err)
					}
				case "dangling":
					if err := os.Symlink(filepath.Join(dir, "absent"), marker); err != nil {
						t.Fatal(err)
					}
				case "parent-loop":
					parent := filepath.Join(dir, "loop")
					if err := os.Symlink(parent, parent); err != nil {
						t.Fatal(err)
					}
					marker = filepath.Join(parent, "group.json")
				}
				get := func(k string) string {
					if group && k == "CARLOS_BOX_REFERENCE" {
						return "group"
					}
					return ""
				}
				c, err := loadGroupConfigurationAt(get, marker)
				fixed := !group && (mode == "absent" || mode == "parent-loop")
				if fixed && (c != nil || err != nil) {
					t.Fatalf("fixed box refused: %v", err)
				}
				if !fixed && err == nil {
					t.Fatal("group marker bypassed")
				}
			})
		}
	}
}

func TestGroupBootClockSource(t *testing.T) {
	raw, err := os.ReadFile("../../infra/modules/region-host/group-init.sh.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(string(raw), "python3 - <<'PYCHRONY'\n")
	if len(parts) != 2 {
		t.Fatal("missing bounded source check")
	}
	script := strings.SplitN(parts[1], "\nPYCHRONY", 2)[0]
	for _, source := range []string{"^* 169.254.169.123", "^+ 169.254.169.123", "^? 169.254.169.123", "^* 192.0.2.1", "timeout"} {
		t.Run(source, func(t *testing.T) {
			setup := `import subprocess, time
calls = 0
sleeps = 0
def sources(args, text, timeout):
    global calls
    calls += 1
    assert args == ['chronyc', '-n', 'sources'] and text and timeout == 2
    if source == 'timeout':
        raise subprocess.TimeoutExpired(args, timeout)
    return source
def sleep(seconds):
    global sleeps
    sleeps += 1
    assert seconds == 1
subprocess.check_output = sources
time.sleep = sleep
`
			tail := `
try:
    exec(script)
except SystemExit as err:
    assert str(err) == 'group_boot_clock_source'
    assert not active and calls == 20 and sleeps == 20
else:
    assert active and calls == 1 and sleeps == 0
`
			active := strings.HasPrefix(source, "^*") && strings.Contains(source, "169.254.169.123") || strings.HasPrefix(source, "^+")
			activeValue := "False"
			if active {
				activeValue = "True"
			}
			code := "source = " + strconv.Quote(source) + "\nscript = " + strconv.Quote(script) + "\nactive = " + activeValue + "\n" + setup + tail
			if out, err := exec.Command("python3", "-c", code).CombinedOutput(); err != nil {
				t.Fatalf("source check: %v %s", err, out)
			}
		})
	}
}
