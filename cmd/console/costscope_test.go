package main

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/console"
)

func TestCostScopeFromEnv(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "CONSOLE_COST_ACCOUNT_CARLOS_ONLY" {
				return v
			}
			return ""
		}
	}
	got, err := costScopeFromEnv(env(""))
	if err != nil || got != (console.CostScope{}) {
		t.Fatalf("unset: got %+v, %v; want zero scope", got, err)
	}
	got, err = costScopeFromEnv(env(" true "))
	if err != nil || !got.AccountCarlosOnly {
		t.Fatalf("true: got %+v, %v; want AccountCarlosOnly", got, err)
	}
	got, err = costScopeFromEnv(env("false"))
	if err != nil || got.AccountCarlosOnly {
		t.Fatalf("false: got %+v, %v; want zero scope", got, err)
	}
	if _, err := costScopeFromEnv(env("maybe")); err == nil || !strings.Contains(err.Error(), "CONSOLE_COST_ACCOUNT_CARLOS_ONLY") {
		t.Fatalf("maybe: err = %v, want an error naming CONSOLE_COST_ACCOUNT_CARLOS_ONLY", err)
	}
}
