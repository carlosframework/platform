package billing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/plans"
)

// The kinds of thing a price is for.
const (
	KindPlan = "plan"
	KindPack = "pack"
)

// maxPriceMapBytes bounds the configured price map.
const maxPriceMapBytes = 64 << 10

var priceIDPattern = regexp.MustCompile(`^price_[A-Za-z0-9]{1,250}$`)

// PriceRef names one price by what it is for: a book, a plan or pack, and
// a currency. Its Key is how the configuration and the provider's
// metadata[price_key] name it.
type PriceRef struct {
	Book, Kind, Name, Currency string
}

// Key is "<book>/<plan>/<currency>" for a plan and
// "<book>/pack/<pack>/<currency>" for a pack.
func (r PriceRef) Key() string {
	if r.Kind == KindPack {
		return r.Book + "/pack/" + r.Name + "/" + r.Currency
	}
	return r.Book + "/" + r.Name + "/" + r.Currency
}

// parsePriceKey is Key's inverse.
func parsePriceKey(key string) (PriceRef, error) {
	parts := strings.Split(key, "/")
	var r PriceRef
	switch {
	case len(parts) == 3 && parts[1] != KindPack:
		r = PriceRef{Book: parts[0], Kind: KindPlan, Name: parts[1], Currency: parts[2]}
	case len(parts) == 4 && parts[1] == KindPack:
		r = PriceRef{Book: parts[0], Kind: KindPack, Name: parts[2], Currency: parts[3]}
	default:
		return PriceRef{}, fmt.Errorf("price key %q is neither <book>/<plan>/<currency> nor <book>/pack/<name>/<currency>", key)
	}
	if r.Book == "" || r.Name == "" {
		return PriceRef{}, fmt.Errorf("price key %q has an empty part", key)
	}
	if !slices.Contains(plans.SoldCurrencies, r.Currency) {
		return PriceRef{}, fmt.Errorf("price key %q: currency %q is not one of %v", key, r.Currency, plans.SoldCurrencies)
	}
	return r, nil
}

// PriceMap is the configured map from price keys to provider price ids,
// both ways. Provider ids live only here, never in the book.
type PriceMap struct {
	byKey map[string]string
	byID  map[string]PriceRef
}

// ParsePriceMap parses the configured JSON object of price key to provider
// price id. Every price the book needs must be present. Keys of other book
// versions are allowed: a subscription bought under an earlier book keeps
// it for life, and its prices must still be recognised. A key under the
// configured book's version must be one the book prices.
func ParsePriceMap(raw string, book *plans.PriceBook) (PriceMap, error) {
	if len(raw) > maxPriceMapBytes {
		return PriceMap{}, fmt.Errorf("price map is larger than %d bytes", maxPriceMapBytes)
	}
	var obj map[string]string
	dec := json.NewDecoder(strings.NewReader(raw))
	if err := dec.Decode(&obj); err != nil {
		return PriceMap{}, fmt.Errorf("price map: %w", err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return PriceMap{}, errors.New("price map: trailing content")
	}
	if obj == nil {
		return PriceMap{}, errors.New("price map: not an object")
	}
	if err := rejectDuplicateKeys([]byte(raw)); err != nil {
		return PriceMap{}, fmt.Errorf("price map: %w", err)
	}
	m := PriceMap{byKey: map[string]string{}, byID: map[string]PriceRef{}}
	for key, id := range obj {
		ref, err := parsePriceKey(key)
		if err != nil {
			return PriceMap{}, err
		}
		if !priceIDPattern.MatchString(id) {
			return PriceMap{}, fmt.Errorf("price key %q: the value is not a price id", key)
		}
		if other, dup := m.byID[id]; dup {
			return PriceMap{}, fmt.Errorf("price keys %q and %q name the same price", other.Key(), key)
		}
		if ref.Book == book.Version && !bookPrices(book, ref) {
			return PriceMap{}, fmt.Errorf("price key %q is under book %s, which does not price it", key, book.Version)
		}
		m.byKey[key] = id
		m.byID[id] = ref
	}
	for _, ref := range bookRefs(book) {
		if _, ok := m.byKey[ref.Key()]; !ok {
			return PriceMap{}, fmt.Errorf("price map has no price for %q", ref.Key())
		}
	}
	return m, nil
}

func bookPrices(book *plans.PriceBook, r PriceRef) bool {
	switch r.Kind {
	case KindPlan:
		_, ok := book.PlanPrice(r.Name, r.Currency)
		return ok
	case KindPack:
		_, ok := book.PackPrice(r.Name, r.Currency)
		return ok
	}
	return false
}

// bookRefs is every price the book needs.
func bookRefs(book *plans.PriceBook) []PriceRef {
	var out []PriceRef
	for name := range book.Plans {
		for _, c := range book.Currencies {
			out = append(out, PriceRef{Book: book.Version, Kind: KindPlan, Name: name, Currency: c})
		}
	}
	for name := range book.Packs {
		for _, c := range book.Currencies {
			out = append(out, PriceRef{Book: book.Version, Kind: KindPack, Name: name, Currency: c})
		}
	}
	return out
}

// Lookup is what a provider price id is for.
func (m PriceMap) Lookup(priceID string) (PriceRef, bool) {
	r, ok := m.byID[priceID]
	return r, ok
}

// ID is the provider price id for r.
func (m PriceMap) ID(r PriceRef) (string, bool) {
	id, ok := m.byKey[r.Key()]
	return id, ok
}

// Refs is every price in the map under book, sorted by key.
func (m PriceMap) Refs(book string) []PriceRef {
	var out []PriceRef
	for _, r := range m.byID {
		if r.Book == book {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

// rejectDuplicateKeys refuses a JSON object with the same key twice:
// encoding/json would keep the last and say nothing.
func rejectDuplicateKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, err := dec.Token(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		if seen[key] {
			return fmt.Errorf("the key %q appears twice", key)
		}
		seen[key] = true
		if _, err := dec.Token(); err != nil { // the value: a string
			return err
		}
	}
	return nil
}
