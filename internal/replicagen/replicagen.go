// Package replicagen names a replica's generations and their prefixes:
// the one rule for `<loc>/g-<id>/` (spec 2026-11-12 region HA storage
// generations, §3). The claim code's prefixes (hostbox.GenerationPrefix,
// moves.ReplicaSource, genselect's prefix) are built here too.
//
// Two kinds of name share the shape. A head.json generation is
// Name(lockGen), `g-` and twenty digits, and only it or Root passes Valid.
// A claim generation is any single path component but Root and twenty
// digits; ClaimName builds its `g-<gen>` and ValidClaim keeps the claim
// code's checks, and refuses the twenty digits a Name carries.
//
// The package imports nothing of the claim code, so lease can use it;
// Root equals hostclaim.RootGeneration (a test holds them together).
package replicagen

import (
	"fmt"
	"strings"
)

// Root is the root generation: the level files directly under the
// location, the legacy layout. It is hostclaim.RootGeneration.
const Root = "@root"

// Name is the generation a take with lock generation lockGen creates,
// zero-padded to twenty digits so names sort as the takes did.
func Name(lockGen int64) string { return fmt.Sprintf("g-%020d", lockGen) }

// Valid reports whether name is Root or a Name: `g-` followed by exactly
// twenty ASCII digits. head.json, the resolver and the door accept only
// these. A claim name (ClaimName) is not Valid unless it happens to be one.
func Valid(name string) bool {
	if name == Root {
		return true
	}
	digits, ok := strings.CutPrefix(name, "g-")
	if !ok || len(digits) != 20 {
		return false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
	}
	return true
}

// ValidClaim reports whether gen is a usable claim generation: one
// non-empty path component (not "." or "..", no "/", "\" or NUL) that is
// not Root, and whose directory ClaimName(gen) is not a head.json
// generation name (Valid): exactly twenty ASCII digits are refused. The
// two kinds share <loc>/g-<id>/, and HA retirement (lease.RetireGenerations)
// may delete an unnamed g-<20 digits> below its holder's lock generation,
// so a claim must never write one. Claim generations are minted as 32 hex
// characters (16 random bytes), so none is refused in practice.
func ValidClaim(gen string) bool {
	return gen != "" && gen != "." && gen != ".." && gen != Root && !strings.ContainsAny(gen, "/\\\x00") && !Valid(ClaimName(gen))
}

// ClaimName is a claim generation's directory name, `g-<gen>`. It does not
// check gen; callers check ValidClaim first.
func ClaimName(gen string) string { return "g-" + gen }

// Prefix is generation name's object prefix under loc, slash-terminated:
// loc+"/" for Root, loc+"/"+name+"/" otherwise. loc carries no trailing
// slash; a caller holding a slash-terminated location trims it. Prefix
// does not check name: callers check Valid or ValidClaim.
func Prefix(loc, name string) string {
	if name == Root {
		return loc + "/"
	}
	return loc + "/" + name + "/"
}

// ClientPath is the Path a Litestream replica client for generation name
// takes: loc for Root, loc+"/"+name otherwise, with no trailing slash,
// since Litestream joins the path and a level with "/" itself. ClientPath
// plus "/" is Prefix.
func ClientPath(loc, name string) string {
	if name == Root {
		return loc
	}
	return loc + "/" + name
}
