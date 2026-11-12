package provision

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The stamped reads return what GetRecord and GetSidecarRecord return,
// with the record's stamp from the same read (release.GetStamped), and
// refuse what they refuse.
func TestRecordStampedReads(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	created := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	put := func(key string, v any) string {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		etag, err := s.Put(ctx, key, body, "")
		if err != nil {
			t.Fatal(err)
		}
		return etag
	}

	etag := put(RecordKey("bab", "shop", "a.example.com"), Record{Account: "bab", App: "shop", Host: "a.example.com", Region: "uk", CreatedAt: created})
	rec, st, err := GetRecordStamped(ctx, s, "bab", "shop", "a.example.com")
	want, _ := GetRecord(ctx, s, "bab", "shop", "a.example.com")
	if err != nil || rec == nil || rec.Host != want.Host || rec.Region != want.Region || st.ETag != etag {
		t.Fatalf("GetRecordStamped = %+v, %+v, %v; want GetRecord's record with ETag %q", rec, st, err, etag)
	}
	put(RecordKey("bab", "shop", "liar.example.com"), Record{Account: "bab", App: "shop", Host: "other.example.com"})
	if _, _, err := GetRecordStamped(ctx, s, "bab", "shop", "liar.example.com"); !errors.Is(err, ErrRecordCorrupt) {
		t.Fatalf("a record disagreeing with its path = %v, want ErrRecordCorrupt", err)
	}
	put(RecordKey("bab", "shop", "gone.example.com"), Record{Account: "bab", App: "shop", Host: "gone.example.com", Retired: true})
	if _, _, err := GetRecordStamped(ctx, s, "bab", "shop", "gone.example.com"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a retired record = %v, want os.ErrNotExist", err)
	}
	if _, _, err := GetRecordStamped(ctx, s, "bab", "shop", "none.example.com"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no record = %v, want os.ErrNotExist", err)
	}

	setag := put(SidecarRecordKey("bab", "shop", "worker"), SidecarRecord{Account: "bab", App: "shop", Name: "worker", Host: "worker.example", Region: "uk"})
	sc, sst, err := GetSidecarRecordStamped(ctx, s, "bab", "shop", "worker")
	if err != nil || sc == nil || sc.Host != "worker.example" || sst.ETag != setag {
		t.Fatalf("GetSidecarRecordStamped = %+v, %+v, %v; want the record with ETag %q", sc, sst, err, setag)
	}
	put(SidecarRecordKey("bab", "shop", "liar"), SidecarRecord{Account: "bab", App: "shop", Name: "other"})
	if _, _, err := GetSidecarRecordStamped(ctx, s, "bab", "shop", "liar"); err == nil {
		t.Fatal("a sidecar record disagreeing with its path was accepted")
	}
	if _, _, err := GetSidecarRecordStamped(ctx, s, "bab", "shop", "none"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no sidecar record = %v, want os.ErrNotExist", err)
	}
}
