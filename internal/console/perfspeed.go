package console

import (
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/perf"
)

// consoleSpeedRow is one line of the Console speed tables on
// /fleet/metrics: one route's requests, how many were over their budget,
// and the p50 and p95 of the judged time. A read's requests are counted
// warm and cold, each with its own over-budget count (perf.WarmBudget,
// perf.ColdBudget); a write's are Writes, over perf.WriteBudget. S3 is the
// S3 requests the route's requests made. Route is what the table's Route
// cell shows: the pattern with the method.
type consoleSpeedRow struct {
	Screen, Method string
	Route          string
	Requests, Over int
	Warm, WarmOver int
	Cold, ColdOver int
	WriteOver      int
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
			Screen:    g.Screen,
			Method:    g.Method,
			Route:     consoleSpeedRoute(g.Screen, g.Method),
			Requests:  g.Requests,
			Over:      g.Over,
			Warm:      g.Warm,
			WarmOver:  g.WarmOver,
			Cold:      g.Cold,
			ColdOver:  g.ColdOver,
			WriteOver: g.WriteOver,
			S3:        g.Calls["s3"],
			P50:       consoleSpeedMillis(g.P50),
			P95:       consoleSpeedMillis(g.P95),
		})
	}
	return rows
}

// consoleSpeedTables splits the rows into the two tables: pages (GET and
// HEAD, judged warm or cold on their first byte) and changes (POST, PUT,
// PATCH and DELETE, judged from the body read against perf.WriteBudget).
// Every other method (OPTIONS, CONNECT, OTHER) has no budget, so it is in
// neither table rather than shown under a budget it is not held to. Each
// table keeps the rows' order.
func consoleSpeedTables(groups []perf.Group) (pages, changes []consoleSpeedRow) {
	for _, row := range consoleSpeedRows(groups) {
		switch row.Method {
		case http.MethodGet, http.MethodHead:
			pages = append(pages, row)
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			changes = append(changes, row)
		}
	}
	return pages, changes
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
