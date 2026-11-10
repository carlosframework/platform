//go:build linux || darwin

package grouproll

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func goldenRows() (map[string]any, map[string]any) {
	begin := map[string]any{
		"transaction": "golden", "config": baseConfig(), "iid": "i-0123456789abcdef0",
		"new": strings.Repeat("b", 64), "attended_by": "a<b>&c",
	}
	intent := map[string]any{
		"at_ms": int64(1762646400123), "op": "describe",
		"args": map[string]any{"group": "example-group"}, "session": nil,
	}
	return begin, intent
}

func newJournal(t *testing.T) (*Journal, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tx.v2.jsonl")
	j, err := openJournal(path, currentOwner(), true, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	return j, path
}

// TestJournalFormat2Golden pins the canonical encoding (V3): keys sorted,
// no spaces, no HTML escaping, integer milliseconds, "format":2 on begin.
// The golden bytes were produced independently by Python's
// json.dumps(sort_keys=True, separators=(",", ":")) over the same rows.
func TestJournalFormat2Golden(t *testing.T) {
	j, path := newJournal(t)
	begin, intent := goldenRows()
	if _, err := j.Add("begin", begin); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Add("intent", intent); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "journal-format2.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("journal bytes\n got: %s\nwant: %s", got, want)
	}
	j.Close()
	r, err := openJournal(path, currentOwner(), false, true)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer r.Close()
	rows := r.Rows()
	if len(rows) != 2 || rows[0]["format"] != int64(2) || rows[1]["at_ms"] != int64(1762646400123) {
		t.Fatalf("rows = %#v", rows)
	}
	if !reflect.DeepEqual(rows, j.Rows()) {
		t.Fatalf("reloaded rows differ from written rows")
	}
}

// TestJournalFloats: a finite number is journaled (the controller's
// ruling on V3, 2026-11-10). An integral one is written as an integer, so
// a drain report's "v":1.0 reads back as 1; a non-integral one in Go's
// shortest round-trip form. Both reload and verify. Times stay integer ms
// by type.
func TestJournalFloats(t *testing.T) {
	j, path := newJournal(t)
	if _, err := j.Add("begin", map[string]any{"transaction": "t"}); err != nil {
		t.Fatal(err)
	}
	report, err := decodeStrict([]byte(`{"v":1.0,"e":1e0,"half":0.5,"tenth":0.10,"big":1e21}`))
	if err != nil {
		t.Fatal(err)
	}
	row, err := j.Add("response", map[string]any{"result": report, "f": 2.0, "g": 0.25})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Split(strings.TrimSpace(string(raw)), "\n")[1]
	if !strings.Contains(line, `"f":2,"g":0.25,`) ||
		!strings.Contains(line, `"result":{"big":1e+21,"e":1,"half":0.5,"tenth":0.1,"v":1}`) {
		t.Fatalf("row bytes: %s", line)
	}
	if v := row["result"].(map[string]any)["v"]; v != int64(1) {
		t.Fatalf("v = %#v, want int64 1", v)
	}
	j.Close()
	r, err := openJournal(path, currentOwner(), false, true)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer r.Close()
	if !reflect.DeepEqual(r.Rows(), j.Rows()) {
		t.Fatalf("reloaded rows differ:\n%#v\n%#v", r.Rows(), j.Rows())
	}
	// An integer literal outside int64 is refused, never rounded.
	w, _ := newJournal(t)
	if _, err := w.Add("begin", map[string]any{"transaction": "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Add("response", map[string]any{"n": json.Number("1000000000000000000001")}); refusalKey(err) != "record" {
		t.Fatalf("out-of-range integer: %v", err)
	}
	// A saved row must be its canonical bytes: numbers that normalize to
	// the hashed value but are written differently refuse on load, so the
	// value kept is the value hashed (review 2026-11-10, item 1).
	for name, swap := range map[string][2]string{
		"1e+21 as a 22-digit integer": {`"big":1e+21`, `"big":1000000000000000000001`},
		"1 as 1.0":                    {`"e":1,`, `"e":1.0,`},
		"1 as 1e0":                    {`"v":1}`, `"v":1e0}`},
		"0.5 as 0.50":                 {`"half":0.5`, `"half":0.50`},
	} {
		t.Run(name, func(t *testing.T) {
			if !bytes.Contains(raw, []byte(swap[0])) {
				t.Fatalf("%s not in the saved row", swap[0])
			}
			bad := filepath.Join(t.TempDir(), "tx.v2.jsonl")
			if err := os.WriteFile(bad, bytes.Replace(raw, []byte(swap[0]), []byte(swap[1]), 1), 0o600); err != nil {
				t.Fatal(err)
			}
			if j, err := openJournal(bad, currentOwner(), false, true); refusalKey(err) != "record" {
				if err == nil {
					j.Close()
				}
				t.Fatalf("load: %v, want record", err)
			}
		})
	}
	// The permit encoder still matches Python byte for byte, so it still
	// refuses a non-integer (TestPythonEncoded); the journal does not.
	if _, err := pythonEncoded(map[string]any{"x": 1.0}); err == nil {
		t.Fatal("pythonEncoded took a float")
	}
}

func TestJournalAddAndLast(t *testing.T) {
	j, _ := newJournal(t)
	if _, err := j.Add("intent", map[string]any{"op": "x"}); refusalKey(err) != "record" {
		t.Fatalf("first row not begin: %v", err)
	}
	begin, _ := goldenRows()
	if _, err := j.Add("begin", begin); err != nil {
		t.Fatal(err)
	}
	for _, f := range []map[string]any{
		{"op": "enter", "n": 1}, {"op": "exit", "n": 2}, {"op": "enter", "n": 3},
	} {
		if _, err := j.Add("intent", f); err != nil {
			t.Fatal(err)
		}
	}
	if r, ok := j.Last("intent", map[string]any{"op": "enter"}); !ok || r["n"] != int64(3) || r["seq"] != int64(3) {
		t.Fatalf("Last = %#v %v", r, ok)
	}
	if _, ok := j.Last("intent", map[string]any{"op": "terminate"}); ok {
		t.Fatal("Last found a missing row")
	}
	if _, ok := j.Last("done", nil); ok {
		t.Fatal("Last found done")
	}
	if _, err := j.Add("intent", map[string]any{"at": math.NaN()}); refusalKey(err) != "record" {
		t.Fatalf("NaN: %v", err)
	}
	if _, err := j.Add("intent", map[string]any{"at": math.Inf(1)}); refusalKey(err) != "record" {
		t.Fatalf("Inf: %v", err)
	}
	if _, err := j.Add("intent", map[string]any{"at": json.Number("1e400")}); refusalKey(err) != "record" {
		t.Fatalf("1e400: %v", err)
	}
	if _, err := j.Add("intent", map[string]any{"seq": 9}); refusalKey(err) != "record" {
		t.Fatalf("reserved field: %v", err)
	}
	if len(j.Rows()) != 4 {
		t.Fatalf("refused rows were kept: %d", len(j.Rows()))
	}
}

// chained returns the journal lines for rows, each hashed as the journal
// does, with mutate applied to row i before hashing.
func chained(t *testing.T, rows []map[string]any) []byte {
	t.Helper()
	var out bytes.Buffer
	previous := strings.Repeat("0", 64)
	for i, r := range rows {
		row := with(r)
		if _, ok := row["seq"]; !ok {
			row["seq"] = int64(i)
		}
		if _, ok := row["previous"]; !ok {
			row["previous"] = previous
		}
		raw, err := encodeRow(row)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		row["hash"] = hex.EncodeToString(sum[:])
		previous = row["hash"].(string)
		line, err := encodeRow(row)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	return out.Bytes()
}

func TestJournalRefusesDamage(t *testing.T) {
	begin := map[string]any{"kind": "begin", "format": int64(2), "transaction": "t"}
	intent := map[string]any{"kind": "intent", "op": "x"}
	good := chained(t, []map[string]any{begin, intent})
	cases := map[string][]byte{
		"truncated last line": good[:len(good)-5],
		"no final newline":    good[:len(good)-1],
		"duplicate key":       bytes.Replace(good, []byte(`{"format":2,`), []byte(`{"format":2,"format":2,`), 1),
		"NaN":                 bytes.Replace(good, []byte(`"op":"x"`), []byte(`"op":NaN`), 1),
		"bad previous":        chained(t, []map[string]any{begin, with(intent, "previous", strings.Repeat("1", 64))}),
		"bad hash":            bytes.Replace(good, []byte(`"op":"x"`), []byte(`"op":"y"`), 1),
		"seq gap":             chained(t, []map[string]any{begin, with(intent, "seq", int64(2))}),
		"empty line":          append(append([]byte{}, good...), '\n'),
		"not begin":           chained(t, []map[string]any{intent}),
		"no format":           chained(t, []map[string]any{{"kind": "begin", "transaction": "t"}}),
		"format 1":            chained(t, []map[string]any{with(begin, "format", int64(1))}),
		"empty":               {},
		"invalid utf-8":       bytes.Replace(good, []byte(`"op":"x"`), []byte("\"op\":\"\xff\""), 1),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "tx.v2.jsonl")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			for _, readonly := range []bool{true, false} {
				j, err := openJournal(path, currentOwner(), false, readonly)
				if err == nil {
					j.Close()
				}
				if got := refusalKey(err); got != "record" {
					t.Fatalf("readonly=%v: refusal %q, want record", readonly, got)
				}
			}
		})
	}
	t.Run("good", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "tx.v2.jsonl")
		if err := os.WriteFile(path, good, 0o600); err != nil {
			t.Fatal(err)
		}
		j, err := openJournal(path, currentOwner(), false, false)
		if err != nil {
			t.Fatalf("good journal refused: %v", err)
		}
		j.Close()
	})
	t.Run("over 64 MiB", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "tx.v2.jsonl")
		if err := os.WriteFile(path, good, 0o600); err != nil {
			t.Fatal(err)
		}
		// Sparse: no 64 MiB of real writes.
		if err := os.Truncate(path, journalCap+1); err != nil {
			t.Fatal(err)
		}
		_, err := openJournal(path, currentOwner(), false, true)
		if got := refusalKey(err); got != "record" {
			t.Fatalf("refusal %q, want record", got)
		}
	})
	t.Run("readonly add", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "tx.v2.jsonl")
		if err := os.WriteFile(path, good, 0o600); err != nil {
			t.Fatal(err)
		}
		j, err := openJournal(path, currentOwner(), false, true)
		if err != nil {
			t.Fatal(err)
		}
		defer j.Close()
		if _, err := j.Add("intent", nil); refusalKey(err) != "record" {
			t.Fatalf("readonly Add: %v", err)
		}
	})
}

// TestJournalLargeRow: journal rows hold drain bodies up to 1 MiB; the
// 65,536-byte cap is only for the small state files.
func TestJournalLargeRow(t *testing.T) {
	j, path := newJournal(t)
	begin, _ := goldenRows()
	if _, err := j.Add("begin", begin); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("x", 74000)
	if _, err := j.Add("response", map[string]any{"op": "session", "result": map[string]any{"stdout": body}}); err != nil {
		t.Fatal(err)
	}
	j.Close()
	r, err := openJournal(path, currentOwner(), false, true)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer r.Close()
	row, ok := r.Last("response", nil)
	if !ok || row["result"].(map[string]any)["stdout"] != body {
		t.Fatal("large row did not round-trip")
	}
}

// A write or fsync failure is sticky: the failed row may be on disk, so a
// later row could repeat its seq and previous hash and fork the chain.
// Every later Add returns the first failure and writes no byte, and the
// saved file still loads (the unsynced row present or not).
func TestJournalFailureIsSticky(t *testing.T) {
	j, path := newJournal(t)
	begin, intent := goldenRows()
	if _, err := j.Add("begin", begin); err != nil {
		t.Fatal(err)
	}
	fail := true
	j.fsync = func(f *os.File) error {
		if fail {
			fail = false
			return os.ErrInvalid
		}
		return f.Sync()
	}
	_, first := j.Add("intent", intent)
	var r Refusal
	if !errors.As(first, &r) || r.Key != "record" {
		t.Fatalf("first failure = %v, want record", first)
	}
	size := func() int64 {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	before := size()
	if _, err := j.Add("response", map[string]any{"op": "describe"}); !errors.As(err, &r) || r.Key != "record" {
		t.Fatalf("later Add = %v, want the first failure %v", err, first)
	}
	if size() != before || len(j.Rows()) != 1 {
		t.Fatalf("a row was written after the failure: %d -> %d bytes, %d rows", before, size(), len(j.Rows()))
	}
	j.Close()
	saved, err := openJournal(path, currentOwner(), false, true)
	if err != nil {
		t.Fatalf("the saved journal does not load: %v", err)
	}
	defer saved.Close()
	if n := len(saved.Rows()); n != 2 {
		t.Fatalf("saved rows = %d, want begin and the unsynced intent", n)
	}
}
