package fixture

// Not compiled: testdata is ignored by the go tool.

import "strings"

// The head is spoken, but the list is joined with " and ", so the row's
// ", ..." is not what an operator reads.
func differs(names []string) string {
	return "the environment differs from the source's: " + strings.Join(names, " and ")
}
