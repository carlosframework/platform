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

	// "New account", in the same column the check sits in (Lucide: plus).
	iconPlus template.HTML = iconOpen + `<path d="M5 12h14"/><path d="M12 5v14"/></svg>`

	// The step between two rungs of the ladder. It points DOWN because the
	// ladder is drawn the way the spec draws it — canary at the top, stable
	// at the foot — so the arrow follows the page, not the metaphor
	// (Lucide: arrow-down).
	iconArrowDown template.HTML = iconOpen + `<path d="M12 5v14"/><path d="m19 12-7 7-7-7"/></svg>`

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

	// The operator pages' narrow-screen rail toggle (Lucide: menu).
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
)

// icons maps each Lucide slug to its vendored markup. Slugs are the Lucide
// names so the mapping back to lucide.dev stays obvious.
var icons = map[string]template.HTML{
	"external-link":  iconExternalLink,
	"chevron-down":   iconChevronDown,
	"check":          iconCheck,
	"plus":           iconPlus,
	"arrow-down":     iconArrowDown,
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
