package fixture

// Not compiled. "valid region" is a different sentence from the recorded
// "invalid region", though the record's text contains it.

func refuse(w int) {
	jsonError(w, 400, "valid region")
	jsonError(w, 400, "invalid region")
}
