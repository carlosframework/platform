package console

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// mockupSlot marks where a mockup's own markup goes in the kit's shell.
const mockupSlot = "<!-- MOCKUP CONTENT -->"

// TestConsoleMockupKit writes docs/console-mockup-kit/shell.html (via
// `make console-mockup-kit`, which sets $CONSOLE_MOCKUP_KIT_DIR): a signed-in
// account page rendered through the real templates, every stylesheet
// inlined, and <main> emptied down to the mockupSlot comment. It is skipped
// unless that variable is set; docs/console-mockup-kit/README.md says how to
// use the file.
//
// The fixture is neutral on purpose: account "shop", signed in as
// you@example.com, no apps.
func TestConsoleMockupKit(t *testing.T) {
	dir := os.Getenv("CONSOLE_MOCKUP_KIT_DIR")
	if dir == "" {
		t.Skip("CONSOLE_MOCKUP_KIT_DIR is not set")
	}
	fx := newConsoleFixture(t)
	const id = 4242
	if err := fx.st.CreateAccount(id, accountSqid(id), "shop", "you@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	c, _ := signInAs(t, fx, "you@example.com", "code-mockup-kit")
	status, _, body := get(t, c, fx.ts.URL+"/a/"+accountSqid(id)+"/")
	if status != 200 {
		t.Fatalf("account home = %d:\n%s", status, body)
	}
	shell, err := mockupShell(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shell.html"), []byte(shell), 0o644); err != nil {
		t.Fatal(err)
	}
}

var (
	stylesheetLink = regexp.MustCompile(`<link rel="stylesheet" href="/static/[0-9a-f]+/([^"]+)">`)
	mainContent    = regexp.MustCompile(`(?s)<main>.*</main>`)
	trailingSpace  = regexp.MustCompile(`(?m)[ \t]+$`)
)

// mockupShell turns a rendered console page into the kit's shell: each
// stylesheet link replaced by the file itself, the page's own content in
// <main> replaced by the slot, and the title made generic.
func mockupShell(page string) (string, error) {
	var missing []string
	page = stylesheetLink.ReplaceAllStringFunc(page, func(link string) string {
		name := stylesheetLink.FindStringSubmatch(link)[1]
		a, ok := assets[name]
		if !ok {
			missing = append(missing, name)
			return link
		}
		return "<style>/* " + name + " */\n" + string(a.Body) + "</style>"
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("stylesheets not in the embedded assets: %v", missing)
	}
	if strings.Contains(page, `rel="stylesheet"`) {
		return "", fmt.Errorf("a stylesheet link was left in the page")
	}
	if n := len(mainContent.FindAllStringIndex(page, -1)); n != 1 {
		return "", fmt.Errorf("want one <main>...</main>, found %d", n)
	}
	page = mainContent.ReplaceAllLiteralString(page, "<main>\n"+mockupSlot+"\n</main>")
	// The session's CSRF token changes every run; a fixed one keeps the
	// file's diff to real template changes.
	page = regexp.MustCompile(`name="csrf" value="[^"]*"`).ReplaceAllLiteralString(page, `name="csrf" value="mockup"`)
	page = regexp.MustCompile(`<title>[^<]*</title>`).ReplaceAllLiteralString(page, "<title>Mockup</title>")
	// Stylesheets and templates carry trailing spaces on blank lines; the
	// kit is committed, and `git diff --check` rejects them.
	page = trailingSpace.ReplaceAllString(page, "")
	return page, nil
}
