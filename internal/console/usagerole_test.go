package console

// The usage role and its switch (instance usage design §9, §12): a
// credential that reads one app's usage and nothing else, minted by an
// owner through the services doors only while CONSOLE_INSTANCE_USAGE is on.

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// usageDoor is the one door the usage role reaches.
const usageDoor = "GET /api/cli/apps/{account}/{app}/usage"

// usageFixture is the console fixture with the instance usage switch set
// to on.
func usageFixture(t *testing.T, on bool) *consoleFixture {
	t.Helper()
	return newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(c *Config) { c.InstanceUsage = on }})
}

func usageURL(fx *consoleFixture, app string) string {
	return fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/" + app + "/usage"
}

// TestUsageRouteGatedBySwitch: off, the route is not registered and a
// member meets the mux's 404; on, it is registered and the member gets
// past it.
func TestUsageRouteGatedBySwitch(t *testing.T) {
	off := usageFixture(t, false)
	if _, ok := off.srv.cliRoles[usageDoor]; ok {
		t.Fatalf("switch off: %s is registered", usageDoor)
	}
	member := cliToken(t, off, "paul@keymail.dev", "code-usage-off")
	if status, body := getRaw(t, usageURL(off, "kass"), member); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("switch off: member at the usage route = %d %q, want the mux's 404", status, body)
	}

	on := usageFixture(t, true)
	set, ok := on.srv.cliRoles[usageDoor]
	if !ok {
		t.Fatalf("switch on: %s is not registered", usageDoor)
	}
	if got := set.Roles(); !slices.Equal(got, []svcrole.Role{svcrole.Admin, svcrole.Instance, svcrole.Operate, svcrole.Usage}) {
		t.Errorf("switch on: %s takes %v, want [admin instance operate usage]", usageDoor, got)
	}
	member = cliToken(t, on, "paul@keymail.dev", "code-usage-on")
	if status, body := getRaw(t, usageURL(on, "kass"), member); status == http.StatusNotFound || status == http.StatusUnauthorized || status == http.StatusForbidden {
		t.Fatalf("switch on: member at the usage route = %d %s, want past the gates", status, body)
	}
}

// TestMintUsage: a usage credential names one app, is refused while the
// switch is off at both mint doors, and once minted reaches the usage door
// of its own app and nothing else.
func TestMintUsage(t *testing.T) {
	const noApp = "A usage credential must name one app. Nothing was minted."
	const off = "Usage credentials are not available on this console. Nothing was minted."

	// The API door.
	for _, c := range []struct {
		name string
		on   bool
		app  string
		want string
	}{
		{"on, no app", true, "", noApp},
		{"off, an app", false, "kass", off},
		{"off, no app", false, "", off},
	} {
		t.Run("api "+c.name, func(t *testing.T) {
			fx := usageFixture(t, c.on)
			owner := cliToken(t, fx, "paul@keymail.dev", "code-usage-mint")
			status, body := postRaw(t, fx.ts.URL+"/api/cli/services/"+fx.sqid, mintBody("meter", "usage", c.app), owner)
			if status != http.StatusBadRequest || jsonField(t, body, "error") != c.want {
				t.Errorf("mint = %d %s, want 400 %q", status, body, c.want)
			}
			if rows, err := fx.st.ServicePrincipals(OpsAccountID); err != nil || len(rows) != 0 {
				t.Errorf("ServicePrincipals = %d rows %v, want the mint refused", len(rows), err)
			}
		})
	}

	// The browser POST, hand-made: the form never offers usage. Both
	// refusals come before the passkey.
	for _, c := range []struct {
		name string
		on   bool
		app  string
		want string
	}{
		{"on, no app", true, "", noApp},
		{"off, an app", false, "kass", off},
		{"off, no app", false, "", off},
	} {
		t.Run("browser "+c.name, func(t *testing.T) {
			fx := usageFixture(t, c.on)
			b := signInPaul(t, fx)
			csrf := sessionToken(t, fx, b)
			status, loc, body := postForm(t, b, fx.u("/services/new"),
				url.Values{"csrf": {csrf}, "name": {"meter"}, "role": {"usage"}, "app": {c.app}})
			if strings.HasPrefix(loc, fx.fk.srv.URL) {
				t.Errorf("the refusal cost a passkey trip (-> %q)", loc)
			}
			if status != http.StatusSeeOther || loc != fx.path("/settings") {
				t.Fatalf("mint = %d -> %q, want 303 back to the page:\n%s", status, loc, body)
			}
			if _, _, page := get(t, b, fx.u("/settings")); !strings.Contains(page, c.want) {
				t.Errorf("the settings page does not say %q:\n%s", c.want, page)
			}
			if rows, err := fx.st.ServicePrincipals(OpsAccountID); err != nil || len(rows) != 0 {
				t.Errorf("ServicePrincipals = %d rows %v, want the mint refused", len(rows), err)
			}
		})
	}

	// On, with an app, the browser mints it as it mints any app-bound role.
	t.Run("browser on, an app", func(t *testing.T) {
		fx := usageFixture(t, true)
		b := signInPaul(t, fx)
		csrf := sessionToken(t, fx, b)
		status, _, body := postGated(t, fx, b, fx.u("/services/new"),
			url.Values{"csrf": {csrf}, "name": {"meter"}, "role": {"usage"}, "app": {"kass"}})
		if status != http.StatusOK {
			t.Fatalf("mint = %d:\n%s", status, body)
		}
		p, ok := fx.st.CLIPrincipal(paneSecret(t, body), time.Now())
		if !ok || p.Role != svcrole.Usage || p.App != "kass" {
			t.Fatalf("the minted secret resolves to %+v %v, want usage on kass", p, ok)
		}
	})

	// On, with an app, through the API: minted, and it reaches the usage
	// door of its own app only.
	fx := usageFixture(t, true)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "other", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, fx, "paul@keymail.dev", "code-usage-mint-on")
	status, body := postRaw(t, fx.ts.URL+"/api/cli/services/"+fx.sqid, mintBody("meter", "usage", "kass"), owner)
	if status != http.StatusCreated {
		t.Fatalf("mint = %d %s, want 201", status, body)
	}
	if got := jsonField(t, body, "role"); got != "usage" {
		t.Errorf("minted role = %q, want usage", got)
	}
	if doors := jsonStrings(t, body, "doors"); !slices.Equal(doors, []string{usageDoor}) {
		t.Errorf("doors = %v, want exactly [%s]", doors, usageDoor)
	}
	tok := jsonField(t, body, "token")
	if status, body := getRaw(t, usageURL(fx, "kass"), tok); status == http.StatusNotFound || status == http.StatusUnauthorized || status == http.StatusForbidden {
		t.Errorf("usage credential at its own app's usage door = %d %s, want past the gates", status, body)
	}
	otherStatus, otherBody := getRaw(t, usageURL(fx, "other"), tok)
	ghostStatus, ghostBody := getRaw(t, usageURL(fx, "ghost"), tok)
	if otherStatus != http.StatusNotFound || ghostStatus != http.StatusNotFound || otherBody != ghostBody {
		t.Errorf("another app = %d %q, an unknown app = %d %q; want the same 404 bytes", otherStatus, otherBody, ghostStatus, ghostBody)
	}
	// Its own app's other reads stay shut: the role gate's 403.
	if status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/analytics", tok); status != http.StatusForbidden {
		t.Errorf("usage credential at the analytics read = %d %s, want 403", status, body)
	}
}

// TestResolveUsageWithoutAppFailsClosed: the Run rule's twin. A usage row
// bound to no app is a row this console did not write, and it does not
// resolve; the same row bound to an app does.
func TestResolveUsageWithoutAppFailsClosed(t *testing.T) {
	s := openTestStore(t)
	insertTokenRow(t, s, "usage-kass", cliKindService, OpsAccountID, "kass", string(svcrole.Usage), 0, 0, 0)
	if p, ok := s.CLIPrincipal("usage-kass", time.Now()); !ok || p.Role != svcrole.Usage || p.App != "kass" {
		t.Fatalf("app-bound usage row = %+v %v, want it to resolve", p, ok)
	}
	insertTokenRow(t, s, "usage-wide", cliKindService, OpsAccountID, "", string(svcrole.Usage), 0, 0, 0)
	if p, ok := s.CLIPrincipal("usage-wide", time.Now()); ok {
		t.Fatalf("usage row bound to no app resolved to %+v", p)
	}
}

// TestServicesFormNeverListsUsage: usage credentials are minted with
// carlos services, so the form's role list skips usage, switch on or off,
// as it skips platform.
func TestServicesFormNeverListsUsage(t *testing.T) {
	for _, on := range []bool{false, true} {
		fx := usageFixture(t, on)
		acct := planAccount(t, fx, 501)
		p := &page{}
		fx.srv.servicePane(p, acct)
		if !slices.Contains(p.ServiceRoles, string(svcrole.Publish)) {
			t.Fatalf("switch %v: the form offers %v, want publish among them", on, p.ServiceRoles)
		}
		if slices.Contains(p.ServiceRoles, string(svcrole.Usage)) {
			t.Errorf("switch %v: the form offers %v, want no %q", on, p.ServiceRoles, svcrole.Usage)
		}
	}
}

// TestRotateUsageRefusedWhileSwitchOff: a usage credential minted while
// the switch was on gets no fresh secret once it is off, at either rotate
// door, and its secret still works. The refusal reads the stored role: an
// operate credential rotates as before, and with the switch on a usage
// credential rotates too.
func TestRotateUsageRefusedWhileSwitchOff(t *testing.T) {
	fx := usageFixture(t, false)
	meter := serviceToken(t, fx.st, OpsAccountID, "meter", "kass", svcrole.Usage)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-usage-rotate")
	stillWorks := func(why string) {
		t.Helper()
		if p, ok := fx.st.CLIPrincipal(meter, time.Now()); !ok || p.Role != svcrole.Usage {
			t.Fatalf("%s: the original secret = %+v %v, want it to authenticate unchanged", why, p, ok)
		}
	}

	status, body := postRaw(t, fx.ts.URL+"/api/cli/services/"+fx.sqid+"/meter/rotate", map[string]string{}, owner)
	if status != http.StatusBadRequest || jsonField(t, body, "error") != usageCopyOff {
		t.Errorf("API rotate = %d %s, want 400 %q", status, body, usageCopyOff)
	}
	stillWorks("API rotate")

	b := signInPaul(t, fx)
	csrf := sessionToken(t, fx, b)
	status, loc, page := postForm(t, b, fx.u("/services/rotate"), url.Values{"csrf": {csrf}, "name": {"meter"}})
	if strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Errorf("the browser refusal cost a passkey trip (-> %q)", loc)
	}
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("browser rotate = %d -> %q, want 303 back to the page:\n%s", status, loc, page)
	}
	if _, _, page := get(t, b, fx.u("/settings")); !strings.Contains(page, usageCopyOff) {
		t.Errorf("the settings page does not say %q", usageCopyOff)
	}
	stillWorks("browser rotate")

	// Another role rotates with the switch off.
	serviceToken(t, fx.st, OpsAccountID, "ops", "kass", svcrole.Operate)
	if status, body := postRaw(t, fx.ts.URL+"/api/cli/services/"+fx.sqid+"/ops/rotate", map[string]string{}, owner); status != http.StatusOK {
		t.Errorf("operate rotate with the switch off = %d %s, want 200", status, body)
	}

	// With the switch on, the usage credential rotates.
	on := usageFixture(t, true)
	old := serviceToken(t, on.st, OpsAccountID, "meter", "kass", svcrole.Usage)
	onOwner := cliToken(t, on, "paul@keymail.dev", "code-usage-rotate-on")
	if status, body := postRaw(t, on.ts.URL+"/api/cli/services/"+on.sqid+"/meter/rotate", map[string]string{}, onOwner); status != http.StatusOK {
		t.Fatalf("usage rotate with the switch on = %d %s, want 200", status, body)
	}
	if _, ok := on.st.CLIPrincipal(old, time.Now()); ok {
		t.Error("the rotated-away secret still authenticates")
	}
}

// TestLinkedAppReachesTheUsageDoor: the usage read is this console's own
// count objects, so a member reading a linked app's usage gets past the
// linked-app guard, where the logs read beside it is refused.
func TestLinkedAppReachesTheUsageDoor(t *testing.T) {
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(c *Config) {
		c.TunnelHost = "tunnel.example.com"
		c.AppsDomain = "apps.example.com"
		c.InstanceUsage = true
	}})
	acct := linkOpsAccount(t, fx)
	linkToken := mintWalkLinkIn(t, fx.st, acct.ID)
	p, _ := fx.st.CLIPrincipal(linkToken, time.Now())
	if _, err := fx.st.CreateLinkedApp(acct.ID, "shop", "link:"+fx.sqid+"/"+p.LinkID, p.LinkID, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The history held verified active and counting started: the read
	// answers.
	fx.srv.usageNow = func() time.Time { return usageT0 }
	holdHosts(fx.srv, activeAt(usageAt1), true)
	seedUsageFrom(t, fx.rel, "2027-01-01", usageAt1)
	refusal := linkCopy(copyLD11, "app", "shop", "home", "walk-home")
	member := mintWalkPerson(t, fx.st)
	status, body := getRaw(t, usageURL(fx, "shop"), member)
	if status != http.StatusOK || linkJSONErr(body) == refusal {
		t.Errorf("member at a linked app's usage door = %d %s, want past the gates and the linked guard: 200", status, body)
	}
	status, body = getRaw(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/logs", member)
	if status != http.StatusConflict || linkJSONErr(body) != refusal {
		t.Errorf("member at a linked app's logs door = %d %s, want the linked refusal", status, body)
	}
}
