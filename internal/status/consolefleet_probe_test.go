package status

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/consolefleet"
)

// TestCollectBoxCarriesConsoleFleet: the block reaches Box.Metrics, and
// survives a JSON round trip as the heartbeat does; a box without it omits
// the key.
func TestCollectBoxCarriesConsoleFleet(t *testing.T) {
	at := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	cf := &ConsoleFleet{Record: &consolefleet.Record{Schema: 1, Outcome: "unchanged", Exclusive: true, At: at}, SocketReady: true, Source: "socket", Result: "ok", At: at}
	box := CollectBox(nil, Probes{ConsoleFleet: cf}, at)
	if box.Metrics == nil || !reflect.DeepEqual(box.Metrics.ConsoleFleet, cf) {
		t.Fatalf("Metrics.ConsoleFleet = %+v", box.Metrics)
	}
	raw, err := json.Marshal(box.Metrics)
	if err != nil {
		t.Fatal(err)
	}
	var back BoxMetrics
	if err := json.Unmarshal(raw, &back); err != nil || !reflect.DeepEqual(back.ConsoleFleet, cf) {
		t.Fatalf("round trip: %+v %v", back.ConsoleFleet, err)
	}
	none := CollectBox(nil, Probes{Release: "v1"}, at)
	raw, _ = json.Marshal(none.Metrics)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if _, ok := m["console_fleet"]; ok {
		t.Fatalf("a box without the block carried console_fleet: %s", raw)
	}
}

// TestConsoleFleetNoCallYetOmitsTheTime: no call since the edge started
// has no source, result or time on the wire.
func TestConsoleFleetNoCallYetOmitsTheTime(t *testing.T) {
	raw, err := json.Marshal(ConsoleFleet{SocketReason: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"socket_ready":false,"socket_reason":"x"}` {
		t.Fatalf("%s", raw)
	}
}
