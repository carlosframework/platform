// Package minorunits is how many decimals a currency's amounts carry,
// shared by the CLI and the console: Stripe counts most currencies in
// hundredths and a few in whole units. It imports nothing of the
// platform's, so the CLI can use it without reaching anything else.
package minorunits

import "strings"

// zeroDecimalCurrencies are the currencies whose minor unit is the whole
// unit (Stripe's zero-decimal list): 1200 jpy is ¥1,200, not 12.00.
var zeroDecimalCurrencies = map[string]bool{
	"bif": true, "clp": true, "djf": true, "gnf": true, "jpy": true, "kmf": true, "krw": true, "mga": true,
	"pyg": true, "rwf": true, "ugx": true, "vnd": true, "vuv": true, "xaf": true, "xof": true, "xpf": true,
}

// ZeroDecimal reports whether currency (any case) counts its amounts in
// whole units: its minor unit is the unit itself, so an amount of 1200 is
// 1,200, not 12.00. Every other currency has two decimals.
func ZeroDecimal(currency string) bool { return zeroDecimalCurrencies[strings.ToLower(currency)] }
