package host

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apperr"
	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/release"
)

func TestErrshipFlushDropsDemoApps(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	sink := apperr.NewSink("box1", time.Now)
	for _, app := range []string{"tmp-demo-plucky-coral-60", "tmp-demo-unknown", "web"} {
		sink.Add("bab", app, apperr.Record{Source: apperr.SourceEdge, Kind: apperr.KindHTTP, Name: "500 GET /", Host: "app.example.com"})
	}
	pending := make(map[applog.AppKey][]apperr.Record)
	errshipGather(sink, pending)
	if known := errshipKnownApps(pending, sink); len(known) != 1 || known[0].App != "web" {
		t.Fatalf("prune worklist should hold only the ordinary app: %v", known)
	}
	errshipFlush(t.Context(), failingStore{}, pending, nil)
	if len(pending) != 1 || len(pending[applog.AppKey{Acct: "bab", App: "web"}]) != 1 {
		t.Fatalf("only ordinary app should remain pending: %v", pending)
	}
	errshipFlush(t.Context(), s, pending, nil)
	keys, err := s.List(t.Context(), "apps/")
	if err != nil || len(keys) != 1 || !strings.HasPrefix(keys[0], "apps/bab/web/errors/") || len(pending) != 0 {
		t.Fatalf("flush: keys %v, pending %v, err %v", keys, pending, err)
	}
}

func TestErrshipFlushWritesOneChunkPerApp(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 7, 10, 0, 0, 0, time.UTC)
	sink := apperr.NewSink("box1", func() time.Time { return now })
	sink.Add("bab", "web", apperr.Record{Source: apperr.SourceEdge, Kind: apperr.KindHTTP, Name: "500 GET /x", Host: "h1"})
	sink.Add("bab", "web", apperr.Record{Source: apperr.SourceEdge, Kind: apperr.KindHTTP, Name: "500 GET /x", Host: "h1"})
	pending := map[applog.AppKey][]apperr.Record{}
	errshipGather(sink, pending)
	errshipFlush(context.Background(), s, pending, nil)
	if len(pending) != 0 {
		t.Fatalf("pending after flush = %d", len(pending))
	}
	recs, _, err := apperr.ReadWindow(context.Background(), s, "bab", "web", apperr.Filter{Since: now.Add(-time.Minute)}, 100)
	if err != nil || len(recs) != 1 || recs[0].Count != 2 {
		t.Fatalf("read back = %+v, %v", recs, err)
	}
}

func TestErrshipFlushHoldsOnFailure(t *testing.T) {
	pending := map[applog.AppKey][]apperr.Record{{Acct: "bab", App: "web"}: {{TS: time.Now(), Source: apperr.SourceEdge, Name: "x", FP: "f", Box: "box1", Seq: 1}}}
	errshipFlush(context.Background(), failingStore{}, pending, nil)
	if len(pending) != 1 {
		t.Fatal("a failed flush must keep its records for the next round")
	}
}
