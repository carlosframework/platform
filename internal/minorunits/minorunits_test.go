package minorunits

import "testing"

func TestZeroDecimal(t *testing.T) {
	for c, want := range map[string]bool{"jpy": true, "JPY": true, "krw": true, "usd": false, "eur": false, "gbp": false, "chf": false, "": false} {
		if got := ZeroDecimal(c); got != want {
			t.Errorf("ZeroDecimal(%q) = %v, want %v", c, got, want)
		}
	}
}
