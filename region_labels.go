package main

import (
	"unicode"
	"unicode/utf8"
)

// The region labels (spec docs/superpowers/specs/2026-10-25-region-labels-design.md,
// §5 surfaces 15 to 30): the CLI prints the label the console sends,
// "London (UK)", and what it printed before when the console sends none.

// placeMaxBytes bounds a label the CLI will print: a city, a code and a
// move phrase fit many times over.
const placeMaxBytes = 128

// cleanPlace is a label the console sent, fit to print: cleanConsoleText
// at placeMaxBytes.
func cleanPlace(s string) string { return cleanConsoleText(s, placeMaxBytes) }

// cleanConsoleText is text the console sent, fit to print: valid UTF-8, at
// most max bytes, every rune printable (no control characters, escapes or
// bidi overrides). Anything else is "", and the caller prints its fallback.
func cleanConsoleText(s string, max int) string {
	if s == "" || len(s) > max || !utf8.ValidString(s) {
		return ""
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return ""
		}
	}
	return s
}

// placeOr is the one rule every surface follows: the console's label when
// it sent one fit to print, else exactly what the surface printed before.
func placeOr(label, fallback string) string {
	if p := cleanPlace(label); p != "" {
		return p
	}
	return fallback
}
