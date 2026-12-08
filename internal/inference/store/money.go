package store

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strings"
)

// Micro is an amount of money in micro-units (one millionth of a major
// unit) of whatever currency the row it sits in names. Money is never a
// float (§8.2).
type Micro int64

// MaxAmount is the largest amount any money string may name: 1,000,000
// major units.
const MaxAmount Micro = 1_000_000_000_000

// ErrAmount is every refusal of a money string. The input is never copied
// into the error: amounts arrive in request bodies, and no log line may
// carry a body byte (§17).
var ErrAmount = errors.New("inference: not an amount")

const (
	microPerUnit = 1_000_000
	maxPlaces    = 6
)

// Balance is an account's currency and what it can still spend.
type Balance struct {
	Currency  string
	Available Micro
}

// ParseMicro reads a decimal string in major units: an optional leading
// "-", one or more ASCII digits, then optionally "." and one to six
// digits. No "+", exponent, space, bare "." or trailing "." is accepted,
// and |m| <= MaxAmount. It is the one money parser; ParseDecimal narrows
// it.
func ParseMicro(s string) (Micro, error) {
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	whole, frac, hasDot := strings.Cut(s, ".")
	switch {
	case whole == "" || !allDigits(whole):
		return 0, fmt.Errorf("%w: want digits before any point", ErrAmount)
	case hasDot && (frac == "" || !allDigits(frac)):
		return 0, fmt.Errorf("%w: want digits after the point", ErrAmount)
	case len(frac) > maxPlaces:
		return 0, fmt.Errorf("%w: more than six decimal places", ErrAmount)
	}
	// The whole part is bounded digit by digit, so no number of digits
	// can overflow int64 before the range check.
	var units int64
	for i := 0; i < len(whole); i++ {
		units = units*10 + int64(whole[i]-'0')
		if units > int64(MaxAmount/microPerUnit) {
			return 0, fmt.Errorf("%w: over the maximum", ErrAmount)
		}
	}
	var micros int64
	for i := 0; i < maxPlaces; i++ {
		micros *= 10
		if i < len(frac) {
			micros += int64(frac[i] - '0')
		}
	}
	m := Micro(units*microPerUnit + micros)
	if m > MaxAmount {
		return 0, fmt.Errorf("%w: over the maximum", ErrAmount)
	}
	if neg {
		m = -m
	}
	return m, nil
}

// ParseDecimal is ParseMicro for an amount a caller asks for (a grant's
// cap): no sign, and 0 < m <= MaxAmount.
func ParseDecimal(s string) (Micro, error) {
	m, err := ParseMicro(s)
	if err != nil {
		return 0, err
	}
	if m <= 0 {
		return 0, fmt.Errorf("%w: must be more than zero", ErrAmount)
	}
	return m, nil
}

// Decimal writes m in major units with exactly six places, "-" first when
// negative: 12_500_000 is "12.500000".
func (m Micro) Decimal() string {
	u := uint64(m)
	sign := ""
	if m < 0 {
		sign = "-"
		u = -u // two's complement, so math.MinInt64 is exact too
	}
	return fmt.Sprintf("%s%d.%06d", sign, u/microPerUnit, u%microPerUnit)
}

// FormatMicro is m.Decimal(), the name plan 4 calls.
func FormatMicro(m Micro) string { return m.Decimal() }

// PriceSnapshot is an alias's prices taken when a hold opens: the sell
// prices in the account's currency and the vendor's in USD, each in
// micro-units per 1M tokens. The hold and its settlement carry it, so a
// price change never reprices a request in flight.
type PriceSnapshot struct {
	Version                                      string
	Input, CachedInput, Output                   Micro // sell, per 1M tokens, account currency
	VendorVersion                                string
	VendorInput, VendorCachedInput, VendorOutput Micro // USD per 1M tokens
}

// Usage is a vendor's usage object in tokens. Output includes Reasoning,
// as vendors report it; Reasoning is recorded, never charged again.
type Usage struct{ Input, CachedInput, Output, Reasoning int64 }

// tokensPerPriceUnit is the token count a price is quoted for.
const tokensPerPriceUnit = 1_000_000

// errOverflow is HoldAmount or Charge past what an int64 of micro-units
// holds.
var errOverflow = errors.New("inference store: amount out of range")

// HoldAmount is §8.3's worst case, rounded up once to the micro-unit:
// estInput x Input + maxOutput x Output, per 1M tokens. It is computed in
// 128 bits, so a result that does not fit is an error, never a wrap.
func HoldAmount(estInput, maxOutput int64, p PriceSnapshot) (Micro, error) {
	if estInput < 0 || maxOutput < 0 || p.Input < 0 || p.Output < 0 {
		return 0, errors.New("inference store: hold amount: negative tokens or price")
	}
	return perMillionCeil(estInput, int64(p.Input), maxOutput, int64(p.Output), 0, 0)
}

// Charge is a settlement's charge in the account's currency and the
// vendor's cost in USD for u (§8.4). Cached input is charged at the cached
// price, the rest of the input (never below zero) at the input price, and
// Output, which already includes Reasoning, at the output price. Each
// amount is rounded up once, so a charge is never under the price.
func Charge(p PriceSnapshot, u Usage) (charge, vendorUSD Micro, err error) {
	if u.Input < 0 || u.CachedInput < 0 || u.Output < 0 || u.Reasoning < 0 {
		return 0, 0, errors.New("inference store: charge: negative token count")
	}
	if p.Input < 0 || p.CachedInput < 0 || p.Output < 0 ||
		p.VendorInput < 0 || p.VendorCachedInput < 0 || p.VendorOutput < 0 {
		return 0, 0, errors.New("inference store: charge: negative price")
	}
	uncached := max(u.Input-u.CachedInput, 0)
	charge, err = perMillionCeil(uncached, int64(p.Input), u.CachedInput, int64(p.CachedInput), u.Output, int64(p.Output))
	if err != nil {
		return 0, 0, err
	}
	vendorUSD, err = perMillionCeil(uncached, int64(p.VendorInput), u.CachedInput, int64(p.VendorCachedInput),
		u.Output, int64(p.VendorOutput))
	if err != nil {
		return 0, 0, err
	}
	return charge, vendorUSD, nil
}

// perMillionCeil is ceil((a1*b1 + a2*b2 + a3*b3) / 1e6) for non-negative
// int64 operands, in 128-bit arithmetic. Each product is below 2^126, so
// the sum of three and the rounding addend cannot carry out of 128 bits;
// the carry is checked anyway. A quotient above MaxInt64 is errOverflow.
func perMillionCeil(a1, b1, a2, b2, a3, b3 int64) (Micro, error) {
	var hi, lo uint64
	for _, t := range [3][2]int64{{a1, b1}, {a2, b2}, {a3, b3}} {
		ph, pl := bits.Mul64(uint64(t[0]), uint64(t[1]))
		var c uint64
		lo, c = bits.Add64(lo, pl, 0)
		hi, c = bits.Add64(hi, ph, c)
		if c != 0 {
			return 0, errOverflow
		}
	}
	var c uint64
	lo, c = bits.Add64(lo, tokensPerPriceUnit-1, 0)
	hi, c = bits.Add64(hi, 0, c)
	if c != 0 || hi >= tokensPerPriceUnit { // bits.Div64 needs hi < divisor
		return 0, errOverflow
	}
	q, _ := bits.Div64(hi, lo, tokensPerPriceUnit)
	if q > math.MaxInt64 {
		return 0, errOverflow
	}
	return Micro(q), nil
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
