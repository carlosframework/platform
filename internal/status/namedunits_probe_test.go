package status

import (
	"reflect"
	"testing"
	"time"
)

func TestCollectBoxCarriesNamedUnits(t *testing.T) {
	rec := &NamedUnitsStatus{Parameter: "p", Outcome: "ok"}
	box := CollectBox(nil, Probes{NamedUnits: rec}, time.Now())
	if box.Metrics == nil || !reflect.DeepEqual(box.Metrics.NamedUnits, rec) {
		t.Fatalf("Metrics.NamedUnits = %+v, want %+v", box.Metrics, rec)
	}
	box = CollectBox(nil, Probes{}, time.Now())
	if box.Metrics != nil {
		t.Errorf("no record and nothing else known: Metrics = %+v, want nil", box.Metrics)
	}
}
