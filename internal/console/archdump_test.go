package console

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/infraview"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

func iptr(i int) *int           { return &i }
func sptr(s string) *string     { return &s }
func bptr(b bool) *bool         { return &b }
func i64ptr(i int64) *int64     { return &i }
func f64ptr(f float64) *float64 { return &f }

// TestArchDump renders /fleet/architecture over a flagship-shaped estate and
// writes the served HTML to $ARCH_DUMP. Not a test of anything — a way to
// look at the page in a browser. Skipped unless ARCH_DUMP is set.
func TestArchDump(t *testing.T) {
	out := os.Getenv("ARCH_DUMP")
	if out == "" {
		t.Skip("set ARCH_DUMP=/path/to/out.html")
	}
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	fx.srv.cfg.Bucket = "carlos-deployment-427880590669"

	// Four flagship regions plus a customer-owned Pi, the shape the estate
	// is actually in.
	boxes := []struct {
		label, region, iid, release string
		static, resident, hib       int
		awake, asleep               int
	}{
		{"carlos-flagship-ie", "eu-west-1", "i-0a1b2c3d4e5f60011", "5ef69c6", 14, 9, 7, 3, 6},
		{"carlos-flagship-uk", "eu-west-2", "i-0a1b2c3d4e5f60022", "5ef69c6", 6, 3, 2, 1, 2},
		{"carlos-flagship-us", "us-east-1", "i-0a1b2c3d4e5f60033", "5ef69c6", 5, 2, 1, 1, 1},
		{"carlos-flagship-au", "ap-southeast-2", "i-0a1b2c3d4e5f60044", "4235e9f", 3, 1, 1, 0, 1},
		{"pi-dublin", "home", "", "5ef69c6", 2, 1, 0, 1, 0},
	}
	for _, b := range boxes {
		if err := status.WriteBox(ctx, fx.rel, status.Box{
			GeneratedAt:     time.Now(),
			Label:           b.label,
			Region:          b.region,
			Routes:          status.RouteCounts{Static: b.static, Resident: b.resident, Hibernating: b.hib, Awake: iptr(b.awake), Asleep: iptr(b.asleep)},
			Load:            sptr("comfortable"),
			Capacity:        sptr("plenty"),
			AdoptionRunning: bptr(true),
			Metrics: &status.BoxMetrics{
				Release:       b.release,
				InstanceID:    b.iid,
				MemTotalBytes: i64ptr(4 << 30),
				MemAvailBytes: i64ptr(1 << 30),
				Load1:         f64ptr(0.42),
				DiskFreeBytes: i64ptr(9 << 30),
				RouteVersions: map[string]string{"kass.carlosapp.dev": "abc123"},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}

	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range []registry.Route{
		{Host: "console.carloku.com", Kind: "instance", Status: "ready", Version: "5ef69c6", App: "console", Channel: "stable"},
		{Host: "carlosframework.com", Kind: "static", Status: "ready", Version: "da3f4b0", App: "website"},
		{Host: "james.keymail.dev", Kind: "instance", Status: "ready", Version: "f10d8e1", App: "jam", Channel: "stable"},
		{Host: "status.carlosframework.com", Kind: "static", Status: "ready", Version: "b187f4d", App: "ledgers"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	routes, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	f, err := status.BuildFleet(ctx, fx.rel, routes, time.Now(), 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := status.PublishFleet(ctx, fx.rel, f); err != nil {
		t.Fatal(err)
	}

	sc := economics.DefaultScenario()
	sc.Name = "flagship"
	sc.RateCard.Boxes["carlos-flagship-ie"] = economics.BoxSpec{HourUSD: 0.0336, Cores: 2, MemGB: 4, EBSGB: 20}
	sc.RateCard.Boxes["carlos-flagship-uk"] = economics.BoxSpec{HourUSD: 0.0184, Cores: 2, MemGB: 2, EBSGB: 20}
	sc.RateCard.Boxes["carlos-flagship-us"] = economics.BoxSpec{HourUSD: 0.0168, Cores: 2, MemGB: 2, EBSGB: 20}
	putStoreJSON(t, fx.rel, economics.ScenarioKey("flagship"), sc)
	putStoreJSON(t, fx.rel, economics.ActiveKey, economics.Active{Schema: 1, Name: "flagship"})

	fx.srv.inventory = func(context.Context) (infraview.Inventory, error) {
		return flagshipInventory(), nil
	}
	if err := fx.srv.infraPass(ctx); err != nil {
		t.Fatal(err)
	}

	st, _, body := get(t, c, fx.ts.URL+"/fleet/architecture")
	if st != 200 {
		t.Fatalf("= %d, want 200", st)
	}
	if err := os.WriteFile(out, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d bytes to %s", len(body), out)
}

func flagshipInventory() infraview.Inventory {
	res := []infraview.Resource{
		{Provider: "aws", Kind: infraview.KindDNSZone, ID: "Z0011", Name: "oncarlos.com", Attrs: map[string]string{"record_count": "38"}},
		{Provider: "aws", Kind: infraview.KindDNSZone, ID: "Z0022", Name: "carloku.com", Attrs: map[string]string{"record_count": "11"}},
	}
	regions := []struct{ region, iid, eip, typ, host string }{
		{"eu-west-1", "i-0a1b2c3d4e5f60011", "52.31.0.11", "t4g.medium", "ie"},
		{"eu-west-2", "i-0a1b2c3d4e5f60022", "18.132.0.22", "t4g.small", "uk"},
		{"us-east-1", "i-0a1b2c3d4e5f60033", "54.87.0.33", "t4g.small", "us"},
		{"ap-southeast-2", "i-0a1b2c3d4e5f60044", "13.55.0.44", "t4g.small", "au"},
	}
	for _, r := range regions {
		res = append(res,
			infraview.Resource{Provider: "aws", Kind: infraview.KindDNSRecord, ID: "rec-" + r.host, Name: r.host + ".oncarlos.com",
				Attrs: map[string]string{"zone": "oncarlos.com", "type": "A", "value": r.eip}},
			infraview.Resource{Provider: "aws", Kind: infraview.KindIP, ID: "eipalloc-" + r.host, Region: r.region,
				Attrs: map[string]string{"address": r.eip, "attached_to": r.iid}},
			infraview.Resource{Provider: "aws", Kind: infraview.KindMachine, ID: r.iid, Name: "carlos-flagship-" + r.host, Region: r.region,
				Attrs: map[string]string{"type": r.typ, "state": "running", "public_ip": r.eip, "az": r.region + "a"}},
			infraview.Resource{Provider: "aws", Kind: infraview.KindDisk, ID: "vol-" + r.host, Region: r.region,
				Attrs: map[string]string{"size_gb": "20", "type": "gp3", "attached_to": r.iid}},
			infraview.Resource{Provider: "aws", Kind: infraview.KindFirewall, ID: "sg-" + r.host, Name: "carlos flagship " + r.host + " host", Region: r.region,
				Attrs: map[string]string{"ingress_rules": "3", "vpc": "vpc-" + r.host}},
			infraview.Resource{Provider: "aws", Kind: infraview.KindAlarm, ID: "alarm-mem-" + r.host, Name: "carlos-flagship-" + r.host + "-memory", Region: r.region,
				Attrs: map[string]string{"state": "OK", "metric": "MemoryAvailablePercent", "target": r.iid}},
			infraview.Resource{Provider: "aws", Kind: infraview.KindAlarm, ID: "alarm-reach-" + r.host, Name: "carlos-flagship-" + r.host + "-reachability", Region: r.region,
				Attrs: map[string]string{"state": "ALARM", "metric": "StatusCheckFailed", "target": r.iid}},
			infraview.Resource{Provider: "aws", Kind: infraview.KindNetwork, ID: "vpc-" + r.host, Name: "carlos-" + r.host, Region: r.region,
				Attrs: map[string]string{"cidr": "10.0.0.0/16"}},
		)
	}
	res = append(res,
		infraview.Resource{Provider: "aws", Kind: infraview.KindMachine, ID: "i-0deadbeef0000001", Name: "annie-welding", Region: "eu-west-1",
			Attrs: map[string]string{"type": "t3.micro", "state": "stopped"}},
		infraview.Resource{Provider: "aws", Kind: infraview.KindDNSRecord, ID: "rec-ext", Name: "mail.carloku.com",
			Attrs: map[string]string{"zone": "carloku.com", "type": "MX", "value": "10 inbound-smtp.eu-west-1.amazonaws.com"}},
		infraview.Resource{Provider: "aws", Kind: infraview.KindBucket, ID: "carlos-deployment-427880590669", Name: "carlos-deployment-427880590669", Region: "eu-west-1",
			Attrs: map[string]string{"versioning": "Enabled", "encryption": "AES256"}},
		infraview.Resource{Provider: "aws", Kind: infraview.KindBucket, ID: "carlos-data-ie", Name: "carlos-data-ie", Region: "eu-west-1",
			Attrs: map[string]string{"versioning": "Enabled", "encryption": "AES256"}},
		infraview.Resource{Provider: "aws", Kind: infraview.KindBucket, ID: "carlos-data-uk", Name: "carlos-data-uk", Region: "eu-west-2",
			Attrs: map[string]string{"versioning": "Enabled", "encryption": "AES256"}},
		infraview.Resource{Provider: "aws", Kind: infraview.KindIdentity, ID: "carlos-flagship-host", Name: "carlos-flagship-host",
			Attrs: map[string]string{"kind": "role", "attached_policies": "4"}},
		infraview.Resource{Provider: "aws", Kind: infraview.KindIdentity, ID: "carlos-mail", Name: "carlos-mail",
			Attrs: map[string]string{"kind": "role", "attached_policies": "1"}},
		infraview.Resource{Provider: "aws", Kind: infraview.KindCertificate, ID: "arn:acm:cert-1", Name: "*.oncarlos.com", Region: "us-east-1",
			Attrs: map[string]string{"status": "ISSUED", "not_after": "2027-02-14"}},
		infraview.Resource{Provider: "aws", Kind: infraview.KindOther, NativeType: "AWS::SNS::Topic", ID: "arn:aws:sns:eu-west-1:427880590669:carlos-alerts", Name: "carlos-alerts", Region: "eu-west-1"},
		infraview.Resource{Provider: "aws", Kind: infraview.KindOther, NativeType: "AWS::SES::ConfigurationSet", ID: "carlos-mail-events", Name: "carlos-mail-events", Region: "eu-west-1"},
	)
	return infraview.Inventory{Provider: "aws", Account: "427880590669", TakenAt: time.Now().UTC().Add(-23 * time.Minute), Resources: res}
}
