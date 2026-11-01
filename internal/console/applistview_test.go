package console

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAppListGroupsRenderExpiryAndOwnerControls(t *testing.T) {
	expiry := time.Date(2026, 11, 7, 14, 0, 0, 0, time.UTC)
	starred := appRow{App: "tmp-favourite", URL: "tmp-favourite.example.com", Starred: true, ExpiresAt: expiry}
	regular := appRow{App: "permanent"}
	temporary := appRow{App: "tmp-other", ExpiresAt: expiry}
	for _, owner := range []bool{false, true} {
		p := page{Account: &Account{Name: "Example"}, Nav: "/a/example", Base: "/a/tst", CSRF: "test-csrf", Role: RoleMember,
			Apps: []appRow{starred, regular, temporary}, StarredApps: []appRow{starred}, RegularApps: []appRow{regular}, TemporaryApps: []appRow{temporary},
			AppListCopy: appListCopy{Starred: "starred-heading", Regular: "regular-heading", Temporary: "temporary-heading"},
		}
		if owner {
			p.Role = RoleOwner
		}
		var out bytes.Buffer
		if err := templates.ExecuteTemplate(&out, "apps", p); err != nil {
			t.Fatal(err)
		}
		body := out.String()
		if strings.Count(body, `class="app-mark"`) != 3 {
			t.Fatal("app identity marks missing from grouped lists")
		}
		if strings.Contains(body, `action="/a/example`) {
			t.Fatal("mutation uses ambiguous account name")
		}
		if !strings.Contains(body, `action="/a/tst/apps/tmp-favourite/star"`) {
			t.Fatal("star form lacks canonical account path")
		}
		if strings.Count(body, `data-app-row data-app-name=`) != 3 {
			t.Fatalf("wrong row count: %d", strings.Count(body, `data-app-row data-app-name=`))
		}
		a, b, c := strings.Index(body, "starred-heading"), strings.Index(body, "regular-heading"), strings.Index(body, "temporary-heading")
		if !(a >= 0 && a < b && b < c) {
			t.Fatal("groups out of order")
		}
		if strings.Count(body, `datetime="2026-11-07T14:00:00Z"`) != 2 {
			t.Fatal("temporary expiry missing, including starred temporary app")
		}
		if got := strings.Count(body, `/extend"`); got != 0 {
			t.Fatalf("owner=%v: %d extension forms", owner, got)
		}
		if !strings.Contains(body, `aria-pressed="true"`) || !strings.Contains(body, `name="csrf" value="test-csrf"`) {
			t.Fatal("star state or CSRF absent")
		}
	}
}

func TestAppExpiryControlsOnlyInSettings(t *testing.T) {
	fx := newConsoleFixture(t)
	expiry := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	tempApp(t, fx, "tmp-settings", expiry)
	if err := fx.st.AddMember(OpsAccountID, "member@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	owner, _ := signInAs(t, fx, "paul@keymail.dev", "expiry-settings-owner")
	member, _ := signInAs(t, fx, "member@keymail.dev", "expiry-settings-member")
	action := `action="` + fx.path("/apps/tmp-settings/extend") + `"`
	for _, c := range []struct {
		name   string
		client *http.Client
		path   string
		want   bool
	}{
		{"owner settings", owner, "/apps/tmp-settings/settings", true},
		{"member settings", member, "/apps/tmp-settings/settings", false},
		{"owner index", owner, "/", false},
		{"permanent settings", owner, "/apps/kass/settings", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, _, body := get(t, c.client, fx.u(c.path))
			if status != http.StatusOK {
				t.Fatalf("status=%d", status)
			}
			if strings.Contains(body, action) != c.want {
				t.Fatalf("expiry form present=%v, want %v", strings.Contains(body, action), c.want)
			}
			if c.want && !strings.Contains(body, `name="csrf"`) {
				t.Fatal("expiry form has no CSRF token")
			}
		})
	}
}
