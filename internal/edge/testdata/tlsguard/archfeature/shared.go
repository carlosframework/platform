//go:build amd64 || arm64.v8.0

package version

// Compiled on amd64 by its GOARCH tag and on arm64 by the arm64.v8.0
// feature tag, which only an arm64 build's tool tags carry. On arm64 cfgT is
// tls.Config and this caps it at TLS 1.2; on amd64 it is a local struct.
// Only an arm64 load sees the cap (Astra branch R1 P2 #2).
func tlsGuardArchFeature(c *cfgT) { c.MaxVersion = 0x0303 }
