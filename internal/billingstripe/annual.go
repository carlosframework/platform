package billingstripe

import "math"

// annualOf is what the subscription will charge for its next year: every
// item's unit amount times its quantity, less each subscription discount
// that still applies at the next renewal, before tax, in minor units of the
// subscription's currency. Prices here are yearly, so one renewal is one
// year. Discounts apply in the order listed, each to the subtotal the ones
// before it left (a percentage of that subtotal, or a fixed amount), and
// the subtotal never goes below 0.
//
// known is false, and amount 0, whenever the read does not show the whole
// answer: more items than were sent, an item with no unit amount, with
// discounts of its own or whose price does not recur yearly, a "once" discount still attached (whether it is
// spent is not in the read), a coupon limited to some products, a fixed
// amount off in another currency, or a coupon whose amount is not known.
func annualOf(s *Subscription) (amount int64, known bool) {
	if s.ItemsHasMore {
		return 0, false
	}
	var gross int64
	for _, it := range s.Items {
		if it.UnitAmount == nil || it.HasDiscounts || it.Interval != "year" {
			return 0, false
		}
		gross += *it.UnitAmount * it.Quantity
	}
	total := gross
	for _, d := range s.Discounts {
		c := d.Coupon
		switch c.Duration {
		case "forever":
		case "repeating":
			if d.End.IsZero() {
				return 0, false // a repeating discount always has an end
			}
			if !d.End.After(s.CurrentPeriodEnd) {
				continue // over before the next renewal
			}
		case "once":
			return 0, false
		default:
			return 0, false
		}
		if len(c.AppliesToProducts) > 0 {
			return 0, false
		}
		switch {
		case c.PercentOff != nil:
			total -= int64(math.Round(float64(total) * *c.PercentOff / 100))
		case c.AmountOff != nil:
			if c.Currency != s.Currency {
				return 0, false
			}
			total -= *c.AmountOff
		default:
			return 0, false
		}
		total = max(total, 0)
	}
	return total, true
}
