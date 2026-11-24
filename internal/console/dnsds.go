package console

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// dnsTypeDS is the DS record type (RFC 4034). dnsmessage has no constant
// for it, so its answers are read as UnknownResource.
const dnsTypeDS = dnsmessage.Type(43)

const dsLookupTimeout = 5 * time.Second

// lookupDS reports whether name has a DS record at its parent, asking
// server (host:port) over UDP and again over TCP when the UDP answer is
// truncated. NXDOMAIN and an empty answer are "no DS". Anything else that
// is not a clean answer to this exact question is an error: SERVFAIL or
// another failure code, a reply to a different ID or question, a reply
// that does not parse, a timeout.
func lookupDS(ctx context.Context, server string, name string) (bool, error) {
	if server == "" {
		return false, errors.New("console: DS lookup: no DNS server")
	}
	qname, err := dnsmessage.NewName(strings.TrimSuffix(name, ".") + ".")
	if err != nil {
		return false, fmt.Errorf("console: DS lookup: %w", err)
	}
	var idb [2]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return false, err
	}
	q := dnsmessage.Question{Name: qname, Type: dnsTypeDS, Class: dnsmessage.ClassINET}
	query := dnsmessage.Message{Header: dnsmessage.Header{ID: binary.BigEndian.Uint16(idb[:]), RecursionDesired: true}, Questions: []dnsmessage.Question{q}}
	packed, err := query.Pack()
	if err != nil {
		return false, fmt.Errorf("console: DS lookup: %w", err)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, dsLookupTimeout)
		defer cancel()
	}
	reply, err := dnsExchange(ctx, "udp", server, packed)
	if err != nil {
		return false, err
	}
	found, truncated, err := dsAnswer(reply, query.ID, q)
	if err != nil || !truncated {
		return found, err
	}
	reply, err = dnsExchange(ctx, "tcp", server, packed)
	if err != nil {
		return false, err
	}
	found, truncated, err = dsAnswer(reply, query.ID, q)
	if err == nil && truncated {
		err = errors.New("console: DS lookup: truncated answer over TCP")
	}
	return found, err
}

// dnsExchange sends one query and reads one reply.
func dnsExchange(ctx context.Context, network, server string, query []byte) ([]byte, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, network, server)
	if err != nil {
		return nil, fmt.Errorf("console: DS lookup: %w", err)
	}
	defer c.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := c.SetDeadline(deadline); err != nil {
			return nil, err
		}
	}
	if network == "tcp" {
		msg := binary.BigEndian.AppendUint16(nil, uint16(len(query)))
		if _, err := c.Write(append(msg, query...)); err != nil {
			return nil, fmt.Errorf("console: DS lookup: %w", err)
		}
		var l [2]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return nil, fmt.Errorf("console: DS lookup: %w", err)
		}
		reply := make([]byte, binary.BigEndian.Uint16(l[:]))
		if _, err := io.ReadFull(c, reply); err != nil {
			return nil, fmt.Errorf("console: DS lookup: %w", err)
		}
		return reply, nil
	}
	if _, err := c.Write(query); err != nil {
		return nil, fmt.Errorf("console: DS lookup: %w", err)
	}
	buf := make([]byte, 65535)
	n, err := c.Read(buf)
	if err != nil {
		return nil, fmt.Errorf("console: DS lookup: %w", err)
	}
	return buf[:n], nil
}

// dsAnswer reads a reply to q: whether it holds a DS for q's name, and
// whether it was truncated.
func dsAnswer(reply []byte, id uint16, q dnsmessage.Question) (found, truncated bool, err error) {
	var p dnsmessage.Parser
	h, err := p.Start(reply)
	if err != nil {
		return false, false, fmt.Errorf("console: DS lookup: malformed reply: %w", err)
	}
	if !h.Response || h.ID != id {
		return false, false, errors.New("console: DS lookup: reply is not an answer to this query")
	}
	qs, err := p.AllQuestions()
	if err != nil {
		return false, false, fmt.Errorf("console: DS lookup: malformed reply: %w", err)
	}
	if len(qs) != 1 || qs[0].Type != q.Type || qs[0].Class != q.Class || !strings.EqualFold(qs[0].Name.String(), q.Name.String()) {
		return false, false, errors.New("console: DS lookup: reply is for another question")
	}
	if h.Truncated {
		return false, true, nil
	}
	switch h.RCode {
	case dnsmessage.RCodeSuccess:
	case dnsmessage.RCodeNameError:
		return false, false, nil
	default:
		return false, false, fmt.Errorf("console: DS lookup: %v", h.RCode)
	}
	for {
		a, err := p.AnswerHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			break
		}
		if err != nil {
			return false, false, fmt.Errorf("console: DS lookup: malformed reply: %w", err)
		}
		if a.Type == dnsTypeDS && a.Class == dnsmessage.ClassINET && strings.EqualFold(a.Name.String(), q.Name.String()) {
			found = true
		}
		if err := p.SkipAnswer(); err != nil {
			return false, false, fmt.Errorf("console: DS lookup: malformed reply: %w", err)
		}
	}
	return found, false, nil
}

// resolvConfServer is the first nameserver in a resolv.conf body, as
// host:port, or "".
func resolvConfServer(body string) string {
	for _, line := range strings.Split(body, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "nameserver" {
			return net.JoinHostPort(f[1], "53")
		}
	}
	return ""
}

// lookupDomainDS is Config.LookupDS, defaulting to lookupDS against
// Config.DNSServer, else the system's first nameserver.
func (s *Server) lookupDomainDS(ctx context.Context, name string) (bool, error) {
	if s.cfg.LookupDS != nil {
		return s.cfg.LookupDS(ctx, name)
	}
	server := s.cfg.DNSServer
	if server == "" {
		b, err := os.ReadFile("/etc/resolv.conf")
		if err != nil {
			return false, fmt.Errorf("console: DS lookup: %w", err)
		}
		server = resolvConfServer(string(b))
	}
	return lookupDS(ctx, server, name)
}

// lookupDomainNS is the domain's nameservers from public DNS (Config.LookupNS,
// defaulting to the system resolver): lower case, no trailing dot, sorted,
// without duplicates.
func (s *Server) lookupDomainNS(ctx context.Context, name string) ([]string, error) {
	lookup := s.cfg.LookupNS
	if lookup == nil {
		lookup = net.DefaultResolver.LookupNS
	}
	records, err := lookup(ctx, name)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range records {
		if r == nil {
			continue
		}
		if host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(r.Host)), "."); host != "" {
			out = append(out, host)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
