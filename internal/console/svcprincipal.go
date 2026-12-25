// Service principals: the console API's non-address caller.
//
// A console API token has always resolved to a Keymail address, and an
// address's authority is the union of its memberships evaluated at request
// time (apiAccount). That is right for a human at a terminal and wrong for a
// server holding a credential: the reach grows without the holder acting, and
// the rate limits are the operator's own. This file is the principal that is
// not an address.
//
// It WIDENS an existing model rather than inventing one. cli_tokens has
// carried kind='app' — bound to one account and one app, minted by a member,
// never expiring — since the instances work, and apiInstancePrincipal has
// gated six doors on it. A legacy row reads back here as an app-scoped
// service principal holding role `instance`, which is defined by observation
// of what those tokens reach TODAY (instances, domains, logs — spec §5), not
// by what the word sounds like.
//
// Spec: docs/superpowers/specs/2026-08-18-service-principals-design.md §2.
package console

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/runs"
	"github.com/carlosframework/platform/internal/svcrole"
)

// PrincipalKind separates the things a bearer token can be. It is a typed
// constant rather than a string compare at each call site so that "is this a
// person?" cannot be written two subtly different ways in two files.
//
// PrincipalLink is a linked deployment's credential (links_store.go). It
// carries no person's authority and no role: every existing gate refuses it
// as if no bearer had been sent (cliGateRefused, serviceBinding,
// sourceAdmission), and only the link doors admit it.
type PrincipalKind int

const (
	PrincipalUser PrincipalKind = iota
	PrincipalService
	PrincipalLink
)

// Principal is one resolved caller.
//
// Address is the CALLER for a person and the MINTER for a service — a fact
// recorded so a human stays answerable, never an authority. Nothing in the
// gate path may read a service's Address as a set of memberships; that
// mistake is exactly what issue #220 is about.
type Principal struct {
	Kind      PrincipalKind
	Address   string
	AccountID int64
	App       string // "" means account-scoped
	Role      svcrole.Role
	Name      string // "" for a person and for legacy kind='app' rows
	// Rungs is a deploy credential's scope, in ladder order. nil for every
	// other role, and never empty for a deploy principal: CLIPrincipal
	// refuses a deploy row it cannot read a scope from.
	Rungs []string
	// CredentialID is the credential's stable identity: its cli_tokens
	// row's random id, kept by rotation and fresh on every mint, so a
	// revoked name minted again is a different credential. Set for every
	// service principal; "" for a person.
	CredentialID string
	// Commands is a run credential's granted command prefixes, in the
	// order minted. nil for every other role, and never empty for a run
	// principal: CLIPrincipal refuses a run row it cannot read them from.
	Commands [][]string
	// Scope is a team credential's scope name (implementation/
	// team-scoped-credentials.md §3): the owner-chosen capability whose
	// owned environments the credential reaches. "" for every other role,
	// and never empty for a team principal: CLIPrincipal refuses a team
	// row whose scope is empty or not canonical.
	Scope string
	// LinkID is a link principal's link (AccountID is its account). ""
	// for every other kind.
	LinkID string
	// PlatformAccountID, Platform and PlatformGeneration are a platform
	// credential's platform: its account id and sqid, and the grant
	// generation it was minted in, which CLIPrincipal found live (Astra
	// r1-2). Zero for every other credential.
	PlatformAccountID  int64
	Platform           string
	PlatformGeneration int64
}

// ErrServiceNameTaken is returned by NewServicePrincipal when the account
// already holds a live credential of that name.
var ErrServiceNameTaken = errors.New("console: a service credential of that name already exists")

// ErrNoServicePrincipal is returned by RotateServicePrincipal,
// RevokeServicePrincipal and RevokeAccountToken when nothing matched —
// zero rows affected, not a database failure. A door needs to tell the two
// apart (404 vs 500) without string-matching an error, which an anonymous
// errors.New at each call site would force it to do.
var ErrNoServicePrincipal = errors.New("console: no such credential")

// CLIPrincipal resolves a bearer token to whichever kind of caller minted it.
// ok is false for unknown, revoked, expired tokens, and — for a kind='service'
// row — for a role name this binary does not recognise: a caller that reads
// "unparseable" as "no authority" would still be wrong if this returned a
// role-less service principal instead of refusing outright, so it refuses.
// It is CLIPrincipalContext for callers with no request to follow.
func (s *Store) CLIPrincipal(rawToken string, now time.Time) (Principal, bool) {
	return s.CLIPrincipalContext(context.Background(), rawToken, now)
}

// CLIPrincipalContext is CLIPrincipal under the caller's context: every CLI
// door's gate resolves its bearer with it.
func (s *Store) CLIPrincipalContext(ctx context.Context, rawToken string, now time.Time) (Principal, bool) {
	if rawToken == "" {
		return Principal{}, false
	}
	hash := hashToken(rawToken)
	var storedHash, addr, kind, app, role, name, rungs, credID, commands, teamScope string
	var accountID, expires, revoked, platformAccountID, platformGeneration int64
	err := s.db.QueryRowContext(ctx, `SELECT token_hash, address, kind, account_id, app, role, name, expires_at, revoked_at, rungs,
credential_id, commands, scope, platform_account_id, platform_generation
FROM cli_tokens WHERE token_hash = ? AND (kind != '' OR `+personOpenSQL+`)`, hash).
		Scan(&storedHash, &addr, &kind, &accountID, &app, &role, &name, &expires, &revoked, &rungs, &credID, &commands, &teamScope,
			&platformAccountID, &platformGeneration)
	if err != nil {
		return Principal{}, false
	}
	if subtle.ConstantTimeCompare([]byte(storedHash), []byte(hash)) != 1 {
		return Principal{}, false
	}
	if revoked != 0 {
		return Principal{}, false
	}
	// Expiry, and it is NOT one rule for every kind.
	//
	// For an app or service row, expires_at = 0 means never: both minters
	// write it deliberately (NewAppToken and NewServicePrincipal both
	// document the trade — a production path that dies on day 91 is worse
	// than a long-lived credential whose rotation is one command, and
	// revocation is the control).
	//
	// For a PERSON's row, 0 means the Unix epoch, which is to say expired,
	// exactly as CLITokenAddress has always read it. NewCLIToken always
	// stamps now+CLITokenTTL so no such row exists today — but this
	// function is on its way to becoming the ONLY resolver, cliUser
	// included, and at that moment its reading of 0 becomes the person's
	// expiry rule. A kind that never expires is a decision each minter
	// makes; inheriting it by accident would turn any user row that ever
	// carried 0 into an immortal credential.
	//
	// For a per-customer platform credential (kind platform), 0 is refused
	// too: it is always minted with an expiry, and a row without one is not
	// a row this console wrote, never one that lives forever.
	switch kind {
	case cliKindUser:
		if now.Unix() > expires {
			return Principal{}, false
		}
	case cliKindPlatform:
		if expires == 0 || now.Unix() > expires {
			return Principal{}, false
		}
	default:
		if !(expires == 0 || now.Unix() <= expires) {
			return Principal{}, false
		}
	}
	// Only a platform credential and a per-customer credential carry a
	// platform: on any other row the columns are a row this console did not
	// write, and reading past them would let a row claim a platform's
	// authority by a column nothing checks.
	isPlatformRow := (kind == cliKindService && role == string(svcrole.Platform)) || kind == cliKindPlatform
	if !isPlatformRow && (platformAccountID != 0 || platformGeneration != 0) {
		return Principal{}, false
	}
	var p Principal
	switch kind {
	case cliKindUser:
		// A person carries no role and no scope — nothing else here, ever.
		p = Principal{Kind: PrincipalUser, Address: addr}
	case cliKindApp:
		// The migration guarantee: identical authority to what
		// apiInstancePrincipal has always granted this row, expressed in the
		// new vocabulary.
		p = Principal{Kind: PrincipalService, Address: addr, AccountID: accountID, App: app, Role: svcrole.Instance,
			CredentialID: credID}
	case cliKindService:
		r, ok := svcrole.Parse(role)
		if !ok {
			return Principal{}, false
		}
		var scope []string
		if r == svcrole.Deploy {
			// Fail closed: a deploy row with no readable scope, or with no
			// app, is not treated as unscoped (spec §5.5).
			scope, ok = parseStoredRungs(rungs)
			if !ok || app == "" {
				return Principal{}, false
			}
		} else if rungs != "" {
			// Rungs on any other role would read as a limit and enforce
			// nothing; a row this console did not write does not resolve.
			return Principal{}, false
		}
		var granted [][]string
		if r == svcrole.Run {
			// Fail closed, the deploy rule's twin: a run row whose
			// commands are missing, unreadable, empty or hold a zero-word
			// prefix is refused, never read as a credential that may run
			// anything. So is one with no app, or with no credential id,
			// which is what its runs are recorded against.
			granted, ok = parseStoredCommands(commands)
			if !ok || app == "" || credID == "" {
				return Principal{}, false
			}
		} else if commands != "" {
			// Commands on any other role would read as a limit and
			// enforce nothing.
			return Principal{}, false
		}
		// The team rules, the deploy rules' third twin (design §2): a team
		// row whose scope is empty or not canonical, or that names no
		// app, does not resolve; a scope on any other role is a row this
		// console did not write.
		if r == svcrole.Team {
			if !ValidTeamScope(teamScope) || app == "" {
				return Principal{}, false
			}
		} else if teamScope != "" {
			return Principal{}, false
		}
		// The Run rule's twin for a usage row: it is minted bound to one
		// app, so one with no app is a row this console did not write,
		// never a credential that reads every app's usage.
		if r == svcrole.Usage && app == "" {
			return Principal{}, false
		}
		// A mail credential is minted bound to one app (instance senders
		// decision 12), so one with no app is a row this console did not
		// write, never a credential onboarding every app's instances.
		if r == svcrole.Mail && app == "" {
			return Principal{}, false
		}
		// A moderator reads across accounts, so its mint rules are read
		// back here: the ops account's own, bound to no app, and never one
		// that lives forever.
		if r == svcrole.Moderator && (accountID != OpsAccountID || app != "" || expires == 0) {
			return Principal{}, false
		}
		p = Principal{Kind: PrincipalService, Address: addr, AccountID: accountID, App: app, Role: r, Name: name, Rungs: scope,
			CredentialID: credID, Commands: granted, Scope: teamScope}
		// A platform credential is its own account's, bound to no app,
		// and works only while the grant generation it was minted in is
		// the live one (Astra r1-2). The generation, not the revoke
		// sweep, is the authority, and not the grant's state alone: a
		// deleted platform's grant row can still read active.
		if r == svcrole.Platform {
			if app != "" || platformAccountID != accountID || platformGeneration == 0 {
				return Principal{}, false
			}
			sqid, live := s.PlatformGenerationLive(ctx, s.db, platformAccountID, platformGeneration)
			if !live {
				return Principal{}, false
			}
			p.PlatformAccountID, p.Platform, p.PlatformGeneration = platformAccountID, sqid, platformGeneration
		}
	case cliKindPlatform:
		var ok bool
		if p, ok = s.platformCustomerPrincipal(ctx, addr, accountID, app, role, name, rungs, credID, commands, teamScope,
			platformAccountID, platformGeneration); !ok {
			return Principal{}, false
		}
	case cliKindLink:
		// A link credential is its link's current credential or nothing:
		// the links row must be live, in the same account, and hold this
		// hash (a rotated-away token is revoked as well, belt and braces).
		// A row carrying an app, a role or any scope column is not one
		// this console wrote. No Address: it speaks for no person.
		if accountID == 0 || app != "" || role != "" || rungs != "" || commands != "" || teamScope != "" ||
			!s.linkPrincipalLive(ctx, hash, accountID, name) {
			return Principal{}, false
		}
		p = Principal{Kind: PrincipalLink, AccountID: accountID, LinkID: name}
	default:
		return Principal{}, false
	}
	// Best-effort: "last used" is for the owner's benefit on the tokens page,
	// and a failed write must not fail the request it is annotating.
	s.db.ExecContext(ctx, `UPDATE cli_tokens SET last_used = ? WHERE token_hash = ?`, now.Unix(), hash)
	return p, true
}

// ErrAccountScopedService is a Service credential minted without an app. It is
// its own sentinel because the mint doors match sentinels rather than strings,
// and a scope refusal is the caller's to fix while a busy database is not.
var ErrAccountScopedService = errors.New("console: a service-role credential must be bound to one app")

// ErrAppScopedPlatform is a platform credential minted with an app. It
// speaks for the whole platform account and is never bound to one app.
var ErrAppScopedPlatform = errors.New("console: a platform credential is never bound to an app")

// ModeratorTTL is how long a moderator credential lives from its mint and
// from each rotate. It is the one service role that expires: it reads
// across every account, so a forgotten one must stop by itself.
const ModeratorTTL = 90 * 24 * time.Hour

// ErrModeratorOpsOnly is a moderator credential minted outside the ops
// account.
var ErrModeratorOpsOnly = errors.New(operatorCopy["mint.ops_only"])

// ErrAppScopedModerator is a moderator credential minted with an app.
var ErrAppScopedModerator = errors.New(operatorCopy["mint.no_app"])

// credentialExpiry is the expires_at a service credential of role gets when
// its secret is made at now: 0, never, for every role but moderator.
func credentialExpiry(role svcrole.Role, now time.Time) int64 {
	if role == svcrole.Moderator {
		return now.Add(ModeratorTTL).Unix()
	}
	return 0
}

// The usage mint refusals' sentences (instance usage copy, section G),
// said verbatim by both mint doors.
const (
	usageCopyNoApp = "A usage credential must name one app. Nothing was minted."
	usageCopyOff   = "Usage credentials are not available on this console. Nothing was minted."
)

// ErrAccountScopedUsage is a usage credential minted without an app. The
// store refuses it, so neither mint door can forget it.
var ErrAccountScopedUsage = errors.New(usageCopyNoApp)

// ErrAccountScopedMail is a mail credential minted without an app.
var ErrAccountScopedMail = errors.New(mailInstanceCopy.MailNoApp)

// ErrUsageOff is a usage credential minted while CONSOLE_INSTANCE_USAGE is
// off. The store has no config, so this one is the server's
// (usageMintRefusal), checked by both mint doors before the store.
var ErrUsageOff = errors.New(usageCopyOff)

// usageMintRefusal is the switch half of the usage mint rules: ErrUsageOff
// for the usage role while the switch is off, nil otherwise. Both mint
// doors call it before the store.
func (s *Server) usageMintRefusal(role svcrole.Role) error {
	if role == svcrole.Usage && !s.cfg.InstanceUsage {
		return ErrUsageOff
	}
	return nil
}

// usageRotateRefusal is usageMintRefusal for a rotation: a fresh secret
// for a stored usage credential is issued only while the switch is on.
// It reads the stored row's role, not anything in the request. ErrUsageOff
// for a live usage credential named name while the switch is off; a store
// error otherwise, so a failed read refuses rather than rotates; nil when
// the switch is on or no live credential has that name (the rotate then
// answers its own not-found).
func (s *Server) usageRotateRefusal(ctx context.Context, accountID int64, name string) error {
	if s.cfg.InstanceUsage {
		return nil
	}
	var role string
	err := s.store.db.QueryRowContext(ctx, `SELECT role FROM cli_tokens
WHERE kind = ? AND account_id = ? AND name = ? AND name != '' AND revoked_at = 0`,
		cliKindService, accountID, name).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("console: read the role of %q: %w", name, err)
	}
	if role == string(svcrole.Usage) {
		return ErrUsageOff
	}
	return nil
}

// ErrAccountScopedDeploy is a deploy credential minted without an app.
var ErrAccountScopedDeploy = errors.New("console: a deploy credential must be bound to one app")

// ErrDeployNeedsRungs is a deploy credential minted with no rungs. There is
// no default set: the minter says what the credential may move.
var ErrDeployNeedsRungs = errors.New("console: a deploy credential needs at least one rung")

// ErrRungsNeedDeploy is rungs named for any other role, where they would
// read as a limit and enforce nothing.
var ErrRungsNeedDeploy = errors.New("console: only a deploy credential takes rungs")

// ErrAccountScopedRun is a run credential minted without an app: the
// Service rule, for the same reason, with its own sentinel so each door can
// say which role it is about.
var ErrAccountScopedRun = errors.New("console: a run credential must be bound to one app")

// ErrRunNeedsCommands is a run credential minted with no command prefixes.
// There is no default list: the minter says what the credential may run.
var ErrRunNeedsCommands = errors.New("console: a run credential needs at least one command")

// ErrCommandsNeedRun is commands named for any other role, where they would
// read as a limit and enforce nothing.
var ErrCommandsNeedRun = errors.New("console: only a run credential takes commands")

// canonicalCommands is the stored form of a command list: JSON, an array of
// arrays of strings, in the order given. "" for none.
func canonicalCommands(prefixes [][]string) (string, error) {
	if len(prefixes) == 0 {
		return "", nil
	}
	b, err := json.Marshal(prefixes)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// parseStoredCommands reads the column back. Only a list that passes
// runs.CheckCommandPrefixes, stored in the exact canonical form this
// console writes, is accepted: anything else is a row this console did not
// write, and a run credential with an unreadable list must not resolve.
func parseStoredCommands(s string) ([][]string, bool) {
	if s == "" {
		return nil, false
	}
	var out [][]string
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, false
	}
	if runs.CheckCommandPrefixes(out) != nil {
		return nil, false
	}
	if canon, err := canonicalCommands(out); err != nil || canon != s {
		return nil, false
	}
	return out, true
}

// NewServicePrincipal mints a credential a SERVER holds, scoped to one
// account and — optionally — one app within it, and carrying exactly one
// role from the closed svcrole catalogue. mintedBy is the member who minted
// it: it goes in `address`, the same field NewAppToken uses for the same
// reason — the credential speaks for a service, but a human stays
// answerable for it.
//
// name must be non-empty. An empty name is not one a caller chose — it is the value
// every legacy kind='app' row already carries by default, and both
// RotateServicePrincipal and RevokeServicePrincipal refuse to match it for
// exactly that reason (a call with an empty name must never reach a legacy
// row it did not name). Minting a kind='service' row with an empty name would
// create a credential neither of those doors could ever address again except
// by RevokeAccountToken's raw id, so the store refuses it at the door
// instead of producing an unaddressable row later. Grammar validation for
// what a GOOD name looks like stays at the console API (Task 6); this is
// only "not empty".
//
// The token never expires (expires_at = 0; a moderator is the exception,
// credentialExpiry), the same deliberate trade
// NewAppToken documents: a production path that silently dies on day 91 is a
// worse failure than a long-lived credential whose rotation is one command.
// Revocation is the control.
//
// rotated_at is stamped equal to created_at at mint: the current secret
// began exactly when the credential did. RotateServicePrincipal advances it
// on every later rotation without touching created_at.
func (s *Store) claimRawNewServicePrincipal(accountID int64, name, app string, role svcrole.Role, mintedBy string, now time.Time) (string, error) {
	return s.NewServicePrincipalScoped(accountID, name, app, role, nil, nil, mintedBy, now)
}

// minterIsOwnerTx is the service mint's re-check of its minter, inside
// tx: errMinterNotMember when address holds no membership in accountID,
// errMinterNotOwner when it holds one that is not owner.
func minterIsOwnerTx(tx *sql.Tx, accountID int64, address string) error {
	var role string
	err := tx.QueryRowContext(context.Background(), `SELECT role FROM memberships WHERE account_id = ? AND address = ?`, accountID, address).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return errMinterNotMember
	}
	if err != nil {
		return err
	}
	if role != RoleOwner {
		return errMinterNotOwner
	}
	return nil
}

// errMinterNotOwner is a service credential mint refused because its minter
// is no longer an owner of the account by the time the row would be written.
var errMinterNotOwner = errors.New("console: the minter is not an owner of the account")

// The team mint rules (design §2, §5), the deploy rules' twin: a team
// credential names one app and a canonical scope; a scope on any other
// role is refused.
func checkTeamMint(role svcrole.Role, app, scope string) error {
	if role == svcrole.Team {
		if app == "" {
			return ErrAccountScopedTeam
		}
		if scope == "" {
			return ErrTeamNeedsScope
		}
		if !ValidTeamScope(scope) {
			return &InvalidScopeError{Scope: scope}
		}
		return nil
	}
	if scope != "" {
		return ErrScopeNeedsTeam
	}
	return nil
}

// NewServicePrincipalScoped is NewServicePrincipal with a rung scope, which
// only a deploy credential takes, and a command list, which only a run
// credential takes. The rules live here rather than in a handler for the
// reason the Service rule does: there are two mint doors.
//
// Every mint draws a fresh credential_id, including one that reuses a
// revoked credential's name.
func (s *Store) claimRawNewServicePrincipalScoped(accountID int64, name, app string, role svcrole.Role, rungs []string, commands [][]string, scope string, mintedBy string, now time.Time) (string, error) {
	if name == "" {
		return "", errors.New("console: a service credential needs a name")
	}
	if _, ok := svcrole.Parse(string(role)); !ok {
		return "", fmt.Errorf("console: unknown service role %q", role)
	}
	// A Service credential must name one app.
	//
	// apiAccountAppBy binds a principal to its app only when p.App != "", so an
	// account-scoped credential reaches every app in the account — which is
	// tolerable for a role a person mints for their own tooling and not for one
	// an APP holds at runtime to spend the deployment's CPU on its own data.
	//
	// The check lives here rather than in a handler because there are two mint
	// doors, the API and the browser form, and the form explicitly offers an
	// account-wide credential. A handler-level check would leave one of them
	// open.
	if role == svcrole.Service && app == "" {
		return "", ErrAccountScopedService
	}
	// A platform credential is the platform account's, never one app's.
	// An app-bound one would also be a row the revoke sweep cannot clear
	// under the armed claim gate: the gate's permit-free revoke covers rows
	// with a platform_account_id, and an app-bound row needs a permit.
	if role == svcrole.Platform && app != "" {
		return "", ErrAppScopedPlatform
	}
	// A usage credential reads one app's usage (instance usage design §9),
	// so it names that app, as Deploy and Run do.
	if role == svcrole.Usage && app == "" {
		return "", ErrAccountScopedUsage
	}
	// A mail credential onboards one app's instances (instance senders
	// decision 12), so it names that app.
	if role == svcrole.Mail && app == "" {
		return "", ErrAccountScopedMail
	}
	if role == svcrole.Moderator && accountID != OpsAccountID {
		return "", ErrModeratorOpsOnly
	}
	if role == svcrole.Moderator && app != "" {
		return "", ErrAppScopedModerator
	}
	canon, err := canonicalRungs(rungs)
	if err != nil {
		return "", err
	}
	if role == svcrole.Deploy {
		if app == "" {
			return "", ErrAccountScopedDeploy
		}
		if canon == "" {
			return "", ErrDeployNeedsRungs
		}
	} else if canon != "" {
		return "", ErrRungsNeedDeploy
	}
	// The run rules, the deploy rules' twin. Commands and rungs are
	// separate fields: a run credential takes no rungs (refused above).
	if role == svcrole.Run {
		if app == "" {
			return "", ErrAccountScopedRun
		}
		if len(commands) == 0 {
			return "", ErrRunNeedsCommands
		}
		if err := runs.CheckCommandPrefixes(commands); err != nil {
			return "", err
		}
	} else if len(commands) != 0 {
		return "", ErrCommandsNeedRun
	}
	cmds, err := canonicalCommands(commands)
	if err != nil {
		return "", err
	}
	if err := checkTeamMint(role, app, scope); err != nil {
		return "", err
	}
	credID, err := newCredentialID()
	if err != nil {
		return "", err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	// Both mint doors are owner-only, so the minter's role is re-read here,
	// in the insert's transaction (security hunt H4-M1, review round 2): a
	// mint that passed the owner gate cannot land after its minter was
	// removed or stepped down to member.
	if err := minterIsOwnerTx(tx, accountID, mintedBy); err != nil {
		return "", err
	}
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM cli_tokens WHERE kind = ? AND account_id = ? AND name = ? AND revoked_at = 0`,
		cliKindService, accountID, name).Scan(&count); err != nil {
		return "", err
	}
	if count > 0 {
		return "", ErrServiceNameTaken
	}
	// A platform credential holds the platform account's grant, so the
	// grant is read in this transaction and the row records the generation
	// it was minted in: a revoke after this commit ends that generation,
	// and with it the credential (Astra r1-2). The account must be live:
	// a deleted platform's grant row can still read active. This function
	// takes no ctx (pre-flight C11).
	var platformAccountID, platformGeneration int64
	if role == svcrole.Platform {
		err := tx.QueryRowContext(context.Background(), `SELECT g.generation FROM platform_grants g
 JOIN accounts a ON a.id = g.account_id WHERE g.account_id = ? AND g.state = ? AND a.deleted_at = 0`,
			accountID, PlatformGrantActive).Scan(&platformGeneration)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotPlatform
		}
		if err != nil {
			return "", err
		}
		platformAccountID = accountID
	}
	raw, err := randomToken()
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO cli_tokens
(token_hash, address, label, remote_addr, created_at, rotated_at, expires_at, kind, account_id, app, role, name, rungs,
credential_id, commands, scope, platform_account_id, platform_generation)
VALUES (?, ?, '', '', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		hashToken(raw), mintedBy, now.Unix(), now.Unix(), credentialExpiry(role, now), cliKindService, accountID, app, string(role), name, canon,
		credID, cmds, scope, platformAccountID, platformGeneration); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return raw, nil
}

// DeployCredentialLiveAt reports whether accountID held a deploy credential
// called name, bound to app or to the whole account, that was live at at:
// created at or before it and not revoked before it. It is the bulk bind's
// check (#1684, rule 4) that a `deploy.<name>` key grant a console before
// v0.44.2 minted, naming no account, was this account's own: such a console
// minted that grant for the credential's promote, so the credential existed
// when the grant was minted.
//
// Revoked rows count. A revoke keeps the row as a tombstone
// (RevokeServicePrincipal), and a credential revoked since the grant was
// minted was still this account's when it signed. A later credential that
// reuses the name is a new row with a later created_at, so it never vouches
// for an older grant; an earlier one revoked before the mint never does
// either. Seconds on both sides: created_at and revoked_at are unix seconds,
// and a grant's minted_at is truncated to the second when it is minted.
// name != "" keeps a legacy kind='app' row, whose name is empty, out.
func (s *Store) DeployCredentialLiveAt(ctx context.Context, accountID int64, app, name string, at time.Time) (bool, error) {
	if name == "" {
		return false, nil
	}
	t := at.Unix()
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cli_tokens
WHERE kind = ? AND role = ? AND account_id = ? AND (app = '' OR app = ?) AND name = ? AND name != ''
AND created_at <= ? AND (revoked_at = 0 OR revoked_at >= ?)`,
		cliKindService, string(svcrole.Deploy), accountID, app, name, t, t).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("console: deploy credential %q of account %d at %s: %w", name, accountID, at.UTC().Format(time.RFC3339), err)
	}
	return n > 0, nil
}

// DeployPromoteAudited reports whether this console's own audit trail
// holds the promote a `deploy.<name>` grant was minted for (#1684, review
// rounds 1 and 2): a "promote" row for this account and app, of version
// to channel through the CLI door, recorded inside the grant's lifetime
// (from its mint to a minute past its end), under the actor the CLI door
// writes for that deploy credential, `service:<sqid>/<name>` (auditActor),
// where this account held a deploy credential called name, for this app
// or account-wide, live at the mint. The CLI promote door writes exactly
// that row after every deploy-credential promote (apicli.go). A person's
// own promote is audited under their address and never matches. The audit
// table lives in the console's own database, which nothing with bucket
// write reaches, so a record planted under a key that merely shares a
// credential's name has no such row. Rows are best-effort, so a missing
// one leaves a genuine record unbound: it is listed for the operator,
// never bound on a guess.
func (s *Store) DeployPromoteAudited(ctx context.Context, accountID int64, sqid, app, name, version, channel string, minted, expires time.Time) (bool, error) {
	if name == "" || sqid == "" {
		return false, nil
	}
	m := minted.Unix()
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cli_tokens t JOIN audit a ON a.account_id = t.account_id
WHERE t.kind = ? AND t.role = ? AND t.account_id = ? AND (t.app = '' OR t.app = ?) AND t.name = ? AND t.name != ''
AND t.created_at <= ? AND (t.revoked_at = 0 OR t.revoked_at >= ?)
AND a.address = ? AND a.app = ? AND a.action = 'promote' AND a.target = ? AND a.detail = ?
AND a.created_at >= ? AND a.created_at <= ?`,
		cliKindService, string(svcrole.Deploy), accountID, app, name, m, m,
		"service:"+sqid+"/"+name, app, channel, "promoted "+version+" to "+channel+" (cli)", m, expires.Add(time.Minute).Unix()).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("console: audit of %s's promote of %s to %s by deploy credential %q: %w", app, version, channel, name, err)
	}
	return n > 0, nil
}

// ServicePrincipals lists one account's live service credentials, newest
// first: kind='service' rows AND legacy kind='app' rows, normalized by
// scanCLITokenRows to the instance role they have always held. Absorbing the
// legacy kind into this model must not make it invisible to the account it
// is bound to.
//
// revoked_at = 0: a revoked row is a tombstone (see RevokeServicePrincipal),
// not history to display — it stays out of this listing the same way it
// stays out of CLITokens.
func (s *Store) ServicePrincipals(accountID int64) ([]CLIToken, error) {
	rows, err := s.db.Query(`SELECT token_hash, address, label, remote_addr, kind, account_id, app,
role, name, created_at, expires_at, last_used, revoked_at, rotated_at, rungs, commands, scope
FROM cli_tokens WHERE account_id = ? AND kind IN (?, ?) AND revoked_at = 0
ORDER BY created_at DESC, token_hash`, accountID, cliKindService, cliKindApp)
	if err != nil {
		return nil, err
	}
	return scanCLITokenRows(rows)
}

// RotateServicePrincipal mints a fresh secret for a live, NAMED credential
// and retires the old one in the same statement: same row, same name, same
// role — only the secret moves, rotated_at advances to now, and last_used
// resets, because a fresh secret has not been used yet. credential_id and
// commands are not touched: a rotated credential is the same credential,
// so it keeps its identity and what it may run. created_at is
// deliberately left alone: overwriting it would make a credential granted a
// year ago read as newly minted on the very page an owner uses to decide
// what is stale. rotated_at is the answer to that question instead — "how
// old is the secret in use right now" — which is why now is taken as a
// parameter here rather than read from the clock inline: this write, like
// every other Store method's, is testable without sleeping. Zero rows
// affected — including a call with name="" — is ErrNoServicePrincipal, which
// the door renders as 404.
//
// The name != "" guard excludes a legacy kind='app' row, whose name column
// is always empty: without it, RotateServicePrincipal(acctID, "") would match that
// row (or, if the account somehow held more than one, all of them) and
// rotate a credential the caller never named.
//
// The second value is the row as rotated, from the same write: its Role, App
// and ExpiresAt are what the new secret has.
func (s *Store) RotateServicePrincipal(accountID int64, name string, now time.Time) (string, CLIToken, error) {
	raw, err := randomToken()
	if err != nil {
		return "", CLIToken{}, err
	}
	row, err := s.retireServiceCredential(accountID, now, `UPDATE cli_tokens SET token_hash = ?, rotated_at = ?, last_used = 0,
expires_at = CASE WHEN role = ? THEN ? ELSE expires_at END
WHERE kind = ? AND account_id = ? AND name = ? AND name != '' AND revoked_at = 0 RETURNING kind, role, name, app, expires_at`,
		hashToken(raw), now.Unix(), string(svcrole.Moderator), credentialExpiry(svcrole.Moderator, now), cliKindService, accountID, name)
	if err != nil {
		return "", CLIToken{}, err
	}
	return raw, row, nil
}

// RevokeServicePrincipal soft-revokes a live, NAMED credential: UPDATE, not
// DELETE. The row is kept as a TOMBSTONE, not as history for a listing to
// show — nothing lists a revoked row (ServicePrincipals and CLITokens both
// filter revoked_at = 0). It is kept for two reasons: so CLIPrincipal goes on
// refusing this exact secret rather than a gap in the table quietly
// resolving it again, and so a later NewServicePrincipal minting the same
// name creates a NEW row rather than resurrecting this one's identity —
// the unique index (cli_tokens_service_name) is scoped to live rows for
// exactly that reason. The same name != "" guard applies here, for
// the same reason RotateServicePrincipal needs it.
func (s *Store) RevokeServicePrincipal(accountID int64, name string, now time.Time) error {
	_, err := s.retireServiceCredential(accountID, now, `UPDATE cli_tokens SET revoked_at = ?
WHERE kind = ? AND account_id = ? AND name = ? AND name != '' AND revoked_at = 0 RETURNING kind, role, name, app, expires_at`,
		now.Unix(), cliKindService, accountID, name)
	return err
}

// retireServiceCredential runs a rotate's or a revoke's UPDATE of one
// credential (update, ending RETURNING kind, role, name, app, expires_at) and, in the same
// transaction, when that credential is a platform credential, ends every
// per-customer credential it minted (endPlatformMintsTx): a platform owner
// rotating or revoking a leaked platform secret also ends what the secret
// minted (final review, Fable I2). Nothing matched is ErrNoServicePrincipal.
// The callers take no ctx (pre-flight C11).
func (s *Store) retireServiceCredential(accountID int64, now time.Time, update string, args ...any) (CLIToken, error) {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return CLIToken{}, err
	}
	defer tx.Rollback()
	var row CLIToken
	var expires int64
	err = tx.QueryRowContext(ctx, update, args...).Scan(&row.Kind, &row.Role, &row.Name, &row.App, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return CLIToken{}, ErrNoServicePrincipal
	}
	if err != nil {
		return CLIToken{}, err
	}
	row.ExpiresAt = timeOrZero(expires)
	if row.Kind == cliKindService && row.Role == string(svcrole.Platform) && row.Name != "" {
		if err := endPlatformMintsTx(ctx, tx, accountID, row.Name, now); err != nil {
			return CLIToken{}, err
		}
	}
	return row, tx.Commit()
}

// endPlatformMintsTx revokes, in tx, every live per-customer credential
// (kind platform) that the platform credential named name on the platform
// account accountID minted. Such a row records its platform
// (platform_account_id), its minter's name, and its minter's actor as its
// address: service:<platform sqid>/<name> (auditActor). The name is unique
// among an account's live service credentials, so it is that credential,
// and an earlier one of the same name ended its own at its revoke. A
// person's mints carry the person's address and are not touched. Revoking
// only raises revoked_at, which the claim gate allows without a permit on a
// platform row (store_gate.go RevokeFree).
func endPlatformMintsTx(ctx context.Context, tx *sql.Tx, accountID int64, name string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE cli_tokens SET revoked_at = ?
 WHERE kind = ? AND platform_account_id = ? AND name = ? AND revoked_at = 0
  AND address = 'service:' || (SELECT sqid FROM accounts WHERE id = ?) || '/' || name`,
		now.Unix(), cliKindPlatform, accountID, name, accountID)
	return err
}

// RevokeAccountToken soft-revokes one credential by its listing id (the
// token hash), scoped to the ACCOUNT rather than to the address that minted
// it — the universal handle: it is the only path that works for every row
// the account pane lists, service-named or legacy-nameless alike, so that
// pane needs exactly one Revoke button rather than one per kind.
// RevokeCLIToken scopes by address instead, which is right for a person
// killing their own terminal — but a legacy kind='app' row has no name to
// address by RevokeServicePrincipal, so this is the only handle it has, and
// an owner revoking a credential a colleague minted needs the account, not
// the minter's address, as the scope.
//
// The broad query (no kind filter) is not a hazard: a person's cli_tokens
// row always carries account_id = 0 (see CLIToken), so an account-scoped
// revoke can never reach a human's terminal token — there is no account id
// for it to match. That is also exactly why accountID == 0 is refused below
// rather than merely producing a query that happens to match nothing: the
// same fact that makes the broad query SAFE for every real caller makes a
// zero-value accountID CATASTROPHIC rather than harmless — a caller that
// reached this door with an unset or mis-looked-up account id, holding any
// person's own token_hash as `id` (a listing id, not a secret — see
// RevokeCLIToken), would revoke that PERSON's terminal token instead of a
// credential the account actually owns. Refusing it here makes that
// precondition structural, not a caller obligation.
func (s *Store) RevokeAccountToken(accountID int64, id string, now time.Time) error {
	if accountID == 0 {
		return ErrNoServicePrincipal
	}
	// A link credential is bound to an account too, and is excluded: only
	// rotate and unlink end one, because only they also end its channel.
	_, err := s.retireServiceCredential(accountID, now, `UPDATE cli_tokens SET revoked_at = ?
WHERE token_hash = ? AND account_id = ? AND revoked_at = 0 AND kind != ? RETURNING kind, role, name, app, expires_at`,
		now.Unix(), id, accountID, cliKindLink)
	return err
}

// ---- rate limits keyed on the principal (Task 5, issue #220 consequence 1)

// principalKey is what a rate limiter counts against.
//
// A person keys on their ADDRESS, byte for byte as before — no human's
// limits move in this change. A NAMED service keys on its NAME, not on its
// token hash, so that rotating a credential does not hand it a fresh
// budget: the name is stable across a secret change precisely so budgets
// and audit rows stay continuous.
//
// A legacy kind='app' row carries no name (Name == ""), and mirrors
// auditActor's own branch for exactly the same row: without this branch,
// EVERY app token in an account — whichever app it is bound to — would
// collapse onto the single key "service:<id>/", sharing one budget between
// credentials that have nothing to do with each other. Concretely: titogo's
// routers each hold their own app token, several bound to different apps in
// the same account; a mistyped CNAME on one router's wildFail budget must
// not 429 every other router's wildcard enable. Keying on App instead of
// Name gives each of them back its own bucket, the same scope App already
// carries for authorization.
//
// The account id rather than the sqid because this string is never shown to
// anyone — it is a map key, and the id is what the resolver already has on
// the Principal without a further lookup.
//
// A LINK keys on its link ID: one budget per linked deployment, kept across
// a rotation, and never the account's or its approver's.
func principalKey(p Principal) string {
	if p.Kind == PrincipalLink {
		return "link:" + p.LinkID
	}
	if p.Kind == PrincipalUser {
		return p.Address
	}
	if p.Name == "" {
		return "app:" + strconv.FormatInt(p.AccountID, 10) + "/" + p.App
	}
	return "service:" + strconv.FormatInt(p.AccountID, 10) + "/" + p.Name
}

// allowCreate, allowWrite and allowShip pick the person or the service
// limiter from the principal, so that no call site has to remember which
// one it is talking to — a call site that got it wrong would be a server
// drawing down an operator's budget, which is the bug this whole change is
// about.
func (s *Server) allowCreate(p Principal, now time.Time) bool {
	if p.Kind == PrincipalUser {
		return s.cli.create.allow(principalKey(p), now)
	}
	return s.cli.svcCreate.allow(principalKey(p), now)
}

// allowAppCreate is allowCreate for app creation, where an owner of the
// ops account skips the person budget (#500). The budget is a ceiling on a
// stolen token, and the platform owner's token already carries the whole
// platform; their benchmark runs create dozens of apps a day on demo
// accounts. Apps only: fleet names are global with no delete door, so
// fleet creation keeps allowCreate as it is. A store error is not an
// exemption, and an exempt create spends nothing.
func (s *Server) allowAppCreate(p Principal, now time.Time) bool {
	if p.Kind == PrincipalUser && s.opsOwner(p.Address) {
		return true
	}
	return s.allowCreate(p, now)
}

// opsOwner reports whether addr owns the ops account, which lifts the
// person limits on creating things (#500): the daily app budget here and
// the free-account allowance (checkNewFreeAccount). A store error is not
// ownership.
func (s *Server) opsOwner(addr string) bool {
	role, err := s.store.Role(OpsAccountID, addr)
	if err != nil {
		log.Printf("console: ops owner: role: %v", err)
	}
	return err == nil && role == RoleOwner
}

// allowTemporaryCreate is /new-temporary's budget: one limiter for both
// principal kinds, keyed like allowCreate (principalKey), separate from it
// so neither kind of create spends the other's day.
func (s *Server) allowTemporaryCreate(p Principal, now time.Time) bool {
	return s.cli.tempCreate.allow(principalKey(p), now)
}

func (s *Server) allowWrite(p Principal, now time.Time) bool {
	if p.Kind == PrincipalUser {
		return s.cli.write.allow(principalKey(p), now)
	}
	return s.cli.svcWrite.allow(principalKey(p), now)
}

// allowShip is the one picker that does NOT key a person on principalKey:
// the person branch keeps handleAPIShip's existing key, the TOKEN HASH, not
// the address — a laptop and a CI runner sharing one human's identity share
// one shipping budget between them otherwise, which is the limit doing less
// than it should. That reasoning is unchanged by this task; only the
// service branch is new.
//
// It is also the one picker that reports HOW LONG a refusal lasts, because
// ship is the one budget a legitimate caller meets in a loop (an agent
// iterating ship-test-ship). The limiter and its key are resolved together
// and the wait is read from THAT limiter — a caller that picked the wait
// from the other one would be told a number belonging to a budget it does
// not spend. The wait is zero, and meaningless, when ok is true.
func (s *Server) allowShip(p Principal, r *http.Request, now time.Time) (ok bool, wait time.Duration) {
	lim, key := s.cli.svcShip, principalKey(p)
	if p.Kind == PrincipalUser {
		lim, key = s.cli.ship, hashToken(bearer(r))
	}
	if lim.allow(key, now) {
		return true, 0
	}
	return false, lim.resetIn(key, now)
}

// allowWildFail and wildFailTripped are wildFail's own picker pair — the
// task's premise is that no call site reaches into s.cli by hand to choose
// a limiter, and wildFail is no exception even though it is a single
// counter shared by every principal kind rather than a person/service pair
// like the three above.
//
// wildFail's caller needs BOTH a peek and a consume (C33 review): a live,
// sequential DNS round trip on the request path must not run at all once a
// principal has already tripped the bound, but only a FAILED lookup may
// ever add to the count — a caller whose CNAME is correct must never
// accumulate toward it no matter how many times it (harmlessly) succeeds.
func (s *Server) allowWildFail(p Principal, now time.Time) bool {
	return s.cli.wildFail.allow(principalKey(p), now)
}

func (s *Server) wildFailTripped(p Principal, now time.Time) bool {
	return s.cli.wildFail.tripped(principalKey(p), now)
}

// allowDomains is the attach/detach convergence-rate ceiling
// (domainsCeilingBurst) — not a workload budget (domains doors are exempt
// from write/instances, spec §4a), a cap on how fast one credential can
// make every box look at control/serial again. One limiter for every
// principal kind, the same shape as allowWildFail and for the same reason:
// the exemption this ceiling sits behind never depended on person vs.
// service, so the ceiling behind it does not either.
func (s *Server) allowDomains(p Principal, now time.Time) bool {
	return s.cli.domainsCeiling.allow(principalKey(p), now)
}
func (s *Store) NewServicePrincipal(accountID int64, name, app string, role svcrole.Role, mintedBy string, now time.Time) (claimResult0 string, claimResult1 error) {
	return s.NewServicePrincipalContext(context.Background(), accountID, name, app, role, mintedBy, now)
}
func (s *Store) NewServicePrincipalContext(claimContext context.Context, accountID int64, name, app string, role svcrole.Role, mintedBy string, now time.Time) (claimResult0 string, claimResult1 error) {
	claimResult1 = s.withAutoAppSQL(claimContext, accountID, app, "sql.NewServicePrincipal", func(claimView *Store) error {
		claimResult0, claimResult1 = claimView.claimRawNewServicePrincipal(accountID, name, app, role, mintedBy, now)
		return claimResult1
	})
	return
}
func (s *Store) NewServicePrincipalScoped(accountID int64, name, app string, role svcrole.Role, rungs []string, commands [][]string, mintedBy string, now time.Time) (claimResult0 string, claimResult1 error) {
	return s.NewServicePrincipalScopedContext(context.Background(), accountID, name, app, role, rungs, commands, mintedBy, now)
}
func (s *Store) NewServicePrincipalScopedContext(claimContext context.Context, accountID int64, name, app string, role svcrole.Role, rungs []string, commands [][]string, mintedBy string, now time.Time) (claimResult0 string, claimResult1 error) {
	return s.NewServicePrincipalWithScopeContext(claimContext, accountID, name, app, role, rungs, commands, "", mintedBy, now)
}

// NewServicePrincipalWithScopeContext is NewServicePrincipalScopedContext
// with a team credential's scope, which only a team credential takes
// (checkTeamMint). The two mint doors call this; every other caller mints
// with no scope through NewServicePrincipalScoped.
func (s *Store) NewServicePrincipalWithScopeContext(claimContext context.Context, accountID int64, name, app string, role svcrole.Role, rungs []string, commands [][]string, scope string, mintedBy string, now time.Time) (claimResult0 string, claimResult1 error) {
	claimResult1 = s.withAutoAppSQL(claimContext, accountID, app, "sql.NewServicePrincipalScoped", func(claimView *Store) error {
		claimResult0, claimResult1 = claimView.claimRawNewServicePrincipalScoped(accountID, name, app, role, rungs, commands, scope, mintedBy, now)
		return claimResult1
	})
	return
}
