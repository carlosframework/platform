package console

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/usage"
)

// TestEconomicsIgnoresInstanceFamily: usage/instances/ objects, even for a
// box label with no usage/edge/ days, change nothing the economics sweep
// reports: not the boxes it discovers, not its meters, not EgressMetered.
func TestEconomicsIgnoresInstanceFamily(t *testing.T) {
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{})
	ctx := context.Background()
	today := time.Now().UTC().Truncate(24 * time.Hour)
	date := usage.DayOf(today)

	for i, box := range []string{"box1", "box2"} {
		putStoreJSON(t, fx.rel, usage.EdgeDayKey(box, date), usage.EdgeDay{
			V: 1, Box: box, Date: date,
			Hours: map[string]map[string]usage.EdgeRow{"09": {
				"a.bab.oncarlos.test": {Account: fixtureAcct, App: fixtureApp, Requests: int64(1000 * (i + 1)), BytesOut: int64(1e9) * int64(i+1)},
			}},
		})
	}
	attrib, _, err := fx.srv.loadAttributionForEconomics()
	if err != nil {
		t.Fatal(err)
	}
	without, err := fx.srv.sweepUsage(ctx, fx.srv.cfg.Releases, today, today, attrib)
	if err != nil {
		t.Fatal(err)
	}
	if len(without.EgressMetered) != 2 || without.PerAccount[fixtureAcct] == nil {
		t.Fatalf("baseline sweep saw nothing to compare: %+v", without)
	}

	// A third box label with only instance objects, and objects under the
	// two metered boxes too.
	for _, box := range []string{"box1", "box2", "box3"} {
		key, err := usage.InstanceDayKey(box, date, fixtureAcct, fixtureApp)
		if err != nil {
			t.Fatal(err)
		}
		putStoreJSON(t, fx.rel, key, usage.InstanceDay{
			V: 1, Box: box, Date: date, Account: fixtureAcct, App: fixtureApp,
			Applied:   map[string]string{"w": "b"},
			Instances: map[string]usage.InstanceCount{"a.bab.oncarlos.test": {Requests: 777, BytesOut: 7e9}},
		})
	}
	with, err := fx.srv.sweepUsage(ctx, fx.srv.cfg.Releases, today, today, attrib)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(with.EgressMetered, without.EgressMetered) {
		t.Errorf("EgressMetered with instances = %v, without = %v", with.EgressMetered, without.EgressMetered)
	}
	if !reflect.DeepEqual(with, without) {
		t.Errorf("sweep differs with usage/instances/ objects:\n with    %+v\n without %+v", with, without)
	}
}
