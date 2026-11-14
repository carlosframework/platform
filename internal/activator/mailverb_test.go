package activator

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/mailsubmit"
	"github.com/carlosframework/platform/internal/registry"
)

// mailRecorder is a mailsubmit.Forwarder that records the stamped requests
// and accepts every one.
type mailRecorder struct {
	mu    sync.Mutex
	calls []mailsubmit.SendRequest
}

func (m *mailRecorder) Send(_ context.Context, req mailsubmit.SendRequest) (int, mailsubmit.Answer, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, req)
	return http.StatusOK, mailsubmit.Answer{MessageID: "m-1"}, "", nil
}

func (m *mailRecorder) hosts() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, c := range m.calls {
		out = append(out, c.Host)
	}
	return out
}

// mailPost sends one well-formed POST /v1/mail on a control socket.
func mailPost(t *testing.T, ctl, bearer string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"from": "hello@docs.example.com", "to": []string{"x@example.org"},
		"raw": base64.StdEncoding.EncodeToString([]byte("From: hello@docs.example.com\r\n\r\nhi\r\n")),
		// The body naming another host changes nothing (test 8.2).
		"host": "someone-else.example.com",
	})
	req, err := http.NewRequest(http.MethodPost, "http://carlos/v1/mail", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := socketClient(ctl).Do(req)
	if err != nil {
		t.Fatalf("dial control socket %s: %v", ctl, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// POST /v1/mail is mounted at BOTH bind sites (design decision 1): the flat
// spawn and the nested listener. It is mounted under its own condition, so
// with Timers and UpdatesReader both nil it is still there, and with Mail
// nil it is absent at both.
func TestMailVerbMountedAtBothBindSites(t *testing.T) {
	t.Run("flat, mounted", func(t *testing.T) {
		b := testExecBackend(t) // Timers and UpdatesReader nil
		rec := &mailRecorder{}
		b.Mail, b.MailSwitch = rec, func(string, string) MailSwitchState { return MailSwitchOn }
		ctl, token, stop := startAndReachControlSocket(t, b, "flatmail.example.com")
		defer stop()
		if code := mailPost(t, ctl, token); code != http.StatusOK {
			t.Fatalf("POST /v1/mail on the flat socket = %d", code)
		}
		if h := rec.hosts(); len(h) != 1 || h[0] != "flatmail.example.com" {
			t.Fatalf("stamped hosts %v, want the socket's", h)
		}
		if code := mailPost(t, ctl, "not-the-token"); code != http.StatusUnauthorized {
			t.Fatalf("wrong bearer = %d", code)
		}
	})
	t.Run("flat, not mounted", func(t *testing.T) {
		b := testExecBackend(t)
		ctl, token, stop := startAndReachControlSocket(t, b, "flatnomail.example.com")
		defer stop()
		if code := mailPost(t, ctl, token); code != http.StatusNotFound {
			t.Fatalf("POST /v1/mail with Mail nil = %d, want 404", code)
		}
	})
	nested := func(t *testing.T, mail mailsubmit.Forwarder) (string, string, func()) {
		b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
		b.GenContainment = true
		b.Mail, b.MailSwitch = mail, func(string, string) MailSwitchState { return MailSwitchOn }
		p0 := b.pathsFor(rt)
		if err := os.MkdirAll(p0.runDir, 0o750); err != nil {
			t.Fatal(err)
		}
		sock := nestedGenSocketIn(p0.runDir, 7)
		p, ctl, logs, _, err := b.prepareAt(rt, instancectl.RoleRun, sock, 7)
		if err != nil {
			t.Fatalf("prepareAt: %v", err)
		}
		if ctl == nil {
			t.Fatal("prepareAt bound no control listener")
		}
		env, err := readEnvFileBeneath(p.dataDir, rt.Host+".env")
		if err != nil {
			t.Fatal(err)
		}
		return sock + ".control", env["CARLOS_ADMIN_TOKEN"], func() {
			ctl.Close()
			if logs != nil {
				logs.Close()
			}
		}
	}
	t.Run("nested, mounted", func(t *testing.T) {
		rec := &mailRecorder{}
		ctl, token, stop := nested(t, rec)
		defer stop()
		if code := mailPost(t, ctl, token); code != http.StatusOK {
			t.Fatalf("POST /v1/mail on the nested socket = %d", code)
		}
		if h := rec.hosts(); len(h) != 1 || h[0] == "someone-else.example.com" {
			t.Fatalf("stamped hosts %v", h)
		}
	})
	t.Run("nested, not mounted", func(t *testing.T) {
		ctl, token, stop := nested(t, nil)
		defer stop()
		if code := mailPost(t, ctl, token); code != http.StatusNotFound {
			t.Fatalf("POST /v1/mail with Mail nil = %d, want 404", code)
		}
	})
}

// Test 8.7 (design decision 11): CARLOS_MAIL=submit follows the bind, not
// mailer health; it needs the switch, the bound socket, the mounted verb and
// an instance record, and anything else strips it, a tenant's own value
// included.
func TestCarlosMailFollowsTheBind(t *testing.T) {
	on := switchedIf(func(acct, app string) bool { return acct == "abcxyz" && app == "docs" })
	off := func(string, string) MailSwitchState { return MailSwitchOff }
	provisioned := registry.Route{Host: "a.docs.example.com", Account: "abcxyz", App: "docs", Provisioned: true}
	handMade := provisioned
	handMade.Provisioned = false
	handMade.Host = "handmade.docs.example.com"
	tenant := map[string]string{"CARLOS_MAIL": "submit", "APP": "1"}
	// A forwarder that would fail every send: health is not consulted.
	failing := &failingForwarder{}
	for _, c := range []struct {
		name    string
		mail    mailsubmit.Forwarder
		sw      func(string, string) MailSwitchState
		rt      registry.Route
		control bool
		want    bool
	}{
		{"switched, bound, provisioned", failing, on, provisioned, true, true},
		{"switched, no control socket", failing, on, provisioned, false, false},
		{"switched, bound, hand-made route", failing, on, handMade, true, false},
		{"switch off", failing, off, provisioned, true, false},
		{"another app is switched", failing, on, registry.Route{Host: "s.example.com", Account: "abcxyz", App: "sheets", Provisioned: true}, true, false},
		{"no switch reader", failing, nil, provisioned, true, false},
		{"verb not mounted", nil, on, provisioned, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &ExecBackend{ServedPools: eligibleSharedPools, Mail: c.mail, MailSwitch: c.sw}
			for _, file := range []map[string]string{{}, tenant} {
				got := b.agentOwnedVars(c.rt, "/run/carlos/x.sock.control", file, c.control)
				v, ok := got["CARLOS_MAIL"]
				if c.want && (!ok || v != "submit") {
					t.Fatalf("file %v: CARLOS_MAIL = %q (present %v), want submit", file, v, ok)
				}
				if !c.want && ok {
					t.Fatalf("file %v: CARLOS_MAIL = %q, want it stripped", file, v)
				}
				if got["APP"] != file["APP"] {
					t.Fatalf("the tenant's own variable changed: %v", got)
				}
			}
		})
	}
	if failing.calls != 0 {
		t.Fatal("composing CARLOS_MAIL called the mailer")
	}

	// A hand-made route of a switched app is logged at error level, once
	// per host, with the remedy.
	buf := captureLog(t)
	b := &ExecBackend{ServedPools: eligibleSharedPools, Mail: failing, MailSwitch: on}
	for range 3 {
		b.agentOwnedVars(handMade, "/run/carlos/x.sock.control", nil, true)
	}
	if n := strings.Count(buf.String(), "has no instance record"); n != 1 {
		t.Fatalf("logged %d times, want once: %q", n, buf.String())
	}
	if !strings.Contains(buf.String(), "ERROR") || !strings.Contains(buf.String(), handMade.Host) || !strings.Contains(buf.String(), "switch submission off") {
		t.Fatalf("log line %q", buf.String())
	}
}

type failingForwarder struct{ calls int }

func (f *failingForwarder) Send(context.Context, mailsubmit.SendRequest) (int, mailsubmit.Answer, string, error) {
	f.calls++
	return 0, mailsubmit.Answer{}, "", io.ErrUnexpectedEOF
}

// A seed has no control socket, so it can never submit: a tenant-supplied
// CARLOS_MAIL is stripped with the two control-channel variables.
func TestSeedVarsStripCarlosMail(t *testing.T) {
	got := seedVars(map[string]string{"CARLOS_MAIL": "submit", "CARLOS_CONTROL_SOCKET": "/x", "CARLOS_PURGE": "header", "APP": "1"}, "h.example.com")
	for _, k := range []string{"CARLOS_MAIL", "CARLOS_CONTROL_SOCKET", "CARLOS_PURGE"} {
		if _, ok := got[k]; ok {
			t.Errorf("seedVars kept %s", k)
		}
	}
	if got["APP"] != "1" || got["CARLOS_HOST"] != "h.example.com" {
		t.Fatalf("seedVars = %v", got)
	}
}
