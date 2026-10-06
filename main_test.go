package main

import (
	"os"
	"testing"
)

// TestMain keeps an exported deploy token out of the root package's tests.
// resolveMode reads CARLOS_SERVICE_TOKEN, and a CI shell running `go test`
// may well export one. In-process tests that call run() or a verb directly
// would then inherit it. Tests that want a token set it with t.Setenv, which
// still works after this Unsetenv.
func TestMain(m *testing.M) {
	os.Unsetenv("CARLOS_SERVICE_TOKEN")
	os.Exit(m.Run())
}
