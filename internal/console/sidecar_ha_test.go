package console

import (
	"context"
	"encoding/json"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"net/http"
	"strings"
	"testing"
)

func TestSidecarHABirthOnly(t *testing.T) {
	for _, region := range []string{"", "ie"} {
		t.Run("home-"+region, func(t *testing.T) {
			fx := haCreateHome(t)
			createCapacityEvidence(t, fx.srv, "allow", func(m map[string]any) { m["served_pools"] = []string{""} })
			enableSidecars(t, fx.consoleFixture, "titogo", provision.SidecarManifest{Schema: 1, App: "titogo", Args: []string{"work"}})
			code, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"name":"bot","region":"`+region+`"}`)
			if code != 201 {
				t.Fatalf("create %d %s", code, out)
			}
			raw, _, err := fx.rel.Get(context.Background(), provision.SidecarRecordKey("bab", "titogo", "bot"))
			if err != nil {
				t.Fatal(err)
			}
			var rec map[string]any
			_ = json.Unmarshal(raw, &rec)
			if rec["ha"] != true || rec["region"] != nil && rec["region"] != "" {
				t.Fatalf("birth stamp: %s", raw)
			}
		})
	}
	t.Run("enable preserves legacy", func(t *testing.T) {
		fx := haCreateHome(t)
		createCapacityEvidence(t, fx.srv, "allow", func(m map[string]any) { m["served_pools"] = []string{""} })
		fx.srv.cfg.HARegions = nil
		enableSidecars(t, fx.consoleFixture, "titogo", provision.SidecarManifest{Schema: 1, App: "titogo", Args: []string{"work"}})
		code, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"name":"bot"}`)
		if code != 201 {
			t.Fatalf("legacy %d %s", code, out)
		}
		key := provision.SidecarRecordKey("bab", "titogo", "bot")
		before, _, _ := fx.rel.Get(context.Background(), key)
		fx.srv.cfg.HARegions = []string{"ie"}
		code, _, out = rawReq(t, http.MethodPut, sidecarEnableURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"args":["work"]}`)
		if code != 200 {
			t.Fatalf("enable %d %s", code, out)
		}
		after, _, _ := fx.rel.Get(context.Background(), key)
		if string(before) != string(after) {
			t.Fatal("enable migrated record")
		}
		var rec map[string]any
		_ = json.Unmarshal(after, &rec)
		if _, ok := rec["ha"]; ok {
			t.Fatal("legacy has stamp")
		}
	})
}

func TestSidecarHARefusals(t *testing.T) {
	for _, mode := range []string{"no-hibernate", "pool", "remote", "files", "lock", "unknown-data", "no-capacity"} {
		t.Run(mode, func(t *testing.T) {
			fx := haCreateHome(t)
			createCapacityEvidence(t, fx.srv, "allow", func(m map[string]any) { m["served_pools"] = []string{""} })
			m := provision.SidecarManifest{Schema: 1, App: "titogo", Args: []string{"work"}}
			region := ""
			want := 409
			switch mode {
			case "no-hibernate":
				v := false
				m.Hibernate = &v
				want = 400
			case "pool":
				m.Pool = "hapair"
			case "remote":
				region = "uk"
				fx.srv.cfg.HARegions = append(fx.srv.cfg.HARegions, "uk")
			case "unknown-data":
				fx.srv.cfg.SeedData = nil
				want = 503
			case "no-capacity":
				createCapacityEvidence(t, fx.srv, "zero", func(m map[string]any) { m["served_pools"] = []string{""} })
				want = 503
			default:
				key := activator.HibernatePrefix(fx.srv.cfg.HibernatePrefix, botHost) + "/lock.json"
				if mode == "files" {
					key = activator.HibernatePrefix(fx.srv.cfg.HibernatePrefix, botHost) + "/files/0/manifest.json"
				}
				if _, err := fx.srv.cfg.SeedData.Put(context.Background(), key, []byte("old"), ""); err != nil {
					t.Fatal(err)
				}
			}
			enableSidecars(t, fx.consoleFixture, "titogo", m)
			control := &haCreateStore{Store: fx.srv.cfg.Releases}
			fx.srv.cfg.Releases = control
			code, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"name":"bot","region":"`+region+`"}`)
			if mode == "no-hibernate" && !strings.Contains(string(out), "high availability sidecars must allow hibernation.") {
				t.Errorf("unapproved refusal copy: %s", out)
			}
			if code != want {
				t.Errorf("%s got %d %s want %d", mode, code, out, want)
			}
			if n, _ := control.counts(); n != 0 {
				t.Errorf("refusal attempted %d writes", n)
			}
		})
	}
}

func TestSidecarHABirthOnlyPlacement(t *testing.T) {
	for _, tc := range []struct {
		name      string
		placement string
		edit      func(map[string]any)
		want      int
	}{
		{"no-inbound", provision.PlacementNoInbound, func(m map[string]any) { m["accepts_inbound"] = false }, 201},
		{"inbound-refused", provision.PlacementNoInbound, func(m map[string]any) { m["accepts_inbound"] = true }, 503},
		{"unknown-pools", provision.PlacementAny, func(m map[string]any) { delete(m, "served_pools") }, 503},
		{"null-pools", provision.PlacementAny, func(m map[string]any) { m["served_pools"] = nil }, 503},
		{"malformed-pools", provision.PlacementAny, func(m map[string]any) { m["served_pools"] = []any{nil} }, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := haCreateHome(t)
			enableSidecars(t, fx.consoleFixture, "titogo", provision.SidecarManifest{Schema: 1, App: "titogo", Placement: tc.placement, Args: []string{"work"}})
			createCapacityEvidence(t, fx.srv, "allow", func(m map[string]any) { m["served_pools"] = []string{""}; tc.edit(m) })
			control, data := haCreateTrack(fx)
			code, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"name":"bot"}`)
			if code != tc.want {
				t.Fatalf("create %d %s want %d", code, out, tc.want)
			}
			if tc.want != 201 {
				haCreateNoWrites(t, control, data)
			}
		})
	}
}
