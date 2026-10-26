package console

import (
	"fmt"
	"math"
	"strings"

	"github.com/carlosframework/platform/internal/perf"
)

// consoleSpeedRow is one line of the Console speed table on /fleet/metrics:
// one route's requests, how many were over the first-byte budget, and its
// p50 and p95. S3 is the S3 requests the route's requests made. Route is
// what the table's Route cell shows: the pattern with the method.
type consoleSpeedRow struct {
	Screen, Method string
	Route          string
	Requests, Over int
	S3             int
	P50, P95       string
}

// consoleSpeedRows turns the recorder's groups into table rows. The order is
// the groups' own (slowest p95 first), and every group is listed, POSTs
// included.
func consoleSpeedRows(groups []perf.Group) []consoleSpeedRow {
	rows := make([]consoleSpeedRow, 0, len(groups))
	for _, g := range groups {
		rows = append(rows, consoleSpeedRow{
			Screen:   g.Screen,
			Method:   g.Method,
			Route:    consoleSpeedRoute(g.Screen, g.Method),
			Requests: g.Requests,
			Over:     g.Over,
			S3:       g.Calls["s3"],
			P50:      consoleSpeedMillis(g.P50),
			P95:      consoleSpeedMillis(g.P95),
		})
	}
	return rows
}

// consoleSpeedMillis is a time in milliseconds, rounded to a whole number.
func consoleSpeedMillis(ms float64) string {
	return fmt.Sprintf("%d ms", int64(math.Round(ms)))
}

// consoleSpeedRoute names a group by its pattern and the requests' method,
// which together are what tell groups apart: a GET pattern also serves
// HEAD, and a method-less pattern serves every method. A pattern that
// starts with the requests' own method is shown as it is; one with no
// method gets the method in front; one registered for another method (a
// HEAD served by a GET pattern) gets the method after it.
func consoleSpeedRoute(screen, method string) string {
	if pm, _, ok := strings.Cut(screen, " "); ok && pm != "" && strings.ToUpper(pm) == pm && !strings.ContainsAny(pm, "/.") {
		if pm == method {
			return screen
		}
		return screen + " (" + method + ")"
	}
	return method + " " + screen
}
