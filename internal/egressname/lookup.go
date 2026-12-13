// Package egressname resolves operator-granted egress host names to private
// IP addresses and reports the TTL of the answer.
//
// Go's net.Resolver does not expose TTLs, and the box agent needs them to know
// when a granted name's addresses must be looked up again. This is a stub
// client: it asks the recursive nameservers from resolv.conf and does no
// iterative resolution of its own.
package egressname

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

var (
	// ErrNotFound means the name does not exist (NXDOMAIN). It is definitive:
	// no other server is asked.
	ErrNotFound = errors.New("no such name")
	// ErrNoAddresses means the name exists but, after following CNAMEs, has no
	// A or AAAA records.
	ErrNoAddresses = errors.New("the name has no addresses")
	// ErrNoServers means there is no nameserver to ask.
	ErrNoServers = errors.New("no nameservers configured")
)

const (
	defaultTimeout = 2 * time.Second
	maxCNAMEHops   = 8
	maxServers     = 3 // as glibc
	ednsUDPSize    = 1232
	udpReadSize    = 4096
)

// Answer is one lookup's result.
type Answer struct {
	// Addrs is every A and AAAA address, unmapped, deduplicated and sorted
	// (netip.Addr.Compare), so callers can compare answers directly.
	Addrs []netip.Addr
	// TTL is the smallest TTL of the records the answer used: each CNAME on
	// the chain from the name, and the address records. Never negative.
	TTL time.Duration
	// Incomplete is set when one of the two queries (A or AAAA) failed and
	// the answer is the other's alone: it says what the name has, never
	// what it lacks, so a caller adds from it and removes nothing.
	Incomplete bool
	// Missing is why the other query failed, set with Incomplete.
	Missing error
}

// Resolver asks recursive nameservers for the addresses of a name.
type Resolver struct {
	// Servers are the nameservers to ask, in order. nil reads ResolvConf on
	// every Lookup, so a changed resolv.conf is picked up without a restart.
	Servers []netip.AddrPort
	// ResolvConf is the file to read when Servers is nil. "" is /etc/resolv.conf.
	ResolvConf string
	// Timeout bounds each exchange. 0 is 2s.
	Timeout time.Duration
	// Exchange sends one wire query to server and returns the wire reply. nil
	// is UDP (then TCP when the UDP reply has TC set). Tests replace it.
	Exchange func(ctx context.Context, server netip.AddrPort, query []byte, tcp bool) ([]byte, error)
}

// Lookup resolves name (lowercase, no trailing dot; Lookup appends the dot)
// for A and AAAA, asking servers in order until one gives a definitive answer.
// NXDOMAIN and an empty NOERROR are definitive; timeouts and server failures
// move on to the next server.
func (r *Resolver) Lookup(ctx context.Context, name string) (Answer, error) {
	servers, err := r.servers()
	if err != nil {
		return Answer{}, err
	}
	qname := strings.ToLower(name)
	if !strings.HasSuffix(qname, ".") {
		qname += "."
	}
	var last error
	for _, s := range servers {
		if err := ctx.Err(); err != nil {
			return Answer{}, fmt.Errorf("looking up %s: %w", name, err)
		}
		ans, err := r.lookupOn(ctx, s, qname)
		if err == nil {
			return ans, nil
		}
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrNoAddresses) {
			return Answer{}, fmt.Errorf("looking up %s: %w", name, err)
		}
		last = err
	}
	return Answer{}, fmt.Errorf("looking up %s: every nameserver failed: %w", name, last)
}

func (r *Resolver) servers() ([]netip.AddrPort, error) {
	servers := r.Servers
	if servers == nil {
		path := r.ResolvConf
		if path == "" {
			path = "/etc/resolv.conf"
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrNoServers, err)
		}
		servers = ParseResolvConf(body)
	}
	if len(servers) == 0 {
		return nil, ErrNoServers
	}
	return servers, nil
}

// lookupOn asks one server for A then AAAA and combines the two.
func (r *Resolver) lookupOn(ctx context.Context, server netip.AddrPort, qname string) (Answer, error) {
	a, aTTL, err := r.query(ctx, server, qname, dnsmessage.TypeA)
	if err != nil {
		return Answer{}, err
	}
	aaaa, aaaaTTL, aaaaErr := r.query(ctx, server, qname, dnsmessage.TypeAAAA)
	if aaaaErr != nil {
		// The A answer is enough when it has addresses. With none we cannot
		// call the name empty: the AAAA side is unknown, so try elsewhere.
		if len(a) == 0 {
			return Answer{}, aaaaErr
		}
		aaaa = nil
	}
	incomplete := aaaaErr != nil
	var missing error
	if incomplete {
		missing = aaaaErr
	}
	addrs := append(a, aaaa...)
	if len(addrs) == 0 {
		return Answer{}, ErrNoAddresses
	}
	ttl := time.Duration(math.MaxInt64)
	if len(a) > 0 {
		ttl = min(ttl, aTTL)
	}
	if len(aaaa) > 0 {
		ttl = min(ttl, aaaaTTL)
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	addrs = slices.Compact(addrs)
	return Answer{Addrs: addrs, TTL: ttl, Incomplete: incomplete, Missing: missing}, nil
}

// query does one question against one server, retrying over TCP on truncation,
// and returns the addresses and the smallest TTL the answer used.
func (r *Resolver) query(ctx context.Context, server netip.AddrPort, qname string, qtype dnsmessage.Type) ([]netip.Addr, time.Duration, error) {
	name, err := dnsmessage.NewName(qname)
	if err != nil {
		return nil, 0, fmt.Errorf("bad name %q: %w", qname, err)
	}
	q := dnsmessage.Question{Name: name, Type: qtype, Class: dnsmessage.ClassINET}
	id := uint16(rand.Uint32())
	wire, err := buildQuery(id, q)
	if err != nil {
		return nil, 0, err
	}
	msg, err := r.roundTrip(ctx, server, wire, false)
	if err == nil && msg.Truncated {
		msg, err = r.roundTrip(ctx, server, wire, true)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("%s %v: %w", server, qtype, err)
	}
	if err := checkReply(msg, id, q); err != nil {
		return nil, 0, fmt.Errorf("%s %v: %w", server, qtype, err)
	}
	switch msg.RCode {
	case dnsmessage.RCodeSuccess:
	case dnsmessage.RCodeNameError:
		return nil, 0, ErrNotFound
	default:
		return nil, 0, fmt.Errorf("%s %v: server replied %v", server, qtype, msg.RCode)
	}
	addrs, ttl, err := collect(msg.Answers, qname, qtype)
	if err != nil {
		return nil, 0, fmt.Errorf("%s %v: %w", server, qtype, err)
	}
	return addrs, ttl, nil
}

func buildQuery(id uint16, q dnsmessage.Question) ([]byte, error) {
	opt := dnsmessage.Resource{Body: &dnsmessage.OPTResource{}}
	if err := opt.Header.SetEDNS0(ednsUDPSize, dnsmessage.RCodeSuccess, false); err != nil {
		return nil, err
	}
	m := dnsmessage.Message{
		Header:      dnsmessage.Header{ID: id, RecursionDesired: true},
		Questions:   []dnsmessage.Question{q},
		Additionals: []dnsmessage.Resource{opt},
	}
	return m.Pack()
}

// roundTrip sends one query under the per-exchange timeout and unpacks the reply.
func (r *Resolver) roundTrip(ctx context.Context, server netip.AddrPort, wire []byte, tcp bool) (dnsmessage.Message, error) {
	timeout := r.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ex := r.Exchange
	if ex == nil {
		ex = exchange
	}
	reply, err := ex(ctx, server, wire, tcp)
	if err != nil {
		return dnsmessage.Message{}, err
	}
	var m dnsmessage.Message
	if err := m.Unpack(reply); err != nil {
		return dnsmessage.Message{}, fmt.Errorf("bad reply: %w", err)
	}
	return m, nil
}

// checkReply rejects replies that are not an answer to exactly our question.
func checkReply(m dnsmessage.Message, id uint16, q dnsmessage.Question) error {
	switch {
	case !m.Response:
		return errors.New("reply is not a response")
	case m.ID != id:
		return errors.New("reply ID does not match the query")
	case len(m.Questions) != 1 || m.Questions[0] != q:
		return errors.New("reply question does not match the query")
	}
	return nil
}

// collect follows the CNAME chain from qname through answers and gathers the
// addresses of qtype at its end. The TTL is the minimum over the CNAMEs
// followed and the address records taken.
func collect(answers []dnsmessage.Resource, qname string, qtype dnsmessage.Type) ([]netip.Addr, time.Duration, error) {
	ttl := time.Duration(math.MaxInt64)
	cur := qname
	seen := map[string]bool{cur: true}
	for hops := 0; ; hops++ {
		target, t, ok := findCNAME(answers, cur)
		if !ok {
			break
		}
		if hops >= maxCNAMEHops {
			return nil, 0, fmt.Errorf("more than %d CNAMEs", maxCNAMEHops)
		}
		if seen[target] {
			return nil, 0, errors.New("CNAME loop")
		}
		seen[target] = true
		ttl = min(ttl, t)
		cur = target
	}
	var addrs []netip.Addr
	for _, rr := range answers {
		if rr.Header.Class != dnsmessage.ClassINET || rr.Header.Type != qtype ||
			!strings.EqualFold(rr.Header.Name.String(), cur) {
			continue
		}
		var addr netip.Addr
		switch b := rr.Body.(type) {
		case *dnsmessage.AResource:
			addr = netip.AddrFrom4(b.A)
		case *dnsmessage.AAAAResource:
			addr = netip.AddrFrom16(b.AAAA)
		default:
			continue
		}
		addrs = append(addrs, addr.Unmap())
		ttl = min(ttl, ttlOf(rr.Header))
	}
	return addrs, ttl, nil
}

func findCNAME(answers []dnsmessage.Resource, owner string) (string, time.Duration, bool) {
	for _, rr := range answers {
		if rr.Header.Class != dnsmessage.ClassINET || rr.Header.Type != dnsmessage.TypeCNAME ||
			!strings.EqualFold(rr.Header.Name.String(), owner) {
			continue
		}
		if b, ok := rr.Body.(*dnsmessage.CNAMEResource); ok {
			return strings.ToLower(b.CNAME.String()), ttlOf(rr.Header), true
		}
	}
	return "", 0, false
}

func ttlOf(h dnsmessage.ResourceHeader) time.Duration {
	return time.Duration(h.TTL) * time.Second
}

// ParseResolvConf returns the nameserver lines of a resolv.conf as port-53
// addresses, in order. Entries with an IPv6 zone, which a stub cannot use
// without an interface, and entries that do not parse are skipped. At most 3
// are returned, as glibc does.
func ParseResolvConf(body []byte) []netip.AddrPort {
	var out []netip.AddrPort
	for _, line := range strings.Split(string(body), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		addr, err := netip.ParseAddr(f[1])
		if err != nil || addr.Zone() != "" {
			continue
		}
		out = append(out, netip.AddrPortFrom(addr, 53))
		if len(out) == maxServers {
			break
		}
	}
	return out
}

// exchange is the default Exchange: one query over UDP or TCP. The context
// deadline bounds the dial, the write and the read.
func exchange(ctx context.Context, server netip.AddrPort, query []byte, tcp bool) ([]byte, error) {
	network := "udp"
	if tcp {
		network = "tcp"
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, network, server.String())
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	// Wake blocked I/O when the caller cancels before the deadline.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	if !tcp {
		if _, err := conn.Write(query); err != nil {
			return nil, err
		}
		buf := make([]byte, udpReadSize)
		n, err := conn.Read(buf)
		return buf[:n], err
	}
	framed := binary.BigEndian.AppendUint16(nil, uint16(len(query)))
	if _, err := conn.Write(append(framed, query...)); err != nil {
		return nil, err
	}
	var hdr [2]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return nil, err
	}
	buf := make([]byte, binary.BigEndian.Uint16(hdr[:]))
	if _, err := io.ReadFull(conn, buf); err != nil {
		return nil, err
	}
	return buf, nil
}
