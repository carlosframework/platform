package host

import "path/filepath"

// edgeAcmeDir is the edge's certificate cache directory: the agent's
// -acme-cache flag when given (the edge honours the same flag), otherwise
// $CARLOS_DATA_DIR/acme ("/data" when unset), the edge's own default. The one
// derivation for every agent reader of that cache: the domains sweep's
// cert_expires_at stamp and the edges-file writer's pre-issued alias check
// (#1293) must read the directory the edge actually serves from.
func edgeAcmeDir(getenv func(string) string, acmeCacheFlag string) string {
	if acmeCacheFlag != "" {
		return acmeCacheFlag
	}
	dd := getenv("CARLOS_DATA_DIR")
	if dd == "" {
		dd = "/data"
	}
	return filepath.Join(dd, "acme")
}
