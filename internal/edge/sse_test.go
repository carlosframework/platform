package edge

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestSSEReader(t *testing.T) {
	type want struct {
		raw     string
		comment bool
		hasID   bool
		id      string
	}
	cases := []struct {
		name   string
		in     string
		blocks []want
		err    error
	}{
		{"id and data", "id: 7\ndata: x\n\n", []want{{"id: 7\ndata: x\n\n", false, true, "7"}}, io.EOF},
		{"bare id resets", "id\n\n", []want{{"id\n\n", false, true, ""}}, io.EOF},
		{"id with NUL ignored", "id: a\x00b\ndata: x\n\n", []want{{"id: a\x00b\ndata: x\n\n", false, false, ""}}, io.EOF},
		{"comment only", ": ping\n\n", []want{{": ping\n\n", true, false, ""}}, io.EOF},
		{"BOM and CRLF", "\xEF\xBB\xBFdata: x\r\n\r\n", []want{{"data: x\n\n", false, false, ""}}, io.EOF},
		{"partial at EOF", "data: x\n", nil, io.ErrUnexpectedEOF},
		{"partial line at EOF", "data: x", nil, io.ErrUnexpectedEOF},
		{"too large line", "data: " + strings.Repeat("a", 70<<10) + "\n\n", nil, errSSEEventTooLarge},
		{"retry is not a comment", "retry: 5\n\n", []want{{"retry: 5\n\n", false, false, ""}}, io.EOF},
		{"last id wins", "id: 1\nid: 2\n\n", []want{{"id: 1\nid: 2\n\n", false, true, "2"}}, io.EOF},
		{"NUL id after good id keeps good", "id: 1\nid: a\x00\n\n", []want{{"id: 1\nid: a\x00\n\n", false, true, "1"}}, io.EOF},
		{"id no space", "id:9\n\n", []want{{"id:9\n\n", false, true, "9"}}, io.EOF},
		{"comment then data", ": c\ndata: x\n\n", []want{{": c\ndata: x\n\n", false, false, ""}}, io.EOF},
		{"two blocks", "id: 1\ndata: a\n\n: ping\n\nid: 2\ndata: b\n\n", []want{
			{"id: 1\ndata: a\n\n", false, true, "1"},
			{": ping\n\n", true, false, ""},
			{"id: 2\ndata: b\n\n", false, true, "2"},
		}, io.EOF},
		{"empty blocks skipped", "\n\n\r\ndata: x\n\n\n", []want{{"data: x\n\n", false, false, ""}}, io.EOF},
		{"lone CR terminators", "data: x\r\rdata: y\r\r", []want{{"data: x\n\n", false, false, ""}, {"data: y\n\n", false, false, ""}}, io.EOF},
		{"CR then LF across blank", "data: x\r\n\r\ndata: y\n\n", []want{{"data: x\n\n", false, false, ""}, {"data: y\n\n", false, false, ""}}, io.EOF},
		{"just under cap", "data: " + strings.Repeat("a", sseMaxEvent-6-2) + "\n\n", []want{{"data: " + strings.Repeat("a", sseMaxEvent-6-2) + "\n\n", false, false, ""}}, io.EOF},
		{"many lines over cap", strings.Repeat("data: "+strings.Repeat("a", 1000)+"\n", 70) + "\n", nil, errSSEEventTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newSSEReader(strings.NewReader(tc.in))
			for i, w := range tc.blocks {
				b, err := r.Next()
				if err != nil {
					t.Fatalf("block %d: %v", i, err)
				}
				if string(b.Raw) != w.raw || b.CommentOnly != w.comment || b.HasID != w.hasID || (w.hasID && b.ID != w.id) {
					t.Fatalf("block %d = %q comment=%v hasID=%v id=%q; want %+v", i, b.Raw, b.CommentOnly, b.HasID, b.ID, w)
				}
			}
			b, err := r.Next()
			if !errors.Is(err, tc.err) {
				t.Fatalf("final err = %v, want %v", err, tc.err)
			}
			if len(b.Raw) != 0 {
				t.Fatalf("block returned with error: %q", b.Raw)
			}
		})
	}
}
