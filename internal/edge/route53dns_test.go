package edge

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
)

// fakeRoute53 satisfies route53API and records the record-set changes.
type fakeRoute53 struct {
	zones   map[string]string // zone name (with trailing dot) → id
	changes []string          // "ACTION|name|value"
}

func (f *fakeRoute53) ListHostedZonesByName(_ context.Context, in *route53.ListHostedZonesByNameInput, _ ...func(*route53.Options)) (*route53.ListHostedZonesByNameOutput, error) {
	out := &route53.ListHostedZonesByNameOutput{}
	for name, id := range f.zones {
		out.HostedZones = append(out.HostedZones, r53types.HostedZone{Name: aws.String(name), Id: aws.String("/hostedzone/" + id)})
	}
	return out, nil
}

func (f *fakeRoute53) ChangeResourceRecordSets(_ context.Context, in *route53.ChangeResourceRecordSetsInput, _ ...func(*route53.Options)) (*route53.ChangeResourceRecordSetsOutput, error) {
	for _, c := range in.ChangeBatch.Changes {
		f.changes = append(f.changes, string(c.Action)+"|"+aws.ToString(c.ResourceRecordSet.Name)+"|"+aws.ToString(c.ResourceRecordSet.ResourceRecords[0].Value))
	}
	return &route53.ChangeResourceRecordSetsOutput{ChangeInfo: &r53types.ChangeInfo{Id: aws.String("c1"), Status: r53types.ChangeStatusInsync}}, nil
}

func (f *fakeRoute53) GetChange(_ context.Context, _ *route53.GetChangeInput, _ ...func(*route53.Options)) (*route53.GetChangeOutput, error) {
	return &route53.GetChangeOutput{ChangeInfo: &r53types.ChangeInfo{Status: r53types.ChangeStatusInsync}}, nil
}

// The fqdn seam: the backend must find the most specific zone that is a
// parent of the record fqdn — tito.io owns _acme-challenge.go.tito.io when
// go.tito.io has no zone of its own, and the value must be quoted (Route53
// stores TXT values as quoted character-strings).
func TestRoute53PresentUpsertsAndCleansUp(t *testing.T) {
	fake := &fakeRoute53{zones: map[string]string{"tito.io.": "Z1", "io.": "Z0"}}
	r := &route53DNS{client: fake, zoneIDs: map[string]string{}}

	cleanup, err := r.present(context.Background(), "_acme-challenge.go.tito.io", "txtvalue")
	if err != nil {
		t.Fatalf("present: %v", err)
	}
	if len(fake.changes) != 1 || fake.changes[0] != `UPSERT|_acme-challenge.go.tito.io.|"txtvalue"` {
		t.Fatalf("changes after present = %v", fake.changes)
	}
	if err := cleanup(context.Background()); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if len(fake.changes) != 2 || !strings.HasPrefix(fake.changes[1], "DELETE|_acme-challenge.go.tito.io.|") {
		t.Fatalf("changes after cleanup = %v", fake.changes)
	}
	if got := r.zoneIDs["_acme-challenge.go.tito.io"]; got != "Z1" {
		t.Fatalf("cached zone id = %q, want Z1 (most specific parent zone)", got)
	}
}

func TestRoute53NoZone(t *testing.T) {
	fake := &fakeRoute53{zones: map[string]string{"example.org.": "Z9"}}
	r := &route53DNS{client: fake, zoneIDs: map[string]string{}}
	if _, err := r.present(context.Background(), "_acme-challenge.go.tito.io", "v"); err == nil {
		t.Fatal("present with no owning zone: want error, got nil")
	}
}
