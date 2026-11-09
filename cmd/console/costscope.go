package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/console"
)

// costScopeFromEnv reads CONSOLE_COST_ACCOUNT_CARLOS_ONLY, the operator's
// declaration that the deployment's AWS account runs CARLOS and nothing
// else (console.Config.CostScope). Unset means the zero scope; a value
// strconv.ParseBool cannot read is an error, and main stops the boot on it,
// the way domainProof does for CONSOLE_DOMAIN_PROOF.
func costScopeFromEnv(getenv func(string) string) (console.CostScope, error) {
	v := strings.TrimSpace(getenv("CONSOLE_COST_ACCOUNT_CARLOS_ONLY"))
	if v == "" {
		return console.CostScope{}, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return console.CostScope{}, fmt.Errorf("console: CONSOLE_COST_ACCOUNT_CARLOS_ONLY %q is not a boolean (use true or false)", v)
	}
	return console.CostScope{AccountCarlosOnly: b}, nil
}
