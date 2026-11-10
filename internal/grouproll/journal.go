package grouproll

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Journal format 2 (spec V3). A journal is append-only: one fsynced JSON
// object per line, hash-chained by seq, previous and hash, as the script's
// Journal class (:836-881). Format 2 differs from the script's journals in
// three ways, and neither tool reads the other's files:
//
//   - the first row, kind "begin", carries "format": 2, and a journal whose
//     first row lacks it is refused as a damaged record;
//   - rows are hashed and written in the one canonical encoding of
//     encodeRow below, not Python's json.dumps;
//   - times are integer milliseconds since the Unix epoch, never floats.
//     The script's float-seconds "at" field is "at_ms" here. Every other
//     field keeps the script's name and the script's row kinds are kept.
//
// Every error this package returns is a Refusal. Where the script let an
// OSError reach main, which printed the "record" text, the error here is
// Refusal{Key: "record"}.
//
// The script's rows are written by its Operator.event, which stamps "at";
// the Go operator stamps "at_ms" the same way. The journal itself stamps
// no time, as in the script.

// FormatVersion is the "format" of a format 2 journal's begin row.
const FormatVersion = 2

// journalCap is the largest journal read (script :845-846). Rows hold
// drain bodies of up to 1 MiB, so no smaller per-line cap applies.
const journalCap = 64 * 1024 * 1024

var zeroHash = strings.Repeat("0", 64)

// Row is one journal row as decoded: nil, bool, string, int64, json.Number
// (a finite non-integral number), []any and map[string]any values only.
type Row map[string]any

// Journal is one open transaction journal or plan log.
type Journal struct {
	path     string
	file     *os.File
	readonly bool
	rows     []Row
	// fsync replaces the row fsync when set (the State's test seam).
	fsync func(f *os.File) error
	// failed is the first write or fsync failure. It is sticky: a row
	// that was written but not fsynced may or may not be on disk, so the
	// journal's next seq and previous hash are unknown, and any later row
	// could fork the chain. Every later Add returns it and writes nothing.
	failed error
}

// encodeRow is the canonical format 2 encoding: object keys sorted, no
// insignificant space, no HTML escaping. An integral number is written as
// an integer (1.0 as 1), any other finite number in Go's shortest
// round-trip form (0.5); NaN, the infinities and a value that does not
// encode as JSON are refused. Times are integer milliseconds by type.
func encodeRow(v map[string]any) ([]byte, error) {
	n, err := normalize(v)
	if err != nil {
		return nil, err
	}
	return encodeNormal(n)
}

func encodeNormal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// normalize returns v as the decoder hands values back, for the journal
// and for comparisons: a finite number that is integral (1.0, 1e0) is an
// int64; any other finite number is a json.Number in Go's shortest
// round-trip form (strconv 'g', -1); NaN and the infinities are refused.
func normalize(v any) (any, error) { return normalizeValue(v, true) }

// integersOnly is normalize refusing every non-integer number, for the
// encoders that must match Python's json.dumps byte for byte (which
// writes 1.0 as 1.0, not 1).
func integersOnly(v any) (any, error) { return normalizeValue(v, false) }

// canonicalFloat is a finite number's journal form.
func canonicalFloat(f float64) (any, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("grouproll: journal numbers are finite, not %v", f)
	}
	if f == math.Trunc(f) && f >= -(1<<63) && f < 1<<63 {
		return int64(f), nil
	}
	return json.Number(strconv.FormatFloat(f, 'g', -1, 64)), nil
}

func normalizeValue(v any, floats bool) (any, error) {
	switch x := v.(type) {
	case nil, bool, string, int64:
		return x, nil
	case int:
		return int64(x), nil
	case int8:
		return int64(x), nil
	case int16:
		return int64(x), nil
	case int32:
		return int64(x), nil
	case uint8:
		return int64(x), nil
	case uint16:
		return int64(x), nil
	case uint32:
		return int64(x), nil
	case uint:
		if uint64(x) > math.MaxInt64 {
			return nil, fmt.Errorf("grouproll: integer %d out of range", x)
		}
		return int64(x), nil
	case uint64:
		if x > math.MaxInt64 {
			return nil, fmt.Errorf("grouproll: integer %d out of range", x)
		}
		return int64(x), nil
	case float32:
		if !floats {
			return nil, fmt.Errorf("grouproll: values are integers, not %v", x)
		}
		return canonicalFloat(float64(x))
	case float64:
		if !floats {
			return nil, fmt.Errorf("grouproll: values are integers, not %v", x)
		}
		return canonicalFloat(x)
	case json.Number:
		if i, ok := integer(string(x)); ok {
			return i, nil
		}
		if !strings.ContainsAny(string(x), ".eE") {
			// An integer literal outside int64: refused, never rounded
			// through float64 (two such integers could share a hash).
			return nil, fmt.Errorf("grouproll: integer %s out of range", x)
		}
		if !floats {
			return nil, fmt.Errorf("grouproll: values are integers, not %s", x)
		}
		f, err := strconv.ParseFloat(string(x), 64)
		if err != nil {
			// Out of float64's range (1e400): not finite.
			return nil, fmt.Errorf("grouproll: journal numbers are finite, not %s", x)
		}
		return canonicalFloat(f)
	case Row:
		return normalizeValue(map[string]any(x), floats)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			n, err := normalizeValue(e, floats)
			if err != nil {
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			n, err := normalizeValue(e, floats)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case []string:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = e
		}
		return out, nil
	}
	// Anything else (structs, typed maps and slices) goes through its JSON
	// form, which the strict decoder then reads back.
	if rv := reflect.ValueOf(v); (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Map || rv.Kind() == reflect.Slice) && rv.IsNil() {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	d, err := decodeStrict(raw)
	if err != nil {
		return nil, err
	}
	return normalizeValue(d, floats)
}

// integer parses s as a JSON integer literal within int64.
func integer(s string) (int64, bool) {
	if strings.ContainsAny(s, ".eE") {
		return 0, false
	}
	i, err := strconv.ParseInt(s, 10, 64)
	return i, err == nil
}

// decodeStrict is the script's decode (:508-513): one JSON value, refusing
// duplicate object keys, NaN and Infinity, invalid UTF-8 and trailing data.
// Integers within int64 come back as int64; any other number stays a
// json.Number, which encodeRow writes in its canonical form (an integral
// one as an integer, a finite one in Go's shortest form) or refuses (an
// integer literal outside int64, or a number beyond float64's range).
func decodeStrict(raw []byte) (any, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("grouproll: invalid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("grouproll: trailing data after JSON value")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := map[string]any{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := kt.(string)
				if !ok {
					return nil, errors.New("grouproll: object key is not a string")
				}
				if _, dup := obj[key]; dup {
					return nil, fmt.Errorf("grouproll: duplicate key %q", key)
				}
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				obj[key] = v
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
		return nil, fmt.Errorf("grouproll: unexpected %v", t)
	case json.Number:
		if i, ok := integer(string(t)); ok {
			return i, nil
		}
		return t, nil
	default:
		return t, nil
	}
}

// rowHash is the hex SHA-256 of the canonical encoding of row without its
// hash field.
func rowHash(row map[string]any) (string, error) {
	raw, err := encodeRow(row)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// openJournal opens the journal at path as the script's Journal does: a
// private file owned by owner, created exclusively when create is set, read
// in full (at most journalCap bytes) and checked row by row.
func openJournal(path string, owner int, create, readonly bool) (*Journal, error) {
	if readonly && create {
		return nil, refuse("record")
	}
	flags := os.O_RDWR | os.O_APPEND
	if readonly {
		flags = os.O_RDONLY
	}
	if create {
		flags |= os.O_CREATE | os.O_EXCL
	}
	f, err := privateFile(path, flags, owner)
	if err != nil {
		return nil, err
	}
	j := &Journal{path: path, file: f, readonly: readonly}
	if err := j.read(create); err != nil {
		f.Close()
		return nil, err
	}
	return j, nil
}

func (j *Journal) read(create bool) error {
	raw, err := io.ReadAll(io.LimitReader(j.file, journalCap+1))
	if err != nil {
		return refuse("record")
	}
	if len(raw) > journalCap || (len(raw) > 0 && raw[len(raw)-1] != '\n') {
		return refuse("record")
	}
	previous := zeroHash
	if len(raw) > 0 {
		for _, line := range bytes.Split(raw[:len(raw)-1], []byte("\n")) {
			v, err := decodeStrict(line)
			if err != nil {
				return refuse("record")
			}
			row, ok := v.(map[string]any)
			if !ok {
				return refuse("record")
			}
			digest, ok := row["hash"].(string)
			if !ok {
				return refuse("record")
			}
			delete(row, "hash")
			seq, ok := row["seq"].(int64)
			if !ok || seq != int64(len(j.rows)) || row["previous"] != previous {
				return refuse("record")
			}
			if h, err := rowHash(row); err != nil || h != digest {
				return refuse("record")
			}
			row["hash"] = digest
			// The saved bytes must be the row's canonical encoding, so the
			// values kept are exactly the values hashed: a number written
			// 1.0, 1e0 or 0.10 (which normalizes to the same hash as 1 or
			// 0.1) refuses.
			if canon, err := encodeRow(row); err != nil || !bytes.Equal(canon, line) {
				return refuse("record")
			}
			j.rows = append(j.rows, Row(row))
			previous = digest
		}
	}
	if !create {
		if len(j.rows) == 0 || j.rows[0]["kind"] != "begin" || j.rows[0]["format"] != int64(FormatVersion) {
			return refuse("record")
		}
	}
	return nil
}

// Path is the journal's file.
func (j *Journal) Path() string { return j.path }

// Rows are the journal's rows in order. The caller must not change them.
func (j *Journal) Rows() []Row { return j.rows }

// Close closes the journal's file.
func (j *Journal) Close() error {
	if j.file == nil {
		return nil
	}
	err := j.file.Close()
	j.file = nil
	return err
}

// Add appends one row: seq, previous and kind, then fields, then the hash,
// written and fsynced before it returns (script Journal.add). The first row
// must be "begin" and gets "format": 2.
func (j *Journal) Add(kind string, fields map[string]any) (Row, error) {
	if j.failed != nil {
		return nil, j.failed
	}
	if j.readonly || j.file == nil {
		return nil, refuse("record")
	}
	row := make(map[string]any, len(fields)+5)
	for k, v := range fields {
		switch k {
		case "seq", "previous", "kind", "hash", "format":
			return nil, refuse("record")
		}
		row[k] = v
	}
	if len(j.rows) == 0 {
		if kind != "begin" {
			return nil, refuse("record")
		}
		row["format"] = FormatVersion
	}
	row["seq"] = len(j.rows)
	row["previous"] = zeroHash
	if len(j.rows) > 0 {
		row["previous"] = j.rows[len(j.rows)-1]["hash"]
	}
	row["kind"] = kind
	n, err := normalize(row)
	if err != nil {
		return nil, refuse("record")
	}
	normal := n.(map[string]any)
	digest, err := rowHash(normal)
	if err != nil {
		return nil, refuse("record")
	}
	normal["hash"] = digest
	line, err := encodeNormal(normal)
	if err != nil {
		return nil, refuse("record")
	}
	if _, err := j.file.Write(append(line, '\n')); err != nil {
		j.failed = refuse("record")
		return nil, j.failed
	}
	sync := (*os.File).Sync
	if j.fsync != nil {
		sync = j.fsync
	}
	if err := sync(j.file); err != nil {
		j.failed = refuse("record")
		return nil, j.failed
	}
	j.rows = append(j.rows, Row(normal))
	return Row(normal), nil
}

// Last is the latest row of kind whose fields equal every value in match
// (script Journal.last). A field absent from the row matches nil.
func (j *Journal) Last(kind string, match map[string]any) (Row, bool) {
	for i := len(j.rows) - 1; i >= 0; i-- {
		r := j.rows[i]
		if r["kind"] != kind {
			continue
		}
		ok := true
		for k, want := range match {
			if !sameValue(r[k], want) {
				ok = false
				break
			}
		}
		if ok {
			return r, true
		}
	}
	return nil, false
}

// sameValue compares a decoded value with any value by canonical encoding,
// so 3 matches int64(3).
func sameValue(have, want any) bool {
	a, err := normalize(have)
	if err != nil {
		return false
	}
	b, err := normalize(want)
	if err != nil {
		return false
	}
	ea, err := encodeNormal(a)
	if err != nil {
		return false
	}
	eb, err := encodeNormal(b)
	return err == nil && bytes.Equal(ea, eb)
}
