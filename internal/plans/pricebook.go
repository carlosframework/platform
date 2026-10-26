package plans

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// A price book prices a catalog (spec §3, §9.3): one annual, tax-exclusive
// price per paid plan and per pack, in each currency the book sells in.
// It is a deployment's configured file, versioned and bound to one catalog
// version. Nothing is ever converted between currencies.
//
// A book carries no billing provider's identifiers. Those live only in the
// console's configuration, keyed by price key, so neither this file nor
// the public export built from it can leak them.

// A book's status. A live console refuses a draft (spec §3).
const (
	BookDraft    = "draft"
	BookApproved = "approved"
)

// SoldCurrencies is every currency a book may sell in, lower case as the
// billing provider writes them. All three have 100 minor units to the
// major unit; another currency needs code, not a book edit.
var SoldCurrencies = []string{"usd", "eur", "gbp"}

// ErrCurrencyNotSold refuses an explicit currency the book does not sell.
// It is never replaced by one the buyer did not ask for.
var ErrCurrencyNotSold = errors.New("currency not sold")

// maxPriceMinor bounds one price: a million in major units.
const maxPriceMinor = 100_000_000

// PriceBook is one version of a deployment's prices.
type PriceBook struct {
	Version         string                      `json:"version"`
	Status          string                      `json:"status"`
	CatalogVersion  string                      `json:"catalog_version"`
	DefaultCurrency string                      `json:"default_currency"`
	Currencies      []string                    `json:"currencies"`
	CountryCurrency map[string][]string         `json:"country_currency"` // currency -> ISO 3166-1 alpha-2, upper case
	Plans           map[string]map[string]int64 `json:"plans"`            // paid plan -> currency -> annual minor units
	Packs           map[string]map[string]int64 `json:"packs"`            // pack -> currency -> annual minor units per unit

	digest    string
	byCountry map[string]string
}

// LoadPriceBook reads and parses the book at path against cat.
func LoadPriceBook(path string, cat *Catalog) (*PriceBook, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	book, err := ParsePriceBook(b, cat)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return book, nil
}

// ParsePriceBook parses and validates a book against the catalog it
// prices. Unknown fields, duplicate keys and trailing content are refused:
// each would let one price silently stand in for another.
func ParsePriceBook(b []byte, cat *Catalog) (*PriceBook, error) {
	if err := rejectDuplicateKeys(b); err != nil {
		return nil, fmt.Errorf("price book: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var book PriceBook
	if err := dec.Decode(&book); err != nil {
		return nil, fmt.Errorf("price book: %w", err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, errors.New("price book: trailing content after the JSON document")
	}
	if err := book.validate(cat); err != nil {
		return nil, fmt.Errorf("price book: %w", err)
	}
	canon, err := json.Marshal(book) // map keys marshal sorted: canonical
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(canon)
	book.digest = hex.EncodeToString(sum[:])[:12]
	return &book, nil
}

// ID names this book's exact content: its version and a digest, as
// Catalog.ID does.
func (b *PriceBook) ID() string { return b.Version + "@" + b.digest }

// Digest is the content digest alone. A console refuses a book whose
// digest changed under a version it has already started with.
func (b *PriceBook) Digest() string { return b.digest }

// Approved reports whether the book may price a live deployment.
func (b *PriceBook) Approved() bool { return b.Status == BookApproved }

// PlanPrice is the annual price of a paid plan in currency, in minor units.
func (b *PriceBook) PlanPrice(plan, currency string) (int64, bool) {
	v, ok := b.Plans[plan][currency]
	return v, ok
}

// PackPrice is the annual price of one unit of a pack in currency.
func (b *PriceBook) PackPrice(pack, currency string) (int64, bool) {
	v, ok := b.Packs[pack][currency]
	return v, ok
}

// ChooseCurrency is the one rule for a purchase's currency. An explicit
// currency must be one the book sells, exactly as written. With none, the
// billing country's currency, then the book's default.
func (b *PriceBook) ChooseCurrency(explicit, country string) (string, error) {
	if explicit != "" {
		if !slices.Contains(b.Currencies, explicit) {
			return "", fmt.Errorf("%w: %q", ErrCurrencyNotSold, explicit)
		}
		return explicit, nil
	}
	if c, ok := b.byCountry[strings.ToUpper(country)]; ok {
		return c, nil
	}
	return b.DefaultCurrency, nil
}

func (b *PriceBook) validate(cat *Catalog) error {
	if b.Version == "" {
		return errors.New("version is required")
	}
	if b.Status != BookDraft && b.Status != BookApproved {
		return fmt.Errorf("status %q is neither %q nor %q", b.Status, BookDraft, BookApproved)
	}
	if b.CatalogVersion != cat.Version {
		return fmt.Errorf("catalog_version %q is not the catalog's %q", b.CatalogVersion, cat.Version)
	}
	if len(b.Currencies) == 0 {
		return errors.New("no currencies")
	}
	sold := map[string]bool{}
	for _, c := range b.Currencies {
		if !slices.Contains(SoldCurrencies, c) {
			return fmt.Errorf("currency %q is not one of %v", c, SoldCurrencies)
		}
		if sold[c] {
			return fmt.Errorf("currency %q is listed twice", c)
		}
		sold[c] = true
	}
	if !sold[b.DefaultCurrency] {
		return fmt.Errorf("default_currency %q is not one of the book's currencies", b.DefaultCurrency)
	}
	b.byCountry = map[string]string{}
	for c, countries := range b.CountryCurrency {
		if !sold[c] {
			return fmt.Errorf("country_currency names %q, which the book does not sell in", c)
		}
		if c == b.DefaultCurrency {
			return fmt.Errorf("country_currency lists the default currency %q: the default needs no country list", c)
		}
		for _, country := range countries {
			if !isAlpha2(country) {
				return fmt.Errorf("country_currency[%q] has %q, which is not an upper-case ISO 3166-1 alpha-2 code", c, country)
			}
			if other, dup := b.byCountry[country]; dup {
				return fmt.Errorf("country %s is given both %q and %q", country, other, c)
			}
			b.byCountry[country] = c
		}
	}

	offered := map[string]bool{}
	for name, p := range cat.Plans {
		if !p.Paid {
			if _, priced := b.Plans[name]; priced {
				return fmt.Errorf("plan %q is not paid and may not be priced", name)
			}
			continue
		}
		if name == "pack" {
			return fmt.Errorf("a paid plan may not be named %q: its price keys would collide with the packs'", name)
		}
		if err := b.priced("plan", name, b.Plans[name], sold); err != nil {
			return err
		}
		for _, pk := range p.Packs {
			offered[pk] = true
		}
	}
	for name := range b.Plans {
		if _, ok := cat.Plans[name]; !ok {
			return fmt.Errorf("%w: the book prices plan %q", ErrUnknownPlan, name)
		}
	}
	for name := range offered {
		if err := b.priced("pack", name, b.Packs[name], sold); err != nil {
			return err
		}
	}
	for name := range b.Packs {
		if _, ok := cat.Packs[name]; !ok {
			return fmt.Errorf("%w: the book prices pack %q", ErrUnknownPack, name)
		}
		if !offered[name] {
			return fmt.Errorf("pack %q is priced but no paid plan offers it", name)
		}
	}
	return nil
}

// priced checks that one plan or pack has a price in exactly the book's
// currencies, each within bounds.
func (b *PriceBook) priced(kind, name string, prices map[string]int64, sold map[string]bool) error {
	if prices == nil {
		return fmt.Errorf("%s %q is not priced", kind, name)
	}
	for c := range sold {
		v, ok := prices[c]
		if !ok {
			return fmt.Errorf("%s %q has no %s price", kind, name, c)
		}
		if v <= 0 {
			return fmt.Errorf("%s %q in %s: price must be positive", kind, name, c)
		}
		if v > maxPriceMinor {
			return fmt.Errorf("%s %q in %s: price is too large", kind, name, c)
		}
	}
	for c := range prices {
		if !sold[c] {
			return fmt.Errorf("%s %q is priced in %q, which the book does not sell in", kind, name, c)
		}
	}
	return nil
}

func isAlpha2(s string) bool {
	return len(s) == 2 && s[0] >= 'A' && s[0] <= 'Z' && s[1] >= 'A' && s[1] <= 'Z'
}

// rejectDuplicateKeys walks a JSON document and refuses one in which an
// object has the same key twice, at any depth. encoding/json would keep
// the last and say nothing: in a price list, one price silently replacing
// another.
func rejectDuplicateKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return err
				}
				// Folded: encoding/json matches a struct field without
				// regard to case, so "eur" and "EUR" would be one field.
				key := strings.ToLower(keyTok.(string))
				if seen[key] {
					return fmt.Errorf("the key %q appears twice in one object", key)
				}
				seen[key] = true
				if err := walk(); err != nil {
					return err
				}
			}
		case '[':
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
		}
		_, err = dec.Token() // the closing delimiter
		return err
	}
	return walk()
}
