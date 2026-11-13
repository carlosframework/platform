// Package proxyproto reads PROXY protocol version 2 headers, the binary
// header an AWS Network Load Balancer puts in front of a TCP stream to
// carry the client's address. Only v2 is parsed; v1 (text) is not.
//
// Limits (spec §4.4): version 2; command LOCAL or PROXY; family and
// protocol UNSPEC, INET/STREAM or INET6/STREAM; the declared length at
// least the address block for the family; at most 512 bytes in total,
// TLVs included. TLVs are skipped unread. Exactly one header is consumed.
package proxyproto

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
)

// Signature is the 12 bytes every PPv2 header starts with.
const Signature = "\r\n\r\n\x00\r\nQUIT\n"

// Command is the low nibble of the version/command byte.
type Command uint8

const (
	// CommandLocal: the connection was made by the proxy itself (an NLB
	// health check). Any address block is ignored.
	CommandLocal Command = 0
	// CommandProxy: the connection is relayed for a client.
	CommandProxy Command = 1
)

// Header is one parsed PPv2 header.
type Header struct {
	Command     Command
	Source      netip.AddrPort
	Destination netip.AddrPort
	// HasAddresses is true only for PROXY with family INET or INET6; it is
	// false for LOCAL and for UNSPEC, and Source and Destination are then
	// the zero value.
	HasAddresses bool
}

// ErrMalformed is wrapped by every error ReadHeader returns.
var ErrMalformed = errors.New("proxyproto: malformed header")

const (
	fixedLen = 16  // signature, version/command, family, length
	maxTotal = 512 // fixedLen + declared length, TLVs included

	version = 0x2

	familyUnspec = 0x00
	familyInet   = 0x11 // AF_INET, STREAM
	familyInet6  = 0x21 // AF_INET6, STREAM

	inetAddrLen  = 12 // 4 + 4 + 2 + 2
	inet6AddrLen = 36 // 16 + 16 + 2 + 2
)

// ReadHeader reads exactly one PPv2 header from r: the 12-byte signature
// (which the caller has seen but which is read and checked again), the
// 4-byte fixed part, then the declared length. It never reads past the
// declared length, and reads nothing past the fixed part when the fixed part
// is refused. Every error wraps ErrMalformed; a read error is wrapped too, so
// errors.Is also finds it (a deadline, for example).
func ReadHeader(r io.Reader) (Header, error) {
	var fixed [fixedLen]byte
	if _, err := io.ReadFull(r, fixed[:]); err != nil {
		return Header{}, fmt.Errorf("%w: reading fixed part: %w", ErrMalformed, err)
	}
	if !bytes.Equal(fixed[:12], []byte(Signature)) {
		return Header{}, fmt.Errorf("%w: bad signature", ErrMalformed)
	}
	if v := fixed[12] >> 4; v != version {
		return Header{}, fmt.Errorf("%w: version %d", ErrMalformed, v)
	}
	cmd := Command(fixed[12] & 0x0f)
	if cmd != CommandLocal && cmd != CommandProxy {
		return Header{}, fmt.Errorf("%w: command %d", ErrMalformed, cmd)
	}
	fam := fixed[13]
	var addrLen int
	switch fam {
	case familyUnspec:
		addrLen = 0
	case familyInet:
		addrLen = inetAddrLen
	case familyInet6:
		addrLen = inet6AddrLen
	default:
		return Header{}, fmt.Errorf("%w: family 0x%02x", ErrMalformed, fam)
	}
	length := int(binary.BigEndian.Uint16(fixed[14:16]))
	if fixedLen+length > maxTotal {
		return Header{}, fmt.Errorf("%w: total length %d over %d", ErrMalformed, fixedLen+length, maxTotal)
	}
	if length < addrLen {
		return Header{}, fmt.Errorf("%w: length %d under the %d-byte address block for family 0x%02x", ErrMalformed, length, addrLen, fam)
	}

	var buf [maxTotal - fixedLen]byte
	body := buf[:length]
	if _, err := io.ReadFull(r, body); err != nil {
		return Header{}, fmt.Errorf("%w: reading %d-byte body: %w", ErrMalformed, length, err)
	}

	h := Header{Command: cmd}
	if cmd != CommandProxy || fam == familyUnspec {
		return h, nil
	}
	ipLen := (addrLen - 4) / 2
	src, _ := netip.AddrFromSlice(body[:ipLen])
	dst, _ := netip.AddrFromSlice(body[ipLen : 2*ipLen])
	ports := body[2*ipLen:]
	h.Source = netip.AddrPortFrom(src, binary.BigEndian.Uint16(ports[0:2]))
	h.Destination = netip.AddrPortFrom(dst, binary.BigEndian.Uint16(ports[2:4]))
	h.HasAddresses = true
	return h, nil
}

// UsableSource reports whether a is a client address a real load balancer
// could send: unicast, and not loopback, unspecified, link-local or
// multicast (nor the IPv4 broadcast address). An IPv4-mapped IPv6 address is
// judged as the IPv4 address it carries.
func UsableSource(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsValid() && a.IsGlobalUnicast()
}
