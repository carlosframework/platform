package edge

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	// The two buckets an app has on each box, in jobs a second and in burst,
	// unless the box sets others (ImageRatesFrom). Anonymous traffic empties
	// the unsigned one, never the signed one.
	imageUnsignedRate  = 2
	imageUnsignedBurst = 10
	imageSignedRate    = 5
	imageSignedBurst   = 20

	// imageMaxRate is the most a box may set either number to.
	imageMaxRate = 1000
)

// ImageRate is how fast one app may start image jobs on a box: PerSecond of
// them, and Burst at once.
type ImageRate struct{ PerSecond, Burst int }

func (r ImageRate) String() string { return fmt.Sprintf("%d/%d", r.PerSecond, r.Burst) }

func (r ImageRate) valid() bool {
	return r.PerSecond >= 1 && r.PerSecond <= r.Burst && r.Burst <= imageMaxRate
}

// ImageRates are the rates of an app's two buckets. One that is not valid,
// the zero one included, means its default.
type ImageRates struct{ Unsigned, Signed ImageRate }

func (r ImageRates) orDefaults() ImageRates {
	if !r.Unsigned.valid() {
		r.Unsigned = ImageRate{imageUnsignedRate, imageUnsignedBurst}
	}
	if !r.Signed.valid() {
		r.Signed = ImageRate{imageSignedRate, imageSignedBurst}
	}
	return r
}

func (r ImageRates) limits(signed bool) (rate, burst float64) {
	of := r.orDefaults()
	if signed {
		return float64(of.Signed.PerSecond), float64(of.Signed.Burst)
	}
	return float64(of.Unsigned.PerSecond), float64(of.Unsigned.Burst)
}

// ImageRatesFrom is the rates a box sets (spec §9): CARLOS_IMAGE_RATE_UNSIGNED
// and CARLOS_IMAGE_RATE_SIGNED, each "<jobs a second>/<burst>". One that is
// not set has its default. So has one that cannot be read, and bad then has a
// line that names it and says what is used.
func ImageRatesFrom(getenv func(string) string) (rates ImageRates, bad []string) {
	const unsigned, signed = "CARLOS_IMAGE_RATE_UNSIGNED", "CARLOS_IMAGE_RATE_SIGNED"
	var unsignedOK, signedOK bool
	rates.Unsigned, unsignedOK = parseImageRate(getenv(unsigned))
	rates.Signed, signedOK = parseImageRate(getenv(signed))
	rates = rates.orDefaults()
	const form = "%s is not <a second>/<burst>, two whole numbers from 1 to %d with the burst at least the rate; using %s"
	if !unsignedOK {
		bad = append(bad, fmt.Sprintf(form, unsigned, imageMaxRate, rates.Unsigned))
	}
	if !signedOK {
		bad = append(bad, fmt.Sprintf(form, signed, imageMaxRate, rates.Signed))
	}
	return rates, bad
}

// parseImageRate reads one setting. Nothing set is ok, and the zero rate.
func parseImageRate(s string) (r ImageRate, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return ImageRate{}, true
	}
	if strings.ContainsFunc(s, func(c rune) bool { return c != '/' && (c < '0' || c > '9') }) {
		return ImageRate{}, false // Atoi takes a leading "+"
	}
	rate, burst, _ := strings.Cut(s, "/")
	var err1, err2 error
	r.PerSecond, err1 = strconv.Atoi(rate)
	r.Burst, err2 = strconv.Atoi(burst)
	if err1 != nil || err2 != nil || !r.valid() {
		return ImageRate{}, false
	}
	return r, true
}
