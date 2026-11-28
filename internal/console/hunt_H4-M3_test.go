package console

import (
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
)

func TestHunt_H4_M3_MemberCannotManageFleetBoxes(t *testing.T) {
	for _, action := range []string{"add", "rotate", "detach", "tags"} {
		t.Run(action, func(t *testing.T) {
			fx, owner := huntFleetFixture(t, "hunt-m3-owner")
			if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, time.Now()); err != nil {
				t.Fatal(err)
			}
			member := huntCLIToken(t, fx, "alice@keymail.dev", "hunt-m3-member")
			base := fleetsURL(fx, fx.sqid)
			if code, out := postJSON(t, base+"/new", map[string]string{"name": "hunt", "bucket": "hunt-data"}, owner); code != http.StatusOK {
				t.Fatalf("setup fleet: %d %v", code, out)
			}
			base += "/hunt/boxes"
			if code, out := postJSON(t, base, map[string]string{"label": "existing"}, owner); code != http.StatusOK {
				t.Fatalf("setup box: %d %v", code, out)
			}
			reg := openTestReg(t, fx)
			defer reg.Close()
			before, err := reg.ListFleetBoxes("hunt")
			if err != nil {
				t.Fatal(err)
			}
			path := base + "/existing/" + action
			body := map[string]string{}
			if action == "add" {
				path = base
				body["label"] = "attacker"
			}
			if action == "tags" {
				body["tags"] = "attacker"
			}
			code, out := postJSON(t, path, body, member)
			after, err := reg.ListFleetBoxes("hunt")
			if err != nil {
				t.Fatal(err)
			}
			if action == "add" || action == "rotate" {
				auth, err := reg.FleetChannelAuth()
				if err != nil {
					t.Fatal(err)
				}
				hub := &edge.TunnelHub{}
				hub.SetDynamicAuth(auth)
				label := "existing"
				if action == "add" {
					label = "attacker"
				}
				token, _ := out["token"].(string)
				if fleet, ok := hub.VerifyDynamic("hunt/"+label, token); ok {
					t.Errorf("member-issued %s token authenticates at edge as fleet=%q; want rejection", action, fleet)
				}
			}
			changed := len(before) != len(after)
			if len(before) == len(after) {
				changed = before[0].TokenHash != after[0].TokenHash || before[0].Status != after[0].Status || before[0].Tags != after[0].Tags
			}
			if code != http.StatusForbidden && code != http.StatusNotFound || changed {
				t.Errorf("member fleet %s: status=%d state_changed=%v token_returned=%v; want refusal and unchanged registry", action, code, changed, out["token"] != "" && out["token"] != nil)
			}
		})
	}
}
