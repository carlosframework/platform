package route53zones

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
	"github.com/carlosframework/platform/internal/zonehost"
)

type fakeRoute53 struct {
	records                                  []r53types.ResourceRecordSet
	batches                                  [][]r53types.Change
	creates                                  []*route53.CreateHostedZoneInput
	lists                                    []*route53.ListResourceRecordSetsInput
	zonePages                                []*route53.ListHostedZonesOutput
	zoneMarkers                              []string
	createErr, listErr, changeErr, deleteErr error
	deleted                                  []string
	pageSize                                 int
}

var _ route53API = (*fakeRoute53)(nil)

func (f *fakeRoute53) CreateHostedZone(_ context.Context, in *route53.CreateHostedZoneInput, _ ...func(*route53.Options)) (*route53.CreateHostedZoneOutput, error) {
	f.creates = append(f.creates, in)
	if f.createErr != nil {
		return nil, f.createErr
	}
	return &route53.CreateHostedZoneOutput{HostedZone: &r53types.HostedZone{Id: aws.String("/hostedzone/ZBOUGHT"), Name: in.Name, CallerReference: in.CallerReference}}, nil
}
func (f *fakeRoute53) ListHostedZones(_ context.Context, in *route53.ListHostedZonesInput, _ ...func(*route53.Options)) (*route53.ListHostedZonesOutput, error) {
	f.zoneMarkers = append(f.zoneMarkers, aws.ToString(in.Marker))
	if len(f.zonePages) == 0 {
		return &route53.ListHostedZonesOutput{}, nil
	}
	out := f.zonePages[0]
	f.zonePages = f.zonePages[1:]
	return out, nil
}
func (f *fakeRoute53) ListResourceRecordSets(_ context.Context, in *route53.ListResourceRecordSetsInput, _ ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error) {
	copy := *in
	f.lists = append(f.lists, &copy)
	if f.listErr != nil {
		return nil, f.listErr
	}
	start := 0
	if in.StartRecordName != nil {
		for i, r := range f.records {
			if aws.ToString(r.Name) == aws.ToString(in.StartRecordName) && r.Type == in.StartRecordType && aws.ToString(r.SetIdentifier) == aws.ToString(in.StartRecordIdentifier) {
				start = i
				break
			}
		}
	}
	end := len(f.records)
	if f.pageSize > 0 && end > start+f.pageSize {
		end = start + f.pageSize
	}
	out := &route53.ListResourceRecordSetsOutput{ResourceRecordSets: f.records[start:end]}
	if end < len(f.records) {
		next := f.records[end]
		out.IsTruncated = true
		out.NextRecordName = next.Name
		out.NextRecordType = next.Type
		out.NextRecordIdentifier = next.SetIdentifier
	}
	return out, nil
}
func (f *fakeRoute53) ChangeResourceRecordSets(_ context.Context, in *route53.ChangeResourceRecordSetsInput, _ ...func(*route53.Options)) (*route53.ChangeResourceRecordSetsOutput, error) {
	if f.changeErr != nil {
		return nil, f.changeErr
	}
	changes := in.ChangeBatch.Changes
	f.batches = append(f.batches, changes)
	for _, c := range changes {
		index := -1
		for i, r := range f.records {
			if sameRecord(r, *c.ResourceRecordSet) {
				index = i
				break
			}
		}
		if c.Action == r53types.ChangeActionDelete {
			if index < 0 || !reflect.DeepEqual(f.records[index], *c.ResourceRecordSet) {
				return nil, fmt.Errorf("delete did not preserve existing record: %#v", c)
			}
			f.records = append(f.records[:index], f.records[index+1:]...)
		} else if index < 0 {
			f.records = append(f.records, *c.ResourceRecordSet)
		} else {
			f.records[index] = *c.ResourceRecordSet
		}
	}
	return &route53.ChangeResourceRecordSetsOutput{}, nil
}
func (f *fakeRoute53) DeleteHostedZone(_ context.Context, in *route53.DeleteHostedZoneInput, _ ...func(*route53.Options)) (*route53.DeleteHostedZoneOutput, error) {
	f.deleted = append(f.deleted, aws.ToString(in.Id))
	return &route53.DeleteHostedZoneOutput{}, f.deleteErr
}
func sameRecord(a, b r53types.ResourceRecordSet) bool {
	return strings.EqualFold(aws.ToString(a.Name), aws.ToString(b.Name)) && a.Type == b.Type && aws.ToString(a.SetIdentifier) == aws.ToString(b.SetIdentifier)
}
func rr(name string, typ r53types.RRType, values ...string) r53types.ResourceRecordSet {
	r := r53types.ResourceRecordSet{Name: aws.String(name), Type: typ, TTL: aws.Int64(300)}
	for _, v := range values {
		r.ResourceRecords = append(r.ResourceRecords, r53types.ResourceRecord{Value: aws.String(v)})
	}
	return r
}
func fixture() (*Host, *fakeRoute53, zonehost.Zone) {
	f := &fakeRoute53{records: []r53types.ResourceRecordSet{
		rr("shop.example.", r53types.RRTypeSoa, "ns.old.example. hostmaster.example. 1 7200 900 1209600 900"),
		rr("shop.example.", r53types.RRTypeNs, "ns.old.example."),
	}}
	h := &Host{client: f, config: Config{DelegationSetID: "NBRAND", Nameservers: []string{"ns1.brand.example", "ns2.brand.example", "ns3.brand.example", "ns4.brand.example"}}}
	return h, f, zonehost.Zone{ID: "ZBOUGHT", Domain: "shop.example"}
}
func latency() zonehost.ManagedSet {
	return zonehost.ManagedSet{Apex: []zonehost.ApexTarget{
		{IP: "192.0.2.1", Region: "eu-west-1", SetID: "eu", HealthCheckID: "hc-eu"},
		{IP: "192.0.2.2", Region: "us-east-1", SetID: "us", HealthCheckID: "hc-us"},
	}}
}
func plain() zonehost.ManagedSet {
	return zonehost.ManagedSet{Apex: []zonehost.ApexTarget{{IP: "192.0.2.3"}, {IP: "192.0.2.4"}}}
}
func TestCreateZoneUsesDelegationSetAndRewritesSOANS(t *testing.T) {
	h, f, want := fixture()
	got, err := h.CreateZone(context.Background(), "shop.example", "purchase:zone")
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("zone = %#v", got)
	}
	if len(f.creates) != 1 || aws.ToString(f.creates[0].DelegationSetId) != "NBRAND" || aws.ToString(f.creates[0].CallerReference) != "purchase:zone" {
		t.Fatalf("create = %#v", f.creates)
	}
	if len(f.batches) != 1 || len(f.batches[0]) != 2 {
		t.Fatalf("batches = %#v", f.batches)
	}
	for _, c := range f.batches[0] {
		if c.Action != r53types.ChangeActionUpsert {
			t.Fatal(c.Action)
		}
		r := c.ResourceRecordSet
		switch r.Type {
		case r53types.RRTypeSoa:
			if aws.ToString(r.ResourceRecords[0].Value) != "ns1.brand.example. hostmaster.example. 1 7200 900 1209600 900" {
				t.Fatalf("SOA = %#v", r)
			}
		case r53types.RRTypeNs:
			want := rr("shop.example.", r53types.RRTypeNs, "ns1.brand.example.", "ns2.brand.example.", "ns3.brand.example.", "ns4.brand.example.")
			want.TTL = aws.Int64(172800)
			if !reflect.DeepEqual(*r, want) {
				t.Fatalf("NS = %#v", r)
			}
		default:
			t.Fatalf("unexpected record %v", r.Type)
		}
	}
}
func TestCreateZoneRetryRepairsBranding(t *testing.T) {
	h, f, z := fixture()
	f.createErr = &r53types.HostedZoneAlreadyExists{}
	f.zonePages = []*route53.ListHostedZonesOutput{
		{HostedZones: []r53types.HostedZone{{Id: aws.String("ZOTHER"), Name: aws.String("shop.example."), CallerReference: aws.String("different")}}, IsTruncated: true, NextMarker: aws.String("next")},
		{HostedZones: []r53types.HostedZone{{Id: aws.String(z.ID), Name: aws.String(z.Domain + "."), CallerReference: aws.String("key")}}},
	}
	got, err := h.CreateZone(context.Background(), z.Domain, "key")
	if err != nil || got != z {
		t.Fatalf("retry = %v %v", got, err)
	}
	if !reflect.DeepEqual(f.zoneMarkers, []string{"", "next"}) || len(f.batches) != 1 {
		t.Fatalf("retry did not recover/repair: %#v", f)
	}
}
func TestSetManagedLatencyCopiesHealthChecks(t *testing.T) {
	h, f, z := fixture()
	m := latency()
	if err := h.SetManaged(context.Background(), z, m); err != nil {
		t.Fatal(err)
	}
	if len(f.batches) != 1 || len(f.batches[0]) != 2 {
		t.Fatalf("changes = %#v", f.batches)
	}
	for i, c := range f.batches[0] {
		r := c.ResourceRecordSet
		a := m.Apex[i]
		if c.Action != r53types.ChangeActionUpsert || r.Type != r53types.RRTypeA || aws.ToString(r.Name) != "shop.example." || aws.ToInt64(r.TTL) != 60 || aws.ToString(r.HealthCheckId) != a.HealthCheckID || string(r.Region) != a.Region || aws.ToString(r.SetIdentifier) != a.SetID || aws.ToString(r.ResourceRecords[0].Value) != a.IP {
			t.Fatalf("target %d = %#v", i, r)
		}
	}
}
func TestSetManagedDropsStaleSet(t *testing.T) {
	h, f, z := fixture()
	ctx := context.Background()
	m := latency()
	if err := h.SetManaged(ctx, z, m); err != nil {
		t.Fatal(err)
	}
	m.Apex = m.Apex[:1]
	if err := h.SetManaged(ctx, z, m); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range f.batches[1] {
		if c.Action == r53types.ChangeActionDelete && aws.ToString(c.ResourceRecordSet.SetIdentifier) == "us" {
			found = true
		}
	}
	if !found {
		t.Fatal("stale set not deleted")
	}
}
func TestWWWIsSameZoneAlias(t *testing.T) {
	h, f, z := fixture()
	m := latency()
	m.WWW = true
	if err := h.SetManaged(context.Background(), z, m); err != nil {
		t.Fatal(err)
	}
	r := f.records[len(f.records)-1]
	a := r.AliasTarget
	if r.Type != r53types.RRTypeA || aws.ToString(r.Name) != "www.shop.example." || r.TTL != nil || len(r.ResourceRecords) != 0 || a == nil || aws.ToString(a.HostedZoneId) != z.ID || aws.ToString(a.DNSName) != "shop.example." || !a.EvaluateTargetHealth {
		t.Fatalf("www = %#v", r)
	}
}
func TestSetManagedOwnership(t *testing.T) {
	h, f, z := fixture()
	ctx := context.Background()
	unrelated := []r53types.ResourceRecordSet{rr("shop.example.", r53types.RRTypeTxt, `"v=spf1 -all"`), rr("verify.shop.example.", r53types.RRTypeTxt, `"customer"`), rr("shop.example.", r53types.RRTypeMx, "10 mail.example."), rr("_carlos-challenge.shop.example.", r53types.RRTypeAaaa, "2001:db8::1")}
	f.records = append(f.records, unrelated...)
	f.pageSize = 1
	m := plain()
	m.WWW = true
	m.TXT = []zonehost.TXT{{Name: "_carlos-challenge.shop.example", Value: "proof"}, {Name: "_carlos-challenge.www.shop.example.", Value: "www proof"}}
	if err := h.SetManaged(ctx, z, m); err != nil {
		t.Fatal(err)
	}
	txts := 0
	for _, r := range f.records {
		if r.Type == r53types.RRTypeTxt && strings.HasPrefix(aws.ToString(r.Name), "_carlos-challenge.") {
			txts++
			if aws.ToInt64(r.TTL) != 300 || !strings.HasPrefix(aws.ToString(r.ResourceRecords[0].Value), `"`) {
				t.Fatal("unquoted TXT or wrong TTL")
			}
		}
	}
	if txts != 2 {
		t.Fatal("missing challenges")
	}
	// A fresh host must derive ownership without an in-memory write history.
	h = &Host{client: f, config: h.config}
	if err := h.SetManaged(ctx, z, plain()); err != nil {
		t.Fatal(err)
	}
	for _, r := range unrelated {
		found := false
		for _, got := range f.records {
			if reflect.DeepEqual(r, got) {
				found = true
			}
		}
		if !found {
			t.Fatalf("unrelated record changed: %#v", r)
		}
	}
	if len(f.records) != len(unrelated)+3 {
		t.Fatalf("stale www/TXT not removed: %v", f.records)
	}
	for _, name := range []string{"verify.shop.example", "_carlos-challenge.other.example", "_carlos-challenge.sub.shop.example", "shop.example"} {
		m := plain()
		m.TXT = []zonehost.TXT{{Name: name, Value: "bad"}}
		before := len(f.lists)
		if err := h.SetManaged(ctx, z, m); err == nil {
			t.Fatalf("accepted TXT %q", name)
		}
		if len(f.lists) != before {
			t.Fatal("invalid TXT reached API")
		}
	}
}
func TestSetManagedEmptyDeletesApexWWWAndProofs(t *testing.T) {
	for _, m := range []zonehost.ManagedSet{latency(), plain()} {
		h, f, z := fixture()
		ctx := context.Background()
		// The zone's own SOA and NS, as they are before anything is set.
		soa, ns := f.records[0], f.records[1]
		mx := rr("shop.example.", r53types.RRTypeMx, "10 mail.example.")
		other := rr("verify.shop.example.", r53types.RRTypeTxt, `"customer"`)
		f.records = append(f.records, mx, other)
		f.pageSize = 1
		proof := func(host string) zonehost.TXT {
			return zonehost.TXT{Name: "_carlos-challenge." + host, Value: "proof " + host}
		}
		if err := h.SetManaged(ctx, z, zonehost.ManagedFor(z.Domain, m.Apex, proof)); err != nil {
			t.Fatal(err)
		}
		before := len(f.records)
		if err := h.SetManaged(ctx, z, zonehost.ManagedSet{}); err != nil {
			t.Fatalf("empty set: %v", err)
		}
		last := f.batches[len(f.batches)-1]
		for _, c := range last {
			if c.Action != r53types.ChangeActionDelete {
				t.Fatalf("empty set wrote %#v", c)
			}
		}
		// apex A sets (one plain or one per latency target), www alias, two proofs
		apexSets := len(m.Apex)
		if m.Apex[0].Region == "" {
			apexSets = 1
		}
		if len(last) != apexSets+3 || len(f.records) != before-len(last) {
			t.Fatalf("deleted %d of %d records: %#v", len(last), before, last)
		}
		aliasDeletesFirst(t, last)
		want := []r53types.ResourceRecordSet{soa, ns, mx, other}
		if len(f.records) != 4 {
			t.Fatalf("records left = %#v", f.records)
		}
		for _, r := range want {
			found := false
			for _, got := range f.records {
				if reflect.DeepEqual(r, got) {
					found = true
				}
			}
			if !found {
				t.Fatalf("unrelated record changed: %#v", r)
			}
		}
		// Unpointing an unpointed zone writes nothing.
		batches := len(f.batches)
		if err := h.SetManaged(ctx, z, zonehost.ManagedSet{}); err != nil || len(f.batches) != batches {
			t.Fatalf("second empty set: %v, batches %d -> %d", err, batches, len(f.batches))
		}
	}
}
func TestSetManagedSwitchesRouting(t *testing.T) {
	h, f, z := fixture()
	ctx := context.Background()
	for _, m := range []zonehost.ManagedSet{latency(), plain(), latency()} {
		if err := h.SetManaged(ctx, z, m); err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, r := range f.records {
			if r.Type != r53types.RRTypeA {
				continue
			}
			count++
			if m.Apex[0].Region == "" && (r.SetIdentifier != nil || len(r.ResourceRecords) != 2 || aws.ToInt64(r.TTL) != 300) {
				t.Fatalf("plain = %#v", r)
			}
		}
		want := len(m.Apex)
		if m.Apex[0].Region == "" {
			want = 1
		}
		if count != want {
			t.Fatalf("apex sets = %d, want %d", count, want)
		}
	}
}
func TestDeleteZoneRemovesEverythingButOwnSOANS(t *testing.T) {
	h, f, z := fixture()
	f.pageSize = 1
	f.records = append(f.records, rr("shop.example.", r53types.RRTypeMx, "10 mail.example."), rr("verify.shop.example.", r53types.RRTypeTxt, `"customer"`), rr("child.shop.example.", r53types.RRTypeNs, "ns.child.example."), rr("child.shop.example.", r53types.RRTypeSoa, "ns.child.example. host.child.example. 1 2 3 4 5"))
	if err := h.SetManaged(context.Background(), z, latency()); err != nil {
		t.Fatal(err)
	}
	if err := h.DeleteZone(context.Background(), z); err != nil {
		t.Fatal(err)
	}
	if len(f.records) != 2 || f.records[0].Type != r53types.RRTypeSoa || f.records[1].Type != r53types.RRTypeNs || !reflect.DeepEqual(f.deleted, []string{z.ID}) {
		t.Fatalf("teardown: records %v, deleted %v", f.records, f.deleted)
	}
}

// aliasDeletesFirst fails unless every alias delete in batch comes before
// every other delete, and at least one alias is deleted: a www alias goes
// before the apex sets it targets.
func aliasDeletesFirst(t *testing.T, batch []r53types.Change) {
	t.Helper()
	aliases, plainSeen := 0, false
	for i, c := range batch {
		if c.Action != r53types.ChangeActionDelete {
			continue
		}
		if c.ResourceRecordSet.AliasTarget == nil {
			plainSeen = true
			continue
		}
		aliases++
		if plainSeen {
			t.Fatalf("alias delete %d (%s) after a non-alias delete: %#v", i, aws.ToString(c.ResourceRecordSet.Name), batch)
		}
	}
	if aliases == 0 {
		t.Fatalf("no alias delete in %#v", batch)
	}
}
func TestDeleteZoneDeletesAliasesFirst(t *testing.T) {
	h, f, z := fixture()
	ctx := context.Background()
	if err := h.SetManaged(ctx, z, zonehost.ManagedFor(z.Domain, plain().Apex, nil)); err != nil {
		t.Fatal(err)
	}
	f.records = append(f.records, rr("shop.example.", r53types.RRTypeMx, "10 mail.example."))
	if err := h.DeleteZone(ctx, z); err != nil {
		t.Fatal(err)
	}
	aliasDeletesFirst(t, f.batches[len(f.batches)-1])
	if len(f.records) != 2 {
		t.Fatalf("records left = %#v", f.records)
	}
}
func TestDeleteZoneNotFoundAndFailures(t *testing.T) {
	for _, stage := range []string{"list", "change", "delete"} {
		for _, missing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%v", stage, missing), func(t *testing.T) {
				h, f, z := fixture()
				f.records = append(f.records, rr("shop.example.", r53types.RRTypeA, "192.0.2.1"))
				var boom error = errors.New("denied")
				if missing {
					boom = &r53types.NoSuchHostedZone{}
				}
				switch stage {
				case "list":
					f.listErr = boom
				case "change":
					f.changeErr = boom
				case "delete":
					f.deleteErr = boom
				}
				err := h.DeleteZone(context.Background(), z)
				if missing && err != nil {
					t.Fatal(err)
				}
				if !missing && !errors.Is(err, boom) {
					t.Fatalf("lost error: %v", err)
				}
				if stage != "delete" && len(f.deleted) != 0 {
					t.Fatal("deleted zone after failed read/change")
				}
			})
		}
	}
}
func TestSteeredReadsSteeringHost(t *testing.T) {
	h, f, _ := fixture()
	h.config.SteeringZoneID = "ZSTEER"
	h.config.SteeringHost = "edge.apps.example"
	f.records = nil
	f.pageSize = 1
	for _, a := range latency().Apex {
		r := rr("edge.apps.example.", r53types.RRTypeA, a.IP)
		r.Region = r53types.ResourceRecordSetRegion(a.Region)
		r.SetIdentifier = aws.String(a.SetID)
		r.HealthCheckId = aws.String(a.HealthCheckID)
		f.records = append(f.records, r)
	}
	f.records = append(f.records, rr("other.apps.example.", r53types.RRTypeA, "192.0.2.9"), rr("edge.apps.example.", r53types.RRTypeTxt, `"ignore"`))
	got, err := h.Steered().ApexTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, latency().Apex) {
		t.Fatalf("targets = %#v", got)
	}
	for _, in := range f.lists {
		if aws.ToString(in.HostedZoneId) != "ZSTEER" {
			t.Fatal("wrong zone")
		}
	}
	if len(f.lists) != 4 || aws.ToString(f.lists[1].StartRecordIdentifier) != "us" {
		t.Fatal("pagination lost record identifier")
	}
	h.config.SteeringZoneID = ""
	if _, err := h.Steered().ApexTargets(context.Background()); err == nil {
		t.Fatal("missing zone accepted")
	}
}

func TestCreateZoneBrandingFailureCanRetry(t *testing.T) {
	h, f, z := fixture()
	ctx := context.Background()
	boom := errors.New("change failed")
	f.changeErr = boom
	got, err := h.CreateZone(ctx, z.Domain, "key")
	if got != z || !errors.Is(err, boom) {
		t.Fatalf("failed branding: %v %v", got, err)
	}
	f.changeErr = nil
	f.createErr = &r53types.HostedZoneAlreadyExists{}
	f.zonePages = []*route53.ListHostedZonesOutput{{HostedZones: []r53types.HostedZone{{Id: aws.String(z.ID), Name: aws.String(z.Domain), CallerReference: aws.String("key")}}}}
	got, err = h.CreateZone(ctx, z.Domain, "key")
	if got != z || err != nil || len(f.batches) != 1 {
		t.Fatalf("retry: %v %v", got, err)
	}
}

func TestCreateZoneRefusesKeyForOtherDomain(t *testing.T) {
	h, f, z := fixture()
	f.createErr = &r53types.HostedZoneAlreadyExists{}
	f.zonePages = []*route53.ListHostedZonesOutput{{HostedZones: []r53types.HostedZone{{Id: aws.String("ZOTHER"), Name: aws.String("other.example."), CallerReference: aws.String("key")}}}}
	if _, err := h.CreateZone(context.Background(), z.Domain, "key"); err == nil {
		t.Fatal("key reused across domains")
	}
	if len(f.lists) != 0 || len(f.batches) != 0 {
		t.Fatal("reused key reached another zone")
	}
}

func TestSetManagedAPIFailures(t *testing.T) {
	for _, stage := range []string{"list", "change"} {
		t.Run(stage, func(t *testing.T) {
			h, f, z := fixture()
			boom := errors.New("denied")
			if stage == "list" {
				f.listErr = boom
			} else {
				f.changeErr = boom
			}
			if err := h.SetManaged(context.Background(), z, plain()); !errors.Is(err, boom) {
				t.Fatalf("lost API error: %v", err)
			}
			if len(f.batches) != 0 {
				t.Fatal("failed API call mutated records")
			}
		})
	}
}

func TestSetManagedGroupsTXTValues(t *testing.T) {
	h, f, z := fixture()
	m := plain()
	m.TXT = []zonehost.TXT{
		{Name: "_CARLOS-CHALLENGE.SHOP.EXAMPLE.", Value: `proof with "quotes"`},
		{Name: "_carlos-challenge.shop.example", Value: "second proof"},
	}
	if err := h.SetManaged(context.Background(), z, m); err != nil {
		t.Fatal(err)
	}
	r := f.records[len(f.records)-1]
	want := rr("_carlos-challenge.shop.example.", r53types.RRTypeTxt, `"proof with \"quotes\""`, `"second proof"`)
	if !reflect.DeepEqual(r, want) {
		t.Fatalf("TXT = %#v", r)
	}
}

func TestDeleteZoneBatchesWholeRecordSets(t *testing.T) {
	h, f, z := fixture()
	for i := 0; i < 1001; i++ {
		f.records = append(f.records, rr(fmt.Sprintf("customer%d.shop.example.", i), r53types.RRTypeTxt, `"value"`))
	}
	if err := h.DeleteZone(context.Background(), z); err != nil {
		t.Fatal(err)
	}
	if len(f.batches) != 2 || len(f.batches[0]) != 1000 || len(f.batches[1]) != 1 || len(f.records) != 2 || len(f.deleted) != 1 {
		t.Fatal("teardown failed to batch and remove all records")
	}
}

func TestSteeredRefusesEmptyOrMalformedTargets(t *testing.T) {
	for _, records := range [][]r53types.ResourceRecordSet{
		nil,
		{rr("edge.apps.example.", r53types.RRTypeA, "192.0.2.1", "192.0.2.2")},
		{rr("edge.apps.example.", r53types.RRTypeA, "invalid")},
	} {
		h, f, _ := fixture()
		h.config.SteeringZoneID = "ZSTEER"
		h.config.SteeringHost = "edge.apps.example"
		f.records = records
		if _, err := h.Steered().ApexTargets(context.Background()); err == nil {
			t.Fatalf("accepted %#v", records)
		}
	}
}

func TestNewRequiresStaticCredentials(t *testing.T) {
	for _, field := range []string{"AccessKeyID", "SecretAccessKey"} {
		t.Run(field, func(t *testing.T) {
			c := Config{AccessKeyID: "ACCESS_SENTINEL", SecretAccessKey: "SECRET_SENTINEL", DelegationSetID: "NTEST", Nameservers: []string{"ns1.dns.example", "ns2.dns.example", "ns3.dns.example", "ns4.dns.example"}}
			if field == "AccessKeyID" {
				c.AccessKeyID = ""
			} else {
				c.SecretAccessKey = ""
			}
			h, err := New(context.Background(), c)
			if h != nil || err == nil || !strings.Contains(err.Error(), field) || strings.Contains(err.Error(), "SENTINEL") {
				t.Fatalf("missing credential field not safely refused: %v", err)
			}
		})
	}
}

func TestConfigRedactsCredentials(t *testing.T) {
	c := Config{AccessKeyID: "ACCESS_SENTINEL", SecretAccessKey: "SECRET_SENTINEL"}
	for _, format := range []string{"%v", "%+v", "%#v"} {
		for _, value := range []any{c, &c} {
			if strings.Contains(fmt.Sprintf(format, value), "SENTINEL") {
				t.Fatal("config formatting leaked credentials")
			}
		}
	}
}

func TestNewUsesStaticCredentialsForZonesAndSteering(t *testing.T) {
	for _, key := range []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE", "AWS_REGION", "AWS_DEFAULT_REGION"} {
		t.Setenv(key, "")
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "BOX_ACCESS")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "BOX_SECRET")
	t.Setenv("AWS_SESSION_TOKEN", "BOX_TOKEN")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	paths := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Authorization"), "Credential=ZONE_ACCESS/") || r.Header.Get("X-Amz-Security-Token") != "" {
			t.Error("Route 53 request did not use the dedicated static credentials")
		}
		paths <- r.URL.Path
		w.Header().Set("Content-Type", "text/xml")
		if strings.HasSuffix(r.URL.Path, "/rrset") {
			io.WriteString(w, `<ListResourceRecordSetsResponse xmlns="https://route53.amazonaws.com/doc/2013-04-01/"><ResourceRecordSets><ResourceRecordSet><Name>edge.apps.example.</Name><Type>A</Type><TTL>60</TTL><ResourceRecords><ResourceRecord><Value>192.0.2.1</Value></ResourceRecord></ResourceRecords></ResourceRecordSet></ResourceRecordSets><IsTruncated>false</IsTruncated><MaxItems>100</MaxItems></ListResourceRecordSetsResponse>`)
			return
		}
		io.WriteString(w, `<ListHostedZonesResponse xmlns="https://route53.amazonaws.com/doc/2013-04-01/"><HostedZones></HostedZones><IsTruncated>false</IsTruncated><MaxItems>100</MaxItems></ListHostedZonesResponse>`)
	}))
	defer server.Close()
	t.Setenv("AWS_ENDPOINT_URL_ROUTE_53", server.URL)
	t.Setenv("AWS_ENDPOINT_URL", server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := New(ctx, Config{AccessKeyID: "ZONE_ACCESS", SecretAccessKey: "ZONE_SECRET", DelegationSetID: "NTEST", Nameservers: []string{"ns1.dns.example", "ns2.dns.example", "ns3.dns.example", "ns4.dns.example"}, SteeringZoneID: "ZSTEER", SteeringHost: "edge.apps.example"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.client.ListHostedZones(ctx, &route53.ListHostedZonesInput{}); err != nil {
		t.Fatal(err)
	}
	targets, err := h.Steered().ApexTargets(ctx)
	if err != nil || len(targets) != 1 || targets[0].IP != "192.0.2.1" {
		t.Fatalf("steering targets: %v, %v", targets, err)
	}
	if len(paths) != 2 {
		t.Fatal("expected zone and steering requests")
	}
	if got := <-paths; got != "/2013-04-01/hostedzone" {
		t.Fatalf("zone path: %q", got)
	}
	if got := <-paths; got != "/2013-04-01/hostedzone/ZSTEER/rrset" {
		t.Fatalf("steering path: %q", got)
	}
}

func TestHostFormattingNeverPrintsKeys(t *testing.T) {
	h, err := New(context.Background(), Config{
		DelegationSetID: "NSET", Nameservers: []string{"ns1.example.net", "ns2.example.net", "ns3.example.net", "ns4.example.net"},
		AccessKeyID: "AKIAEXAMPLEKEYID", SecretAccessKey: "very-secret-value",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		out := fmt.Sprintf(f, h)
		if strings.Contains(out, "very-secret-value") || strings.Contains(out, "AKIAEXAMPLEKEYID") {
			t.Fatalf("%s printed a key: %q", f, out)
		}
	}
	if h.config.SecretAccessKey != "" || h.config.AccessKeyID != "" {
		t.Fatal("Host kept the keys after building its client")
	}
}
