package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDomainsBuySaysAndConfirmsPublicWhois(t *testing.T) {
	for _, public := range []bool{false, true} {
		var sent map[string]any
		mux := http.NewServeMux()
		mux.HandleFunc("POST "+buyTestPath+"/check", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"domain":"shop.com","available":true,"price":1299,"currency":"eur","public_whois":%v}`, public)
		})
		mux.HandleFunc("GET "+buyTestPath+"/contacts", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"contacts":[]}`) })
		mux.HandleFunc("POST "+buyTestPath+"/purchases", func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Error(err)
			}
			fmt.Fprint(w, `{"id":"p1","checkout_url":"https://checkout.example.test/1","domain":"shop.com","app":"kass"}`)
		})
		ts := httptest.NewServer(mux)
		var out bytes.Buffer
		o := buyTestOptions(&out)
		o.noWait = true
		err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "kass", o)
		ts.Close()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), domainsBuyCopy["publicWhois"]) != public || (sent["public_whois"] == true) != public {
			t.Fatalf("public=%v sent=%v out=%s", public, sent, out.String())
		}
	}
}
