// Package-level actEntry literals with a process or generation already on
// them.
package activator

var residentEntry = &actEntry{host: "shop.example.com", proc: (*fakeGuardProc)(nil)}

var residentEntries = []actEntry{{host: "shop.example.com", gen: Gen{N: 1}}}

// fakeGuardProc is a Proc for the literal above.
type fakeGuardProc struct{ Proc }
