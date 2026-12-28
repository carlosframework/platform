package billing

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/plans"
)

// BoxPrice is what one managed box of a size costs a month in one currency.
type BoxPrice struct {
	// Price is the provider's price ID, and Amount what it charges in minor
	// units, before tax.
	Price  string `json:"price"`
	Amount int64  `json:"amount"`
	// Earlier is the price IDs this size was sold under before. Nothing new
	// is sold on them, but a subscription that has one keeps its places.
	Earlier []string `json:"earlier"`
}

// BoxPrices is the configured monthly box prices, by size and then currency.
// They are kept apart from the yearly price book, so a mistake here can't
// stop the yearly sync. A nil BoxPrices is one that was never configured.
type BoxPrices struct {
	// Sell is whether owners can buy. Turning it off leaves every place
	// already paid for as it is.
	Sell  bool                           `json:"sell"`
	Sizes map[string]map[string]BoxPrice `json:"sizes"`
	// About is what a size gives, for the Billing page: "2 GB of memory".
	About map[string]string `json:"about"`

	byID map[string]BoxPriceRef
}

// BoxPriceRef names one box price by what it is for.
type BoxPriceRef struct{ Size, Currency string }

// Key is "boxes/<size>/<currency>", which the provider's price carries in
// metadata[price_key].
func (r BoxPriceRef) Key() string { return "boxes/" + r.Size + "/" + r.Currency }

var boxSizePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ParseBoxPrices parses the configured box prices. Every size needs a price
// in every sold currency, because an account's boxes are paid for in its
// plan's currency, and no price ID may be named twice.
func ParseBoxPrices(raw string) (*BoxPrices, error) {
	if len(raw) > maxPriceMapBytes {
		return nil, fmt.Errorf("box prices are larger than %d bytes", maxPriceMapBytes)
	}
	var p BoxPrices
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("box prices: %w", err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, errors.New("box prices: trailing content")
	}
	if len(p.Sizes) == 0 {
		return nil, errors.New("box prices: no sizes")
	}
	for size, about := range p.About {
		if _, ok := p.Sizes[size]; !ok || about == "" || len(about) > 80 {
			return nil, fmt.Errorf("box prices: about %q needs a size with prices and 1 to 80 characters", size)
		}
	}
	p.byID = map[string]BoxPriceRef{}
	for _, size := range slices.Sorted(maps.Keys(p.Sizes)) {
		if !boxSizePattern.MatchString(size) {
			return nil, fmt.Errorf("box prices: %q is not a size", size)
		}
		prices := p.Sizes[size]
		for c := range prices {
			if !slices.Contains(plans.SoldCurrencies, c) {
				return nil, fmt.Errorf("box prices: %s: currency %q is not one of %v", size, c, plans.SoldCurrencies)
			}
		}
		for _, c := range plans.SoldCurrencies {
			bp, ok := prices[c]
			ref := BoxPriceRef{Size: size, Currency: c}
			if !ok || bp.Amount <= 0 {
				return nil, fmt.Errorf("box prices: %s needs a price and an amount", ref.Key())
			}
			for _, id := range append([]string{bp.Price}, bp.Earlier...) {
				if !priceIDPattern.MatchString(id) {
					return nil, fmt.Errorf("box prices: %s: a value is not a price id", ref.Key())
				}
				if other, dup := p.byID[id]; dup {
					return nil, fmt.Errorf("box prices: %s and %s name the same price", other.Key(), ref.Key())
				}
				p.byID[id] = ref
			}
		}
	}
	return &p, nil
}

// Lookup is what a provider price ID is for, one of the earlier ones too.
func (p *BoxPrices) Lookup(priceID string) (BoxPriceRef, bool) {
	if p == nil {
		return BoxPriceRef{}, false
	}
	r, ok := p.byID[priceID]
	return r, ok
}

// Overlaps reports whether a yearly price is also named as a box price.
func (p *BoxPrices) Overlaps(m PriceMap) bool {
	if p == nil {
		return false
	}
	for id := range p.byID {
		if _, ok := m.Lookup(id); ok {
			return true
		}
	}
	return false
}
