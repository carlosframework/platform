// A fixture of TestOnlySealKeyForBuildsSealers: the file a linux build
// compiles in a stand-in for internal/secretseal. The walk skips it, as it
// skips every file the listing compiles; its neighbour excluded.go is the
// case under test.
package secretseal

// Seal stands in for secretseal.Seal.
func Seal() {}
