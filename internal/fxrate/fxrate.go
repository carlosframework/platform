// Package fxrate reads daily euro reference rates. The console converts
// the money record's other currencies to euros with them, on read only;
// the ECB's XML stays in this package, behind Source.
package fxrate

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Rates is one day's set of reference rates.
type Rates struct {
	// Day is the publisher's date for the set, "2006-01-02".
	Day string
	// PerEUR maps a lower-case currency code to its units per euro.
	PerEUR map[string]float64
}

// Source gives the newest published set of rates.
type Source interface {
	Latest(ctx context.Context) (Rates, error)
}

// ECBDailyURL is the European Central Bank's daily reference rates.
const ECBDailyURL = "https://www.ecb.europa.eu/stats/eurofxref/eurofxref-daily.xml"

// ecbMaxBody is the most of a response Latest reads; the real file is
// under 2 KiB.
const ecbMaxBody = 64 << 10

// ecbTimeout is the default client's timeout.
const ecbTimeout = 20 * time.Second

// ECB reads the European Central Bank's daily reference rates from URL.
type ECB struct {
	URL string
	// Client is the HTTP client; nil is one with a 20 s timeout.
	Client *http.Client
}

// ecbEnvelope is the shape of eurofxref-daily.xml: Cube/Cube[@time]/
// Cube[@currency,@rate]. Element names match in any namespace.
type ecbEnvelope struct {
	Days []struct {
		Time  string `xml:"time,attr"`
		Rates []struct {
			Currency string `xml:"currency,attr"`
			Rate     string `xml:"rate,attr"`
		} `xml:"Cube"`
	} `xml:"Cube>Cube"`
}

// Latest fetches and parses the daily set. It refuses a status other than
// 200, a body over 64 KiB, a missing or unparsable date, an empty set, and
// any rate that is not a positive finite number.
func (e ECB) Latest(ctx context.Context) (Rates, error) {
	client := e.Client
	if client == nil {
		client = &http.Client{Timeout: ecbTimeout}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.URL, nil)
	if err != nil {
		return Rates{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return Rates{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Rates{}, fmt.Errorf("ecb rates: status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ecbMaxBody+1))
	if err != nil {
		return Rates{}, fmt.Errorf("ecb rates: reading: %w", err)
	}
	if len(body) > ecbMaxBody {
		return Rates{}, fmt.Errorf("ecb rates: body over %d bytes", ecbMaxBody)
	}
	return parseECB(body)
}

func parseECB(body []byte) (Rates, error) {
	var env ecbEnvelope
	if err := xml.Unmarshal(body, &env); err != nil {
		return Rates{}, fmt.Errorf("ecb rates: %w", err)
	}
	if len(env.Days) != 1 {
		return Rates{}, fmt.Errorf("ecb rates: %d dated sets, want 1", len(env.Days))
	}
	d := env.Days[0]
	day, err := time.Parse(time.DateOnly, strings.TrimSpace(d.Time))
	if err != nil {
		return Rates{}, fmt.Errorf("ecb rates: date %q: %w", d.Time, err)
	}
	if len(d.Rates) == 0 {
		return Rates{}, errors.New("ecb rates: no rates")
	}
	out := Rates{Day: day.Format(time.DateOnly), PerEUR: make(map[string]float64, len(d.Rates))}
	for _, r := range d.Rates {
		code := strings.ToLower(strings.TrimSpace(r.Currency))
		if len(code) != 3 {
			return Rates{}, fmt.Errorf("ecb rates: currency %q", r.Currency)
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(r.Rate), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return Rates{}, fmt.Errorf("ecb rates: %s rate %q is not a positive number", code, r.Rate)
		}
		if _, dup := out.PerEUR[code]; dup {
			return Rates{}, fmt.Errorf("ecb rates: %s listed twice", code)
		}
		out.PerEUR[code] = v
	}
	return out, nil
}
