package host

import (
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/reqrec"
)

func TestNewRequestRecorderGates(t *testing.T) {
	sink := applog.NewSink("box1", time.Now)
	on := func(string) string { return "" }
	off := func(k string) string {
		if k == "CARLOS_EDGE_RECORDS" {
			return "off"
		}
		return ""
	}
	if newRequestRecorder(nil, t.TempDir(), on, time.Now) != nil {
		t.Error("nil sink must give nil recorder")
	}
	if newRequestRecorder(sink, t.TempDir(), off, time.Now) != nil {
		t.Error("kill switch ignored")
	}
	if newRequestRecorder(sink, t.TempDir(), on, time.Now) == nil {
		t.Error("recorder missing")
	}
}

func TestReqrecLoopFlushesToSink(t *testing.T) {
	sink := applog.NewSink("box1", time.Now)
	rec := newRequestRecorder(sink, t.TempDir(), func(string) string { return "" }, time.Now)
	at := time.Now().UTC().Add(-2 * time.Minute)
	rec.Response(reqrec.Response{Acct: "a1", App: "shop", Status: 404, Method: "GET", Path: "/x", ClientIP: "203.0.113.7", When: at})
	tick := make(chan time.Time, 1)
	tick <- time.Now()
	close(tick)
	reqrecLoop(rec, tick)
	recs := sink.Drain()[applog.AppKey{Acct: "a1", App: "shop"}]
	var kinds []string
	for _, r := range recs {
		kinds = append(kinds, r.Fields["kind"])
		if r.Stream != applog.StreamEdge {
			t.Fatalf("stream %q", r.Stream)
		}
	}
	if !slices.Contains(kinds, "notfound") || !slices.Contains(kinds, "minute") {
		t.Fatalf("kinds %v", kinds)
	}
	for _, r := range recs {
		if r.Fields["kind"] == "notfound" && len(r.Fields["cid"]) != 12 {
			t.Fatalf("salt not wired: %v", r.Fields)
		}
	}
}
