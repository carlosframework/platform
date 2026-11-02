package registrartest

import (
	"context"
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

	mu          sync.Mutex
	registered  map[string]registrar.Registered
	contacts    map[string]registrar.Contact
	nextContact int
}

var _ registrar.Registrar = (*Fake)(nil)

func New() *Fake {
	return &Fake{
		Available:  make(map[string]registrar.Availability),
		Domains:    make(map[string]registrar.Registered),
		registered: make(map[string]registrar.Registered),
		contacts:   make(map[string]registrar.Contact),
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
