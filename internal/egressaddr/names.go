package egressaddr

// Names (#1732): an operator may grant a DNS name instead of an address,
// so a managed service whose nodes move (an ElastiCache failover, say)
// stays reachable without a policy change. A name is an entry like any
// other: it counts toward MaxAllow, and it opens addresses, never a port.
//
// The name is resolved on the box by the agent (internal/egressname), never
// by root, and every address it resolves to is held to Allowed, exactly as
// an address the operator wrote, before root writes it. At most MaxPerName
// addresses are taken from one name, so the most a policy can open is
// MaxHeld addresses.

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// MaxPerName is the most addresses one name may open at a time.
const MaxPerName = 8

// MaxHeld is the most addresses root writes for one host: every entry a
// name at its MaxPerName. The operator's entries stay at most MaxAllow.
const MaxHeld = MaxAllow * MaxPerName

// maxNameLen is a DNS name's length limit in presentation form, without
// the trailing dot (RFC 1035 §2.3.4).
const maxNameLen = 253

// Refusal text for names. A person reads these at the door.
const (
	msgNameWild   = "%q is a wildcard. name one host"
	msgNameLabels = "%q needs at least two labels, like cache.example.com"
	msgNameShape  = "%q is not a valid host name"
	msgNamePort   = "%q has a port. an allow opens a name's addresses, never a port"
)

// IsName reports whether s, as an operator wrote it, is meant as a name
// rather than an address or prefix. Anything that parses as an address, a
// prefix or an address with a port is not. Otherwise a '*' makes it a
// name; with no ':' any letter does; with a ':' (an IPv6 address, or a
// name with a port) only a letter past IPv6's hex digits before the last
// ':' does. An entry IsName says no to is read as an address
// (ParseEntry), whose refusals then apply.
func IsName(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return false
	}
	if _, err := netip.ParsePrefix(s); err == nil {
		return false
	}
	if _, err := netip.ParseAddrPort(s); err == nil {
		return false
	}
	if strings.Contains(s, "*") {
		return true
	}
	host, hex := s, false
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		host, hex = s[:i], true
		// One colon after a dotted host is a name with a port
		// (abc.de:6379), whatever letters the host holds.
		if strings.Count(s, ":") == 1 && strings.Contains(host, ".") {
			return true
		}
	}
	for _, r := range host {
		switch {
		case (r >= 'g' && r <= 'z') || (r >= 'G' && r <= 'Z'):
			return true
		case !hex && ((r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')):
			return true
		}
	}
	return false
}

// ParseName reads one name as an operator writes it: surrounding space and
// one trailing dot trimmed, lowercased, and then held to the host-name
// shape: two or more labels of letters, digits and hyphens, each 1 to 63
// long and not starting or ending with a hyphen, at most 253 in all, and a
// last label that is not all digits. A port or a wildcard is refused.
func ParseName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", errors.New(msgEmpty)
	}
	orig := s
	if strings.Contains(s, ":") {
		return "", fmt.Errorf(msgNamePort, orig)
	}
	if strings.Contains(s, "*") {
		return "", fmt.Errorf(msgNameWild, orig)
	}
	s = strings.ToLower(strings.TrimSuffix(s, "."))
	if len(s) == 0 || len(s) > maxNameLen {
		return "", fmt.Errorf(msgNameShape, orig)
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf(msgNameLabels, orig)
	}
	for _, l := range labels {
		if !validLabel(l) {
			return "", fmt.Errorf(msgNameShape, orig)
		}
	}
	if allDigits(labels[len(labels)-1]) {
		return "", fmt.Errorf(msgNameShape, orig)
	}
	return s, nil
}

func validLabel(l string) bool {
	if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for i := 0; i < len(l); i++ {
		c := l[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func allDigits(l string) bool {
	for i := 0; i < len(l); i++ {
		if l[i] < '0' || l[i] > '9' {
			return false
		}
	}
	return true
}

// ValidStoredName reports whether s is a name in its stored form: what
// ParseName returns for it, unchanged.
func ValidStoredName(s string) bool {
	n, err := ParseName(s)
	return err == nil && n == s
}

// NormalizeEntries is Normalize for a list that may hold names: it splits
// the operator's entries into addresses and prefixes (Normalize's stored
// form and order) and names (ParseName's form, duplicates collapsed,
// sorted), and refuses more than MaxAllow entries of both kinds together.
// An empty part is nil. The first refused entry is the error.
func NormalizeEntries(in []string) (addrs, names []string, err error) {
	var rest []string
	seen := map[string]bool{}
	for _, s := range in {
		if strings.TrimSpace(s) == "" {
			continue
		}
		if !IsName(s) {
			rest = append(rest, s)
			continue
		}
		n, err := ParseName(s)
		if err != nil {
			return nil, nil, err
		}
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	addrs, err = Normalize(rest)
	if err != nil {
		return nil, nil, err
	}
	if total := len(addrs) + len(names); total > MaxAllow {
		return nil, nil, fmt.Errorf(msgTooMany, MaxAllow, total)
	}
	slices.Sort(names)
	return addrs, names, nil
}

// A name travels in a row's egress_allow column as one token,
// "<name>=<addr>,<addr>", so the addresses the agent resolved for it reach
// root beside the entries the operator wrote, in the one column root
// already reads. "<name>=" holds none yet. An older root reads a token as
// an entry that is not an address and refuses that entry alone.

// NameToken is name's column token holding addrs, in the order given.
func NameToken(name string, addrs []string) string {
	return name + "=" + strings.Join(addrs, ",")
}

// SplitNameToken reads a column token: ok is false for a token that is not
// a name token (an address or prefix entry). The name and the addresses
// come back as written; validating them is the reader's job.
func SplitNameToken(tok string) (name string, addrs []string, ok bool) {
	name, rest, ok := strings.Cut(tok, "=")
	if !ok {
		return "", nil, false
	}
	if rest != "" {
		addrs = strings.Split(rest, ",")
	}
	return name, addrs, true
}

// MergeNameAddrs is the column want (a policy's EgressColumn, its name
// tokens empty) with each name token replaced by the token for the same
// name in have (the row's column as it stands), so a policy converge keeps
// the addresses the names loop resolved, drops a name the policy no longer
// lists, and leaves every other entry as want has it.
func MergeNameAddrs(want, have string) string {
	held := map[string]string{}
	for _, tok := range strings.Fields(have) {
		if name, _, ok := SplitNameToken(tok); ok {
			held[name] = tok
		}
	}
	if len(held) == 0 {
		return want
	}
	toks := strings.Fields(want)
	for i, tok := range toks {
		if name, _, ok := SplitNameToken(tok); ok {
			if h, ok := held[name]; ok {
				toks[i] = h
			}
		}
	}
	return strings.Join(toks, " ")
}

// InsideFence reports whether a lies in the instance fence (FenceDeny):
// an address outside it is public, already reachable, and needs no allow.
func InsideFence(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range FenceDeny {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
