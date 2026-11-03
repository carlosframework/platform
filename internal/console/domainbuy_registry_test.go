package console

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registrar/openprovider"
)

func TestPurchaseRegistryErrors(t *testing.T) {
	for _, code := range []int{399, 309, 19010} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f := newPurchaseFixture(t)
			const message = "Nameserver creation or update failed: Parent domain does not exist for host"
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/auth/login" {
					fmt.Fprint(w, `{"code":0,"data":{"token":"test-token"}}`)
					return
				}
				fmt.Fprintf(w, `{"code":%d,"desc":%q}`, code, message)
			}))
			defer ts.Close()
			reg, err := openprovider.New(openprovider.Config{BaseURL: ts.URL + "/v1", Username: "test-user", Password: "test-pass", HTTP: ts.Client()})
			if err != nil {
				t.Fatal(err)
			}
			f.srv.cfg.Registrar = reg
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			alerts := 0
			pageDomainPurchase = func(context.Context, string, string, string) error { alerts++; return nil }
			for i := 0; i < 2; i++ {
				_, _, ref := startQuotedPurchase(f.srv, context.Background(), f.acct, "kass", "shop.com", purchaseContact(), "buyer@example.test")
				if ref == nil || ref.Msg != domainBuyCopy["unavailable"] {
					t.Fatalf("refusal: %+v", ref)
				}
			}
			if !strings.Contains(logs.String(), message) {
				t.Fatalf("missing registry message: %s", logs.String())
			}
			if code != 399 && alerts != 1 {
				t.Fatalf("alerts=%d", alerts)
			}
		})
	}
}
