package host

import (
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
)

// kgTestKeys builds Keys in production code through the test helper.
func kgTestKeys(t testing.TB) appconfig.Keys { return appconfigtest.Keys(t, nil, nil) }
