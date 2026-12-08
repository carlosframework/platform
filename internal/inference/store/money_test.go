package store

import (
	"errors"
	"math"
	"testing"
)

func TestParseDecimal(t *testing.T) {
	accept := map[string]Micro{
		"1":             1_000_000,
		"0.000001":      1,
		"12.5":          12_500_000,
		"1000000":       MaxAmount,
		"0.5":           500_000,
		"999999.999999": MaxAmount - 1,
	}
	for in, want := range accept {
		got, err := ParseDecimal(in)
		if err != nil || got != want {
			t.Errorf("ParseDecimal(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	refuse := []string{
		"0", "-1", "1e3", " 1", "1 ", "1.0000001", "1000000.000001", "", ".", "1.",
		"+1", "-0", "0.000000", ".5", "1,5", "0x10", "١", "1.5.0", "99999999999999999999999",
	}
	for _, in := range refuse {
		if got, err := ParseDecimal(in); !errors.Is(err, ErrAmount) {
			t.Errorf("ParseDecimal(%q) = %d, %v; want ErrAmount", in, got, err)
		}
	}
}

func TestDecimalFormat(t *testing.T) {
	cases := map[Micro]string{
		12_500_000:    "12.500000",
		-1:            "-0.000001",
		0:             "0.000000",
		1:             "0.000001",
		MaxAmount:     "1000000.000000",
		-12_345_678:   "-12.345678",
		math.MinInt64: "-9223372036854.775808",
		math.MaxInt64: "9223372036854.775807",
	}
	for m, want := range cases {
		if got := m.Decimal(); got != want {
			t.Errorf("Micro(%d).Decimal() = %q, want %q", int64(m), got, want)
		}
		if got := FormatMicro(m); got != want {
			t.Errorf("FormatMicro(%d) = %q, want %q", int64(m), got, want)
		}
	}
}

func TestParseMicro(t *testing.T) {
	accept := map[string]Micro{
		"0":         0,
		"-1.5":      -1_500_000,
		"1000000":   MaxAmount,
		"-1000000":  -MaxAmount,
		"-0":        0,
		"12.5":      12_500_000,
		"-0.000001": -1,
	}
	for in, want := range accept {
		got, err := ParseMicro(in)
		if err != nil || got != want {
			t.Errorf("ParseMicro(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	refuse := []string{
		"+1", "--1", "1e3", "1.0000001", "-1000000.000001", "1000000.000001",
		"", "-", ".", "-.", "1.", "-.5", " -1", "- 1", "1-",
	}
	for _, in := range refuse {
		if got, err := ParseMicro(in); !errors.Is(err, ErrAmount) {
			t.Errorf("ParseMicro(%q) = %d, %v; want ErrAmount", in, got, err)
		}
	}
	// Round trip: every formatted amount in range parses back to itself.
	for _, m := range []Micro{0, 1, -1, 999_999, MaxAmount, -MaxAmount, 12_500_000} {
		got, err := ParseMicro(m.Decimal())
		if err != nil || got != m {
			t.Errorf("ParseMicro(%q) = %d, %v; want %d", m.Decimal(), got, err, m)
		}
	}
}
