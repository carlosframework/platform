package reqrec

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
)

func TestReplicaRecordWireFields(t *testing.T) {
	s := &memSink{}
	now := time.Unix(100, 0).UTC()
	r := NewRecorder(s, nil, func() time.Time { return now })
	x := Response{Acct: "bab", App: "shop", Method: "GET", Path: "/", Status: 404, When: now}
	r.Response(x)
	old, _ := json.Marshal(s.recs[0])
	if string(old) != `{"kind":"notfound","method":"GET","path":"/","status":"404","ua":"empty"}` {
		t.Fatalf("legacy record changed: %s", old)
	}
	x.SelectedBox = "box-01"
	x.Attempts = 2
	r.Response(x)
	f := s.recs[1]
	if f["selected_box"] != "box-01" || f["attempts"] != "2" {
		t.Fatalf("selection absent: %v", f)
	}
	// The sink/chunk and console/CLI decoders carry the generic Fields map.
	records := []applog.Record{{TS: now, Fields: f}}
	wire, err := applog.EncodeChunk(records)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := applog.DecodeChunk(wire)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, records) {
		t.Fatalf("wire lost fields: %+v", decoded)
	}
	delete(f, "selected_box")
	delete(f, "attempts")
	b, _ := json.Marshal(f)
	if string(b) != string(old) {
		t.Fatal("replica metadata changed legacy fields")
	}
}
