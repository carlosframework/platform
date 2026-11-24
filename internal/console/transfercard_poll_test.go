package console

import (
	"net/http"

	"golang.org/x/net/html"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

// TestTransferCardPollingScript runs the live transfer card's own script,
// as rendered, in node against a fake page (testdata/transfer_card_poll.mjs):
// it polls every 5 s, then every minute to the hour, then every 5 minutes
// while the page is visible, and when it stops (five errors in a row, or a
// lapsed session) it shows the stale notice with its reload link.
func TestTransferCardPollingScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no installed node for the card script")
	}
	tf := newTransferFixture(t)
	c, _ := tf.ownerBrowser(t)
	p := transferCardPurchase(t, tf, PurchaseTransferPending, func(p *DomainPurchase) {
		p.Facts.Registrar, p.Facts.Payment = rPending, pCaptured
	})
	status, _, body := get(t, c, tf.ts.URL+domainPurchaseURL(tf.acct.Sqid, p.ID))
	if status != http.StatusOK {
		t.Fatalf("card: %d", status)
	}
	stale := purchaseElement(t, body, "purchase-stale")
	reload := purchaseElement(t, body, "purchase-reload")
	if text := purchaseText(stale); !strings.Contains(text, transferCardCopy.StaleNote) || !strings.Contains(text, transferCardCopy.Reload) ||
		purchaseAttr(reload, "href") != domainPurchaseURL(tf.acct.Sqid, p.ID) || !hasAttr(stale, "hidden") {
		t.Fatalf("stale notice: %q, reload %q", text, purchaseAttr(reload, "href"))
	}
	_, rest, ok := strings.Cut(body, "<script>\n(function () {\n const endpoint")
	script, _, ok2 := strings.Cut(rest, "</script>")
	if !ok || !ok2 {
		t.Fatal("no card script")
	}
	path := filepath.Join(t.TempDir(), "card.js")
	if err := os.WriteFile(path, []byte("(function () {\n const endpoint"+script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "testdata/transfer_card_poll.mjs", path).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Log(strings.TrimSpace(string(out)))
}
