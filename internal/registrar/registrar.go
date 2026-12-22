package registrar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"
)

type Money struct {
	Currency string // ISO 4217 lower case
	Minor    int64  // minor units
}

type Availability struct {
	Domain             string
	Available, Premium bool
	Cost               Money
}

type Contact struct {
	// Country ISO 3166-1 alpha-2
	FirstName        string `json:"first_name"`
	LastName         string `json:"last_name"`
	Company          string `json:"company"`
	Email            string `json:"email"`
	Phone            string `json:"phone"`
	Street           string `json:"street"`
	City             string `json:"city"`
	State            string `json:"state"`
	PostalCode       string `json:"postal_code"`
	Country          string `json:"country"`
	PhoneCountryCode string `json:"phone_country_code"`
	HouseNumber      string `json:"house_number"`
}

type Registration struct {
	Domain      string
	Years       int
	Nameservers []string
	OwnerHandle string
	Key         string // idempotency, the purchase ID
	// PublicWhois registers without WHOIS privacy, for a registry that
	// refuses it. The zero value asks for privacy.
	PublicWhois bool
}

type Registered struct {
	Domain, RegistrarID string
	Expires             time.Time
	Nameservers         []string
}

type Registrar interface {
	Check(ctx context.Context, domain string) (Availability, error)
	EnsureContact(ctx context.Context, existingHandle string, c Contact) (handle string, err error)
	Register(ctx context.Context, r Registration) (Registered, error)
	Lookup(ctx context.Context, domain string) (Registered, bool, error) // false: not in our account
	Balance(ctx context.Context) (Money, error)

	// CheckTransfer is best effort: Transferable may be true for a domain
	// the registrar later refuses (a lock or code it cannot see from here).
	CheckTransfer(ctx context.Context, domain string) (TransferCheck, error)
	// RequestTransfer sends the transfer once. ErrRefused is definite and
	// nothing is pending: the status is TransferFailed with a Reason.
	// ErrIndeterminate means it may have been sent; the reply never decides
	// the outcome, the next TransferStatus does.
	RequestTransfer(ctx context.Context, r TransferRequest) (TransferStatus, error)
	// TransferStatus reads one transfer record of domain: the one named ref
	// (TransferStatus.Ref from RequestTransfer's answer, or an earlier read)
	// when ref is set, else the domain's newest record. A record that is
	// not there, or a domain not in our account, is TransferNone; an answer
	// the adapter cannot read is an error. A domain may have several
	// records (an earlier failed transfer, then a retry): the caller decides
	// which is its own by Ref and Created.
	TransferStatus(ctx context.Context, domain, ref string) (TransferStatus, error)
	// TransferRecords is every live transfer record of domain in our
	// account, each read as TransferStatus reads one (with its Ref and
	// Created), in no promised order. None is an empty list; an answer the
	// adapter cannot read in full is an error.
	TransferRecords(ctx context.Context, domain string) ([]TransferStatus, error)
}

type TransferCheck struct {
	Domain       string
	Transferable bool   // false: Reason says why (locked, too recent, ...)
	Reason       string // provider-neutral code: "locked", "recent", "expired", "not_registered", "unsupported", ""
	Cost         Money  // the registrar's transfer cost, one year
	Premium      bool
}

// TransferRequest carries the auth code, a secret: every way it prints or
// marshals leaves the code out. Read r.AuthCode directly where it is sent.
type TransferRequest struct {
	Domain, AuthCode, OwnerHandle, Key string // Key: idempotency, the purchase ID
	Nameservers                        []string
}

func (r TransferRequest) String() string {
	code := ""
	if r.AuthCode != "" {
		code = "[redacted]"
	}
	return fmt.Sprintf("registrar.TransferRequest{Domain:%q, AuthCode:%q, OwnerHandle:%q, Key:%q, Nameservers:%q}",
		r.Domain, code, r.OwnerHandle, r.Key, r.Nameservers)
}

func (r TransferRequest) GoString() string { return r.String() }

// Format covers every verb, including those (%d, %t, ...) for which fmt
// would otherwise print the fields without String.
func (r TransferRequest) Format(f fmt.State, verb rune) { _, _ = io.WriteString(f, r.String()) }

func (r TransferRequest) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (r TransferRequest) MarshalJSON() ([]byte, error) {
	redacted := r
	if redacted.AuthCode != "" {
		redacted.AuthCode = "[redacted]"
	}
	type plain TransferRequest // no methods: no recursion into MarshalJSON
	return json.Marshal(plain(redacted))
}

type TransferState string

const (
	TransferPending   TransferState = "pending"   // accepted, waiting on the losing registrar or registry
	TransferCompleted TransferState = "completed" // the domain is now in our account
	TransferFailed    TransferState = "failed"    // definite; Reason says why
	TransferNone      TransferState = "none"      // no transfer for this domain in our account
)

type TransferStatus struct {
	State TransferState
	// Provider-neutral: "auth_code", "rejected", "timeout", "locked", "".
	// A refusal at submit can also carry a TransferCheck reason ("recent",
	// "expired", "not_registered", "unsupported"): the same fact, found late.
	Reason     string
	Registered Registered // set when State == TransferCompleted (expiry from the registrar)
	// Ref is the registrar's own identity for this transfer record ("" when
	// the answer carries none), and Created when the registrar created the
	// record (zero when it does not say). A retry after an earlier failed
	// transfer of the same domain makes a new record: these tell them apart.
	Ref     string
	Created time.Time
}

var ErrUnavailable = errors.New("registrar: domain not available")
var ErrRefused = errors.New("registrar: refused")               // definite, nothing registered
var ErrIndeterminate = errors.New("registrar: outcome unknown") // timeout, 5xx after send

func (c Contact) Validate() error {
	for _, field := range []struct{ name, value string }{
		{"FirstName", c.FirstName},
		{"LastName", c.LastName},
		{"Email", c.Email},
		{"PhoneCountryCode", c.PhoneCountryCode},
		{"Phone", c.Phone},
		{"Street", c.Street},
		{"City", c.City},
		{"PostalCode", c.PostalCode},
		{"Country", c.Country},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("registrar: %s is required", field.name)
		}
	}
	for _, field := range []struct{ name, value string }{
		{"PhoneCountryCode", c.PhoneCountryCode}, {"Phone", c.Phone},
	} {
		for _, digit := range field.value {
			if digit < '0' || digit > '9' {
				return fmt.Errorf("registrar: %s must contain ASCII digits only", field.name)
			}
		}
	}
	if len(c.PhoneCountryCode) > 3 {
		return errors.New("registrar: PhoneCountryCode must contain 1-3 digits")
	}
	if len(c.Country) != 2 || c.Country[0] < 'A' || c.Country[0] > 'Z' || c.Country[1] < 'A' || c.Country[1] > 'Z' {
		return errors.New("registrar: Country must be two uppercase ASCII letters")
	}
	return nil
}

// ErrSetup requires the operator to complete the registrar account setup.
var ErrSetup = errors.New("registrar: account setup incomplete")
