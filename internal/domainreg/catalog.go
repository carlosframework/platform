package domainreg

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/registrar"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

type TLD struct {
	Register map[string]int64 `json:"register"` // currency -> minor units, one year
	Renew    map[string]int64 `json:"renew"`
	MaxCost  registrar.Money  `json:"max_cost"`
}

type Catalog struct {
	Version  string         `json:"version"`
	TLDs     map[string]TLD `json:"tlds"`
	DailyCap int            `json:"daily_cap"`
}

type Quote struct {
	Domain, TLD, Currency string
	Price                 int64
	Cost                  registrar.Money
}

var (
	ErrNotRegistrable   = errors.New("domainreg: name is not a registrable domain")
	ErrTLDNotOffered    = errors.New("domainreg: TLD not offered")
	ErrPremium          = errors.New("domainreg: premium domain")
	ErrNotAvailable     = errors.New("domainreg: domain not available")
	ErrCostAboveCeiling = errors.New("domainreg: registrar cost exceeds ceiling or cannot be compared")
)

func LoadCatalog(path string) (*Catalog, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Catalog
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: domain catalog: %w", path, err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, fmt.Errorf("%s: domain catalog: trailing content", path)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: domain catalog: %w", path, err)
	}
	return &c, nil
}

func (c *Catalog) validate() error {
	if c.Version == "" || len(c.TLDs) == 0 || c.DailyCap < 0 {
		return errors.New("version and TLDs are required; daily_cap must be non-negative")
	}
	for name, tld := range c.TLDs {
		if normalized, err := Normalize("catalog." + name); err != nil || normalized != "catalog."+name {
			return fmt.Errorf("invalid TLD %q", name)
		}
		if !validCurrency(tld.MaxCost.Currency) || tld.MaxCost.Minor < 0 {
			return fmt.Errorf("TLD %q: invalid max_cost", name)
		}
		for kind, prices := range map[string]map[string]int64{"register": tld.Register, "renew": tld.Renew} {
			if len(prices) == 0 {
				return fmt.Errorf("TLD %q: %s prices are required", name, kind)
			}
			for currency, price := range prices {
				if !validCurrency(currency) || price <= 0 {
					return fmt.Errorf("TLD %q: invalid %s price for %q", name, kind, currency)
				}
			}
		}
	}
	return nil
}

func validCurrency(currency string) bool {
	return len(currency) == 3 && currency[0] >= 'a' && currency[0] <= 'z' &&
		currency[1] >= 'a' && currency[1] <= 'z' && currency[2] >= 'a' && currency[2] <= 'z'
}

func Normalize(name string) (string, error) {
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	name, err := idna.Lookup.ToASCII(name)
	if err != nil || len(name) > 253 {
		return "", ErrNotRegistrable
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 {
			return "", ErrNotRegistrable
		}
	}
	registrable, err := publicsuffix.EffectiveTLDPlusOne(name)
	if err != nil || registrable != name {
		return "", ErrNotRegistrable
	}
	return name, nil
}

func (c *Catalog) Quote(domain, currency string, a registrar.Availability) (Quote, error) {
	domain, err := Normalize(domain)
	if err != nil {
		return Quote{}, err
	}
	suffix, _ := publicsuffix.PublicSuffix(domain)
	tld, ok := c.TLDs[suffix]
	if !ok {
		return Quote{}, ErrTLDNotOffered
	}
	if a.Premium {
		return Quote{}, ErrPremium
	}
	if !a.Available {
		return Quote{}, ErrNotAvailable
	}
	if !validCurrency(tld.MaxCost.Currency) || a.Cost.Currency != tld.MaxCost.Currency ||
		a.Cost.Minor < 0 || a.Cost.Minor > tld.MaxCost.Minor {
		return Quote{}, ErrCostAboveCeiling
	}
	price, ok := tld.Register[currency]
	if !ok || price <= 0 {
		return Quote{}, fmt.Errorf("%w: %s in %q", ErrTLDNotOffered, suffix, currency)
	}
	return Quote{Domain: domain, TLD: suffix, Currency: currency, Price: price, Cost: a.Cost}, nil
}
