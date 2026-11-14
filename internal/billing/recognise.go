package billing

import (
	"errors"
	"fmt"
	"slices"

	"github.com/carlosframework/platform/internal/plans"
)

// Purchase is what a subscription bought: one paid plan and the packs on
// it, under one book, in one currency. Every plan is flat (#1033), so what
// a purchase grants never depends on how many people the account has.
type Purchase struct {
	Book, Currency, Plan string
	Packs                map[string]int
}

// MaxEarlierPlanQuantity bounds the plan item's quantity on a subscription
// under an earlier book than the configured one. Books before 2026-11-14-v1
// sold Community and Business per member, at 10 to 10,000 members; such a
// subscription keeps its quantity until an operator moves it to the
// current book, and the quantity buys nothing more.
const MaxEarlierPlanQuantity = 10000

// ErrUnrecognised is a subscription whose items are not a purchase the
// console sells. Each error wraps it with the reason.
var ErrUnrecognised = errors.New("billing: subscription not recognised")

func unrecognised(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrUnrecognised, fmt.Sprintf(format, a...))
}

// Recognise turns a subscription's items into a purchase: exactly one paid
// plan, and at most one item per pack that plan offers, each within its
// quantity bounds, all under one book and in the subscription's currency.
// The plan item's quantity is 1 under book, the configured book's version;
// under an earlier book it may be 1 to MaxEarlierPlanQuantity, the seats a
// per-member plan was billed for. A subscription under an earlier book is
// otherwise read from its keys alone; the current book is not consulted.
func Recognise(sub *Subscription, prices PriceMap, cat *plans.Catalog, book string) (Purchase, error) {
	if !sub.ItemsComplete {
		return Purchase{}, unrecognised("the provider did not send every item")
	}
	p := Purchase{Currency: sub.Currency, Packs: map[string]int{}}
	var packItems []PriceRef
	var packQty []int64
	for _, it := range sub.Items {
		ref, ok := prices.Lookup(it.PriceID)
		if !ok {
			return Purchase{}, unrecognised("price %s is not in the price map", it.PriceID)
		}
		if ref.Currency != sub.Currency || it.Currency != sub.Currency {
			return Purchase{}, unrecognised("item %s is in %s, the subscription in %s", ref.Key(), it.Currency, sub.Currency)
		}
		if p.Book == "" {
			p.Book = ref.Book
		} else if p.Book != ref.Book {
			return Purchase{}, unrecognised("items from books %s and %s", p.Book, ref.Book)
		}
		switch ref.Kind {
		case KindPlan:
			if p.Plan != "" {
				return Purchase{}, unrecognised("more than one plan item")
			}
			plan, ok := cat.Plans[ref.Name]
			if !ok || !plan.Paid {
				return Purchase{}, unrecognised("plan %q is not a paid plan in the catalog", ref.Name)
			}
			switch {
			case ref.Book == book && it.Quantity != 1:
				return Purchase{}, unrecognised("plan %s has quantity %d", ref.Name, it.Quantity)
			case it.Quantity < 1 || it.Quantity > MaxEarlierPlanQuantity:
				return Purchase{}, unrecognised("plan %s under book %s has quantity %d, allowed 1 to %d", ref.Name, ref.Book, it.Quantity, MaxEarlierPlanQuantity)
			}
			p.Plan = ref.Name
		case KindPack:
			packItems = append(packItems, ref)
			packQty = append(packQty, it.Quantity)
		}
	}
	if p.Plan == "" {
		return Purchase{}, unrecognised("no plan item")
	}
	offered := cat.Plans[p.Plan].Packs
	for i, ref := range packItems {
		if _, dup := p.Packs[ref.Name]; dup {
			return Purchase{}, unrecognised("pack %s appears twice", ref.Name)
		}
		pk, ok := cat.Packs[ref.Name]
		if !ok || !slices.Contains(offered, ref.Name) {
			return Purchase{}, unrecognised("plan %s does not offer pack %q", p.Plan, ref.Name)
		}
		if packQty[i] < 1 || packQty[i] > int64(pk.MaxQuantity) {
			return Purchase{}, unrecognised("pack %s has quantity %d, allowed 1 to %d", ref.Name, packQty[i], pk.MaxQuantity)
		}
		p.Packs[ref.Name] = int(packQty[i])
	}
	return p, nil
}
