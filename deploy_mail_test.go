package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// TestDeployAndCanaryCarryTheMailDeclaration: `carlos deploy --mail submit`
// and `carlos canary deploy --mail submit` declare the build's mail
// transport exactly as `carlos ship --mail submit` does, through the same
// ship (apiSession.shipMail), against a real console: a value but submit
// is refused in ship's words before anything is written; the manifest
// carries the declaration; a re-deploy of the version with a different
// declaration is the console's conflict; and a console that does not echo
// it stops the deploy before the promote. A rootfs release has no door
// here: deploy and canary ship binaries and sites only, and the console
// refuses a rootfs release that declares --mail (PMS-C38).
//
// Each subtest has its own console because the ship door allows a token
// two uploads a minute (cliShipBurst).
func TestDeployAndCanaryCarryTheMailDeclaration(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	ctx := context.Background()
	deploy := func(e *regionE2E, version string, extra ...string) []string {
		args := []string{"deploy", "--app", "titogo", "--console", e.url, "--channel", "canary/e2e",
			"--version", version, "--timeout", "1s"}
		return append(append(args, extra...), artifact(t))
	}
	canary := func(e *regionE2E, version string, extra ...string) []string {
		args := []string{"canary", "deploy", "--app", "titogo", "--name", "probe", "--console", e.url,
			"--version", version, "--timeout", "1s"}
		return append(append(args, extra...), artifact(t))
	}
	mailOf := func(t *testing.T, e *regionE2E, version string) string {
		t.Helper()
		m, err := release.GetManifest(ctx, e.store, release.OpsAccount, "titogo", version)
		if err != nil {
			t.Fatalf("manifest %s: %v", version, err)
		}
		return m.Mail
	}

	t.Run("deploy", func(t *testing.T) {
		e := regionE2EConsole(t, "")
		for _, args := range [][]string{deploy(e, "v0", "--mail", "smtp"), canary(e, "v0", "--mail", "smtp")} {
			out, err := e.run(t, args...)
			if err == nil || !strings.Contains(out, fmt.Sprintf(shipBadMail, "smtp")) {
				t.Fatalf("%s --mail smtp: %v\n%s", args[0], err, out)
			}
		}
		if n := e.writes.Load(); n != 0 || e.releases(t) != 0 {
			t.Fatalf("a refused --mail wrote %d time(s) and stored %d release(s)", n, e.releases(t))
		}
		if out, _ := e.run(t, deploy(e, "v1", "--mail", "submit")...); mailOf(t, e, "v1") != release.MailSubmit {
			t.Fatalf("deploy --mail submit stored v1 without it:\n%s", out)
		}
		out, err := e.run(t, deploy(e, "v1")...)
		if err == nil || !strings.Contains(out, "version v1 was already shipped with a different mail declaration") {
			t.Fatalf("re-deploy of v1 with no declaration: %v\n%s", err, out)
		}
	})

	t.Run("canary", func(t *testing.T) {
		e := regionE2EConsole(t, "")
		if out, _ := e.run(t, canary(e, "v1", "--mail", "submit")...); mailOf(t, e, "v1") != release.MailSubmit {
			t.Fatalf("canary deploy --mail submit stored v1 without it:\n%s", out)
		}
		if out, _ := e.run(t, deploy(e, "v2")...); mailOf(t, e, "v2") != "" {
			t.Fatalf("deploy with no --mail stored a declaration:\n%s", out)
		}
	})

	t.Run("no echo", func(t *testing.T) {
		e := regionE2EConsole(t, "")
		e.mode.Store("no-mail-echo")
		for _, args := range [][]string{deploy(e, "v1", "--mail", "submit"), canary(e, "v2", "--mail", "submit")} {
			out, err := e.run(t, args...)
			if err == nil || !strings.Contains(out, shipMailNoEcho) {
				t.Fatalf("%s against a console that does not echo --mail: %v\n%s", args[0], err, out)
			}
		}
		keys, err := e.store.List(ctx, release.ChannelsPrefix(release.OpsAccount, "titogo"))
		if err != nil || len(keys) != 0 {
			t.Fatalf("a ship the console did not confirm was promoted: %v %v", keys, err)
		}
	})
}
