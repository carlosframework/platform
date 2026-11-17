// Package lines is the line metrics' fixture, scanned with a function
// limit of 5 code lines and a file limit of 25.
package lines

// long has 7 code lines, the signature and closing brace included:
// counted.
func long() int {
	a := 1
	a++
	a++
	a++
	return a
}

// commented has 5 code lines among comments and blank lines: not counted,
// though it is 12 lines long.
func commented() int {
	// one

	// two
	a := 1
	/* three
	   four */
	a++

	return a
}

// raw is 6 code lines: each line of a raw string is code. Counted.
func raw() string {
	return `a
b
c
d`
}

type T struct{}

// Long is a pointer method of 6 code lines: counted as (*T).Long.
func (t *T) Long() int {
	a := 1
	a++
	a++
	return a
}

type G[K comparable] struct{}

// Long on a generic type is G.Long: 6 code lines, counted.
func (g G[K]) Long() int {
	a := 1
	a++
	a++
	return a
}

// run is a package-level function literal of 6 code lines: counted as run.
// The comment and the blank line inside it are not counted.
var run = func() int {
	a := 1
	// not code

	a++
	a++
	return a
}

// short is a literal of 5 code lines among comments: not counted.
var short = func() int {
	// one
	a := 1
	// two
	a++
	return a
}

func register(f func() int) int { return f() }

// callbacks is 15 code lines: counted. Its two literals are 6 each and
// counted too: the unnamed callback by its ordinal (callbacks.func1), the
// assigned one by its variable (callbacks.helper).
func callbacks() {
	register(func() int {
		a := 1
		a++
		a++
		return a
	})
	helper := func() int {
		a := 1
		a++
		a++
		return a
	}
	_ = helper
}

// table holds a callback in a package-level initializer: table.func1, 6
// code lines, counted.
var table = map[string]func() int{
	"x": func() int {
		a := 1
		a++
		a++
		return a
	},
}
