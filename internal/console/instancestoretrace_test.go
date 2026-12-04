package console

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"testing"
)

// #1653 Step 0: a private-storage create logs one timing line, success or
// failure, naming its steps and nothing an operator must not see in a log.
// Not parallel: the line goes to the standard log, captured here.

// captureTimingLines sends the standard log to a buffer for the test and
// returns the instance store timing lines written to it so far.
func captureTimingLines(t *testing.T) func() []string {
	t.Helper()
	logs := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	return func() []string {
		var out []string
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, "console: instance store timing ") {
				out = append(out, line)
			}
		}
		return out
	}
}

func TestPrivateCreateLogsItsTimingLine(t *testing.T) {
	fx, _, token, _ := privateStorageFixture(t, "code-priv-timing")
	enableInstances(t, fx, "titogo", privateManifest())
	lines := captureTimingLines(t)

	status, out := createInstance(t, fx, token, `{"host":"acme.go.tito.io","region":"ie"}`)
	if status != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", status, out)
	}
	got := lines()
	if len(got) != 1 {
		t.Fatalf("timing lines = %q, want one", got)
	}
	line := got[0]
	t.Logf("%s", line)
	if !strings.Contains(line, "console: instance store timing bab/titogo/acme: total=") {
		t.Fatalf("line = %s, want it to name the store as account/app/environment", line)
	}
	// Every step the door and the walk take on a first grant, in order.
	order := []string{"outcome=ok", "ceiling", "lockwait", "preflight", "walklock", "approval", "prefix", "read", "declare",
		"walkread", "colliders", "scan", "claims", "grantblock", "user", "health", "bucket", "reap", "mint", "deliver",
		"provisioned", "record", "serial"}
	at := -1
	for _, name := range order {
		needle := " " + name + "="
		if strings.Contains(name, "=") {
			needle = " " + name
		}
		i := strings.Index(line, needle)
		if i < 0 {
			t.Fatalf("line lacks %s: %s", name, line)
		}
		if i < at {
			t.Errorf("%s is out of order: %s", name, line)
		}
		at = i
	}
	if !strings.Contains(line, "scan=") || !strings.Contains(line, ", none)") {
		t.Errorf("line lacks the scan's counts and outcome: %s", line)
	}
	rec := envStore(t, fx, "acme")
	for _, secret := range []string{rec.Provisioned.Bucket, rec.Provisioned.IAMUser, rec.Provisioned.KeyID, rec.Provisioned.UserARN} {
		if strings.Contains(line, secret) {
			t.Errorf("line names %q: %s", secret, line)
		}
	}
}

// A walk that fails logs its line too: the step and the error's class, not
// its text, which carries the bucket and ARN.
func TestPrivateCreateLogsAFailedWalk(t *testing.T) {
	fx, fake, token, _ := privateStorageFixture(t, "code-priv-timing-fail")
	enableInstances(t, fx, "titogo", privateManifest())
	fake.FailNext["EnsureBucket"] = errors.New("injected: create bucket carlos-bab-titogo-acme for arn:aws:iam::123456789012:user/carlos-store-bab-titogo-acme: AccessDenied")
	lines := captureTimingLines(t)

	status, out := createInstance(t, fx, token, `{"host":"acme.go.tito.io","region":"ie"}`)
	if status != http.StatusBadGateway {
		t.Fatalf("create = %d %s, want 502", status, out)
	}
	got := lines()
	if len(got) != 1 {
		t.Fatalf("timing lines = %q, want one", got)
	}
	line := got[0]
	if !strings.Contains(line, " outcome=walk:error ") || !strings.Contains(line, " bucket=") {
		t.Fatalf("line = %s, want outcome walk:error and the bucket step", line)
	}
	for _, secret := range []string{"carlos-bab-titogo-acme", "arn:", "123456789012", "AccessDenied", "injected"} {
		if strings.Contains(line, secret) {
			t.Errorf("line carries %q: %s", secret, line)
		}
	}
}

// A create whose app does not give instances their own storage logs no
// timing line: the trace is armed only on the private-storage path.
func TestPlainCreateLogsNoTimingLine(t *testing.T) {
	fx, token := instanceFixture(t, "code-plain-timing")
	enableInstances(t, fx, "titogo", titoManifest())
	lines := captureTimingLines(t)
	status, out := createInstance(t, fx, token, `{"host":"plain.go.tito.io","region":"ie"}`)
	if status != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", status, out)
	}
	if got := lines(); len(got) != 0 {
		t.Fatalf("timing lines = %q, want none", got)
	}
}
