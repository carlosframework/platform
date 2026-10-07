package fixture

// Not compiled. A parameter is a sentence only if every call site passes one.

func refuse(w int, err error) {
	jsonError(w, 400, wrap("a literal"))
	jsonError(w, 400, wrap(err.Error()))
}

func wrap(m string) string {
	return m
}
