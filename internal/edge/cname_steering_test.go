package edge

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// The cert warm only orders for a host whose DNS lands wholly on this
// deployment. A custom domain CNAMEd at the steering hostname passes when that
// host resolves into the edge set (configured public ingress is part of it
// through PLATFORM_EDGE_IPS), and fails when it does not.
func TestCertWarmGateFollowsACNAMEToTheSteeringHost(t *testing.T) {
	const ingress = "192.0.2.90"
	resolve := cnameDNS(t, []string{"shop.example.com", "edge.oncarlos.test"}, []string{ingress})
	if !dnsGate(resolve, func() []string { return []string{"192.0.2.1", ingress} })("shop.example.com") {
		t.Error("CNAME to the steering host on configured ingress was refused a certificate")
	}
	if dnsGate(resolve, func() []string { return []string{"192.0.2.1"} })("shop.example.com") {
		t.Error("CNAME to an address outside the edge set was offered a certificate")
	}
}

// cnameDNS is a one-zone authoritative fake for the CNAME tests: it answers
// every A query for a name in chain with the whole CNAME chain to the end
// name plus that name's A records, the way a recursive resolver hands a
// stub the answer. AAAA gets the chain alone. Anything else is NXDOMAIN.
// It is reached through a real net.Resolver (PreferGo, dialing it), so
// the lookup under test is the production LookupHost, CNAME-following and
// all, with only the network swapped.
func cnameDNS(t *testing.T, chain []string, ips []string) func(string) ([]string, error) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	fq := func(n string) string { return strings.TrimSuffix(strings.ToLower(n), ".") + "." }
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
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
			b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: h.ID, Response: true, Authoritative: true, RecursionAvailable: true})
			b.EnableCompression()
			_ = b.StartQuestions()
			_ = b.Question(q)
			_ = b.StartAnswers()
			start := -1
			for i, name := range chain {
				if fq(name) == strings.ToLower(q.Name.String()) {
					start = i
				}
			}
			if start < 0 {
				b = dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: h.ID, Response: true, Authoritative: true, RCode: dnsmessage.RCodeNameError})
				_ = b.StartQuestions()
				_ = b.Question(q)
			} else {
				for i := start; i+1 < len(chain); i++ {
					_ = b.CNAMEResource(dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(fq(chain[i])), Class: dnsmessage.ClassINET, TTL: 60},
						dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName(fq(chain[i+1]))})
				}
				if q.Type == dnsmessage.TypeA {
					for _, ip := range ips {
						var a [4]byte
						copy(a[:], net.ParseIP(ip).To4())
						_ = b.AResource(dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(fq(chain[len(chain)-1])), Class: dnsmessage.ClassINET, TTL: 60},
							dnsmessage.AResource{A: a})
					}
				}
			}
			msg, err := b.Finish()
			if err != nil {
				continue
			}
			_, _ = pc.WriteTo(msg, addr)
		}
	}()
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
	return func(host string) ([]string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return r.LookupHost(ctx, host)
	}
}
