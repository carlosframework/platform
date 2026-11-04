package console

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/release"
	"reflect"
	"testing"
	"time"
)

type capacityRecorder struct {
	got   []regionCapacity
	calls int
}

func (c *capacityRecorder) PublishCapacity(_ context.Context, counts []regionCapacity) error {
	c.got = counts
	c.calls++
	return nil
}

func TestRegionCapacitiesObservation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		edit       func(*testing.T, release.Store)
		wantIE     int
		incomplete bool
	}{
		{name: "eligible", wantIE: 1},
		{name: "empty", edit: func(t *testing.T, store release.Store) {
			if err := store.Delete(context.Background(), "control/edges/leo.json"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "missing_status", incomplete: true, edit: func(t *testing.T, store release.Store) {
			if err := store.Delete(context.Background(), "status/boxes/leo.json"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "wrong_file_aws_region", incomplete: true, edit: func(t *testing.T, store release.Store) {
			haPut(t, store, "control/edges/leo.json", haEdit(t, haGolden(t), func(m map[string]any) { m["region"] = "us-east-1" }))
		}},
		{name: "pool_and_inbound_independent", wantIE: 1, edit: func(t *testing.T, store release.Store) {
			haPut(t, store, "control/edges/leo.json", haEdit(t, haGolden(t), func(m map[string]any) {
				delete(m, "named_pools")
				m["accepts_inbound"] = false
				m["serves_shared_pool"] = false
			}))
		}},
		{name: "file_cannot_add_region", edit: func(t *testing.T, store release.Store) {
			haPut(t, store, "control/edges/leo.json", haEdit(t, haGolden(t), func(m map[string]any) { m["placement"] = "us" }))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, store, _ := haFixture(t)
			if tc.edit != nil {
				tc.edit(t, store)
			}
			clock := newHATestClock()
			o.clock = clock
			o.current.Store(haObserve(t, o))
			s := &Server{}
			s.haCapacity.Store(o)
			rec := &capacityRecorder{}
			err := s.publishCapacity(context.Background(), rec)
			if errors.Is(err, hostops.ErrEvidenceIncomplete) != tc.incomplete || (err != nil && !tc.incomplete) {
				t.Fatalf("error=%v", err)
			}
			want := []regionCapacity{{"de", "eu-central-1", 0}}
			if !tc.incomplete {
				want = append(want, regionCapacity{"ie", "eu-west-1", tc.wantIE})
			}
			if !reflect.DeepEqual(rec.got, want) || rec.calls != 1 {
				t.Fatalf("got=%+v calls=%d want=%+v", rec.got, rec.calls, want)
			}
			// The same stored generation expires at use, without another store read.
			clock.advance(120*time.Second, false)
			rec = &capacityRecorder{}
			if err = s.publishCapacity(context.Background(), rec); !errors.Is(err, hostops.ErrEvidenceIncomplete) || rec.calls != 0 {
				t.Fatalf("expired: %v %+v", err, rec)
			}
		})
	}
}

func TestRegionCapacitiesConfiguredUnion(t *testing.T) {
	c, err := parseHACapacityConfig(haTestConfig, []string{"ie"}, "ie")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.universe, []string{"de", "ie"}) {
		t.Fatalf("universe=%v", c.universe)
	}
	c, err = parseHACapacityConfig(haTestConfig, nil, "ie")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.universe, []string{"de", "ie"}) {
		t.Fatalf("metrics-only universe=%v", c.universe)
	}
}

func TestPlacementChooserIsScopedLikeCreate(t *testing.T) {
	s := &Server{cfg: Config{RegionHA: true}}
	if s.placementChooser("") != nil {
		t.Fatal("a chooser with no claim runtime")
	}
	x := &hostops.ExecutorChooser{Namespace: "stale", Pool: "acme"}
	s.cfg.ClaimAuthority = &hostops.ProductionAuthority{Namespace: "platform", Executors: x}
	got := s.placementChooser("")
	if got == nil || got.Namespace != "platform" || got.Pool != "" || x.Namespace != "stale" {
		t.Fatalf("chooser %+v, original %+v", got, x)
	}
	s.cfg.RegionHA = false
	if s.placementChooser("") != nil {
		t.Fatal("a chooser with region HA off")
	}
}

func TestCapacityCloudWatchPublishesEachRegionInItsOwnRegion(t *testing.T) {
	now := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	type call struct {
		region, ns, metric, dim string
		value                   float64
	}
	var calls []call
	c := cloudWatchCapacity{now: func() time.Time { return now }, put: func(_ context.Context, region string, in *cloudwatch.PutMetricDataInput) error {
		d := in.MetricData[0]
		calls = append(calls, call{region, *in.Namespace, *d.MetricName, *d.Dimensions[0].Name + "=" + *d.Dimensions[0].Value, *d.Value})
		if !d.Timestamp.Equal(now) || d.Unit != "Count" {
			t.Fatalf("datum %+v", d)
		}
		return nil
	}}
	err := c.PublishCapacity(context.Background(), []regionCapacity{{"ie", "eu-west-1", 2}, {"uk", "eu-west-2", 0}})
	want := []call{{"eu-west-1", "Carlos/Region", "EligibleBoxes", "Region=ie", 2}, {"eu-west-2", "Carlos/Region", "EligibleBoxes", "Region=uk", 0}}
	if err != nil || !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls %+v %v", calls, err)
	}
	if capacityPublisherFromEnv(context.Background(), func(string) string { return "" }) != nil {
		t.Fatal("published with CARLOS_REGION_METRICS unset")
	}
}

func TestRegionCapacitiesUnavailablePublishesNothing(t *testing.T) {
	o, store, _ := haFixture(t)
	haPut(t, store, "control/edges/leo.json", []byte(`{`))
	o.clock = newHATestClock()
	o.current.Store(haObserve(t, o))
	s := &Server{}
	s.haCapacity.Store(o)
	for _, srv := range []*Server{s, {}} {
		rec := &capacityRecorder{}
		if err := srv.publishCapacity(context.Background(), rec); !errors.Is(err, hostops.ErrEvidenceIncomplete) || rec.calls != 0 {
			t.Fatalf("unavailable: error=%v published=%+v", err, rec)
		}
	}
}
