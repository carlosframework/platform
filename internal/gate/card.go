package gate

import (
	_ "embed"
	"html/template"
)

//go:embed card.css
var cardCSS string

// CardCSS is the one stylesheet of the pages the edge writes in front of an
// app (card.css). It is inlined into each page, so a page needs no second
// request to a host that may be answering nothing else.
func CardCSS() template.CSS { return template.CSS(cardCSS) }

// The marks at the top of a card, one per kind of answer. Constants of our
// own markup, from Lucide (https://lucide.dev, ISC licence); each sits above
// a heading that says the same thing, so each is hidden from a screen
// reader.
const (
	markOpen = `<div class="mark" aria-hidden="true"><svg viewBox="0 0 24 24">`
	// MarkPrivate is a padlock (Lucide: lock).
	MarkPrivate template.HTML = markOpen + `<rect width="18" height="11" x="3" y="11" rx="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/></svg></div>`
	// MarkAddress is a globe (Lucide: globe): an address with nothing at it
	// yet.
	MarkAddress template.HTML = markOpen + `<circle cx="12" cy="12" r="10"/><path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20"/><path d="M2 12h20"/></svg></div>`
	// MarkOffline is a power sign (Lucide: power): something that is
	// off.
	MarkOffline template.HTML = markOpen + `<path d="M12 2v10"/><path d="M18.4 6.6a9 9 0 1 1-12.77.04"/></svg></div>`
)

// cardFuncs gives this package's page templates the stylesheet and the
// padlock.
var cardFuncs = template.FuncMap{
	"cardCSS": CardCSS,
	"mark":    func() template.HTML { return MarkPrivate },
}
