package imagewire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func frame(body string) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(body))), body...)
}

func TestFrameRoundTrips(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		q   Request
		src string
	}{
		{Request{V: 1, Op: OpTransform, Options: "w=80,h=80,fit=cover", Class: "webp", SrcLen: 5}, "bytes"},
		{Request{V: 1, Op: OpInfo}, ""},
	} {
		var b bytes.Buffer
		if err := WriteRequest(&b, c.q, strings.NewReader(c.src)); err != nil {
			t.Fatal(err)
		}
		got, err := ReadRequest(&b)
		if err != nil || got != c.q {
			t.Fatalf("read %+v, %v, want %+v", got, err, c.q)
		}
		if rest := b.String(); rest != c.src {
			t.Fatalf("after the frame: %q, want %q", rest, c.src)
		}
	}
	for _, c := range []struct {
		p   Reply
		out string
	}{
		{Reply{Status: StatusResized, Type: "image/webp", Len: 3, Engine: "e-1"}, "out"},
		{Reply{Status: StatusPassthrough}, ""},
		{Reply{Status: StatusTooLarge}, ""},
		{Reply{Status: StatusInvalid}, ""},
		{Reply{Status: StatusInfo, Engine: "stub-1", AVIF: true, Inputs: []string{"jpeg", "png"}}, ""},
	} {
		var b bytes.Buffer
		if err := WriteReply(&b, c.p, strings.NewReader(c.out)); err != nil {
			t.Fatal(err)
		}
		got, err := ReadReply(&b)
		if err != nil || !reflect.DeepEqual(got, c.p) {
			t.Fatalf("read %+v, %v, want %+v", got, err, c.p)
		}
		if rest := b.String(); rest != c.out {
			t.Fatalf("after the frame: %q, want %q", rest, c.out)
		}
	}
	// A field from a newer side is ignored.
	if _, err := ReadReply(bytes.NewReader(frame(`{"status":"passthrough","later":1}`))); err != nil {
		t.Errorf("an unknown field: %v", err)
	}
	// A source shorter than it was declared does not pass for a whole one.
	q := Request{V: 1, Op: OpTransform, Options: "w=80", Class: "webp", SrcLen: 5}
	if err := WriteRequest(io.Discard, q, strings.NewReader("byte")); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a short source: %v", err)
	}
}

func TestFrameRefusesOversizedHeader(t *testing.T) {
	t.Parallel()
	// Only the length is there: it is refused before any body is read.
	for _, n := range []uint32{0, MaxHeader + 1, 1 << 31} {
		r := bytes.NewReader(binary.BigEndian.AppendUint32(nil, n))
		if _, err := ReadReply(r); err == nil || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			t.Errorf("a header of %d bytes: %v, want it refused by its length", n, err)
		}
	}
	long := Request{V: 1, Op: OpTransform, Options: strings.Repeat("w", MaxHeader), Class: "webp", SrcLen: 1}
	var b bytes.Buffer
	if err := WriteRequest(&b, long, strings.NewReader("x")); err == nil || b.Len() != 0 {
		t.Errorf("an oversized request: %v, %d bytes written, want it refused unwritten", err, b.Len())
	}
}

func TestFrameRefusesMalformed(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{`, `{"status":"passthrough"}{}`, `{}`, `{"status":"later"}`,
		`{"status":"resized"}`, `{"status":"resized","len":3}`, `{"status":"resized","type":"image/webp","len":3}`, `{"status":"resized","type":"image/webp","len":-1}`,
		`{"status":"passthrough","len":1}`, `{"status":"info"}`, `{"status":"info","engine":"a b"}`,
	} {
		if p, err := ReadReply(bytes.NewReader(frame(body))); err == nil {
			t.Errorf("reply %s read as %+v", body, p)
		}
	}
	for _, body := range []string{
		`{"op":"info"}`, `{"v":2,"op":"info"}`, `{"v":1,"op":"later"}`, `{"v":1,"op":"info","src_len":1}`,
		`{"v":1,"op":"transform","options":"w=80","class":"webp"}`, `{"v":1,"op":"transform","options":"w=80","src_len":1}`,
		`{"v":1,"op":"transform","options":"w=80","class":"webp","src_len":33554433}`,
	} {
		if q, err := ReadRequest(bytes.NewReader(frame(body))); err == nil {
			t.Errorf("request %s read as %+v", body, q)
		}
	}
	whole := frame(`{"status":"passthrough"}`)
	for _, n := range []int{2, 4, len(whole) - 1} {
		if _, err := ReadReply(bytes.NewReader(whole[:n])); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("a frame cut at %d: %v", n, err)
		}
	}
}

func TestValidEngine(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{
		"stub-1": true, "libwebp_1.5+avif-2": true, strings.Repeat("a", 64): true,
		"": false, strings.Repeat("a", 65): false, "a|b": false, "a b": false, "é": false,
	} {
		if got := ValidEngine(v); got != want {
			t.Errorf("ValidEngine(%q) = %v", v, got)
		}
	}
}
