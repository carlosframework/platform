package changelog

import (
	"reflect"
	"strings"
	"testing"
)

func TestBranchName(t *testing.T) {
	cases := map[string]string{
		"fix/canary-one-label\n\nSquashed from fix/canary-one-label into main.":                  "fix/canary-one-label",
		"deploy-credential: a thing (#229)\n\nSquashed from design-deploy-credential into main.": "design-deploy-credential",
		"Merge branch 'tenant-iso-mail' into main\n\nMail: members can't adopt":                  "tenant-iso-mail",
		"Merge pull request #409 from carlosframework/edge-replica-placements\n\nprovision":      "edge-replica-placements",
		"Merge pull request #12 from someone/feat/nested-name":                                   "feat/nested-name",
		"console: a Database tile on the app Overview":                                           "",
	}
	for msg, want := range cases {
		if got := BranchName(msg); got != want {
			t.Errorf("BranchName(%q) = %q, want %q", msg, got, want)
		}
	}
}

func TestDiscussionRefs(t *testing.T) {
	msg := "console: refuse (#199 stopgap)\n\nSee discussion 207 and amadan #155; also #199 again.\nissue #412 and PR #409."
	got := DiscussionRefs(msg)
	want := []int{155, 199, 207, 409, 412}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DiscussionRefs = %v, want %v", got, want)
	}
	if got := DiscussionRefs("colour #fff and a #1abc anchor"); len(got) != 0 {
		t.Fatalf("DiscussionRefs(hex) = %v, want none", got)
	}
}

const bulletNotes = "carlos v0.24.0 (platform eef3e121, 2026-10-06)\n\n" +
	"- **Canaries have a one-label address, and can be created again.** A canary's host is now `<name>-<app>`. You need this release's CLI.\n" +
	"- **One address, one app.** `carlos instances create` and `carlos canary` are refused when another app holds the host.\n" +
	"  It continues here.\n\n" +
	"**For operators**\n\n" +
	"- **Check every box's secrets key before rolling the boxes.** A box now takes an exec instance only if it can open the config.\n\n" +
	"Verify a download against `SHA256SUMS.txt`; `SHA256SUMS.txt.sig` is the ed25519 signature (base64) over that file.\n"

func TestParseNotesBullets(t *testing.T) {
	n := ParseNotes(bulletNotes)
	if n.Form != "bullets" {
		t.Fatalf("Form = %q", n.Form)
	}
	if len(n.Sections) != 2 || n.Sections[0].Title != "" || n.Sections[1].Title != "For operators" {
		t.Fatalf("sections = %+v", n.Sections)
	}
	b := n.Sections[0].Bullets
	if len(b) != 2 || b[0].Lead != "Canaries have a one-label address, and can be created again." {
		t.Fatalf("bullets = %+v", b)
	}
	if !strings.HasSuffix(b[1].MD, "the host.\nIt continues here.") {
		t.Fatalf("continuation lost: %q", b[1].MD)
	}
	if len(n.Sections[1].Bullets) != 1 {
		t.Fatalf("operator bullets = %+v", n.Sections[1].Bullets)
	}
	for _, s := range n.Sections {
		for _, bl := range s.Bullets {
			if strings.Contains(bl.MD, "Verify a download") {
				t.Fatalf("boilerplate kept: %q", bl.MD)
			}
		}
	}
}

func TestParseNotesOperatorHeadingVariants(t *testing.T) {
	for _, h := range []string{"**Before you roll**", "**Before you roll a console to this release**", "**For operators**"} {
		body := "carlos v0.20.0 (platform 0d2fdd44, 2026-09-23)\n\n- **A.** a.\n\n" + h + "\n\n- **B.** b.\n"
		n := ParseNotes(body)
		if len(n.Sections) != 2 || n.Sections[1].Title != strings.Trim(h, "*") {
			t.Errorf("%s: sections = %+v", h, n.Sections)
		}
	}
}

func TestParseNotesMarkdown(t *testing.T) {
	body := "## carlos deploy — seconds to live\n\nOne command.\n\n```\n## not a heading\n```\n\n### Three things\n\ntext\n\n## Install\n\n- Homebrew: brew install\n\nSHA256SUMS.txt is signed.\n\n## After install\n\nkept\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)\n"
	n := ParseNotes(body)
	if n.Form != "markdown" {
		t.Fatalf("Form = %q", n.Form)
	}
	for _, want := range []string{"#### carlos deploy", "##### Three things", "\n## not a heading\n", "#### After install"} {
		if !strings.Contains(n.MD, want) {
			t.Errorf("markdown lacks %q:\n%s", want, n.MD)
		}
	}
	for _, gone := range []string{"Install", "Homebrew", "SHA256SUMS", "Generated with"} {
		if strings.Contains(n.MD, gone) {
			t.Errorf("markdown kept %q:\n%s", gone, n.MD)
		}
	}
}

func TestParseNotesOneParagraph(t *testing.T) {
	n := ParseNotes("First tagged release of `carlos`. Built from carlosframework/platform @ v0.1.0.\n")
	if n.Form != "markdown" || !strings.HasPrefix(n.MD, "First tagged release") {
		t.Fatalf("notes = %+v", n)
	}
}

func TestParseNotesEmailLikeTextSurvives(t *testing.T) {
	body := "carlos v0.23.0 (platform x, 2026-10-05)\n\n- **Operators.** live for bill@ on Tito's console.\n"
	n := ParseNotes(body)
	if len(n.Sections) != 1 || !strings.Contains(n.Sections[0].Bullets[0].MD, "bill@") {
		t.Fatalf("notes = %+v", n)
	}
}

func TestCLIDocLinks(t *testing.T) {
	headings := map[string]string{
		"carlos db":         "carlos-db",
		"carlos store":      "carlos-store",
		"carlos store scan": "carlos-store-scan",
		"carlos services":   "carlos-services",
	}
	md := "`carlos db pull --app <a>` and `carlos store scan` and `carlos services create --role deploy` and `carlos nope` and `carlos db query`"
	got := CLIDocLinks(md, headings)
	want := []string{"/docs/cli#carlos-db", "/docs/cli#carlos-store-scan", "/docs/cli#carlos-services"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CLIDocLinks = %v, want %v", got, want)
	}
}
