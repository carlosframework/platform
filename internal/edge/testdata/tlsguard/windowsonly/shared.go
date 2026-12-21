package version

// On windows cfgT is tls.Config, and this caps it at TLS 1.2; on every
// other target it is a local struct. Only a windows load sees the cap.
func tlsGuardWindowsOnly(c *cfgT) { c.MaxVersion = 0x0303 }
