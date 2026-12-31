package pubclass

import (
	"slices"
	"strings"
)

// reservedWords are the parts of the names the platform gives a host's files
// in a flat data directory, after the host: <host>.db, <host>.db-wal,
// <host>.config.env, <host>.db.release.json, <host>.crash-3-0a1b2c. A last
// label that is one of them, or one of them and a "-", is reserved.
//
// No top-level domain is one of them, and none ends in "-sidecar", so no
// public hostname is refused. TestEveryFileNameIsReserved holds the list to
// the names the code makes.
var reservedWords = []string{"assigned", "config", "corrupt", "crash", "db", "demo-init-pending", "env", "files", "gen",
	"instance-key-adoption", "json", "release", "restore", "seed", "stale", "tmp"}

const sidecarEnding = "-sidecar" // <host>-sidecar.env

// ReservedEnding is the ending that makes host unusable as a new instance's
// hostname, or "". A host shop.example.com.db would have its files directory
// where shop.example.com has its database.
//
// Under the nested layout each host has a directory of its own and nothing is
// shared, but an instance still lands flat (an offline move's landing, a box
// without the nested layout), so the rule holds for every new host.
func ReservedEnding(host string) string {
	if dot := strings.LastIndex(host, "."); dot > 0 && reservedLabel(host[dot+1:]) {
		return host[dot:]
	}
	if strings.HasSuffix(host, sidecarEnding) {
		return sidecarEnding
	}
	return ""
}

func reservedLabel(label string) bool {
	word, _, _ := strings.Cut(label, "-")
	return slices.Contains(reservedWords, word) || slices.Contains(reservedWords, label)
}

// SharesNames reports whether other's files could have the same names as
// host's in one flat data directory: other is host and nothing but reserved
// parts. shop.example.com.au.db is another host's neighbour, not
// shop.example.com's.
func SharesNames(host, other string) bool {
	rest, ok := strings.CutPrefix(other, host)
	if !ok || rest == "" {
		return false
	}
	labels := strings.Split(strings.TrimPrefix(rest, sidecarEnding), ".")
	return labels[0] == "" && !slices.ContainsFunc(labels[1:], func(l string) bool { return !reservedLabel(l) })
}

// HostReservedMsg says why a new instance's hostname is refused: the
// hostname, the ending. The console's create door and `carlos add` say it.
const HostReservedMsg = "%s cannot be an instance's hostname. names ending in %s clash with the platform's own file names"
