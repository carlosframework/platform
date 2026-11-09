package fxrate

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// serve answers every GET with status and body, on 127.0.0.1 only.
func serve(t *testing.T, status int, body string) ECB {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method %s, want GET", r.Method)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return ECB{URL: srv.URL, Client: srv.Client()}
}

func daily(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/eurofxref-daily.xml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestECBParsesDaily(t *testing.T) {
	r, err := serve(t, http.StatusOK, daily(t)).Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Day != "2026-11-06" {
		t.Errorf("Day = %q, want 2026-11-06", r.Day)
	}
	want := map[string]float64{"usd": 1.0823, "gbp": 0.8412}
	if len(r.PerEUR) != len(want) {
		t.Errorf("PerEUR = %v, want %v", r.PerEUR, want)
	}
	for c, v := range want {
		if r.PerEUR[c] != v {
			t.Errorf("PerEUR[%s] = %v, want %v", c, r.PerEUR[c], v)
		}
	}
}

func TestECBRefusesBadRates(t *testing.T) {
	good := daily(t)
	withRate := func(rate string) string {
		return strings.Replace(good, "rate='1.0823'", "rate='"+rate+"'", 1)
	}
	noCubes := `<?xml version="1.0" encoding="UTF-8"?>
<gesmes:Envelope xmlns:gesmes="http://www.gesmes.org/xml/2002-08-01" xmlns="http://www.ecb.int/vocabulary/2002-08-01/eurofxref">
	<Cube><Cube time='2026-11-06'></Cube></Cube>
</gesmes:Envelope>`
	big := strings.Replace(good, "<Cube>", "<!--"+strings.Repeat("x", 64<<10)+"--><Cube>", 1)
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"zero rate", 200, withRate("0")},
		{"negative rate", 200, withRate("-1")},
		{"NaN rate", 200, withRate("NaN")},
		{"infinite rate", 200, withRate("+Inf")},
		{"unparsable rate", 200, withRate("abc")},
		{"no time", 200, strings.Replace(good, " time='2026-11-06'", "", 1)},
		{"bad time", 200, strings.Replace(good, "2026-11-06", "6 Nov 2026", 1)},
		{"no cubes", 200, noCubes},
		{"no currency", 200, strings.Replace(good, "currency='USD' ", "", 1)},
		{"status 500", 500, good},
		{"over 64 KiB", 200, big},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := serve(t, c.status, c.body).Latest(context.Background())
			if err == nil {
				t.Fatalf("Latest = %+v, want an error", r)
			}
		})
	}
}
