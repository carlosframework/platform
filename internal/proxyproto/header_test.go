package proxyproto

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"testing"
	"testing/iotest"
)

// build returns a PPv2 header: the signature, version 2 with cmd, family
// fam, the address block for src and dst (empty when both are ""), then tlv.
// The declared length covers the address block and tlv.
func build(cmd, fam byte, src, dst string, tlv []byte) []byte {
	var addrs []byte
	if src != "" || dst != "" {
		s := netip.MustParseAddrPort(src)
		d := netip.MustParseAddrPort(dst)
		addrs = append(addrs, s.Addr().AsSlice()...)
		addrs = append(addrs, d.Addr().AsSlice()...)
		addrs = binary.BigEndian.AppendUint16(addrs, s.Port())
		addrs = binary.BigEndian.AppendUint16(addrs, d.Port())
	}
	body := append(addrs, tlv...)
	h := []byte(Signature)
	h = append(h, 0x20|cmd, fam)
	h = binary.BigEndian.AppendUint16(h, uint16(len(body)))
	return append(h, body...)
}

// withLength rewrites the declared length of a built header and pads or
// trims the body to match, so only the length check can refuse it.
func withLength(h []byte, n int) []byte {
	out := append([]byte(nil), h[:16]...)
	binary.BigEndian.PutUint16(out[14:16], uint16(n))
	body := append([]byte(nil), h[16:]...)
	for len(body) < n {
		body = append(body, 0)
	}
	return append(out, body[:n]...)
}

func TestReadHeaderProxyV4(t *testing.T) {
	h, err := ReadHeader(bytes.NewReader(build(0x1, 0x11, "203.0.113.7:51000", "54.77.110.223:443", nil)))
	if err != nil {
		t.Fatalf("ReadHeader: %v", err)
	}
	if h.Command != CommandProxy {
		t.Errorf("Command = %d, want CommandProxy", h.Command)
	}
	if want := netip.MustParseAddrPort("203.0.113.7:51000"); h.Source != want {
		t.Errorf("Source = %v, want %v", h.Source, want)
	}
	if want := netip.MustParseAddrPort("54.77.110.223:443"); h.Destination != want {
		t.Errorf("Destination = %v, want %v", h.Destination, want)
	}
	if !h.HasAddresses {
		t.Error("HasAddresses = false, want true")
	}
}

func TestReadHeaderProxyV6(t *testing.T) {
	h, err := ReadHeader(bytes.NewReader(build(0x1, 0x21, "[2001:db8::1]:51000", "[2001:db8::2]:443", nil)))
	if err != nil {
		t.Fatalf("ReadHeader: %v", err)
	}
	if h.Command != CommandProxy {
		t.Errorf("Command = %d, want CommandProxy", h.Command)
	}
	if want := netip.MustParseAddrPort("[2001:db8::1]:51000"); h.Source != want {
		t.Errorf("Source = %v, want %v", h.Source, want)
	}
	if want := netip.MustParseAddrPort("[2001:db8::2]:443"); h.Destination != want {
		t.Errorf("Destination = %v, want %v", h.Destination, want)
	}
	if !h.HasAddresses {
		t.Error("HasAddresses = false, want true")
	}
}

func TestReadHeaderLocal(t *testing.T) {
	raw := build(0x0, 0x00, "", "", nil)
	if got := binary.BigEndian.Uint16(raw[14:16]); got != 0 {
		t.Fatalf("declared length = %d, want 0", got)
	}
	h, err := ReadHeader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("ReadHeader: %v", err)
	}
	if h.Command != CommandLocal {
		t.Errorf("Command = %d, want CommandLocal", h.Command)
	}
	if h.HasAddresses {
		t.Error("HasAddresses = true, want false")
	}
}

func TestReadHeaderUnspecProxy(t *testing.T) {
	h, err := ReadHeader(bytes.NewReader(build(0x1, 0x00, "", "", nil)))
	if err != nil {
		t.Fatalf("ReadHeader: %v", err)
	}
	if h.Command != CommandProxy {
		t.Errorf("Command = %d, want CommandProxy", h.Command)
	}
	if h.HasAddresses {
		t.Error("HasAddresses = true, want false")
	}
}

func TestReadHeaderSkipsTLVs(t *testing.T) {
	// PP2_TYPE_AWS (0xEA), length 7, then 7 value bytes: 10 bytes in all.
	tlv := []byte{0xEA, 0x00, 0x07, 0x01, 'v', 'p', 'c', 'e', '-', '1'}
	if len(tlv) != 10 {
		t.Fatalf("tlv is %d bytes, want 10", len(tlv))
	}
	raw := build(0x1, 0x11, "203.0.113.7:51000", "54.77.110.223:443", tlv)
	payload := []byte("GET / HTTP/1.1\r\n")

	for _, tc := range []struct {
		name string
		wrap func(io.Reader) io.Reader
	}{
		{"whole", func(r io.Reader) io.Reader { return r }},
		{"byte at a time", iotest.OneByteReader},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.wrap(bytes.NewReader(append(append([]byte(nil), raw...), payload...)))
			h, err := ReadHeader(r)
			if err != nil {
				t.Fatalf("ReadHeader: %v", err)
			}
			if want := netip.MustParseAddrPort("203.0.113.7:51000"); h.Source != want || !h.HasAddresses {
				t.Errorf("Source = %v (HasAddresses %v), want %v", h.Source, h.HasAddresses, want)
			}
			next := make([]byte, 1)
			if _, err := io.ReadFull(r, next); err != nil {
				t.Fatalf("reading the byte after the header: %v", err)
			}
			if next[0] != payload[0] {
				t.Errorf("next byte = %q, want %q (payload start)", next[0], payload[0])
			}
		})
	}
}

// A second header after the first is left in the reader as payload.
func TestReadHeaderConsumesExactlyOne(t *testing.T) {
	first := build(0x1, 0x11, "203.0.113.7:51000", "54.77.110.223:443", nil)
	second := build(0x1, 0x11, "198.51.100.9:1234", "54.77.110.223:443", nil)
	r := bytes.NewReader(append(append([]byte(nil), first...), second...))
	if _, err := ReadHeader(r); err != nil {
		t.Fatalf("ReadHeader: %v", err)
	}
	rest, _ := io.ReadAll(r)
	if !bytes.Equal(rest, second) {
		t.Errorf("left %d bytes, want the second header (%d bytes) untouched", len(rest), len(second))
	}
}

func TestReadHeaderRefuses(t *testing.T) {
	v4 := build(0x1, 0x11, "203.0.113.7:51000", "54.77.110.223:443", nil)
	v6 := build(0x1, 0x21, "[2001:db8::1]:51000", "[2001:db8::2]:443", nil)

	setByte := func(h []byte, i int, b byte) []byte {
		out := append([]byte(nil), h...)
		out[i] = b
		return out
	}

	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"bad signature", setByte(v4, 11, 'X')},
		{"version nibble 1", setByte(v4, 12, 0x11)},
		{"command 2", setByte(v4, 12, 0x22)},
		{"family 0x12 INET/DGRAM", setByte(v4, 13, 0x12)},
		{"family 0x31 UNIX", setByte(v4, 13, 0x31)},
		{"family 0x01 UNSPEC/STREAM", setByte(v4, 13, 0x01)},
		{"INET length 11", withLength(v4, 11)},
		{"INET6 length 35", withLength(v6, 35)},
		{"total length 513", withLength(v4, 497)},
		{"truncated in the signature", v4[:6]},
		{"truncated after the fixed part", v4[:16]},
		{"truncated inside the addresses", v4[:16+5]},
		{"empty", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReadHeader(bytes.NewReader(tc.raw))
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("err = %v, want ErrMalformed", err)
			}
		})
	}
}

// The largest header allowed, 512 bytes in total, parses.
func TestReadHeaderAcceptsLimit(t *testing.T) {
	raw := withLength(build(0x1, 0x11, "203.0.113.7:51000", "54.77.110.223:443", nil), 512-16)
	if len(raw) != 512 {
		t.Fatalf("header is %d bytes, want 512", len(raw))
	}
	if _, err := ReadHeader(bytes.NewReader(raw)); err != nil {
		t.Fatalf("ReadHeader: %v", err)
	}
}

// Over the limit, the body is not read: the bytes after the fixed part stay
// in the reader.
func TestReadHeaderOverLimitReadsNoBody(t *testing.T) {
	raw := withLength(build(0x1, 0x11, "203.0.113.7:51000", "54.77.110.223:443", nil), 497)
	br := bytes.NewReader(raw)
	if _, err := ReadHeader(br); !errors.Is(err, ErrMalformed) {
		t.Fatalf("err = %v, want ErrMalformed", err)
	}
	rest, _ := io.ReadAll(br)
	if len(rest) != 497 {
		t.Errorf("%d bytes left after refusal, want 497", len(rest))
	}
}

// A read error other than EOF (a deadline, say) stays visible through the
// wrap, so the caller can tell a timeout from bad bytes.
func TestReadHeaderKeepsReadError(t *testing.T) {
	boom := errors.New("boom")
	raw := build(0x1, 0x11, "203.0.113.7:51000", "54.77.110.223:443", nil)
	r := io.MultiReader(bytes.NewReader(raw[:20]), iotest.ErrReader(boom))
	_, err := ReadHeader(r)
	if !errors.Is(err, ErrMalformed) || !errors.Is(err, boom) {
		t.Fatalf("err = %v, want both ErrMalformed and the read error", err)
	}
}

func TestUsableSource(t *testing.T) {
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"203.0.113.7", true},
		{"2001:db8::1", true},
		{"10.1.2.3", true},
		{"127.0.0.1", false},
		{"0.0.0.0", false},
		{"169.254.1.1", false},
		{"224.0.0.1", false},
		{"::1", false},
		{"fe80::1", false},
		{"::", false},
		{"ff02::1", false},
		{"255.255.255.255", false},
		{"::ffff:127.0.0.1", false},
		{"::ffff:203.0.113.7", true},
	} {
		if got := UsableSource(netip.MustParseAddr(tc.addr)); got != tc.want {
			t.Errorf("UsableSource(%s) = %v, want %v", tc.addr, got, tc.want)
		}
	}
	if UsableSource(netip.Addr{}) {
		t.Error("UsableSource(zero Addr) = true, want false")
	}
}
