// The team credential's scope: a name stored on the credential, the grammar
// it takes, and the mint rules for it. The door-side half (which
// environments and instances a scope reaches) is teamdoors.go.
//
// Design: implementation/team-scoped-credentials.md (§2, §3, §5).
package console

import (
	"errors"
	"regexp"
)

// teamScopeRe is the canonical scope name: 3 to 32 characters, a letter
// first, letters, digits and hyphens, a letter or digit last (§3).
var teamScopeRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}[a-z0-9]$`)

// ValidTeamScope reports whether s is a canonical scope name. The stored
// form IS the typed form: nothing is trimmed or lower-cased on the way in,
// so a row this console did not write (a padded or upper-cased scope) does
// not read back as a scope.
func ValidTeamScope(s string) bool { return teamScopeRe.MatchString(s) }

// ErrAccountScopedTeam is a team credential minted without an app. A team
// credential is always bound to one app (§2).
var ErrAccountScopedTeam = errors.New("console: a team credential must be bound to one app")

// ErrTeamNeedsScope is a team credential minted with no scope. There is no
// default scope: the minter names the capability the credential holds.
var ErrTeamNeedsScope = errors.New("console: a team credential needs a scope")

// ErrScopeNeedsTeam is a scope named for any other role, where it would
// read as a limit and enforce nothing (the rungs rule's twin).
var ErrScopeNeedsTeam = errors.New("console: only a team credential takes a scope")

// InvalidScopeError is a mint that names a scope outside the grammar. It
// carries the name so both mint doors can say which one (UnknownRungError's
// shape, §5).
type InvalidScopeError struct{ Scope string }

func (e *InvalidScopeError) Error() string { return "console: invalid scope " + e.Scope }
