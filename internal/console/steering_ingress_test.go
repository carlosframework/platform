package console

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// Configured ingress replaces the A-record set, not the steering CNAME
// (8a3d302 ruling, 2026-11-08): where the deployment steers, a subdomain is
// still told to CNAME at the steering hostname. Without an apps domain the
// steering hostname means nothing and is dropped, as before.
func TestConfiguredIngressKeepsTheSteeringHost(t *testing.T) {
	for _, c := range []struct {
		name string
		s    *Server
		want string
	}{
		{"steering with an apps domain", &Server{cfg: Config{AppsDomain: "oncarlos.test", RegionIngress: []string{ingressIP}}, steeringHost: "edge.oncarlos.test"}, "edge.oncarlos.test"},
		{"no apps domain", &Server{cfg: Config{RegionIngress: []string{ingressIP}}, steeringHost: "edge.oncarlos.test"}, ""},
		{"no steering", &Server{cfg: Config{AppsDomain: "oncarlos.test", RegionIngress: []string{ingressIP}}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := c.s.dnsTargets(context.Background())
			if !got.ConfiguredIngress || got.SteeringHost != c.want {
				t.Fatalf("dnsTargets = %+v, want ingress with steering host %q", got, c.want)
			}
		})
	}
}

// Under configured ingress a subdomain gets today's steering-CNAME advice
// with the ingress union as its A alternative; an apex keeps the ingress
// A-record advice. Sentence, records and cname_target agree.
func TestConfiguredIngressGuidanceOffersTheSteeringCNAME(t *testing.T) {
	s := &Server{cfg: Config{AppsDomain: "oncarlos.test", EdgeIPs: []string{"192.0.2.1"}, RegionIngress: []string{ingressIP}}, steeringHost: "edge.oncarlos.test"}
	targets := s.dnsTargets(context.Background())
	union := "192.0.2.1, " + ingressIP
	for host, want := range map[string]string{
		"shop.example.com":  "Point a CNAME for shop.example.com at edge.oncarlos.test. The steering service chooses a healthy edge. An A record for shop.example.com at " + union + " also works. It distributes requests across the listed edges without choosing by location. Checks run every few minutes.",
		"*.app.example.com": "Point a CNAME for *.app.example.com at edge.oncarlos.test. The steering service chooses a healthy edge. An A record for *.app.example.com at " + union + " also works. It distributes requests across the listed edges without choosing by location. Checks run every few minutes.",
		"example.com":       "example.com is an apex domain and cannot use a CNAME. Point its A record at the configured public ingress addresses: " + union + ". Checks run every few minutes.",
		"example.co.uk":     "example.co.uk is an apex domain and cannot use a CNAME. Point its A record at the configured public ingress addresses: " + union + ". Checks run every few minutes.",
	} {
		if got := domainGuidance(host, targets); got != want {
			t.Errorf("%s:\n got  %q\n want %q", host, got, want)
		}
		apex := isApexDomain(host)
		if got := cnameTarget(host, targets); (got == "") != apex || (!apex && got != "edge.oncarlos.test") {
			t.Errorf("%s cnameTarget = %q", host, got)
		}
		cnames := 0
		for _, r := range domainRecords(host, targets, false, "") {
			switch r.Type {
			case "CNAME":
				cnames++
				if r.Value != "edge.oncarlos.test" || r.Set != "cname" {
					t.Errorf("%s CNAME record %+v", host, r)
				}
			case "A":
				if r.Value != "192.0.2.1" && r.Value != ingressIP {
					t.Errorf("%s A record %+v outside the ingress union", host, r)
				}
			}
		}
		if cnames != map[bool]int{true: 0, false: 1}[apex] {
			t.Errorf("%s: %d CNAME records", host, cnames)
		}
	}
}

// Every kind of row on the domains door names the same CNAME target under
// configured ingress: an alias of an instance, a first-route claim, an alias
// of another custom name and an instance catch-all all get the steering
// hostname, and the apex none. The Settings page says the same.
func TestDomainDoorsNameTheSteeringHostUnderIngress(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-steer-ingress")
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	fx.srv.cfg.EdgeIPs = []string{"192.0.2.1"}
	fx.srv.cfg.RegionIngress = []string{ingressIP}
	fx.srv.steeringHost = "edge.oncarlos.test"
	sqid := release.OpsAccount
	attachShopClaim(t, fx, sqid, "titogo", "shop.example.com", "eu.bab.oncarlos.test")
	attachShopClaim(t, fx, sqid, "titogo", "first.example.com", "")
	attachShopClaim(t, fx, sqid, "titogo", "raw.example.com", "example.com")
	attachShopClaim(t, fx, sqid, "titogo", "example.com", "eu.bab.oncarlos.test")
	if _, _, err := domains.AttachClaim(context.Background(), fx.rel, domains.Claim{
		Host: "*.app.example.com", Account: sqid, App: "titogo", Instances: true,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"shop.example.com": "edge.oncarlos.test", "first.example.com": "edge.oncarlos.test",
		"raw.example.com": "edge.oncarlos.test", "*.app.example.com": "edge.oncarlos.test",
		"example.com": "",
	}
	code, _, out := rawReq(t, http.MethodGet, domainsURL(fx, "bab", "titogo"), member, "")
	if code != http.StatusOK {
		t.Fatalf("list = %d %s", code, out)
	}
	var got struct {
		Domains []struct {
			Host        string      `json:"host"`
			Guidance    string      `json:"guidance"`
			CNAMETarget string      `json:"cname_target"`
			Records     []dnsRecord `json:"records"`
		} `json:"domains"`
		Deployment struct {
			SteeringHost string   `json:"steering_host"`
			EdgeIPs      []string `json:"edge_ips"`
		} `json:"deployment"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	targets := fx.srv.dnsTargets(context.Background())
	seen := 0
	for _, d := range got.Domains {
		w, ok := want[d.Host]
		if !ok {
			continue
		}
		seen++
		if d.CNAMETarget != w {
			t.Errorf("%s cname_target = %q, want %q", d.Host, d.CNAMETarget, w)
		}
		if g := domainGuidance(d.Host, targets); d.Guidance != g {
			t.Errorf("%s guidance = %q, want %q", d.Host, d.Guidance, g)
		}
		for _, r := range d.Records {
			if r.Type == "CNAME" && r.Value != w {
				t.Errorf("%s CNAME record %+v, want %q", d.Host, r, w)
			}
		}
	}
	if seen != len(want) {
		t.Fatalf("saw %d of %d rows in %s", seen, len(want), out)
	}
	if got.Deployment.SteeringHost != "edge.oncarlos.test" || len(got.Deployment.EdgeIPs) == 0 {
		t.Errorf("deployment block = %+v", got.Deployment)
	}
	code, _, out = rawReq(t, http.MethodGet, domainGetURL(fx, "bab", "titogo", "first.example.com"), member, "")
	if code != http.StatusOK {
		t.Fatalf("per-host door = %d %s", code, out)
	}
	var one struct {
		Domain struct {
			CNAMETarget string `json:"cname_target"`
		} `json:"domain"`
	}
	if err := json.Unmarshal([]byte(out), &one); err != nil || one.Domain.CNAMETarget != "edge.oncarlos.test" {
		t.Errorf("per-host door cname_target: %v %s", err, out)
	}
	acct, err := fx.st.AccountBySqid(sqid)
	if err != nil || acct == nil {
		t.Fatal(err)
	}
	for _, dv := range fx.srv.settingsDomains(withReqMemo(context.Background()), acct, "titogo", nil) {
		if _, ok := want[dv.Domain]; ok && dv.Domain != "example.com" && dv.Guidance != domainGuidance(dv.Domain, targets) {
			t.Errorf("settings %s guidance = %q", dv.Domain, dv.Guidance)
		}
	}
}
