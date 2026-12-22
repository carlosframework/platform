package registrartest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registrar"
)

type Fake struct {
	Available    map[string]registrar.Availability
	Domains      map[string]registrar.Registered
	BalanceMoney registrar.Money
	RegisterErr  error
	Calls        []string
	LastRegister registrar.Registration // the newest order sent

	// Transfers, scripted: see RequestTransfer and Advance.
	TransferChecks map[string]registrar.TransferCheck
	// Transfers is each domain's newest transfer record (or, before a
	// request, its scripted outcome). Earlier holds records from before it,
	// such as an earlier failed transfer of the same domain: a read by ref
	// finds them, a read without one answers the newest by Created.
	Transfers map[string]registrar.TransferStatus
	Earlier   map[string][]registrar.TransferStatus
	// Now is the registrar's clock for new records' Created; nil: time.Now.
	Now            func() time.Time
	RequestErr     error                     // one-shot, for the next RequestTransfer
	RequestApplies bool                      // with RequestErr: the request still took effect
	LastTransfer   registrar.TransferRequest // with the auth code, for tests; prints redacted

	mu          sync.Mutex
	nextRecord  int
	registered  map[string]registrar.Registered
	contacts    map[string]registrar.Contact
	nextContact int
}

var _ registrar.Registrar = (*Fake)(nil)

func New() *Fake {
	return &Fake{
		Available:      make(map[string]registrar.Availability),
		Domains:        make(map[string]registrar.Registered),
		TransferChecks: make(map[string]registrar.TransferCheck),
		Transfers:      make(map[string]registrar.TransferStatus),
		registered:     make(map[string]registrar.Registered),
		contacts:       make(map[string]registrar.Contact),
	}
}

func (f *Fake) Check(ctx context.Context, domain string) (registrar.Availability, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "check:"+domain)
	a := f.Available[domain]
	a.Domain = domain
	if _, exists := f.Domains[domain]; exists {
		a.Available = false
	}
	return a, nil
}

func (f *Fake) EnsureContact(ctx context.Context, existingHandle string, c registrar.Contact) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "contact:"+existingHandle)
	if err := c.Validate(); err != nil {
		return "", err
	}
	if existingHandle != "" {
		previous, ok := f.contacts[existingHandle]
		if !ok {
			return "", fmt.Errorf("%w: unknown contact", registrar.ErrRefused)
		}
		if previous.FirstName == c.FirstName && previous.LastName == c.LastName && previous.Company == c.Company {
			f.contacts[existingHandle] = c
			return existingHandle, nil
		}
	}
	f.nextContact++
	handle := fmt.Sprintf("contact-%d", f.nextContact)
	f.contacts[handle] = c
	return handle, nil
}

func (f *Fake) Register(ctx context.Context, r registrar.Registration) (registrar.Registered, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if stored, ok := f.registered[r.Key]; ok {
		return clone(stored), nil
	}
	f.Calls = append(f.Calls, "register:"+r.Domain)
	f.LastRegister = r
	if f.RegisterErr != nil {
		err := f.RegisterErr
		f.RegisterErr = nil
		return registrar.Registered{}, err
	}
	if _, exists := f.Domains[r.Domain]; exists {
		return registrar.Registered{}, registrar.ErrUnavailable
	}
	registered := registrar.Registered{
		Domain: r.Domain, RegistrarID: "registration-" + r.Domain,
		Expires:     time.Now().UTC().AddDate(r.Years, 0, 0),
		Nameservers: slices.Clone(r.Nameservers),
	}
	f.Domains[r.Domain] = clone(registered)
	f.registered[r.Key] = clone(registered)
	return registered, nil
}

func (f *Fake) Lookup(ctx context.Context, domain string) (registrar.Registered, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "lookup:"+domain)
	r, ok := f.Domains[domain]
	return clone(r), ok, nil
}

func (f *Fake) Balance(ctx context.Context) (registrar.Money, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "balance")
	return f.BalanceMoney, nil
}

func clone(r registrar.Registered) registrar.Registered {
	r.Nameservers = slices.Clone(r.Nameservers)
	return r
}

// CheckTransfer answers from TransferChecks; an unscripted domain is not
// transferable ("unsupported").
func (f *Fake) CheckTransfer(ctx context.Context, domain string) (registrar.TransferCheck, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "check-transfer:"+domain)
	c, ok := f.TransferChecks[domain]
	if !ok {
		c = registrar.TransferCheck{Reason: "unsupported"}
	}
	c.Domain = domain
	return c, nil
}

// RequestTransfer records r in LastTransfer, auth code included. A
// Transfers entry scripted before the request is its outcome: TransferFailed
// is a refusal (ErrRefused, the entry removed: nothing pending), any other
// state is accepted as scripted. Unscripted, the request is accepted as
// pending. RequestErr is returned once; RequestApplies says whether that
// request still took effect (a lost response).
func (f *Fake) RequestTransfer(ctx context.Context, r registrar.TransferRequest) (registrar.TransferStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "request-transfer:"+r.Domain)
	r.Nameservers = slices.Clone(r.Nameservers)
	f.LastTransfer = r
	refused := registrar.TransferStatus{State: registrar.TransferFailed, Reason: "rejected"}
	if r.Domain == "" || r.AuthCode == "" || r.OwnerHandle == "" || len(r.Nameservers) == 0 {
		return refused, fmt.Errorf("%w: incomplete transfer", registrar.ErrRefused)
	}
	outcome, scripted := f.Transfers[r.Domain]
	if !scripted || outcome.State == "" || outcome.State == registrar.TransferNone || outcome.Ref != "" {
		// Unscripted, or the newest is a real earlier record: accepted.
		outcome = registrar.TransferStatus{State: registrar.TransferPending}
	}
	if scripted && outcome.Ref == "" && f.Transfers[r.Domain].Ref == "" {
		// A scripted outcome is not a record of its own.
		delete(f.Transfers, r.Domain)
	}
	outcome = f.newRecord(r.Domain, outcome)
	if f.RequestErr != nil {
		err := f.RequestErr
		f.RequestErr = nil
		if f.RequestApplies {
			f.setTransfer(r.Domain, outcome)
		}
		if errors.Is(err, registrar.ErrRefused) {
			return refused, err
		}
		return registrar.TransferStatus{}, err
	}
	if outcome.State == registrar.TransferFailed {
		// Refused: nothing pending, no record kept.
		return cloneTransfer(outcome), fmt.Errorf("%w: transfer refused", registrar.ErrRefused)
	}
	f.setTransfer(r.Domain, outcome)
	return cloneTransfer(outcome), nil
}

// TransferStatus reads the record named ref among Transfers and Earlier,
// or with no ref the newest of them (Transfers, unless an Earlier record
// was created after it); none is TransferNone.
func (f *Fake) TransferStatus(ctx context.Context, domain, ref string) (registrar.TransferStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "transfer-status:"+domain)
	var records []registrar.TransferStatus
	if cur, ok := f.Transfers[domain]; ok {
		records = append(records, cur)
	}
	records = append(records, f.Earlier[domain]...)
	var found *registrar.TransferStatus
	for i := range records {
		r := &records[i]
		if ref != "" {
			if r.Ref == ref {
				found = r
			}
		} else if found == nil || r.Created.After(found.Created) {
			found = r
		}
	}
	if found == nil {
		return registrar.TransferStatus{State: registrar.TransferNone}, nil
	}
	return cloneTransfer(*found), nil
}

// TransferRecords lists the domain's records: Transfers' and Earlier's.
func (f *Fake) TransferRecords(ctx context.Context, domain string) ([]registrar.TransferStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "transfer-records:"+domain)
	var out []registrar.TransferStatus
	if cur, ok := f.Transfers[domain]; ok {
		out = append(out, cloneTransfer(cur))
	}
	for _, r := range f.Earlier[domain] {
		out = append(out, cloneTransfer(r))
	}
	return out, nil
}

// Advance moves the domain's newest transfer to s, as the registrar would,
// keeping that record's Ref and Created (a domain with none gets a new
// record). A completed transfer puts the domain in the account (Domains, so
// Lookup finds it).
func (f *Fake) Advance(domain string, s registrar.TransferStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cur, ok := f.Transfers[domain]; ok && s.Ref == "" {
		s.Ref, s.Created = cur.Ref, cur.Created
	}
	f.setTransfer(domain, s)
}

// newRecord is a new transfer record of domain: the previous newest, if it
// was a real record (it has a Ref), moves to Earlier.
func (f *Fake) newRecord(domain string, s registrar.TransferStatus) registrar.TransferStatus {
	if cur, ok := f.Transfers[domain]; ok && cur.Ref != "" {
		if f.Earlier == nil {
			f.Earlier = make(map[string][]registrar.TransferStatus)
		}
		f.Earlier[domain] = append(f.Earlier[domain], cloneTransfer(cur))
	}
	f.nextRecord++
	s.Ref = fmt.Sprintf("transfer-%d", f.nextRecord)
	s.Created = time.Now().UTC()
	if f.Now != nil {
		s.Created = f.Now().UTC()
	}
	return s
}

func (f *Fake) setTransfer(domain string, s registrar.TransferStatus) {
	if f.Transfers == nil {
		f.Transfers = make(map[string]registrar.TransferStatus)
	}
	if s.Ref == "" {
		s = f.newRecord(domain, s)
	}
	f.Transfers[domain] = cloneTransfer(s)
	if s.State == registrar.TransferCompleted {
		if f.Domains == nil {
			f.Domains = make(map[string]registrar.Registered)
		}
		r := clone(s.Registered)
		if r.Domain == "" {
			r.Domain = domain
		}
		f.Domains[domain] = r
	}
}

func cloneTransfer(s registrar.TransferStatus) registrar.TransferStatus {
	s.Registered = clone(s.Registered)
	return s
}
