package host

import "github.com/carlosframework/platform/internal/appconfig/keyenvtest"

// kgKeyEnv is the tests' map-backed key environment, in production code.
var kgKeyEnv = keyenvtest.Getenv
