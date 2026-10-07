package fixture

// Not compiled. The parameter is bound to the argument, so the sentence is
// read as it is spoken: "an unrecorded sentence".

func refuse(w int) {
	jsonError(w, 400, wrap("an unrecorded sentence"))
}

func wrap(m string) string {
	return m
}
