package console

// Hunt H5-M7 (verifier: opus). A fleet box may PUT any body up to 32 MiB
// under apps/<own sqid>/<app>/logs/** through the edge store door
// (storedoor.go aclWriteAppFamily + io.ReadAll(MaxBytesReader(32 MiB)) ->
// store.Put, no content check). The console's logs door then hands every
// chunk in the window to applog.ReadChunks, whose DecodeJSONL decodes the
// whole gzip stream into one []T before the filter or collectCap run.
//
// This test writes the chunk straight into the deployment store (the bytes
// the store door would have stored verbatim) and drives the REAL CLI logs
// route with limit=1. It asserts the secure behaviour: a chunk a few KiB
// compressed must not cost the console tens of MiB of heap.

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/release"
)

func TestHunt_H5_M7_GzipChunkFullyDecoded(t *testing.T) {
	fx, token := instanceFixture(t, "code-h5m7")
	now := time.Now().UTC()

	const lines = 400_000
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	zw.Write([]byte(strings.Repeat("{}\n", lines)))
	zw.Close()
	body := buf.Bytes()
	key := mustKey(t)(applog.ChunkKey(release.OpsAccount, "titogo", "box1", applog.HourOf(now), 1, len(body)))
	if _, err := fx.rel.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	status, _, out := rawReq(t, http.MethodGet, logsURL(fx, fx.sqid, "titogo", "limit=1"), token, "")
	runtime.ReadMemStats(&after)
	if status != http.StatusOK {
		t.Fatalf("GET logs = %d %s", status, out)
	}
	alloc := after.TotalAlloc - before.TotalAlloc
	const budget = 32 << 20
	if alloc > budget {
		t.Fatalf("H5-M7: one logs read (limit=1) of a %d-byte gzip chunk allocated %d MiB in the console "+
			"(%d records decoded before any filter or cap; ratio %dx). A 32 MiB chunk at this ratio is ~%d GiB of records. Want <= %d MiB.",
			len(body), alloc>>20, lines, alloc/uint64(len(body)), (alloc*uint64(32<<20)/uint64(len(body)))>>30, budget>>20)
	}
}
