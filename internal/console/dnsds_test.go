package console

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// dsResponder is a local DNS server on 127.0.0.1 answering UDP and TCP on
// the same ephemeral port. answer builds the reply to a parsed query; nil
// sends nothing (a timeout).
type dsResponder struct {
	addr string
	udp  net.PacketConn
	tcp  net.Listener
}

func newDSResponder(t *testing.T, udpAnswer, tcpAnswer func(q dnsmessage.Message) []byte) *dsResponder {
	t.Helper()
	var r dsResponder
	for try := 0; ; try++ {
		udp, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := udp.LocalAddr().(*net.UDPAddr).Port
		tcp, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			udp.Close()
			if try < 20 {
				continue
			}
			t.Fatal(err)
		}
		r = dsResponder{addr: udp.LocalAddr().String(), udp: udp, tcp: tcp}
		break
	}
	t.Cleanup(func() { r.udp.Close(); r.tcp.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := r.udp.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(buf[:n]) != nil {
				continue
			}
			if reply := udpAnswer(q); reply != nil {
				_, _ = r.udp.WriteTo(reply, from)
			}
		}
	}()
	go func() {
		for {
			c, err := r.tcp.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var l [2]byte
				if _, err := io.ReadFull(c, l[:]); err != nil {
					return
				}
				b := make([]byte, binary.BigEndian.Uint16(l[:]))
				if _, err := io.ReadFull(c, b); err != nil {
					return
				}
				var q dnsmessage.Message
				if q.Unpack(b) != nil || tcpAnswer == nil {
					return
				}
				reply := tcpAnswer(q)
				binary.BigEndian.PutUint16(l[:], uint16(len(reply)))
				_, _ = c.Write(append(l[:], reply...))
			}()
		}
	}()
	return &r
}

// dsReply answers q with rcode and, when withDS, one DS record for the
// question's name. edit may change the message before packing.
func dsReply(q dnsmessage.Message, rcode dnsmessage.RCode, withDS bool, edit func(*dnsmessage.Message)) []byte {
	m := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true, RecursionDesired: true, RecursionAvailable: true, RCode: rcode},
		Questions: q.Questions}
	if withDS {
		m.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: q.Questions[0].Name, Type: dnsTypeDS, Class: dnsmessage.ClassINET, TTL: 300},
			Body:   &dnsmessage.UnknownResource{Type: dnsTypeDS, Data: []byte{0x30, 0x39, 13, 2, 0xde, 0xad, 0xbe, 0xef}},
		}}
	}
	if edit != nil {
		edit(&m)
	}
	b, err := m.Pack()
	if err != nil {
		panic(err)
	}
	return b
}

func TestLookupDSAnswersAndFailures(t *testing.T) {
	cases := []struct {
		name    string
		udp     func(q dnsmessage.Message) []byte
		tcp     func(q dnsmessage.Message) []byte
		want    bool
		wantErr bool
	}{
		{name: "DS present", udp: func(q dnsmessage.Message) []byte { return dsReply(q, dnsmessage.RCodeSuccess, true, nil) }, want: true},
		{name: "NODATA", udp: func(q dnsmessage.Message) []byte { return dsReply(q, dnsmessage.RCodeSuccess, false, nil) }},
		{name: "NXDOMAIN", udp: func(q dnsmessage.Message) []byte { return dsReply(q, dnsmessage.RCodeNameError, false, nil) }},
		{name: "SERVFAIL", udp: func(q dnsmessage.Message) []byte { return dsReply(q, dnsmessage.RCodeServerFailure, false, nil) }, wantErr: true},
		{name: "mismatched ID", udp: func(q dnsmessage.Message) []byte {
			return dsReply(q, dnsmessage.RCodeSuccess, true, func(m *dnsmessage.Message) { m.ID++ })
		}, wantErr: true},
		{name: "mismatched question", udp: func(q dnsmessage.Message) []byte {
			return dsReply(q, dnsmessage.RCodeSuccess, true, func(m *dnsmessage.Message) {
				m.Questions = []dnsmessage.Question{{Name: dnsmessage.MustNewName("other.com."), Type: dnsTypeDS, Class: dnsmessage.ClassINET}}
			})
		}, wantErr: true},
		{name: "not a response", udp: func(q dnsmessage.Message) []byte {
			return dsReply(q, dnsmessage.RCodeSuccess, true, func(m *dnsmessage.Message) { m.Response = false })
		}, wantErr: true},
		{name: "malformed", udp: func(q dnsmessage.Message) []byte {
			b := dsReply(q, dnsmessage.RCodeSuccess, true, nil)
			return b[:len(b)-6]
		}, wantErr: true},
		{name: "timeout", udp: func(q dnsmessage.Message) []byte { return nil }, wantErr: true},
		{name: "truncated UDP, then TCP", udp: func(q dnsmessage.Message) []byte {
			return dsReply(q, dnsmessage.RCodeSuccess, false, func(m *dnsmessage.Message) { m.Truncated = true })
		}, tcp: func(q dnsmessage.Message) []byte { return dsReply(q, dnsmessage.RCodeSuccess, true, nil) }, want: true},
		{name: "truncated UDP, TCP answers NODATA", udp: func(q dnsmessage.Message) []byte {
			return dsReply(q, dnsmessage.RCodeSuccess, true, func(m *dnsmessage.Message) { m.Truncated = true })
		}, tcp: func(q dnsmessage.Message) []byte { return dsReply(q, dnsmessage.RCodeSuccess, false, nil) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newDSResponder(t, c.udp, c.tcp)
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			got, err := lookupDS(ctx, r.addr, "Shop.com")
			if (err != nil) != c.wantErr || got != c.want {
				t.Fatalf("lookupDS = %v, %v; want %v, error %v", got, err, c.want, c.wantErr)
			}
		})
	}

	// The server's default reads Config.DNSServer; LookupDS replaces it.
	r := newDSResponder(t, func(q dnsmessage.Message) []byte { return dsReply(q, dnsmessage.RCodeSuccess, true, nil) }, nil)
	s := &Server{cfg: Config{DNSServer: r.addr}}
	if got, err := s.lookupDomainDS(context.Background(), "shop.com"); err != nil || !got {
		t.Fatalf("server DS lookup = %v, %v", got, err)
	}
	if _, err := lookupDS(context.Background(), "", "shop.com"); err == nil {
		t.Fatal("no server: no error")
	}
}

func TestResolvConfServer(t *testing.T) {
	for in, want := range map[string]string{
		"# comment\nsearch example.test\nnameserver 192.0.2.53\nnameserver 192.0.2.54\n": "192.0.2.53:53",
		"nameserver 2001:db8::53\n": "[2001:db8::53]:53",
		"search example.test\n":     "",
	} {
		if got := resolvConfServer(in); got != want {
			t.Errorf("resolvConfServer(%q) = %q, want %q", in, got, want)
		}
	}
}
