package mailwire

// The instance-sender rules the mailer and the console share (instance
// senders on submission design,
// docs/superpowers/specs/2026-11-30-instance-senders-on-submission-design.md):
// the canonical form of an address grant (decision 6), the SES-safe sender
// tag (decision 11) and the From rule for an instance sender's address
// grants (decision 8). Pure: no store, no AWS.

import (
	"encoding/base32"
	"errors"
	"net/mail"
	"regexp"
	"slices"
	"strings"
)

// ScopeInstance is an instance sender's scope, internal/mail's ScopeInstance
// (a test there pins them equal).
const ScopeInstance = "instance"

// The CanonicalAddress refusals. Each names one rule, so a door can say
// which one an address broke.
var (
	ErrAddressSyntax   = errors.New("mail: not a single bare email address")
	ErrAddressNotASCII = errors.New("mail: address is not ASCII")
	ErrAddressTooLong  = errors.New("mail: address is longer than 254 bytes")
	ErrAddressDomain   = errors.New("mail: address domain is not a valid domain name")
)

// MaxAddressLen is the longest canonical address (RFC 5321's path limit).
const MaxAddressLen = 254

// addressDomainRe is internal/mail's domainRe, copied because this package
// may not import that one; a test in internal/mail pins the two equal.
var addressDomainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// localPartRe is a dot-atom local part without "/" or "\x60": the address
// becomes a bucket key segment (addresses.go's AddressKey), so a separator
// can never reach it, and a quoted local part is refused rather than
// normalised.
var localPartRe = regexp.MustCompile("^[a-z0-9!#$%&'*+=?^_{|}~-]+(\\.[a-z0-9!#$%&'*+=?^_{|}~-]+)*$")

// AddressDomainPattern is addressDomainRe's source, for that pin.
func AddressDomainPattern() string { return addressDomainRe.String() }

// CanonicalAddress is the one form an address grant is stored, indexed,
// compared and cleaned up in (decision 6): exactly one bare address, no
// display name or angle brackets, ASCII, at most 254 bytes, lowercased as a
// whole, its domain a valid LDH name of two or more labels.
func CanonicalAddress(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ErrAddressSyntax
	}
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return "", ErrAddressNotASCII
		}
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Name != "" || !strings.EqualFold(a.Address, s) {
		return "", ErrAddressSyntax
	}
	if len(a.Address) > MaxAddressLen {
		return "", ErrAddressTooLong
	}
	addr := strings.ToLower(a.Address)
	at := strings.LastIndexByte(addr, '@')
	if at <= 0 || at == len(addr)-1 || !localPartRe.MatchString(addr[:at]) {
		return "", ErrAddressSyntax
	}
	if d := addr[at+1:]; len(d) > 253 || !addressDomainRe.MatchString(d) {
		return "", ErrAddressDomain
	}
	return addr, nil
}

// senderIDRe is internal/mail's senderIDRe, copied for the same reason as
// addressDomainRe and pinned equal by the same test.
var senderIDRe = regexp.MustCompile(`^_?[a-z0-9]([a-z0-9.-]{0,62}[a-z0-9])?$`)

// SenderIDPattern is senderIDRe's source, for that pin.
func SenderIDPattern() string { return senderIDRe.String() }

func validSenderID(id string) bool {
	if id == "" || len(id) > 64 || id == "." || id == ".." || !senderIDRe.MatchString(id) {
		return false
	}
	return !(len(id) > 5 && id[len(id)-5:] == ".json")
}

// senderTagPrefix marks an encoded instance sender id. "app" can never begin
// with it, so the two forms cannot collide.
const senderTagPrefix = "i-"

var tagEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// SenderTag is the sender's SES `sender` tag value (decision 11). SES
// documents tag values as [A-Za-z0-9_-], and an instance id is usually a
// host name with dots, so an instance id travels as "i-" plus its lowercase,
// unpadded base32. The app sender stays "app", so events from a mailer that
// predates this still attribute.
func SenderTag(id string) string {
	if id == SenderAppID {
		return SenderAppID
	}
	return senderTagPrefix + strings.ToLower(tagEncoding.EncodeToString([]byte(id)))
}

// SenderFromTag is SenderTag's exact inverse. Anything that is not "app" or
// an "i-" tag decoding to a valid sender id other than "app" is invalid.
func SenderFromTag(tag string) (string, bool) {
	if tag == SenderAppID {
		return SenderAppID, true
	}
	enc, ok := strings.CutPrefix(tag, senderTagPrefix)
	if !ok || enc == "" || enc != strings.ToLower(enc) {
		return "", false
	}
	raw, err := tagEncoding.DecodeString(strings.ToUpper(enc))
	if err != nil {
		return "", false
	}
	id := string(raw)
	if id == SenderAppID || !validSenderID(id) || SenderTag(id) != tag {
		return "", false
	}
	return id, true
}

// CheckInstanceFrom is the From rule for an instance sender's address
// grants (decision 8, address half): from, canonicalised, is one of sn's
// granted addresses (never a reservation or a release, which the view does
// not carry), and its domain is sendable by the app sender under
// CheckFromDomain, and held by app alone. dv is the record of from's domain
// (nil when absent).
// The owned-domain half arrives with slice 2.
func CheckInstanceFrom(sn, appSender *SenderView, from, app, region string, dv *DomainView) FromVerdict {
	addr, err := CanonicalAddress(from)
	if err != nil || sn == nil || sn.Grant == nil || !slices.Contains(sn.Grant.Addresses, addr) {
		return FromNotGranted
	}
	var granted []string
	if appSender != nil && appSender.Grant != nil {
		granted = appSender.Grant.Domains
	}
	v := CheckFromDomain(granted, addr[strings.LastIndexByte(addr, '@')+1:], app, region, dv)
	// An address grant's domain is held by its app ALONE (decision 6). The
	// console refuses to share such a domain, and this refuses to send from
	// one that became shared anyway (a race on a console without the mail
	// claim gate): the address rule fails closed at the enforcement point.
	if v == FromSendable && (len(dv.Apps) != 1 || dv.Apps[0] != app) {
		return FromAppNotListed
	}
	return v
}
