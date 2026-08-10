package applog

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// hourFormat is the UTC hour vocabulary in chunk keys — deliberately the
// same format internal/metrics uses for its raw chunks, so the bucket
// speaks one hour dialect.
const hourFormat = "2006-01-02-15"

// HourOf formats t as the UTC hour directory a chunk belongs to.
func HourOf(t time.Time) string { return t.UTC().Format(hourFormat) }

// HourBefore reports whether hour (a HourOf-formatted directory name) ends
// strictly before cutoff's own hour — the retention test. An unparsable
// name never matches: pruning must not delete on a guess.
func HourBefore(hour string, cutoff time.Time) bool {
	t, err := time.ParseInLocation(hourFormat, hour, time.UTC)
	if err != nil {
		return false
	}
	return t.Add(time.Hour).Sub(cutoff.UTC()) <= 0 && HourOf(cutoff) != hour
}

// Prefix is the app's whole log subtree — under release.AppPrefix on
// purpose (spec §3): logs are the app's data, so the owner gate maps onto
// the prefix and app trash/purge sweeps them for free.
func Prefix(acct, app string) string { return release.AppPrefix(acct, app) + "logs/" }

// BoxPrefix is one box's subtree within an app's logs — the unit of
// write-side ownership: each box prunes only what it wrote.
func BoxPrefix(acct, app, box string) string { return Prefix(acct, app) + box + "/" }

// HourPrefix is one UTC hour within a box's subtree.
func HourPrefix(acct, app, box, hour string) string {
	return BoxPrefix(acct, app, box) + hour + "/"
}

// ChunkKey names one flushed chunk: seq is the first record's per-box
// sequence number, zero-padded so lexical listing order is numeric order.
// Chunks are written once and never appended or rewritten (spec §3).
func ChunkKey(acct, app, box, hour string, seq uint64) string {
	return fmt.Sprintf("%s%012d.jsonl.gz", HourPrefix(acct, app, box, hour), seq)
}

// EncodeChunk renders records as gzipped JSONL, one record per line.
func EncodeChunk(recs []Record) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	enc := json.NewEncoder(zw)
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// DecodeChunk parses a chunk, skipping malformed lines rather than failing
// the whole object — one corrupt line must not cost the member the rest of
// the hour. Corrupt gzip is an error: that is a broken object, not a line.
func DecodeChunk(b []byte) ([]Record, error) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	var out []Record
	sc := bufio.NewScanner(zr)
	sc.Buffer(nil, 1<<20) // lines are capped well below this at the tee
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		out = append(out, r)
	}
	if err := sc.Err(); err != nil && err != io.EOF {
		return out, err
	}
	return out, nil
}
