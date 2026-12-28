package billing

import "fmt"

// RoleBoxes is the role a box subscription's checkout writes in its
// metadata. A plan's subscription has none.
const RoleBoxes = "boxes"

// SubscriptionKind is what a subscription pays for.
type SubscriptionKind int

const (
	// SubPlan has no role and no box price: the yearly rules decide what it
	// buys, or that it buys nothing they know.
	SubPlan SubscriptionKind = iota
	// SubBoxes has the role, and every line is a monthly box price.
	SubBoxes
	// SubUnknown says one thing and holds another. It grants nothing.
	SubUnknown
)

// ClassifySubscription tells the two kinds of subscription apart by role and
// by price together, so neither one alone can turn a plan into boxes or
// boxes into a plan. For SubBoxes it answers the places by size, and for
// SubUnknown the reason.
func ClassifySubscription(sub *Subscription, p *BoxPrices) (SubscriptionKind, map[string]int, error) {
	if sub.Role == "" {
		for _, it := range sub.Items {
			if ref, ok := p.Lookup(it.PriceID); ok {
				return SubUnknown, nil, unrecognised("it has the box price %s and no role", ref.Key())
			}
		}
		return SubPlan, nil, nil
	}
	places, err := boxPlaces(sub, p)
	if err != nil {
		return SubUnknown, nil, err
	}
	return SubBoxes, places, nil
}

func boxPlaces(sub *Subscription, p *BoxPrices) (map[string]int, error) {
	switch {
	case sub.Role != RoleBoxes:
		return nil, unrecognised("it has the role %q", sub.Role)
	case p == nil:
		return nil, unrecognised("it has the role %q, and no box prices are configured", sub.Role)
	case !sub.ItemsComplete:
		return nil, unrecognised("the provider did not send every item")
	case len(sub.Items) == 0:
		return nil, unrecognised("it has no items")
	}
	places := map[string]int{}
	for _, it := range sub.Items {
		ref, ok := p.Lookup(it.PriceID)
		if !ok {
			return nil, unrecognised("price %s is not a box price", it.PriceID)
		}
		if ref.Currency != sub.Currency || it.Currency != sub.Currency {
			return nil, unrecognised("item %s is in %s, the subscription in %s", ref.Key(), it.Currency, sub.Currency)
		}
		if _, dup := places[ref.Size]; dup {
			return nil, unrecognised("size %s appears twice", ref.Size)
		}
		if it.Quantity < 1 || it.Quantity > maxBoxPlaces {
			return nil, unrecognised("size %s has quantity %d", ref.Size, it.Quantity)
		}
		places[ref.Size] = int(it.Quantity)
	}
	return places, nil
}

// maxBoxPlaces is far above any account's box limit; it only keeps a
// mistyped quantity from being believed.
const maxBoxPlaces = 1000

// BoxItem is the subscription's line for a size, on whichever of the size's
// prices it was bought.
func BoxItem(sub *Subscription, p *BoxPrices, size string) (Item, bool) {
	if sub == nil {
		return Item{}, false
	}
	for _, it := range sub.Items {
		if ref, ok := p.Lookup(it.PriceID); ok && ref.Size == size {
			return it, true
		}
	}
	return Item{}, false
}

// String names a kind in a log line.
func (k SubscriptionKind) String() string {
	switch k {
	case SubPlan:
		return "plan"
	case SubBoxes:
		return "boxes"
	case SubUnknown:
		return "unknown"
	}
	return fmt.Sprintf("SubscriptionKind(%d)", int(k))
}
