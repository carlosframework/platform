package docsite

import (
	"strings"
	"testing"
)

// cliFile is the projection of the CLI's command tree, relative to this
// package (package main's TestCLIProjection writes it).
const cliFile = "../../parity/cli.tsv"

// cliPage is the page that must document all of it.
const cliPage = "cli"

// TestTopLevelNamesReadsTheProjection checks the reader before the gate
// that depends on it. A reader that silently returns nothing turns the
// gate below into a test that always passes.
func TestTopLevelNamesReadsTheProjection(t *testing.T) {
	cmds, err := TopLevelNames(cliFile)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(cmds) < 20 {
		t.Fatalf("found %d commands (%v) — the reader is broken, not the docs", len(cmds), cmds)
	}
	for _, want := range []string{"ship", "promote", "deploy", "domains", "logs", "fleets"} {
		if !contains(cmds, want) {
			t.Errorf("reader missed the %q command", want)
		}
	}
	for _, unwanted := range []string{"-h", "--help", ""} {
		if contains(cmds, unwanted) {
			t.Errorf("reader kept %q, which is not a command", unwanted)
		}
	}
	for _, c := range cmds {
		if strings.HasPrefix(c, "__") {
			t.Errorf("reader kept the internal word %q", c)
		}
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// TestCLICommandsAreDocumented is the gate. It reads the command tree's
// projection rather than the usage text on purpose: usage text is prose
// someone can forget to update, so gating against it would only prove
// the docs match a second copy of the docs. The tree is the CLI.
//
// It asks for a HEADING, not a substring of the body, and that is not
// a stylistic preference. A substring check is defeated by prefixes:
// "route" is a prefix of "routes", so the literal text "carlos routes"
// anywhere on the page satisfies a Contains check for "route" — the
// whole `### carlos route` section can be deleted with every test
// still green (a reviewer did exactly that, 2026-08-25). The same
// check also counts a mention inside another command's example fence,
// or in a link, as documentation. A heading is the thing a reader can
// actually land on, and `#carlos-route` and `#carlos-routes` are
// distinct anchors. Do not "simplify" this back to Contains.
func TestCLICommandsAreDocumented(t *testing.T) {
	site, err := Load(root)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	page, ok := site.BySlug[cliPage]
	if !ok {
		t.Fatalf("no %s page — every command has to be documented somewhere", cliPage)
	}
	cmds, err := TopLevelNames(cliFile)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for _, cmd := range cmds {
		if !hasAnchor(page, Anchor("carlos "+cmd)) {
			t.Errorf("%s.md has no heading for %q (expected a heading anchoring #%s)",
				cliPage, cmd, Anchor("carlos "+cmd))
		}
	}
}

// TestManagedFleetVerbsAreDocumented holds the managed fleet sub-verbs to
// the same heading rule: the projection gate above reads top-level words
// only, and a member removing a box lands on its own section.
func TestManagedFleetVerbsAreDocumented(t *testing.T) {
	site, err := Load(root)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	page := site.BySlug[cliPage]
	for _, cmd := range []string{"fleets boxes add", "fleets boxes remove", "fleets remove", "system managed-fleets confirm-gone"} {
		if !hasAnchor(page, Anchor("carlos "+cmd)) {
			t.Errorf("%s.md has no heading for %q", cliPage, cmd)
		}
	}
}
