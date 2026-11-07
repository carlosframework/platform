package steering

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
	"github.com/carlosframework/platform/internal/registry"
)

func TestG3Membership(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		keep        bool
	}{
		{"absent", "", true}, {"shared", `,"serves_shared_pool":true`, true}, {"pool-only", `,"serves_shared_pool":false`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := parseEdgesFileView([]byte(`{"v":1,"box":"g-fixed","eip":"192.0.2.1","region":"us-east-1"` + tc.field + `}`))
			if err != nil {
				t.Fatal(err)
			}
			log := captureLog(t)
			got := desiredState(nil, []edgesFileView{f}, "example.com")
			if (len(got) == 1) != tc.keep {
				t.Fatalf("records = %v", got)
			}
			if !tc.keep && strings.Count(log.String(), "edge g-fixed unarmed: does not serve the shared pool") != 1 {
				t.Fatalf("log = %s", log)
			}
		})
	}
}

func TestG3FakeRejectsDuplicateRegionAtomically(t *testing.T) {
	f := newFake()
	a := desiredRRSet(dublinRec, "a")
	b := a
	b.SetIdentifier = aws.String("second")
	f.records = []r53types.ResourceRecordSet{a}
	good := desiredRRSet(oregonRec, "b")
	_, err := f.ChangeResourceRecordSets(context.Background(), &route53.ChangeResourceRecordSetsInput{ChangeBatch: &r53types.ChangeBatch{Changes: []r53types.Change{
		{Action: r53types.ChangeActionUpsert, ResourceRecordSet: &good},
		{Action: r53types.ChangeActionUpsert, ResourceRecordSet: &b},
	}}})
	var invalid *r53types.InvalidChangeBatch
	if !errors.As(err, &invalid) {
		t.Fatalf("want InvalidChangeBatch, got %v", err)
	}
	if len(f.records) != 1 || aws.ToString(f.records[0].SetIdentifier) != "dublin" {
		t.Fatalf("failed batch changed zone: %v", f.records)
	}
}

func TestG3RegionWinner(t *testing.T) {
	for _, incumbent := range []string{"", "z-fixed"} {
		t.Run("incumbent-"+incumbent, func(t *testing.T) {
			f := newFake()
			if incumbent != "" {
				f.records = []r53types.ResourceRecordSet{desiredRRSet(desiredRecord{Name: "edge.example.com.", Box: incumbent, EIP: "192.0.2.2", Region: "us-east-1"}, "foreign")}
			}
			log := captureLog(t)
			bodies := [][]byte{
				[]byte(`{"v":1,"box":"z-fixed","eip":"192.0.2.2","region":"us-east-1","serves_shared_pool":true}`),
				[]byte(`{"v":1,"box":"a-fixed","eip":"192.0.2.1","region":"us-east-1","serves_shared_pool":true}`),
			}
			err := ConvergeDeployment(context.Background(), f, testZone, []registry.Route{{Host: "app.example.com", Steering: "latency"}}, bodies, "example.com")
			if err != nil {
				t.Fatal(err)
			}
			winner := incumbent
			if winner == "" {
				winner = "a-fixed"
			}
			if len(f.records) != 2 || len(f.checks) != 1 {
				t.Fatalf("records=%d checks=%d", len(f.records), len(f.checks))
			}
			for _, rr := range f.records {
				if aws.ToString(rr.SetIdentifier) != winner {
					t.Fatalf("winner=%s record=%v", winner, rr)
				}
			}
			if strings.Count(log.String(), "ERROR steering: dropped duplicate region target") != 1 || !strings.Contains(log.String(), "name_count=2") {
				t.Fatalf("log=%s", log)
			}
		})
	}
}

func TestG3OneConflictAmong135(t *testing.T) {
	f := newFake()
	conflict := desiredRRSet(desiredRecord{Name: "h050.example.com.", Box: "foreign", EIP: "192.0.2.9", Region: "us-east-1"}, "foreign-check")
	f.records = []r53types.ResourceRecordSet{conflict}
	var routes []registry.Route
	for i := 0; i < 134; i++ {
		routes = append(routes, registry.Route{Host: fmt.Sprintf("h%03d.example.com", i), Steering: "latency"})
	}
	log := captureLog(t)
	err := ConvergeDeployment(context.Background(), f, testZone, routes, [][]byte{[]byte(`{"v":1,"box":"adi","eip":"192.0.2.1","region":"us-east-1"}`)}, "example.com")
	if err == nil {
		t.Fatal("partial failure reported as success")
	}
	if len(f.submitted) != 134 || len(f.records) != 135 {
		t.Fatalf("applied=%d records=%d", len(f.submitted), len(f.records))
	}
	if strings.Count(log.String(), "refused change") != 1 || !strings.Contains(log.String(), "h050.example.com.") || !strings.Contains(log.String(), "set=adi") || !strings.Contains(log.String(), "second latency RRSet") {
		t.Fatalf("log=%s", log)
	}
	if len(f.checks) != 1 {
		t.Fatalf("referenced check removed: %v", f.checks)
	}
}

func TestG3RegionWinnerPreservesReplicaHome(t *testing.T) {
	for _, incumbent := range []bool{false, true} {
		t.Run(fmt.Sprint(incumbent), func(t *testing.T) {
			f := newFake()
			home := desiredRecord{Name: "app.example.com.", Box: "z-home", EIP: "192.0.2.2", Region: "us-east-1"}
			want := []desiredRecord{home}
			if incumbent {
				want = append(want, desiredRecord{Name: "edge.example.com.", Box: "a-replica", EIP: "192.0.2.1", Region: "us-east-1"})
			}
			mustConverge(t, f, want)
			var originalHome r53types.ResourceRecordSet
			for _, rr := range f.records {
				if aws.ToString(rr.Name) == home.Name {
					originalHome = rr
				}
			}
			bodies := [][]byte{
				[]byte(`{"v":1,"box":"a-replica","eip":"192.0.2.1","region":"us-east-1","hosts":{"app.example.com":{"replica":true}}}`),
				[]byte(`{"v":1,"box":"z-home","eip":"192.0.2.2","region":"us-east-1","hosts":{"app.example.com":{}}}`),
			}
			log := captureLog(t)
			if err := ConvergeDeployment(context.Background(), f, testZone, []registry.Route{steeredRoute("app.example.com")}, bodies, "example.com"); err != nil {
				t.Fatal(err)
			}
			if len(f.records) != 2 {
				t.Fatalf("records=%v", f.records)
			}
			foundHome := false
			for _, rr := range f.records {
				if aws.ToString(rr.Name) == home.Name {
					foundHome = true
					if !sameRRSet(rr, originalHome) {
						t.Fatalf("home changed: %v", rr)
					}
				}
			}
			if !foundHome {
				t.Fatal("home record was deleted")
			}
			if strings.Count(log.String(), "dropped duplicate region target") != 1 || !strings.Contains(log.String(), "examples=[edge.example.com.]") {
				t.Fatalf("log=%s", log)
			}
			writes := f.writes()
			if err := ConvergeDeployment(context.Background(), f, testZone, []registry.Route{steeredRoute("app.example.com")}, bodies, "example.com"); err != nil || f.writes() != writes {
				t.Fatalf("second pass err=%v writes=%d", err, f.writes()-writes)
			}
		})
	}
}

func TestG3SwapsStayAtomicWhenSecondChunkFails(t *testing.T) {
	for _, refusal := range []bool{false, true} {
		t.Run(fmt.Sprint(refusal), func(t *testing.T) {
			f := newFake()
			var routes []registry.Route
			for i := 0; i < 100; i++ {
				routes = append(routes, steeredRoute(fmt.Sprintf("h%03d.example.com", i)))
			}
			bodies := [][]byte{
				[]byte(`{"v":1,"box":"old","eip":"192.0.2.1","region":"us-east-1"}`),
				[]byte(`{"v":1,"box":"west","eip":"192.0.2.3","region":"us-west-2"}`),
			}
			if err := ConvergeDeployment(context.Background(), f, testZone, routes, bodies, "example.com"); err != nil {
				t.Fatal(err)
			}
			before := len(f.submitted)
			bodies[0] = []byte(`{"v":1,"box":"new","eip":"192.0.2.2","region":"us-east-1"}`)
			client := &g3FailureClient{fakeR53: f, failSecondChunk: !refusal}
			if refusal {
				client.refuseUpsertName = "h074.example.com."
			}
			log := captureLog(t)
			if err := ConvergeDeployment(context.Background(), client, testZone, routes, bodies, "example.com"); err == nil {
				t.Fatal("failed chunk reported as success")
			}
			byName := map[string]int{}
			old, replaced := 0, 0
			for _, rr := range f.records {
				if rr.Region == "us-east-1" {
					byName[aws.ToString(rr.Name)]++
					switch aws.ToString(rr.SetIdentifier) {
					case "old":
						old++
					case "new":
						replaced++
					}
				}
			}
			if len(f.records) != 202 || len(byName) != 101 {
				t.Fatalf("a name lost its record: records=%d east names=%d", len(f.records), len(byName))
			}
			for name, count := range byName {
				if count != 1 {
					t.Fatalf("%s has %d east records", name, count)
				}
			}
			wantOld := 50
			if refusal {
				wantOld = 1
			}
			if old != wantOld || replaced != 101-wantOld {
				t.Fatalf("old=%d replaced=%d", old, replaced)
			}
			applied := f.submitted[before:]
			for i := 0; i < len(applied); i += 2 {
				if i+1 == len(applied) || applied[i].Action != r53types.ChangeActionDelete || applied[i+1].Action != r53types.ChangeActionUpsert || !strings.EqualFold(aws.ToString(applied[i].ResourceRecordSet.Name), aws.ToString(applied[i+1].ResourceRecordSet.Name)) {
					t.Fatalf("replacement split at %d: %v", i, applied)
				}
			}
			if !refusal && (strings.Count(log.String(), "change request failed") != 1 || !strings.Contains(log.String(), "count=100")) {
				t.Fatalf("failure log=%s", log)
			}
		})
	}
}

type g3FailureClient struct {
	*fakeR53
	failSecondChunk    bool
	refuseUpsertName   string
	failDelete         bool
	failReadAfterWrite bool
	uncertainWrite     bool
	calls              int
}

func (f *g3FailureClient) ChangeResourceRecordSets(ctx context.Context, in *route53.ChangeResourceRecordSetsInput, opts ...func(*route53.Options)) (*route53.ChangeResourceRecordSetsOutput, error) {
	f.calls++
	if f.failSecondChunk && f.calls == 2 {
		return nil, errors.New("second chunk transport failure")
	}
	for _, c := range in.ChangeBatch.Changes {
		if c.Action == r53types.ChangeActionUpsert && aws.ToString(c.ResourceRecordSet.Name) == f.refuseUpsertName {
			return nil, invalidBatch("replacement refused")
		}
	}
	if f.failDelete {
		for _, c := range in.ChangeBatch.Changes {
			if c.Action == r53types.ChangeActionDelete {
				return nil, invalidBatch("delete refused")
			}
		}
	}
	out, err := f.fakeR53.ChangeResourceRecordSets(ctx, in, opts...)
	if f.uncertainWrite && f.calls == 1 && err == nil {
		return nil, errors.New("response lost after write")
	}
	return out, err
}

func (f *g3FailureClient) ListResourceRecordSets(ctx context.Context, in *route53.ListResourceRecordSetsInput, opts ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error) {
	if f.failReadAfterWrite && f.calls > 0 {
		return nil, errors.New("zone read unavailable")
	}
	return f.fakeR53.ListResourceRecordSets(ctx, in, opts...)
}

func TestG3CleanupAfterFailedDelete(t *testing.T) {
	f := newFake()
	mustConverge(t, f, []desiredRecord{dublinRec, oregonRec})
	f.checks = append(f.checks, r53types.HealthCheck{Id: aws.String("orphan"), HealthCheckConfig: &r53types.HealthCheckConfig{Type: r53types.HealthCheckTypeHttps, Port: aws.Int32(443), IPAddress: aws.String("192.0.2.99")}})
	f.tags["orphan"] = []r53types.Tag{{Key: aws.String(steeringTagKey), Value: aws.String(testZone)}}
	client := &g3FailureClient{fakeR53: f, failDelete: true}
	if err := converge(context.Background(), client, testZone, []desiredRecord{dublinRec}); err == nil {
		t.Fatal("failed delete not reported")
	}
	if len(f.records) != 2 {
		t.Fatalf("surviving records=%d", len(f.records))
	}
	if len(f.deletedChecks) != 1 || f.deletedChecks[0] != "orphan" {
		t.Fatalf("GC=%v; must collect only the orphan", f.deletedChecks)
	}
}

func TestG3UncertainWriteAndCleanupReadFailure(t *testing.T) {
	for _, readFailure := range []bool{false, true} {
		t.Run(fmt.Sprint(readFailure), func(t *testing.T) {
			f := newFake()
			client := &g3FailureClient{fakeR53: f, uncertainWrite: true, failReadAfterWrite: readFailure}
			var want []desiredRecord
			for i := 0; i < 135; i++ {
				rec := dublinRec
				rec.Name = fmt.Sprintf("h%03d.example.com.", i)
				want = append(want, rec)
			}
			err := converge(context.Background(), client, testZone, want)
			if err == nil || !strings.Contains(err.Error(), "response lost") {
				t.Fatalf("error=%v", err)
			}
			if readFailure && !strings.Contains(err.Error(), "zone read unavailable") {
				t.Fatalf("read failure lost: %v", err)
			}
			if client.calls != 2 || len(f.records) != 135 {
				t.Fatalf("calls=%d records=%d", client.calls, len(f.records))
			}
			if len(f.checks) != 1 || f.nDeleteCheck != 0 {
				t.Fatalf("referenced check deleted: %v", f.deletedChecks)
			}
		})
	}
}

func TestG3RegionDropLogSummary(t *testing.T) {
	f := newFake()
	var routes []registry.Route
	for i := range 134 {
		routes = append(routes, steeredRoute(fmt.Sprintf("h%03d.example.com", i)))
	}
	var bodies [][]byte
	for _, region := range []string{"us-east-1", "eu-west-1"} {
		for i, box := range []string{"a", "b", "c"} {
			bodies = append(bodies, []byte(fmt.Sprintf(`{"v":1,"box":%q,"eip":"192.0.2.%d","region":%q,"serves_shared_pool":true}`, box+"-"+region, i+1, region)))
		}
	}
	log := captureLog(t)
	for range 2 {
		log.Reset()
		if err := ConvergeDeployment(t.Context(), f, testZone, routes, bodies, "example.com"); err != nil {
			t.Fatal(err)
		}
		if strings.Count(log.String(), "ERROR steering: dropped duplicate region target") != 4 {
			t.Fatalf("want four region/winner/loser summaries, got %s", log)
		}
		for _, region := range []string{"us-east-1", "eu-west-1"} {
			for _, box := range []string{"b", "c"} {
				want := fmt.Sprintf("region=%s kept=a-%s dropped=%s-%s name_count=135 examples=\"[edge.example.com. h000.example.com. h001.example.com.]\"", region, region, box, region)
				if strings.Count(log.String(), want) != 1 {
					t.Fatalf("missing summary %q: %s", want, log)
				}
			}
		}
		if len(f.records) != 270 {
			t.Fatalf("records=%d, want one per name and region", len(f.records))
		}
	}
}
