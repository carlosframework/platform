//go:build race

package edge

// raceEnabled is true under -race, whose runtime allocates on paths that
// allocate nothing in a normal build, so allocation-count tests skip there.
const raceEnabled = true
