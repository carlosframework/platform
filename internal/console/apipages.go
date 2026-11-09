package console

import "net/http"

// The edge page cache's PATCH door sentence (design §4), the approved copy
// row EPC-1 (docs/superpowers/plans/2026-11-08-edge-page-cache-copy.md). It
// lives here, not in apiinstances.go, as apiAssetsOnOff does.
const apiPagesOnOff = "pages must be on or off."

// pagesSwitch reads the PATCH body's pages value as the record's field: "on"
// is nil (take part), "off" is false. Absent (v nil) is ok and the caller
// leaves the record alone. Anything else answers EPC-1 and reports ok false;
// the caller runs this before reading the record, so nothing is written.
func pagesSwitch(w http.ResponseWriter, v *string) (pages *bool, ok bool) {
	if v == nil || *v == "on" {
		return nil, true
	}
	if *v == "off" {
		off := false
		return &off, true
	}
	jsonError(w, http.StatusBadRequest, apiPagesOnOff)
	return nil, false
}
