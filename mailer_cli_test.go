package main

import (
	"bytes"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// runMailerServeBinary runs `carlos mailer serve` from a scratch directory
// with env added to carlosTestEnv's, and returns its exit code and stderr.
func runMailerServeBinary(t *testing.T, env ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(buildCarlos(t), "mailer", "serve")
	cmd.Dir = t.TempDir()
	cmd.Env = carlosTestEnv(t, append([]string{"LISTEN_PID=", "LISTEN_FDS="}, env...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run: %v", err)
	}
	return cmd.ProcessState.ExitCode(), stderr.String()
}

// mailerBaseEnv is everything carlos mailer serve reads before the socket.
var mailerBaseEnv = []string{"CARLOS_DEPLOYMENT_BUCKET=b", "CARLOS_MAIL_REGION=eu-west-1", "CARLOS_DEPLOYMENT_REGION=eu-west-1", "STATE_DIRECTORY=/nonexistent"}

// With no socket from systemd the mailer refuses to start, with one line,
// rather than binding the path itself.
func TestMailerServeRefusesWithoutSocket(t *testing.T) {
	code, stderr := runMailerServeBinary(t, mailerBaseEnv...)
	if code == 0 {
		t.Fatal("mailer serve with no socket exited 0")
	}
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "LISTEN_PID") {
		t.Fatalf("stderr = %q, want one line naming the missing socket", stderr)
	}
}

// Plan round 1 P2-3: the mailer names its AWS regions explicitly, and
// refuses to start without either, naming the missing key, before it
// serves anything (it never reaches the socket).
func TestMailerRefusesWithoutRegion(t *testing.T) {
	for _, missing := range []string{"CARLOS_MAIL_REGION", "CARLOS_DEPLOYMENT_REGION", "CARLOS_DEPLOYMENT_BUCKET"} {
		var env []string
		for _, kv := range mailerBaseEnv {
			if strings.HasPrefix(kv, missing+"=") {
				kv = missing + "="
			}
			env = append(env, kv)
		}
		code, stderr := runMailerServeBinary(t, env...)
		lines := strings.Split(strings.TrimSpace(stderr), "\n")
		if code == 0 || len(lines) != 1 || !strings.Contains(lines[0], missing) || strings.Contains(stderr, "LISTEN_PID") {
			t.Errorf("without %s: exit %d, stderr %q; want one line naming it", missing, code, stderr)
		}
	}
	// CARLOS_REGION is a placement label, never the AWS region: it does
	// not stand in for either.
	code, stderr := runMailerServeBinary(t, "CARLOS_REGION=eu-west-1", "CARLOS_DEPLOYMENT_BUCKET=b", "STATE_DIRECTORY=/x")
	if code == 0 || !strings.Contains(stderr, "CARLOS_MAIL_REGION") {
		t.Errorf("CARLOS_REGION alone: exit %d, stderr %q", code, stderr)
	}
}
