package edge

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/registry"
)

const signinGatedCol = "https://console.example.com 0123456789abcdef0123456789abcdef"

// A fleet forward front's prefix never selects a gated target (#1722), and
// a sign-in target is gated (Route.Gated, #852 spec §5.2): the hub never
// judges a login or a pass for a fleet hostname, even for a row that
// carries signin alone.
func TestSigninFleetFrontNotSigninTarget(t *testing.T) {
	for _, c := range []struct {
		name         string
		gate, signin string
		want         bool
	}{
		{"open", "", "", true},
		{"password gate", "$2a$10$pw", "", false},
		{"sign-in gate", "$2a$10$unknowable", signinGatedCol, false},
		{"signin alone", "", signinGatedCol, false},
	} {
		tu := upstream{route: registry.Route{Host: "t.example.com", Kind: "instance", Gate: c.gate, SignIn: c.signin}}
		if got := fleetFrontTarget(tu); got != c.want {
			t.Errorf("%s: fleetFrontTarget = %v, want %v", c.name, got, c.want)
		}
		// The same question elsewhere: the page cache and a login passed down
		// a -tunnel row answer it with Gated too.
		page := registry.Route{Host: "t.example.com", Kind: "instance", Status: "ready", Gate: c.gate, SignIn: c.signin}
		if got := pageRowEligible(page); got != c.want {
			t.Errorf("%s: pageRowEligible = %v, want %v", c.name, got, c.want)
		}
		front := upstream{route: page, tenancy: tenancy{Arm: ArmTunnel}}
		if got := loginPassesThrough(front, front); got != c.want {
			t.Errorf("%s: loginPassesThrough = %v, want %v", c.name, got, c.want)
		}
	}
}

// A sign-in target never accepts carlos_gate, whatever its Gate holds (spec
// §5.1), and a row carrying signin alone is never served as ungated:
// admitGate tests SignIn before Gate, and until the edge admits by pass it
// admits nobody. A login POST on one is not proxied either.
func TestSigninTargetNeverTakesTheGateCookie(t *testing.T) {
	backend, seen := cookieEchoBackend(t, "secret page")
	h, err := gate.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	reg := openReg(t)
	const host = "gated.example.com"
	if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, &fakeActivator{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	cookie := gate.CookieName + "=" + gate.Mint(host, h, time.Now().Add(time.Hour))
	for _, pair := range [][2]string{{h, signinGatedCol}, {"", signinGatedCol}} {
		if err := reg.SetGate(host, pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
		if err := e.Reload(); err != nil {
			t.Fatal(err)
		}
		*seen = ""
		resp := doHost(t, srv, http.MethodGet, host, "/", cookie)
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode == http.StatusOK || strings.Contains(string(b), "secret page") || *seen != "" {
			t.Fatalf("gate %q signin set: a carlos_gate cookie got %d %q (upstream saw %q)", pair[0], resp.StatusCode, b, *seen)
		}
		form := url.Values{"password": {"correct horse"}, "next": {"/"}}
		req, _ := http.NewRequest(http.MethodPost, srv.URL+gate.LoginPath, strings.NewReader(form.Encode()))
		req.Host = host
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://"+host)
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		post, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		post.Body.Close()
		if len(post.Cookies()) != 0 || post.StatusCode == http.StatusOK || *seen != "" {
			t.Fatalf("gate %q signin set: a login POST got %d, cookies %v (upstream saw %q)", pair[0], post.StatusCode, post.Cookies(), *seen)
		}
	}
}
