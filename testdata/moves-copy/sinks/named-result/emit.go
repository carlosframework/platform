package fixture

// Not compiled. A bare return speaks the named result.

func refuse(w int) {
	jsonError(w, 400, say())
}

func say() (msg string) {
	msg = "an unrecorded sentence"
	return
}
