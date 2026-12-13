// The console's icon set — every piece of interface chrome, one file. This
// is the server-side twin of Eleven's web/static/icons.js: static, in-code
// SVG strings in the Lucide idiom (24×24 viewBox, currentColor, stroke, round
// caps and joins), inlined into the page at render time.
//
// Vendored, never a CDN. The console has the same hard constraint as the
// fleet status page — no build step, no JavaScript framework, and no external
// request, ever. A <script src> or <link href> at some icon host would be a
// second origin the console cannot vouch for, cannot cache-control, and
// cannot serve when it is offline. Inlining the paths is the only option, so
// the paths live here.
//
// Icons are vendored from Lucide — https://lucide.dev — used under the ISC
// licence:
//
//	Copyright (c) for portions of Lucide are held by Cole Bemis 2013-2022 as
//	part of Feather (MIT). All other copyright (c) for Lucide are held by
//	Lucide Contributors 2022.
//
//	Permission to use, copy, modify, and/or distribute this software for any
//	purpose with or without fee is hereby granted, provided that the above
//	copyright notice and this permission notice appear in all copies. THE
//	SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES WITH
//	REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
//	MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
//	ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
//	WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
//	ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
//	OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
//
// Emoji policy, inherited from Eleven's docs/icons.md: emoji are CONTENT — a
// mark a person or a model chose, like the footer's factor-X disclosure — and
// never chrome. Interface furniture uses these icons. Adding one = paste the
// Lucide SVG's paths in below, keep the (Lucide: <slug>) comment, register it
// in the icons map, use it as {{icon "<slug>"}}.
//
// Each icon carries aria-hidden="true" because every one of them sits beside
// its own text label — the label is the accessible name, and a second one
// from the icon would only be read out twice. An icon used as the ONLY label
// must not use these constants bare: give its button or link an aria-label.
package console

import "html/template"

// template.HTML is used HERE AND ONLY HERE in the console, and this is why it
// is safe here and nowhere else: every string in this file is a compile-time
// constant of our own markup. No user input, no bucket object, no registry
// row, nothing derived from a request is ever concatenated into one. Anything
// from those sources must stay a plain string so html/template escapes it —
// a review in this repo has already flagged template.HTML on bucket-derived
// text as a Critical finding, and that judgement stands.
const (
	iconExternalLink template.HTML = iconOpen + `<path d="M15 3h6v6"/><path d="M10 14 21 3"/><path d="M21 14v5a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5"/></svg>`
	// iconOpen is the shared opening tag: no width or height, so the icon
	// sizes from the CSS .icon rule (1em) and tracks the text beside it.
	iconOpen = `<svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" ` +
		`stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">`

	// The account switcher's disclosure caret (Lucide: chevron-down).
	iconChevronDown template.HTML = iconOpen + `<path d="m6 9 6 6 6-6"/></svg>`

	// The switcher menu's mark on the account you are currently in
	// (Lucide: check).
	iconCheck template.HTML = iconOpen + `<path d="M20 6 9 17l-5-5"/></svg>`

	// (Lucide: star)
	iconStar template.HTML = iconOpen + `<path d="M11.525 2.295a.53.53 0 0 1 .95 0l2.31 4.679a2.123 2.123 0 0 0 1.595 1.16l5.166.756a.53.53 0 0 1 .294.904l-3.736 3.638a2.123 2.123 0 0 0-.611 1.878l.882 5.14a.53.53 0 0 1-.771.56l-4.618-2.428a2.122 2.122 0 0 0-1.973 0L6.396 21.01a.53.53 0 0 1-.77-.56l.881-5.139a2.123 2.123 0 0 0-.611-1.879L2.16 9.795a.53.53 0 0 1 .294-.906l5.165-.755a2.123 2.123 0 0 0 1.597-1.16z"/></svg>`

	// "New account", in the same column the check sits in (Lucide: plus).
	iconPlus template.HTML = iconOpen + `<path d="M5 12h14"/><path d="M12 5v14"/></svg>`

	// The step between two rungs of the ladder. It points DOWN because the
	// ladder is drawn the way the spec draws it — canary at the top, stable
	// at the foot — so the arrow follows the page, not the metaphor
	// (Lucide: arrow-down).
	iconArrowDown template.HTML = iconOpen + `<path d="M12 5v14"/><path d="m19 12-7 7-7-7"/></svg>`

	// A pending promote's live-now -> proposed handover (Lucide: arrow-right).
	iconArrowRight template.HTML = iconOpen + `<path d="M5 12h14"/><path d="m12 5 7 7-7 7"/></svg>`

	// A route following a canary channel (Lucide: flask-conical).
	iconFlask template.HTML = iconOpen +
		`<path d="M14 2v6a2 2 0 0 0 .245.96l5.51 10.08A2 2 0 0 1 18 22H6a2 2 0 0 1-1.755-2.96l5.51-10.08A2 2 0 0 0 10 8V2"/>` +
		`<path d="M6.453 15h11.094"/><path d="M8.5 2h7"/></svg>`

	// A canary that looks production-wired — the one badge on the app page
	// that has to stop a reader (Lucide: triangle-alert).
	iconTriangleAlert template.HTML = iconOpen +
		`<path d="m21.73 18-8-14a2 2 0 0 0-3.48 0l-8 14A2 2 0 0 0 4 21h16a2 2 0 0 0 1.73-3"/>` +
		`<path d="M12 9v4"/><path d="M12 17h.01"/></svg>`

	// A route's bound environment, beside the rung it is listed under
	// (Lucide: layers).
	iconLayers template.HTML = iconOpen +
		`<path d="m12.83 2.18a2 2 0 0 0-1.66 0L2.6 6.08a1 1 0 0 0 0 1.83l8.58 3.91a2 2 0 0 0 1.66 0l8.58-3.9a1 1 0 0 0 0-1.83z"/>` +
		`<path d="m6.08 9.5-3.5 1.6a1 1 0 0 0 0 1.81l8.58 3.91a2 2 0 0 0 1.66 0l8.58-3.9a1 1 0 0 0 0-1.83l-3.5-1.59"/>` +
		`<path d="m6.08 14.5-3.5 1.6a1 1 0 0 0 0 1.81l8.58 3.91a2 2 0 0 0 1.66 0l8.58-3.9a1 1 0 0 0 0-1.83l-3.5-1.59"/></svg>`

	// A canary/* route whose lease has run out (spec §5 "Canaries expire") —
	// distinct from iconTriangleAlert's prod-wired warning, because expiry is
	// a clock running out, not a hazard (Lucide: hourglass).
	iconHourglass template.HTML = iconOpen +
		`<path d="M5 22h14"/><path d="M5 2h14"/>` +
		`<path d="M17 22v-4.172a2 2 0 0 0-.586-1.414L12 12l-4.414 4.414A2 2 0 0 0 7 17.828V22"/>` +
		`<path d="M7 2v4.172a2 2 0 0 0 .586 1.414L12 12l4.414-4.414A2 2 0 0 0 17 6.172V2"/></svg>`

	// The operator bar's way back on a phone, an icon link named "Back"
	// (Lucide: chevron-left).
	iconChevronLeft template.HTML = iconOpen + `<path d="m15 18-6-6 6-6"/></svg>`
	// The Logs row's mark on the customer console's index (Lucide: menu).
	iconMenu template.HTML = iconOpen + `<path d="M4 12h16"/><path d="M4 6h16"/><path d="M4 18h16"/></svg>`

	// The profile menu's button (Lucide: user-round).
	iconUserRound template.HTML = iconOpen + `<circle cx="12" cy="8" r="5"/><path d="M20 21a8 8 0 0 0-16 0"/></svg>`

	// A healthy status word's mark (Lucide: circle-check).
	iconCircleCheck template.HTML = iconOpen + `<circle cx="12" cy="12" r="10"/><path d="m9 12 2 2 4-4"/></svg>`

	// A failed status word's mark (Lucide: circle-x).
	iconCircleX template.HTML = iconOpen + `<circle cx="12" cy="12" r="10"/><path d="m15 9-6 6"/><path d="m9 9 6 6"/></svg>`

	// A neutral note's mark (Lucide: info).
	iconInfo template.HTML = iconOpen + `<circle cx="12" cy="12" r="10"/><path d="M12 16v-4"/><path d="M12 8h.01"/></svg>`

	// The people search field's mark (Lucide: search).
	iconSearch template.HTML = iconOpen + `<circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/></svg>`

	// Close, for a dismissable note or the open rail (Lucide: x).
	iconX template.HTML = iconOpen + `<path d="M18 6 6 18"/><path d="m6 6 12 12"/></svg>`

	// A pointer that arrived by hotfix — the ladder was bypassed, and the
	// badge is permanent (Lucide: zap).
	iconZap template.HTML = iconOpen +
		`<path d="M4 14a1 1 0 0 1-.78-1.63l9.9-10.2a.5.5 0 0 1 .86.46l-1.92 6.02A1 1 0 0 0 13 10h7a1 1 0 0 1 .78 1.63l-9.9 10.2a.5.5 0 0 1-.86-.46l1.92-6.02A1 1 0 0 0 11 14z"/></svg>`

	// A pointer whose bake window was waived — fast-tracked, badge equally
	// permanent (Lucide: fast-forward).
	iconFastForward template.HTML = iconOpen +
		`<polygon points="13 19 22 12 13 5 13 19"/>` +
		`<polygon points="2 19 11 12 2 5 2 19"/></svg>`
	// Lucide: activity.
	iconActivity template.HTML = iconOpen + `<path d="M22 12h-2.48a2 2 0 0 0-1.93 1.46l-2.35 8.36a.25.25 0 0 1-.48 0L9.24 2.18a.25.25 0 0 0-.48 0l-2.35 8.36A2 2 0 0 1 4.49 12H2" /></svg>`

	// Lucide: chart-no-axes-combined.
	iconChartNoAxesCombined template.HTML = iconOpen + `<path d="M12 16v5" /> <path d="M16 14.639V21" /> <path d="M20 10.656V21" /> <path d="m22 3-8.646 8.646a.5.5 0 0 1-.708 0L9.354 8.354a.5.5 0 0 0-.707 0L2 15" /> <path d="M4 18.463V21" /> <path d="M8 14.656V21" /></svg>`

	// Lucide: chevron-right.
	iconChevronRight template.HTML = iconOpen + `<path d="m9 18 6-6-6-6" /></svg>`

	// Lucide: credit-card.
	iconCreditCard template.HTML = iconOpen + `<rect width="20" height="14" x="2" y="5" rx="2" /> <line x1="2" x2="22" y1="10" y2="10" /> <path d="M6 14h2" /></svg>`

	// Lucide: database.
	iconDatabase template.HTML = iconOpen + `<ellipse cx="12" cy="5" rx="9" ry="3" /> <path d="M3 5V19A9 3 0 0 0 21 19V5" /> <path d="M3 12A9 3 0 0 0 21 12" /></svg>`

	// Lucide: flag.
	iconFlag template.HTML = iconOpen + `<path d="M4 22V4a1 1 0 0 1 .4-.8A6 6 0 0 1 8 2c3 0 5 2 7.333 2q2 0 3.067-.8A1 1 0 0 1 20 4v10a1 1 0 0 1-.4.8A6 6 0 0 1 16 16c-3 0-5-2-8-2a6 6 0 0 0-4 1.528" /></svg>`

	// Lucide: globe.
	iconGlobe template.HTML = iconOpen + `<circle cx="12" cy="12" r="10" /> <path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20" /> <path d="M2 12h20" /></svg>`

	// Lucide: layout-grid.
	iconLayoutGrid template.HTML = iconOpen + `<rect width="7" height="7" x="3" y="3" rx="1" /> <rect width="7" height="7" x="14" y="3" rx="1" /> <rect width="7" height="7" x="14" y="14" rx="1" /> <rect width="7" height="7" x="3" y="14" rx="1" /></svg>`

	// Lucide: mail.
	iconMail template.HTML = iconOpen + `<path d="m22 7-8.991 5.727a2 2 0 0 1-2.009 0L2 7" /> <rect x="2" y="4" width="20" height="16" rx="2" /></svg>`

	// Lucide: server.
	iconServer template.HTML = iconOpen + `<rect width="20" height="8" x="2" y="2" rx="2" ry="2" /> <rect width="20" height="8" x="2" y="14" rx="2" ry="2" /> <line x1="6" x2="6.01" y1="6" y2="6" /> <line x1="6" x2="6.01" y1="18" y2="18" /></svg>`

	// Lucide: shield.
	iconShield template.HTML = iconOpen + `<path d="M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z" /></svg>`

	// Lucide: sliders-horizontal.
	iconSlidersHorizontal template.HTML = iconOpen + `<path d="M10 5H3" /> <path d="M12 19H3" /> <path d="M14 3v4" /> <path d="M16 17v4" /> <path d="M21 12h-9" /> <path d="M21 19h-5" /> <path d="M21 5h-7" /> <path d="M8 10v4" /> <path d="M8 12H3" /></svg>`

	// Lucide: trash.
	iconTrash template.HTML = iconOpen + `<path d="M10 11v6" /> <path d="M14 11v6" /> <path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6" /> <path d="M3 6h18" /> <path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2" /></svg>`

	// Lucide: users.
	iconUsers template.HTML = iconOpen + `<path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2" /> <path d="M16 3.128a4 4 0 0 1 0 7.744" /> <path d="M22 21v-2a4 4 0 0 0-3-3.87" /> <circle cx="9" cy="7" r="4" /></svg>`
)

// icons maps each Lucide slug to its vendored markup. Slugs are the Lucide
// names so the mapping back to lucide.dev stays obvious.
var icons = map[string]template.HTML{
	"activity":               iconActivity,
	"chart-no-axes-combined": iconChartNoAxesCombined,
	"chevron-right":          iconChevronRight,
	"credit-card":            iconCreditCard,
	"database":               iconDatabase,
	"flag":                   iconFlag,
	"globe":                  iconGlobe,
	"layout-grid":            iconLayoutGrid,
	"mail":                   iconMail,
	"server":                 iconServer,
	"shield":                 iconShield,
	"sliders-horizontal":     iconSlidersHorizontal,
	"trash":                  iconTrash,
	"users":                  iconUsers,

	"external-link":  iconExternalLink,
	"chevron-down":   iconChevronDown,
	"chevron-left":   iconChevronLeft,
	"check":          iconCheck,
	"plus":           iconPlus,
	"star":           iconStar,
	"arrow-down":     iconArrowDown,
	"arrow-right":    iconArrowRight,
	"flask-conical":  iconFlask,
	"triangle-alert": iconTriangleAlert,
	"zap":            iconZap,
	"fast-forward":   iconFastForward,
	"layers":         iconLayers,
	"hourglass":      iconHourglass,
	"menu":           iconMenu,
	"user-round":     iconUserRound,
	"circle-check":   iconCircleCheck,
	"circle-x":       iconCircleX,
	"info":           iconInfo,
	"search":         iconSearch,
	"x":              iconX,
}

// icon renders one chrome icon by its Lucide slug: {{icon "chevron-down"}}.
// An unknown slug renders nothing rather than panicking a page mid-response —
// a typo must cost a missing caret, not a 500. TestTemplateIconSlugsAllExist
// is what actually catches the typo, at test time.
func icon(slug string) template.HTML { return icons[slug] }
