//go:build !race

package relay

// raceDetector is false in an ordinary build. See race_on_test.go.
const raceDetector = false
