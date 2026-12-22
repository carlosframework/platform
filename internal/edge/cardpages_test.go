package edge

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/gate"
)

// cardPages is every page the edge writes in front of an app on the shared
// card, by name.
func cardPages(t *testing.T) map[string]string {
	t.Helper()
	const host, password = "shop.example.com", "correct horse"
	hash, err := gate.Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	g := gate.New()
	login := func(r *http.Request) string {
		w := httptest.NewRecorder()
		if g.Admit(w, r, host, hash) {
			t.Fatal("the password gate admitted a request with no password")
		}
		return w.Body.String()
	}
	wrong := httptest.NewRequest(http.MethodPost, "https://"+host+gate.LoginPath, strings.NewReader("password=wrong&next=%2F"))
	wrong.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	signin := func(p gate.SigninPage) string {
		w := httptest.NewRecorder()
		gate.WriteSigninPage(w, httptest.NewRequest(http.MethodGet, "/", nil), http.StatusUnauthorized, p)
		return w.Body.String()
	}
	unreadable := httptest.NewRecorder()
	gate.WriteUnreadableSigninCookie(unreadable, httptest.NewRequest(http.MethodGet, "/", nil))
	private := httptest.NewRecorder()
	devboxPrivate(private)
	return map[string]string{
		"password":   login(httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil)),
		"wrong":      login(wrong),
		"pending":    string(renderPendingPage("")),
		"disabled":   string(disabledPage),
		"offline":    string(linkOfflinePage),
		"private":    private.Body.String(),
		"signin":     signin(gate.SigninPage{Host: "shop.example.com", Start: "/.carlos/signin/start?next=%2F"}),
		"closed":     signin(gate.SigninPage{Host: "a-long-name-for-a-shop.preview.example.com", RecordHost: "shop.example.com"}),
		"unreadable": unreadable.Body.String(),
	}
}

// TestCardPages: every page in front of an app is one card in the shared
// stylesheet, whole and self-contained, and names no product.
func TestCardPages(t *testing.T) {
	for name, body := range cardPages(t) {
		if !strings.Contains(body, string(gate.CardCSS())) {
			t.Errorf("%s: the shared stylesheet is missing or was escaped", name)
		}
		for _, once := range []string{"<main>", "</main>", "<h1", `<div class="mark"`, `name="viewport"`, "</html>"} {
			if n := strings.Count(body, once); n != 1 {
				t.Errorf("%s: %d of %q, want 1", name, n, once)
			}
		}
		for _, no := range []string{"ZgotmplZ", "Carloku", "CARLOS", `src="`, `rel="stylesheet"`} {
			if strings.Contains(strings.ReplaceAll(body, string(gate.CardCSS()), ""), no) {
				t.Errorf("%s: contains %q", name, no)
			}
		}
	}
}

// TestCardPagesWrongPassword: a refused password says so in the card.
func TestCardPagesWrongPassword(t *testing.T) {
	pages := cardPages(t)
	if !strings.Contains(pages["wrong"], `<p class="error" role="alert">`) || strings.Contains(pages["password"], `role="alert"`) {
		t.Error("the alert should show on a refused password and only then")
	}
}

// TestCardPagesPreview writes the pages to $EDGE_CARD_PREVIEW_DIR, for
// looking at in a browser. Skipped unless that is set.
func TestCardPagesPreview(t *testing.T) {
	dir := os.Getenv("EDGE_CARD_PREVIEW_DIR")
	if dir == "" {
		t.Skip("EDGE_CARD_PREVIEW_DIR is not set")
	}
	for name, body := range cardPages(t) {
		if err := os.WriteFile(filepath.Join(dir, name+".html"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
