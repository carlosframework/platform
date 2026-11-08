package console

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/plans"
)

// RemoveDemoHoldingMember is only for the box-side member tool. The registry
// is attached read-only so fleet ownership and membership are read in the same
// transaction. Use a dedicated Store: the attachment lasts for this call.
// HTTP removal continues to use removeMemberTx and its last-owner guard.
func (s *Store) RemoveDemoHoldingMember(accountID int64, address string, cfg demo.Config, registryPath string, cat *plans.Catalog, now time.Time) (err error) {
	// Preparation works before admission is enabled, but needs the complete
	// admission tuple. Validate a copy without changing the operator's switch.
	cfg.Enabled = true
	if err := cfg.Validate(); err != nil {
		return err
	}
	if accountID == OpsAccountID {
		return fmt.Errorf("console: the ops account cannot be a demo holding account")
	}
	var old *AccountPlanRow
	if cat != nil {
		if old, err = s.AccountPlan(accountID); err != nil {
			return err
		}
	}
	path, err := filepath.Abs(registryPath)
	if err != nil {
		return err
	}
	uri := (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String()
	if _, err := s.db.Exec(`ATTACH DATABASE ? AS demo_holding_registry`, uri); err != nil {
		return fmt.Errorf("console: cannot check demo fleet ownership: %w", err)
	}
	defer func() {
		_, detachErr := s.db.Exec(`DETACH DATABASE demo_holding_registry`)
		if err == nil && detachErr != nil {
			err = fmt.Errorf("console: removal committed but registry detach failed: %w", detachErr)
		}
	}()
	_, err = s.MembershipTransition(accountID, cat, old, removeDemoHoldingMemberWrite(accountID, address, cfg), now)
	return err
}

// Recheck both identities here; an earlier command-side lookup cannot grant
// the exception. No token is revoked by this write.
func removeDemoHoldingMemberWrite(accountID int64, address string, cfg demo.Config) func(*sql.Tx) error {
	return func(tx *sql.Tx) error {
		cfg.Enabled = true
		if err := cfg.Validate(); err != nil {
			return err
		}
		var sqid string
		if err := tx.QueryRow(`SELECT sqid FROM accounts WHERE id = ?`, accountID).Scan(&sqid); err != nil {
			return err
		}
		if sqid != cfg.Account || accountID == OpsAccountID {
			return fmt.Errorf("console: account %q is not the configured demo holding account", sqid)
		}
		var owner string
		err := tx.QueryRow(`SELECT account FROM demo_holding_registry.fleets WHERE name = ?`, cfg.Fleet).Scan(&owner)
		if err != nil && err != sql.ErrNoRows {
			return fmt.Errorf("console: cannot check demo fleet ownership: %w", err)
		}
		if err == sql.ErrNoRows || owner != sqid {
			return fmt.Errorf("console: account %q does not own demo fleet %q", sqid, cfg.Fleet)
		}
		var role string
		err = tx.QueryRow(`SELECT role FROM memberships WHERE account_id = ? AND address = ?`, accountID, address).Scan(&role)
		if err == sql.ErrNoRows {
			return fmt.Errorf("console: %s is not a member of %s", address, sqid)
		}
		if err != nil {
			return err
		}
		if role == RoleOwner {
			var owners int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM memberships WHERE account_id = ? AND role = ?`, accountID, RoleOwner).Scan(&owners); err != nil {
				return err
			}
			if owners == 1 {
				// Keep an owner who can revoke credentials through the service
				// pages. Count expired but unrevoked tokens, as admission does.
				rows, err := tx.Query(accountCLITokensSQL, accountID)
				if err != nil {
					return err
				}
				tokens, err := scanCLITokenRows(rows)
				if err != nil {
					return err
				}
				if len(tokens) != 0 {
					var message strings.Builder
					message.WriteString("console: cannot remove the last owner while CLI or service tokens remain unrevoked. revoke them first through the account's service pages (including expired tokens):")
					for _, tok := range tokens {
						fmt.Fprintf(&message, "\n%s\taddress=%q\tname=%q\tlabel=%q\tkind=%q\tapp=%q", tok.ID, tok.Address, tok.Name, tok.Label, tok.Kind, tok.App)
					}
					return fmt.Errorf("%s", message.String())
				}
			}
		}
		if _, err := tx.Exec(`DELETE FROM app_stars WHERE account_id = ? AND address = ?`, accountID, address); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM getting_started_marks WHERE account_id = ? AND address = ?`, accountID, address); err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM memberships WHERE account_id = ? AND address = ?`, accountID, address)
		return err
	}
}

// AccountCLITokens matches demo admission's credential check, including expired
// but unrevoked rows and credentials minted by other people. IDs are hashes,
// never bearer secrets.
func (s *Store) AccountCLITokens(accountID int64) ([]CLIToken, error) {
	rows, err := s.db.Query(accountCLITokensSQL, accountID)
	if err != nil {
		return nil, err
	}
	return scanCLITokenRows(rows)
}

const accountCLITokensSQL = `SELECT token_hash, address, label, remote_addr, kind, account_id, app,
role, name, created_at, expires_at, last_used, revoked_at, rotated_at, rungs, commands, scope
FROM cli_tokens WHERE account_id = ? AND revoked_at = 0 ORDER BY created_at DESC, token_hash`
