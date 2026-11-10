package lease

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	lss3 "github.com/benbjohnson/litestream/s3"
)

// The embedded replicator's per-sync INFO lines stay out of carlos's journal
// (#802); its warnings still reach it, labelled as litestream labels them.
func TestNewStoreHoldsLitestreamToWarn(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	l := lss3.NewLeaser()
	l.Path = "instances/x.example/inc"
	h := &Held{leaser: l, replicaClient: &generationFake{}}
	store, db, err := h.newStore(filepath.Join(t.TempDir(), "app.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}

	db.Replica.Logger().Info("replica sync")
	db.Logger.Info("db info")
	store.Logger.Info("starting compaction monitor")
	db.Replica.Logger().Warn("replica sync warn")
	db.Logger.Error("compaction failed")

	got := buf.String()
	for _, quiet := range []string{"msg=\"replica sync\"", "db info", "starting compaction monitor"} {
		if strings.Contains(got, quiet) {
			t.Errorf("INFO line %s reached the log:\n%s", quiet, got)
		}
	}
	for _, loud := range []string{"replica sync warn", "compaction failed"} {
		if !strings.Contains(got, loud) {
			t.Errorf("%q did not reach the log:\n%s", loud, got)
		}
	}
	if !strings.Contains(got, "system=store") || !strings.Contains(got, "db=app.db") {
		t.Errorf("warnings lost litestream's labels:\n%s", got)
	}
}
