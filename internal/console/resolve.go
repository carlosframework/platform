package console

import "strings"

// matchAccounts resolves one path/flag segment against the accounts the
// VIEWER belongs to, matching it as a sqid or a name — symmetrically, with
// no precedence between the two spaces. Precedence is how a reference
// silently changes meaning the day a colliding account appears; a multi-
// match is returned whole so the caller can be loud instead (picker page,
// CLI error). Names match case-insensitively; an account whose name equals
// its own sqid still counts once.
//
// The returned pointers address accts, so each match carries whatever
// AccountsFor filled in — the viewer's Role included.
func matchAccounts(accts []Account, seg string) []*Account {
	var out []*Account
	for i := range accts {
		if accts[i].Sqid == seg || strings.EqualFold(accts[i].Name, seg) {
			out = append(out, &accts[i])
		}
	}
	return out
}
