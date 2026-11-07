# The Go changes affect only the internal/edge envelope; the CSS external unit also changes.
# internal/edge/demo_banner.go:demoBannerMarkup	Render the approved remaining-time words with floor rounding; no read or authority added. Existing origin validation, escaping and expiry source remain in place.
# internal/edge/demo_copy.go:demoBannerCountdown	Pure formatting of remaining seconds into approved words, including conservative final-minute ranges; no reads.
internal/edge/demo_assets/banner.css:external	Arrange the warning and remaining time on two rows below 640px, keeping the icon and chevron beside them; no URLs, script, inline style or root inputs added.
