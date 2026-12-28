package console

import (
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/plans"
)

// boxesView is the Billing page's Boxes section. It is built from what the
// console stored: a page view makes no provider request.
type boxesView struct {
	Lede   string   // what a box is, for an account that has none
	States []string // what is going on with the ones it has
	Sizes  []boxSizeView
	Button string
	// CanStop is whether an owner can stop paying now, and Stop what that
	// does, "" for boxes nobody pays for already.
	CanStop bool
	Stop    string
}

type boxSizeView struct {
	Name, Label, About, Price, Use string
	Form                           bool // an owner can buy this size now
	Value, Min, Max                int
}

// boxesViewFor is the section, nil for an account that neither has boxes nor
// can buy any.
func (s *Server) boxesViewFor(ctx context.Context, acct *Account, in billingPageInput) (*boxesView, error) {
	prices := s.billing.cfg.Boxes
	if prices == nil || in.Exempt {
		return nil, nil
	}
	box, err := s.store.BoxBilling(ctx, acct.ID)
	if err != nil {
		return nil, err
	}
	intent, err := s.store.CheckoutIntentOf(acct.ID, billing.RoleBoxes)
	if err != nil {
		return nil, err
	}
	paying := intent != nil && !intentTerminal(intent)
	// A first payment that failed leaves a subscription behind for as long as
	// its payment page is open. It pays for nothing, and buying again replaces
	// both, so until then the account is one that is still buying.
	live := box != nil && box.Live && !(box.Unfinished && paying)
	ended := box.ended()
	// Nothing can be bought until a purchase is settled, one on a subscription
	// that has ended since too (refuseBoxOpsLocked). A stop is settled by the
	// next purchase itself (finishBoxStopLocked).
	var op *billingOp
	if box != nil {
		if op, err = s.store.OutstandingOp(box.Subscription); err != nil {
			return nil, err
		}
		if op != nil && !live && op.Kind != opBoxes {
			op = nil
		}
	}
	if !live {
		box = &boxBilling{}
	}
	snap, err := s.managedSnapshot(ctx)
	if err != nil {
		log.Printf("console: billing page %s: managed fleet settings: %v", acct.Sqid, err)
		snap = managedConfigSnapshot{} // nothing on sale
	}
	sale := map[string]bool{}
	for size := range prices.Sizes {
		sale[size] = s.boxSaleRefusal(acct, in.Billing, snap, size) == nil
	}
	onSale := slices.Contains(slices.Collect(maps.Values(sale)), true)
	if !live && (!onSale || !in.Owner) {
		return nil, nil
	}
	used, err := managedPlacesUsed(ctx, s.store.db, acct.Sqid)
	if err != nil {
		return nil, err
	}

	v := &boxesView{Button: billingCopy["boxes.change"]}
	waiting := op != nil || box.PendingUpdate || box.Unfinished || box.Collecting && box.PeriodPaid
	acting := in.Owner && in.Ready && !in.Retiring
	buying := acting && len(in.Problems) == 0 && !waiting && (!live || box.PeriodPaid && !box.CancelAtPeriodEnd)
	if !live {
		v.Lede, v.Button = billingCopy["boxes.lede"], billingCopy["boxes.buy"]
		inUse := 0
		for _, n := range used {
			inUse += n
		}
		if ended && inUse > 0 {
			v.Lede, v.States = "", append(v.States, billingCopy["boxes.state_ended"])
		}
		if waiting {
			v.States = append(v.States, billingCopy["boxes.state_waiting"])
		} else if paying {
			for _, size := range heldPacks(intent.Packs) {
				v.States = append(v.States, fmt.Sprintf(billingCopy["boxes.state_open"], intent.Packs[size], boxCount(intent.Packs[size], size)))
			}
		}
	} else {
		v.States = boxStates(box, in, waiting, onSale)
	}
	total := 0
	for _, n := range box.Places {
		total += n
	}
	currency := box.Currency
	if currency == "" && in.Billing != nil {
		currency = in.Billing.Currency
	}
	// Cheapest first, as the plans are.
	sizes := slices.SortedFunc(maps.Keys(prices.Sizes), func(a, b string) int {
		if d := prices.Sizes[a][currency].Amount - prices.Sizes[b][currency].Amount; d != 0 {
			return int(d)
		}
		return strings.Compare(a, b)
	})
	for _, size := range sizes {
		paid := box.Places[size]
		if !sale[size] && paid == 0 && used[size] == 0 {
			continue
		}
		row := boxSizeView{Name: size, Label: plans.Capitalise(size), About: prices.About[size], Use: billingCopy["boxes.use_none"],
			Price: fmt.Sprintf(billingCopy["boxes.price"], plans.FormatMinor(currency, prices.Sizes[size][currency].Amount)),
			Value: max(paid, 0), Min: paid, Max: snap.accountLimit() - (total - paid)}
		if paid > 0 || used[size] > 0 {
			row.Use = fmt.Sprintf(billingCopy["boxes.use"], used[size], paid)
		}
		if !live {
			if used[size] > 0 {
				row.Use = fmt.Sprintf(billingCopy["boxes.use_unpaid"], used[size])
			}
			row.Value, row.Min = max(1, min(used[size], row.Max)), 1
		} else if slices.Contains(box.Earlier, size) {
			row.Price = "" // what it was sold at, which isn't today's price
		}
		row.Form = buying && sale[size] && row.Max > paid
		v.Sizes = append(v.Sizes, row)
	}
	v.CanStop = live && acting && !waiting && !box.CancelAtPeriodEnd
	if v.CanStop && !box.ended() {
		v.Stop = fmt.Sprintf(billingCopy[monthKey("boxes.stop_hint", box.PeriodPaid)], billingDate(box.PeriodEnd))
		names, err := s.managedBoxNames(ctx, acct.Sqid)
		if err != nil {
			return nil, err
		}
		if names != "" {
			v.Stop += " " + fmt.Sprintf(billingCopy["boxes.stop_names"], names)
		}
	}
	return v, nil
}

// boxStates is what an owner or member should know about the boxes the
// account pays for, the most pressing first.
func boxStates(box *boxBilling, in billingPageInput, waiting, onSale bool) []string {
	var out []string
	switch {
	case box.ended():
		return append(out, billingCopy["boxes.state_lapsed"])
	case waiting:
		out = append(out, billingCopy["boxes.state_waiting"])
	case !box.PeriodPaid:
		out = append(out, billingCopy["boxes.state_unpaid"])
	}
	noPlan := in.Billing == nil || in.Billing.State != billing.StatePaid
	switch {
	case box.CancelAtPeriodEnd:
		return append(out, fmt.Sprintf(billingCopy[monthKey("boxes.state_ending", box.PeriodPaid)], billingDate(box.PeriodEnd)))
	case noPlan:
		out = append(out, billingCopy["boxes.state_no_plan"])
	case !onSale:
		out = append(out, billingCopy["boxes.state_off"])
	}
	if box.PeriodPaid {
		out = append(out, fmt.Sprintf(billingCopy["boxes.renews"], billingDate(box.PeriodEnd)))
	}
	return out
}

// monthKey is the copy key for what ends with the month: key itself, or its
// "_retrying" twin while the month's payment is still being retried, when
// nothing can be promised until the month's end.
func monthKey(key string, paid bool) string {
	if paid {
		return key
	}
	return key + "_retrying"
}

// managedBoxNames is the account's boxes as "fleet/box-1, ...".
func (s *Server) managedBoxNames(ctx context.Context, account string) (string, error) {
	boxes, err := managedPlacedBoxes(ctx, s.store.db, account)
	return boxNames(boxes), err
}

func boxNames(boxes []managedBox) string {
	names := make([]string, 0, len(boxes))
	for _, b := range boxes {
		names = append(names, b.Fleet+"/"+b.Label)
	}
	return strings.Join(names, ", ")
}
