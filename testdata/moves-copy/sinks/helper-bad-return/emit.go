package fixture

// Not compiled. A helper with one good return and one bad one is not a
// sentence helper.

func refuse(w int, n int, err error) {
	jsonError(w, 400, say(n, err))
}

func say(n int, err error) string {
	if n > 1 {
		return "too many boxes"
	}
	return err.Error()
}
