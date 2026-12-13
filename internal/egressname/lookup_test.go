package egressname

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const testName = "cache.example.internal"

var (
	srv1 = netip.MustParseAddrPort("10.0.0.2:53")
	srv2 = netip.MustParseAddrPort("10.0.0.3:53")
)

type call struct {
	server netip.AddrPort
	qtype  dnsmessage.Type
	tcp    bool
}

// fake is a scripted Exchange: handle sees the decoded query and returns the
// wire reply (or an error), and every call is recorded.
type fake struct {
	calls  []call
	handle func(server netip.AddrPort, q dnsmessage.Message, tcp bool) ([]byte, error)
}

func (f *fake) exchange(_ context.Context, server netip.AddrPort, query []byte, tcp bool) ([]byte, error) {
	var q dnsmessage.Message
	if err := q.Unpack(query); err != nil {
		return nil, err
	}
	f.calls = append(f.calls, call{server, q.Questions[0].Type, tcp})
	return f.handle(server, q, tcp)
}

func (f *fake) resolver(servers ...netip.AddrPort) *Resolver {
	return &Resolver{Servers: servers, Exchange: f.exchange}
}

func (f *fake) asked(server netip.AddrPort) int {
	n := 0
	for _, c := range f.calls {
		if c.server == server {
			n++
		}
	}
	return n
}

func reply(t *testing.T, q dnsmessage.Message, rcode dnsmessage.RCode, tc bool, rrs ...dnsmessage.Resource) []byte {
	t.Helper()
	m := dnsmessage.Message{
		Header: dnsmessage.Header{
			ID: q.ID, Response: true, RecursionDesired: true, RecursionAvailable: true,
			RCode: rcode, Truncated: tc,
		},
		Questions: q.Questions,
		Answers:   rrs,
	}
	b, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func hdr(name string, typ dnsmessage.Type, ttl uint32) dnsmessage.ResourceHeader {
	return dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(name + "."), Type: typ, Class: dnsmessage.ClassINET, TTL: ttl}
}

func aRR(name string, ttl uint32, ip string) dnsmessage.Resource {
	return dnsmessage.Resource{Header: hdr(name, dnsmessage.TypeA, ttl), Body: &dnsmessage.AResource{A: netip.MustParseAddr(ip).As4()}}
}

func aaaaRR(name string, ttl uint32, ip string) dnsmessage.Resource {
	return dnsmessage.Resource{Header: hdr(name, dnsmessage.TypeAAAA, ttl), Body: &dnsmessage.AAAAResource{AAAA: netip.MustParseAddr(ip).As16()}}
}

func cnameRR(name string, ttl uint32, target string) dnsmessage.Resource {
	return dnsmessage.Resource{Header: hdr(name, dnsmessage.TypeCNAME, ttl), Body: &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName(target + ".")}}
}

// byType serves a fixed set of records for A and AAAA queries.
func byType(t *testing.T, a, aaaa []dnsmessage.Resource) func(netip.AddrPort, dnsmessage.Message, bool) ([]byte, error) {
	return func(_ netip.AddrPort, q dnsmessage.Message, _ bool) ([]byte, error) {
		if q.Questions[0].Type == dnsmessage.TypeA {
			return reply(t, q, dnsmessage.RCodeSuccess, false, a...), nil
		}
		return reply(t, q, dnsmessage.RCodeSuccess, false, aaaa...), nil
	}
}

func addrs(ss ...string) []netip.Addr {
	var out []netip.Addr
	for _, s := range ss {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func wantAnswer(t *testing.T, got Answer, want []netip.Addr, ttl time.Duration) {
	t.Helper()
	if !slices.Equal(got.Addrs, want) {
		t.Errorf("Addrs = %v, want %v", got.Addrs, want)
	}
	if got.TTL != ttl {
		t.Errorf("TTL = %v, want %v", got.TTL, ttl)
	}
}

func TestPlainA(t *testing.T) {
	f := &fake{handle: byType(t, []dnsmessage.Resource{
		aRR(testName, 60, "10.0.0.9"), aRR(testName, 30, "10.0.0.1"),
	}, nil)}
	got, err := f.resolver(srv1).Lookup(context.Background(), testName)
	if err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, got, addrs("10.0.0.1", "10.0.0.9"), 30*time.Second)
}

func TestCNAMEChain(t *testing.T) {
	f := &fake{handle: byType(t, []dnsmessage.Resource{
		cnameRR(testName, 15, "mid.example.internal"),
		cnameRR("mid.example.internal", 900, "real.example.internal"),
		aRR("other.example.internal", 1, "10.9.9.9"),
		aRR("real.example.internal", 300, "10.0.0.5"),
		aRR("real.example.internal", 300, "10.0.0.4"),
	}, nil)}
	got, err := f.resolver(srv1).Lookup(context.Background(), testName)
	if err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, got, addrs("10.0.0.4", "10.0.0.5"), 15*time.Second)
}

func TestUnionIPv4First(t *testing.T) {
	f := &fake{handle: byType(t,
		[]dnsmessage.Resource{aRR(testName, 100, "10.0.0.1")},
		[]dnsmessage.Resource{aaaaRR(testName, 50, "fd00::1")})}
	got, err := f.resolver(srv1).Lookup(context.Background(), testName)
	if err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, got, addrs("10.0.0.1", "fd00::1"), 50*time.Second)
}

func TestAAAAServfailStillSucceeds(t *testing.T) {
	f := &fake{handle: func(_ netip.AddrPort, q dnsmessage.Message, _ bool) ([]byte, error) {
		if q.Questions[0].Type == dnsmessage.TypeAAAA {
			return reply(t, q, dnsmessage.RCodeServerFailure, false), nil
		}
		return reply(t, q, dnsmessage.RCodeSuccess, false, aRR(testName, 20, "10.0.0.1")), nil
	}}
	got, err := f.resolver(srv1).Lookup(context.Background(), testName)
	if err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, got, addrs("10.0.0.1"), 20*time.Second)
	if !got.Incomplete || got.Missing == nil {
		t.Fatalf("Answer = %+v, want Incomplete with the AAAA failure in Missing", got)
	}
}

func TestNXDOMAINIsDefinitive(t *testing.T) {
	f := &fake{handle: func(_ netip.AddrPort, q dnsmessage.Message, _ bool) ([]byte, error) {
		return reply(t, q, dnsmessage.RCodeNameError, false), nil
	}}
	_, err := f.resolver(srv1, srv2).Lookup(context.Background(), testName)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if n := f.asked(srv2); n != 0 {
		t.Errorf("second server asked %d times", n)
	}
}

func TestNoAddresses(t *testing.T) {
	f := &fake{handle: byType(t, nil, nil)}
	_, err := f.resolver(srv1, srv2).Lookup(context.Background(), testName)
	if !errors.Is(err, ErrNoAddresses) {
		t.Fatalf("err = %v, want ErrNoAddresses", err)
	}
	if n := f.asked(srv2); n != 0 {
		t.Errorf("second server asked %d times", n)
	}
}

func TestFallsThroughToSecondServer(t *testing.T) {
	for name, first := range map[string]func(q dnsmessage.Message) ([]byte, error){
		"timeout": func(dnsmessage.Message) ([]byte, error) { return nil, context.DeadlineExceeded },
		"servfail": func(q dnsmessage.Message) ([]byte, error) {
			return reply(t, q, dnsmessage.RCodeServerFailure, false), nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{handle: func(s netip.AddrPort, q dnsmessage.Message, _ bool) ([]byte, error) {
				if s == srv1 {
					return first(q)
				}
				return byType(t, []dnsmessage.Resource{aRR(testName, 40, "10.0.0.7")}, nil)(s, q, false)
			}}
			got, err := f.resolver(srv1, srv2).Lookup(context.Background(), testName)
			if err != nil {
				t.Fatal(err)
			}
			wantAnswer(t, got, addrs("10.0.0.7"), 40*time.Second)
		})
	}
}

func TestAllServersFail(t *testing.T) {
	f := &fake{handle: func(netip.AddrPort, dnsmessage.Message, bool) ([]byte, error) {
		return nil, context.DeadlineExceeded
	}}
	_, err := f.resolver(srv1, srv2).Lookup(context.Background(), testName)
	if err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrNoAddresses) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v does not wrap the last failure", err)
	}
}

func TestBadReplyIsFailure(t *testing.T) {
	other := dnsmessage.Question{Name: dnsmessage.MustNewName("evil.example.internal."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}
	cases := map[string]func(q *dnsmessage.Message){
		"id":       func(q *dnsmessage.Message) { q.ID++ },
		"question": func(q *dnsmessage.Message) { q.Questions = []dnsmessage.Question{other} },
		"type": func(q *dnsmessage.Message) {
			q.Questions = []dnsmessage.Question{{Name: q.Questions[0].Name, Type: dnsmessage.TypeTXT, Class: dnsmessage.ClassINET}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fake{handle: func(s netip.AddrPort, q dnsmessage.Message, tcp bool) ([]byte, error) {
				if s == srv1 {
					mutate(&q)
				}
				return byType(t, []dnsmessage.Resource{aRR(testName, 10, "10.0.0.1")}, nil)(s, q, tcp)
			}}
			// Alone, the bad server fails the lookup.
			_, err := f.resolver(srv1).Lookup(context.Background(), testName)
			if err == nil {
				t.Fatal("bad reply accepted")
			}
			// With a good second server, the lookup moves on to it.
			got, err := f.resolver(srv1, srv2).Lookup(context.Background(), testName)
			if err != nil {
				t.Fatal(err)
			}
			wantAnswer(t, got, addrs("10.0.0.1"), 10*time.Second)
		})
	}
}

func TestTruncatedRetriesOverTCP(t *testing.T) {
	f := &fake{}
	f.handle = func(_ netip.AddrPort, q dnsmessage.Message, tcp bool) ([]byte, error) {
		if q.Questions[0].Type == dnsmessage.TypeAAAA {
			return reply(t, q, dnsmessage.RCodeSuccess, false), nil
		}
		if !tcp {
			return reply(t, q, dnsmessage.RCodeSuccess, true), nil
		}
		return reply(t, q, dnsmessage.RCodeSuccess, false, aRR(testName, 77, "10.0.0.3")), nil
	}
	got, err := f.resolver(srv1).Lookup(context.Background(), testName)
	if err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, got, addrs("10.0.0.3"), 77*time.Second)
	want := []call{{srv1, dnsmessage.TypeA, false}, {srv1, dnsmessage.TypeA, true}, {srv1, dnsmessage.TypeAAAA, false}}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
}

func TestCNAMELoop(t *testing.T) {
	f := &fake{handle: byType(t, []dnsmessage.Resource{
		cnameRR(testName, 10, "b.example.internal"),
		cnameRR("b.example.internal", 10, testName),
		aRR(testName, 10, "10.0.0.1"),
	}, nil)}
	_, err := f.resolver(srv1).Lookup(context.Background(), testName)
	if err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrNoAddresses) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
}

func TestCNAMEChainTooLong(t *testing.T) {
	names := []string{testName}
	for i := range 9 {
		names = append(names, string(rune('a'+i))+".example.internal")
	}
	var rrs []dnsmessage.Resource
	for i := 0; i+1 < len(names); i++ {
		rrs = append(rrs, cnameRR(names[i], 10, names[i+1]))
	}
	rrs = append(rrs, aRR(names[len(names)-1], 10, "10.0.0.1"))
	f := &fake{handle: byType(t, rrs, nil)}
	if _, err := f.resolver(srv1).Lookup(context.Background(), testName); err == nil {
		t.Fatal("9-hop chain accepted")
	}
}

func TestParseResolvConf(t *testing.T) {
	body := `# generated
; also a comment
search example.internal
nameserver 10.0.0.2
nameserver fe80::1%eth0
nameserver ::1
nameserver not-an-ip
nameserver
garbage line here
nameserver 10.0.0.4
nameserver 10.0.0.5
`
	want := []netip.AddrPort{
		netip.MustParseAddrPort("10.0.0.2:53"),
		netip.MustParseAddrPort("[::1]:53"),
		netip.MustParseAddrPort("10.0.0.4:53"),
	}
	if got := ParseResolvConf([]byte(body)); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestNoServers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte("# nothing\nsearch x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fake{handle: byType(t, nil, nil)}
	r := &Resolver{ResolvConf: path, Exchange: f.exchange}
	if _, err := r.Lookup(context.Background(), testName); !errors.Is(err, ErrNoServers) {
		t.Fatalf("err = %v, want ErrNoServers", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("exchange called %d times", len(f.calls))
	}
}

func TestResolvConfReadPerLookup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(path, []byte("nameserver 10.0.0.3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fake{handle: byType(t, []dnsmessage.Resource{aRR(testName, 5, "10.0.0.1")}, nil)}
	r := &Resolver{ResolvConf: path, Exchange: f.exchange}
	if _, err := r.Lookup(context.Background(), testName); err != nil {
		t.Fatal(err)
	}
	if f.asked(srv2) == 0 {
		t.Errorf("server from resolv.conf not asked: %v", f.calls)
	}
}

func TestIPv4MappedUnmapped(t *testing.T) {
	f := &fake{handle: byType(t, nil, []dnsmessage.Resource{aaaaRR(testName, 12, "::ffff:10.0.0.1")})}
	got, err := f.resolver(srv1).Lookup(context.Background(), testName)
	if err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, got, addrs("10.0.0.1"), 12*time.Second)
	if !got.Addrs[0].Is4() {
		t.Errorf("%v is not a plain IPv4 address", got.Addrs[0])
	}
}

func TestCancelledContext(t *testing.T) {
	f := &fake{handle: byType(t, nil, nil)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := f.resolver(srv1).Lookup(ctx, testName)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("exchange called %d times after cancel", len(f.calls))
	}
}
