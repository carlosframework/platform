package fixture

// Not compiled. A chain of local aliases longer than the gate reads. Running out
// of depth is a violation, not an approval.

func chainLiteral(w int) {
	a1 := "this box has no secrets key"
	a2 := a1
	a3 := a2
	a4 := a3
	a5 := a4
	a6 := a5
	a7 := a6
	a8 := a7
	a9 := a8
	a10 := a9
	a11 := a10
	a12 := a11
	jsonError(w, 400, a12)
}

func chainError(w int, err error) {
	b1 := err.Error()
	b2 := b1
	b3 := b2
	b4 := b3
	b5 := b4
	b6 := b5
	b7 := b6
	b8 := b7
	b9 := b8
	b10 := b9
	b11 := b10
	b12 := b11
	jsonError(w, 400, b12)
}
