package applog

import (
	"bytes"
	"compress/gzip"
	"io"
	"testing"
	"time"
)

func mustGunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func mustGzip(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestKeysAndHourFormat(t *testing.T) {
	at := time.Date(2026, 8, 10, 21, 59, 3, 0, time.UTC)
	if got := HourOf(at); got != "2026-08-10-21" {
		t.Fatalf("HourOf = %q", got) // same vocabulary as metrics' hourFormat
	}
	if got := Prefix("bde", "ledgerpay"); got != "apps/bde/ledgerpay/logs/" {
		t.Fatalf("Prefix = %q", got)
	}
	if got := BoxPrefix("bde", "ledgerpay", "box1"); got != "apps/bde/ledgerpay/logs/box1/" {
		t.Fatalf("BoxPrefix = %q", got)
	}
	if got := HourPrefix("bde", "ledgerpay", "box1", "2026-08-10-21"); got != "apps/bde/ledgerpay/logs/box1/2026-08-10-21/" {
		t.Fatalf("HourPrefix = %q", got)
	}
	// Zero-padded so lexical order is numeric order; the byte size rides in
	// the key so retention can count without a Store interface change.
	key := ChunkKey("bde", "ledgerpay", "box1", "2026-08-10-21", 41822, 8123)
	if key != "apps/bde/ledgerpay/logs/box1/2026-08-10-21/0000000000041822-8123.jsonl.gz" {
		t.Fatalf("ChunkKey = %q", key)
	}
	if n, ok := ChunkKeySize(key); !ok || n != 8123 {
		t.Fatalf("ChunkKeySize = %d, %v", n, ok)
	}
	for _, bad := range []string{"x/no-size.jsonl.gz", "x/whatever.json", "0000000000041822-8123.jsonl.gz.bak"} {
		if _, ok := ChunkKeySize(bad); ok {
			t.Errorf("ChunkKeySize(%q) parsed", bad)
		}
	}
}

func TestChunkRoundTrip(t *testing.T) {
	in := []Record{
		{TS: time.Date(2026, 8, 10, 21, 0, 1, 0, time.UTC), Box: "b1", Host: "h", Stream: StreamApp, Msg: "one", Seq: 1},
		{TS: time.Date(2026, 8, 10, 21, 0, 2, 0, time.UTC), Box: "b1", Stream: StreamPlatform, Level: LevelError, Msg: "two", Seq: 2, Fields: map[string]string{"k": "v"}},
	}
	b, err := EncodeChunk(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeChunk(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || !out[0].TS.Equal(in[0].TS) || out[1].Fields["k"] != "v" || out[1].Seq != 2 {
		t.Fatalf("round trip lost data: %+v", out)
	}
}

// TestDecodeChunkSkipsMalformedLines: one corrupt line must not cost the
// member the rest of the hour — decode keeps what parses.
func TestDecodeChunkSkipsMalformedLines(t *testing.T) {
	good := []Record{{TS: time.Date(2026, 8, 10, 21, 0, 1, 0, time.UTC), Msg: "ok", Seq: 9}}
	b, err := EncodeChunk(good)
	if err != nil {
		t.Fatal(err)
	}
	// Splice garbage into the gzip payload by re-encoding by hand.
	raw := append([]byte("this is not json\n"), mustGunzip(t, b)...)
	out, err := DecodeChunk(mustGzip(t, raw))
	if err != nil {
		t.Fatalf("decode failed outright on one bad line: %v", err)
	}
	if len(out) != 1 || out[0].Msg != "ok" {
		t.Fatalf("good line lost: %+v", out)
	}
	// Truly corrupt gzip IS an error — that's a broken object, not a line.
	if _, err := DecodeChunk([]byte("not gzip at all")); err == nil {
		t.Fatal("corrupt chunk decoded to no error")
	}
}

func TestHourBefore(t *testing.T) {
	cutoff := time.Date(2026, 8, 10, 21, 30, 0, 0, time.UTC)
	for hour, want := range map[string]bool{
		"2026-08-10-20": true,  // strictly before the cutoff's hour
		"2026-08-10-21": false, // the cutoff's own hour is live
		"2026-08-10-22": false,
		"garbage":       false, // unparsable never matches — never delete on a guess
	} {
		if got := HourBefore(hour, cutoff); got != want {
			t.Errorf("HourBefore(%q) = %v, want %v", hour, got, want)
		}
	}
}
