package edge

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/signin"
)

// TestSigninUpperCaseHostIsGated: main's host fold (#1971) lets a Host in
// capitals reach the route its lower-case form names. A sign-in target
// reached that way is gated exactly as under its own name: the Sign-in page
// with its link, nothing to the app; the start leg names the lower-case host
// the console accepts; and only a valid pass admits.
func TestSigninUpperCaseHostIsGated(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "annie")
	mixed := strings.ToUpper(sgHost[:1]) + sgHost[1:]
	for _, host := range []string{strings.ToUpper(sgHost), mixed, strings.ToUpper(sgHost) + ":443"} {
		wantSigninPage(t, host, s.get(host, "/docs"), http.StatusUnauthorized, true)
		rec := s.get(host, signin.LegPrefix+"/start?next=%2Fdocs")
		loc, err := url.Parse(rec.Header().Get("Location"))
		if rec.Code != http.StatusSeeOther || err != nil || loc.Query().Get("h") != sgHost {
			t.Fatalf("%s: start leg %d %q, want a redirect naming h=%s", host, rec.Code, rec.Header().Get("Location"), sgHost)
		}
		bad := mintPass(t, s.root, time.Now(), func(p *signin.Pass) { p.GID = strings.Repeat("f", 32) })
		wantSigninPage(t, host+" wrong gid", s.get(host, "/", passCookie(bad)), http.StatusUnauthorized, true)
	}
	if saw := s.appSaw(); len(saw) != 0 {
		t.Fatalf("the app saw %q before any valid pass", saw)
	}
	if rec := s.get(strings.ToUpper(sgHost), "/", passCookie(mintPass(t, s.root, time.Now(), nil))); rec.Code != http.StatusOK {
		t.Fatalf("a good pass on the upper-case host: %d %q", rec.Code, rec.Body.String())
	}
}
