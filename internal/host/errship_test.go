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

// H5-M7 review 2, errship: storage commits chunk A but the flush sees a
// timeout; the retry counts A delivered and delivers B, nothing twice.
func TestErrshipLostAckDoesNotStrandLaterChunks(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	app := applog.AppKey{Acct: "bab", App: "web"}
	ts := time.Date(2026, 9, 7, 10, 0, 0, 0, time.UTC)
	recs := make([]apperr.Record, applog.WriteChunkLines+100) // two chunks by line count
	for i := range recs {
		recs[i] = apperr.Record{TS: ts, Box: "box1", Seq: uint64(1 + i), Source: apperr.SourceEdge, Name: "500 GET /x", FP: "f"}
	}
	runs, _, err := apperr.EncodeChunks(recs)
	if err != nil || len(runs) != 2 {
		t.Fatalf("EncodeChunks: %d runs, %v", len(runs), err)
	}
	s := &lostAckStore{Store: dir, lost: 1}
	pending := map[applog.AppKey][]apperr.Record{app: recs}
	errshipFlush(context.Background(), s, pending, nil)
	if len(pending[app]) != len(recs) {
		t.Fatalf("after the lost acknowledgement %d records held, want all %d", len(pending[app]), len(recs))
	}
	errshipFlush(context.Background(), s, pending, nil)
	if len(pending) != 0 {
		t.Fatalf("%d records still held after the retry; later chunks stranded", len(pending[app]))
	}
	prefix := mustKey(t)(applog.FamilyPrefix(applog.FamilyErrors, app.Acct, app.App))
	perBox, trimmed, err := applog.ReadChunks[apperr.Record](context.Background(), dir, prefix,
		time.Time{}, time.Time{}, func(apperr.Record) bool { return true }, 2*len(recs))
	if err != nil || trimmed || len(perBox) != 1 || len(perBox[0]) != len(recs) {
		t.Fatalf("read back: %v trimmed=%v; want %d records once each", err, trimmed, len(recs))
	}
	for i, r := range perBox[0] {
		if r.Seq != recs[i].Seq {
			t.Fatalf("record %d has seq %d, want %d", i, r.Seq, recs[i].Seq)
		}
	}
}

// TestErrshipUploadErrorForgetsLedger: see requireUploadErrorForgetsLedger.
func TestErrshipUploadErrorForgetsLedger(t *testing.T) {
	t.Parallel()
	requireUploadErrorForgetsLedger(t, applog.FamilyErrors, func(ctx context.Context, s release.Store, f *pruneFixture, l *pruneLedger, at time.Time) {
		errshipFlush(ctx, s, map[applog.AppKey][]apperr.Record{f.k: {{TS: at, Box: "box1", Seq: 99, Source: "log", Name: "boom", FP: "fp"}}}, l)
	})
}
