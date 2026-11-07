package host

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"
	"github.com/carlosframework/platform/internal/steering"
)

type g3DNSRecord struct {
	Name          string
	Type          string
	SetIdentifier string
	Region        string
	TTL           int64
	Values        []string `xml:"ResourceRecords>ResourceRecord>Value"`
	HealthCheckId string
}

type g3DNSChange struct {
	Action string
	Record g3DNSRecord `xml:"ResourceRecordSet"`
}

// g3Route53 serves the SDK's XML protocol on loopback. Tests use NewClient,
// the DirStore constructor and the same pass factory as steeringLoop.
type g3Route53 struct {
	t                        *testing.T
	mu                       sync.Mutex
	records                  map[string]g3DNSRecord
	checks                   map[string]types.HealthCheck
	tags                     map[string][]types.Tag
	writes, created, applied int
	batches                  []int
	deletedChecks            []string
}

func (f *g3Route53) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "text/xml")
	reply := func(name string, body any) {
		enc := xml.NewEncoder(w)
		if err := enc.EncodeElement(body, xml.StartElement{Name: xml.Name{Local: name}}); err != nil {
			panic(err)
		}
	}
	decode := func(body any) bool {
		if err := xml.NewDecoder(r.Body).Decode(body); err != nil {
			http.Error(w, err.Error(), 400)
			return false
		}
		return true
	}
	path := strings.TrimPrefix(r.URL.Path, "/2013-04-01/")
	switch {
	case path == "hostedzone/ZG3TEST/rrset" && r.Method == "GET":
		var records []g3DNSRecord
		for _, rr := range f.records {
			records = append(records, rr)
		}
		sort.Slice(records, func(i, j int) bool {
			return records[i].Name+records[i].SetIdentifier < records[j].Name+records[j].SetIdentifier
		})
		reply("ListResourceRecordSetsResponse", struct {
			Records     []g3DNSRecord `xml:"ResourceRecordSets>ResourceRecordSet"`
			IsTruncated bool
		}{Records: records})
	case path == "hostedzone/ZG3TEST/rrset" && r.Method == "POST":
		var in struct {
			Changes []g3DNSChange `xml:"ChangeBatch>Changes>Change"`
		}
		if !decode(&in) {
			return
		}
		f.writes++
		f.batches = append(f.batches, len(in.Changes))
		if len(in.Changes) > 100 {
			http.Error(w, "batch exceeds 100", 400)
			return
		}
		projected := make(map[string]g3DNSRecord, len(f.records))
		for key, rr := range f.records {
			projected[key] = rr
		}
		for _, c := range in.Changes {
			key := c.Record.Name + "|" + c.Record.Type + "|" + c.Record.SetIdentifier
			switch c.Action {
			case "UPSERT":
				projected[key] = c.Record
			case "DELETE":
				delete(projected, key)
			default:
				http.Error(w, "unexpected action", 400)
				return
			}
		}
		regions := map[string]bool{}
		for _, rr := range projected {
			if rr.Region == "" {
				continue
			}
			key := rr.Name + "|" + rr.Type + "|" + rr.Region
			if regions[key] {
				w.WriteHeader(400)
				fmt.Fprint(w, `<ErrorResponse><Error><Code>InvalidChangeBatch</Code><Message>second latency RRSet in region</Message><Messages><Message>second latency RRSet in region</Message></Messages></Error></ErrorResponse>`)
				return
			}
			regions[key] = true
		}
		f.records = projected
		f.applied += len(in.Changes)
		reply("ChangeResourceRecordSetsResponse", struct{}{})
	case path == "healthcheck" && r.Method == "GET":
		var checks []types.HealthCheck
		for _, hc := range f.checks {
			checks = append(checks, hc)
		}
		reply("ListHealthChecksResponse", struct {
			Checks      []types.HealthCheck `xml:"HealthChecks>HealthCheck"`
			IsTruncated bool
		}{Checks: checks})
	case path == "healthcheck" && r.Method == "POST":
		var in struct {
			CallerReference   string
			HealthCheckConfig types.HealthCheckConfig
		}
		if !decode(&in) {
			return
		}
		f.writes++
		f.created++
		id := fmt.Sprintf("hc-%d", f.created)
		hc := types.HealthCheck{Id: &id, CallerReference: &in.CallerReference, HealthCheckConfig: &in.HealthCheckConfig}
		f.checks[id] = hc
		reply("CreateHealthCheckResponse", struct {
			Check types.HealthCheck `xml:"HealthCheck"`
		}{hc})
	case strings.HasPrefix(path, "healthcheck/") && r.Method == "DELETE":
		id := strings.TrimPrefix(path, "healthcheck/")
		f.deletedChecks = append(f.deletedChecks, id)
		for _, rr := range f.records {
			if rr.HealthCheckId == id {
				f.t.Errorf("deleted health check %s still referenced by %s", id, rr.Name)
			}
		}
		f.writes++
		delete(f.checks, id)
		delete(f.tags, id)
		reply("DeleteHealthCheckResponse", struct{}{})
	case path == "tags/healthcheck" && r.Method == "POST":
		var in struct {
			IDs []string `xml:"ResourceIds>ResourceId"`
		}
		if !decode(&in) {
			return
		}
		type tagSet struct {
			ResourceId   string
			ResourceType string
			Tags         []types.Tag `xml:"Tags>Tag"`
		}
		var sets []tagSet
		for _, id := range in.IDs {
			sets = append(sets, tagSet{id, "healthcheck", f.tags[id]})
		}
		reply("ListTagsForResourcesResponse", struct {
			Sets []tagSet `xml:"ResourceTagSets>ResourceTagSet"`
		}{sets})
	case strings.HasPrefix(path, "tags/healthcheck/") && r.Method == "POST":
		var in struct {
			Tags []types.Tag `xml:"AddTags>Tag"`
		}
		if !decode(&in) {
			return
		}
		f.writes++
		f.tags[strings.TrimPrefix(path, "tags/healthcheck/")] = in.Tags
		reply("ChangeTagsForResourceResponse", struct{}{})
	default:
		http.Error(w, "unexpected local Route53 request: "+r.Method+" "+path, 400)
	}
}

type g3LocalHTTPClient struct {
	base   string
	client *http.Client
}

func (c g3LocalHTTPClient) Do(r *http.Request) (*http.Response, error) {
	if !strings.HasPrefix(r.URL.String(), c.base+"/") {
		return nil, fmt.Errorf("refusing non-local Route53 request to %s", r.URL.Host)
	}
	return c.client.Do(r)
}

func TestSteeringG3HousekeeperPass(t *testing.T) {
	fake := &g3Route53{t: t, records: map[string]g3DNSRecord{}, checks: map[string]types.HealthCheck{}, tags: map[string][]types.Tag{}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	for key, value := range map[string]string{
		"AWS_ACCESS_KEY_ID": "g3-local-test", "AWS_SECRET_ACCESS_KEY": "g3-local-test", "AWS_SESSION_TOKEN": "",
		"AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "", "AWS_CONFIG_FILE": "/dev/null", "AWS_SHARED_CREDENTIALS_FILE": "/dev/null",
		"AWS_REGION": "us-east-1", "AWS_EC2_METADATA_DISABLED": "true",
	} {
		t.Setenv(key, value)
	}
	ctx := context.Background()
	client, err := steering.NewClient(ctx, func(o *route53.Options) {
		o.BaseEndpoint = &server.URL
		o.HTTPClient = g3LocalHTTPClient{base: server.URL, client: server.Client()}
	})
	if err != nil {
		t.Fatal(err)
	}
	// Prove the wire fake refuses the original same-region membership and
	// leaves the whole batch unapplied before exercising the production pass.
	var collision []types.Change
	for _, box := range []string{"adi", "g-00000000000000000001"} {
		collision = append(collision, types.Change{Action: types.ChangeActionUpsert, ResourceRecordSet: &types.ResourceRecordSet{
			Name: aws.String("edge.example.com."), Type: types.RRTypeA, SetIdentifier: aws.String(box), Region: types.ResourceRecordSetRegionUsEast1, TTL: aws.Int64(60),
			ResourceRecords: []types.ResourceRecord{{Value: aws.String("192.0.2.1")}},
		}})
	}
	_, err = client.ChangeResourceRecordSets(ctx, &route53.ChangeResourceRecordSetsInput{HostedZoneId: aws.String("ZG3TEST"), ChangeBatch: &types.ChangeBatch{Changes: collision}})
	var invalid *types.InvalidChangeBatch
	fake.mu.Lock()
	if !errors.As(err, &invalid) || len(fake.records) != 0 {
		t.Fatalf("collision must fail atomically: err=%v records=%v", err, fake.records)
	}
	fake.writes = 0
	fake.batches = nil
	fake.mu.Unlock()

	store := steeringTestStore(t, map[string][]byte{
		"control/edges/adi.json": []byte(`{"v":1,"box":"adi","eip":"192.0.2.1","region":"us-east-1","serves_shared_pool":true,"served_pools":[""],"hosts":{}}`),
	})
	for i := 1; i <= 3; i++ {
		ref := fmt.Sprintf("g-%020x", i)
		stamp := "2026-11-07T12:00:00Z"
		if i == 3 {
			ref = "g-cfbd25eb45f1d796d877"
			stamp = "2026-11-01T00:00:00Z"
		}
		body := []byte(fmt.Sprintf(`{"v":1,"box":%q,"eip":"192.0.2.%d","region":"us-east-1","serves_shared_pool":false,"named_pools":["ha"],"hosts":{},"generation":%q}`, ref, i+1, stamp))
		if _, err := store.Put(ctx, "control/edges/"+ref+".json", body, ""); err != nil {
			t.Fatal(err)
		}
	}
	sqid := seedAccount(t, store, 731, "g3-steering")
	// 134 instance records plus the synthetic edge record exercise two batches.
	for i := 0; i < 134; i++ {
		seedRecord(t, store, sqid, "app", fmt.Sprintf("h%03d.example.com", i), "latency", "")
	}
	pass := steeringPassFor(store, client, "ZG3TEST", "example.com", nil)
	if err := pass(ctx); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	if fake.applied != 135 || len(fake.batches) != 2 || fake.batches[0] != 100 || fake.batches[1] != 35 {
		t.Fatalf("applied=%d batches=%v", fake.applied, fake.batches)
	}
	if len(fake.records) != 135 || len(fake.checks) != 1 {
		t.Fatalf("records=%d checks=%d", len(fake.records), len(fake.checks))
	}
	for _, rr := range fake.records {
		if rr.SetIdentifier != "adi" {
			t.Fatalf("member received record: %+v", rr)
		}
	}
	for _, hc := range fake.checks {
		if *hc.HealthCheckConfig.IPAddress != "192.0.2.1" {
			t.Fatalf("member received check: %+v", hc)
		}
	}
	writes := fake.writes
	fake.mu.Unlock()
	if err := pass(ctx); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.writes != writes {
		t.Fatalf("second pass wrote %d times", fake.writes-writes)
	}
}
