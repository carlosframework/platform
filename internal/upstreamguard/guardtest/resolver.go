// Package guardtest is a test helper for upstreamguard's callers: a
// net.Resolver backed by a one-name fake DNS server on loopback, so a test
// can make a hostname resolve to 169.254.169.254 without touching real DNS
// or connecting there. Only tests import it.
package guardtest

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// Resolver answers A queries for name with ip (an IPv4 literal), AAAA
// queries for name with nothing, and anything else with NXDOMAIN. Pass it
// as a net.Dialer's Resolver.
func Resolver(t testing.TB, name, ip string) *net.Resolver {
	t.Helper()
	addr := netip.MustParseAddr(ip).As4()
	fq := strings.ToLower(strings.TrimSuffix(name, ".")) + "."
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var p dnsmessage.Parser
			h, err := p.Start(buf[:n])
			if err != nil {
				continue
			}
			q, err := p.Question()
			if err != nil {
				continue
			}
			hdr := dnsmessage.Header{ID: h.ID, Response: true, Authoritative: true}
			known := strings.ToLower(q.Name.String()) == fq
			if !known {
				hdr.RCode = dnsmessage.RCodeNameError
			}
			b := dnsmessage.NewBuilder(nil, hdr)
			_ = b.StartQuestions()
			_ = b.Question(q)
			if known && q.Type == dnsmessage.TypeA {
				_ = b.StartAnswers()
				_ = b.AResource(dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 60},
					dnsmessage.AResource{A: addr})
			}
			msg, err := b.Finish()
			if err != nil {
				continue
			}
			_, _ = pc.WriteTo(msg, from)
		}
	}()
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
}
