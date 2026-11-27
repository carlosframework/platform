package edge

// Hunt H5-M11 (verifier: opus). The gate login limiter is keyed on
// clientKey(r)+host, and clientKey reads r.RemoteAddr (gate.go). Behind
// backhaul, a login that arrives at the home edge over a verified hop keeps
// the sending edge's address as its RemoteAddr (acceptHop does not rewrite
// it to the forwarded client). So every visitor entering through one sending
// edge shares a single limiter bucket: one client's ten wrong passwords
// exhaust the burst, and a DIFFERENT client's correct password is then
// answered 429 before its password is ever checked.
//
// Production wiring: two real edges over a real TLS hop; a gated route homed
// on annie. Two distinct client source addresses stand in for two visitors;
// the secure assertion is that the second visitor's correct password is
// honoured despite the first's wrong guesses.

import (
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/gate"
)

func loginVia(t *testing.T, client *http.Client, host, password string) *http.Response {
	t.Helper()
	form := url.Values{"password": {password}, "next": {"/"}}
	req, err := http.NewRequest(http.MethodPost, "https://"+host+"/.carlos/gate", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("login POST: %v", err)
	}
	return resp
}

func TestHunt_H5_M11_BackhaulCollapsesLoginBucket(t *testing.T) {
	s := huntBackhaulScene(t, []string{e2eHomedHost})
	if s.clientIP == "" {
		t.Skip("needs a second loopback source address to stand in for a second visitor")
	}
	h, err := gate.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	gateHostOnAnnie(t, s, e2eHomedHost, h)

	// Victim: a client dialling from a DIFFERENT real source than the scene
	// client (the attacker). Both still reach annie over the same hop.
	victim := e2eClientFor(s.b, s.ca, &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})

	for i := 0; i < gateBurstForTest(); i++ {
		resp := loginVia(t, s.b.client, e2eHomedHost, "wrong")
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("attacker hit 429 on its own attempt %d before exhausting the burst", i)
		}
	}

	resp := loginVia(t, victim, e2eHomedHost, "correct horse")
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		t.Fatalf("H5-M11: a second visitor's CORRECT password was answered 429 — the attacker's ten wrong guesses " +
			"through the sending edge exhausted a limiter bucket keyed on the sending edge's address, shared by every visitor")
	}
	if len(resp.Cookies()) == 0 && resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("victim login = %d with no cookie; want a gate cookie", resp.StatusCode)
	}
}

func gateBurstForTest() int { return 10 }
