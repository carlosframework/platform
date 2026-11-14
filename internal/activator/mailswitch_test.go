package activator

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// switchedIf is a MailSwitch that reads every app it names as on and
// every other as off: a switch that always reads.
func switchedIf(on func(acct, app string) bool) func(string, string) MailSwitchState {
	return func(acct, app string) MailSwitchState {
		if on(acct, app) {
			return MailSwitchOn
		}
		return MailSwitchOff
	}
}

// An unreadable switch is never read as off (Fable's final review, P2-2,
// ruled 2026-11-14). The instance's own environment decides: a From and no
// SMTP host submits, anything else keeps what its bundle carries. Before
// the fix an unknown answer was off, so a switched app's instance started
// in a store blip after an agent restart had neither channel.
func TestMailUnknownSwitchDecidedByTheBundle(t *testing.T) {
	unknown := func(string, string) MailSwitchState { return MailSwitchUnknown }
	rt := registry.Route{Host: "a.docs.example.com", Account: "abcxyz", App: "docs", Provisioned: true}
	handMade := rt
	handMade.Host, handMade.Provisioned = "handmade.docs.example.com", false
	const from, host = "hello@docs.example.com", "email-smtp.eu-west-1.amazonaws.com"
	for _, c := range []struct {
		name string
		rt   registry.Route
		env  map[string]string
		want bool
	}{
		{"a From and no SMTP host: switched, submit", rt, map[string]string{"TITO_MAIL_FROM": from, "APP": "1"}, true},
		{"the default stem's From", rt, map[string]string{"CARLOS_MAIL_FROM": from}, true},
		{"a tenant's CARLOS_MAIL changes nothing", rt, map[string]string{"TITO_MAIL_FROM": from, "CARLOS_MAIL": "off"}, true},
		{"From and SMTP host: mid-flip, SMTP works", rt, map[string]string{"TITO_MAIL_FROM": from, "TITO_SMTP_HOST": host}, false},
		{"SMTP only: an unswitched app", rt, map[string]string{"TITO_SMTP_HOST": host, "TITO_SMTP_FROM": from}, false},
		{"no mail at all", rt, map[string]string{"APP": "1"}, false},
		{"an empty From", rt, map[string]string{"TITO_MAIL_FROM": ""}, false},
		{"a hand-made route still cannot submit", handMade, map[string]string{"TITO_MAIL_FROM": from}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &ExecBackend{ServedPools: eligibleSharedPools, Mail: &failingForwarder{}, MailSwitch: unknown}
			got := b.agentOwnedVars(c.rt, "/run/carlos/x.sock.control", c.env, true)
			v, ok := got["CARLOS_MAIL"]
			if c.want && v != "submit" {
				t.Fatalf("CARLOS_MAIL = %q (present %v), want submit", v, ok)
			}
			if !c.want && ok {
				t.Fatalf("CARLOS_MAIL = %q, want it stripped", v)
			}
		})
	}

	// Each host is logged once, saying which channel it got.
	buf := captureLog(t)
	b := &ExecBackend{ServedPools: eligibleSharedPools, Mail: &failingForwarder{}, MailSwitch: unknown}
	for range 3 {
		b.agentOwnedVars(rt, "/run/carlos/x.sock.control", map[string]string{"TITO_MAIL_FROM": from}, true)
	}
	if n := strings.Count(buf.String(), "could not be read"); n != 1 || !strings.Contains(buf.String(), "starts with submission") {
		t.Fatalf("logged %d times: %q", n, buf.String())
	}

	// The verb forwards an unknown app to the mailer, which reads the
	// switch itself; only an app known to be off is refused at the socket.
	for _, c := range []struct {
		sw   func(string, string) MailSwitchState
		want bool
	}{
		{unknown, true},
		{switchedIf(func(string, string) bool { return true }), true},
		{switchedIf(func(string, string) bool { return false }), false},
		{nil, false},
	} {
		if got := (&ExecBackend{MailSwitch: c.sw}).mailVerbSwitched("abcxyz", "docs"); got != c.want {
			t.Errorf("verb switched = %v, want %v", got, c.want)
		}
	}

	// The spawn-time warning is for a switch read as on, never an unknown
	// one: it reads no manifest.
	nb := &ExecBackend{MailSwitch: unknown, ManifestOf: func(registry.Route, string) (*release.Manifest, error) {
		t.Fatal("an unknown switch read the manifest")
		return nil, nil
	}}
	nb.warnUndeclaredMailBuild(rt, "v1")
}
