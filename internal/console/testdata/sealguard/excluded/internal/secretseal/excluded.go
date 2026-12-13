//go:build darwin

// A negative fixture of TestOnlySealKeyForBuildsSealers: a file of
// internal/secretseal that a linux build leaves out, taking its own
// package's Seal as a function value. It imports nothing and never calls
// Seal, so a text search for a call misses it; only a match on the
// identifier finds it. (Its comments must not spell such a call either.)
package secretseal

var sealGuardExcludedValue = Seal
