package fixture

// Not compiled. Values the gate cannot read.

func methodResult(w int, s server) {
	jsonError(w, 400, s.render(1))
}

func indexed(w int, names []string) {
	jsonError(w, 400, names[0])
}

func bare(a, b string) Check {
	return Check{Reason: a + b}
}

func dynamicFormat(w int, format string) {
	jsonError(w, 400, fmt.Sprintf(format, 1))
}

func field(w int, r record) {
	jsonError(w, 400, r.Message)
}
