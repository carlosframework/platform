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
	// Transferable: the operator marks only TLDs whose transfer adds one year
	// to the existing expiry (§12.6). The recorded expiry is always the
	// registrar's, never computed from this.
	Transferable bool `json:"transferable"`
	// Transfer is optional, one year; a currency missing here uses Renew.
	Transfer map[string]int64 `json:"transfer"`
	MaxCost  registrar.Money  `json:"max_cost"`
	// WhoisPrivacy is false for a TLD whose registry allows no WHOIS privacy.
	// Absent means privacy, so the unsafe value is always written out.
	WhoisPrivacy *bool `json:"whois_privacy"`
}

// PublicWhois reports whether a registration under the TLD goes without
// WHOIS privacy: the customer is told before paying, and the order does not
// ask for it.
func (tld TLD) PublicWhois() bool { return tld.WhoisPrivacy != nil && !*tld.WhoisPrivacy }

type Catalog struct {
	Version  string         `json:"version"`
	TLDs     map[string]TLD `json:"tlds"`
	DailyCap int            `json:"daily_cap"`
}

type Quote struct {
	Domain, TLD, Currency string
	Price                 int64
	Cost                  registrar.Money
	PublicWhois           bool // the registration has no WHOIS privacy
}

var (
	ErrNotRegistrable   = errors.New("domainreg: name is not a registrable domain")
	ErrTLDNotOffered    = errors.New("domainreg: TLD not offered")
	ErrPremium          = errors.New("domainreg: premium domain")
	ErrNotAvailable     = errors.New("domainreg: domain not available")
	ErrCostAboveCeiling = errors.New("domainreg: registrar cost exceeds ceiling or cannot be compared")
	ErrNotTransferable  = errors.New("domainreg: domain cannot be transferred now")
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
			if currency, ok := validPrices(prices); !ok {
				return fmt.Errorf("TLD %q: invalid %s price for %q", name, kind, currency)
			}
		}
		if currency, ok := validPrices(tld.Transfer); !ok {
			return fmt.Errorf("TLD %q: invalid transfer price for %q", name, currency)
		}
		// A transfer always asks for privacy, and its form gives no notice.
		if tld.Transferable && tld.PublicWhois() {
			return fmt.Errorf("TLD %q: a TLD without whois_privacy cannot be transferable", name)
		}
	}
	return nil
}

// validPrices reports false with the first currency whose code or price is invalid.
func validPrices(prices map[string]int64) (string, bool) {
	for currency, price := range prices {
		if !validCurrency(currency) || price <= 0 {
			return currency, false
		}
	}
	return "", true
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
	domain, suffix, tld, err := c.lookup(domain)
	if err != nil {
		return Quote{}, err
	}
	if a.Premium {
		return Quote{}, ErrPremium
	}
	if !a.Available {
		return Quote{}, ErrNotAvailable
	}
	return tld.quote(domain, suffix, currency, a.Cost, tld.Register)
}

// QuoteTransfer prices a transfer in: one year at the TLD's transfer price
// in currency, or its renewal price when no transfer price is set. The TLD
// must be in the catalog and marked transferable; the check must not be
// premium and must say the domain can move now. The cost ceiling is Quote's.
func (c *Catalog) QuoteTransfer(domain, currency string, t registrar.TransferCheck) (Quote, error) {
	domain, suffix, tld, err := c.lookup(domain)
	if err != nil {
		return Quote{}, err
	}
	if !tld.Transferable {
		return Quote{}, fmt.Errorf("%w: %s is not transferable", ErrTLDNotOffered, suffix)
	}
	if t.Premium {
		return Quote{}, ErrPremium
	}
	if !t.Transferable {
		if t.Reason == "" {
			return Quote{}, ErrNotTransferable
		}
		return Quote{}, fmt.Errorf("%w: %s", ErrNotTransferable, t.Reason)
	}
	prices := tld.Renew
	if price, ok := tld.Transfer[currency]; ok {
		prices = map[string]int64{currency: price}
	}
	return tld.quote(domain, suffix, currency, t.Cost, prices)
}

// lookup normalises domain and finds its TLD in the catalog.
func (c *Catalog) lookup(domain string) (string, string, TLD, error) {
	domain, err := Normalize(domain)
	if err != nil {
		return "", "", TLD{}, err
	}
	suffix, _ := publicsuffix.PublicSuffix(domain)
	tld, ok := c.TLDs[suffix]
	if !ok {
		return "", "", TLD{}, ErrTLDNotOffered
	}
	return domain, suffix, tld, nil
}

// quote applies the cost ceiling, then prices one year from prices.
func (tld TLD) quote(domain, suffix, currency string, cost registrar.Money, prices map[string]int64) (Quote, error) {
	if !validCurrency(tld.MaxCost.Currency) || cost.Currency != tld.MaxCost.Currency ||
		cost.Minor < 0 || cost.Minor > tld.MaxCost.Minor {
		return Quote{}, ErrCostAboveCeiling
	}
	price, ok := prices[currency]
	if !ok || price <= 0 {
		return Quote{}, fmt.Errorf("%w: %s in %q", ErrTLDNotOffered, suffix, currency)
	}
	return Quote{Domain: domain, TLD: suffix, Currency: currency, Price: price, Cost: cost, PublicWhois: tld.PublicWhois()}, nil
}
