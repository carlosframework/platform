package registrar

import (
	"context"
	"errors"
	"fmt"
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
