package console

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/registrar"
)

type PurchaseState string

const (
	PurchaseAwaitingPayment PurchaseState = "awaiting_payment"
	PurchaseAuthorised      PurchaseState = "authorised"
	PurchaseZoneReady       PurchaseState = "zone_ready"
	PurchaseRegistering     PurchaseState = "registering"
	PurchaseRegistered      PurchaseState = "registered"
	PurchaseCaptured        PurchaseState = "captured"
	PurchaseDone            PurchaseState = "done"
	PurchaseFailed          PurchaseState = "failed"
	PurchaseExpired         PurchaseState = "expired"
	PurchaseUnpaid          PurchaseState = "unpaid"
)

var (
	ErrDomainPurchaseLive = errors.New("console: live domain purchase exists")
	ErrPurchaseStateMoved = errors.New("console: domain purchase state moved")
	// ErrSavedContactNotFound is an edit or removal of a saved contact that
	// does not exist or belongs to another account.
	ErrSavedContactNotFound = errors.New("console: saved contact not found")
)

type purchaseDetails struct {
	Principal         string
	OwnerHandle       string
	Contact           registrar.Contact
	CheckoutPrepared  *billing.Prepared
	RegisterStartedAt time.Time
	RegisterNextAt    time.Time
	RegisterAlerted   bool
	SetupStartedAt    time.Time
	SetupAlerted      bool
	// ContactID and ContactVersion name the saved contact the purchase froze
	// at start. ContactID is "" on purchases made before saved contacts: such
	// a legacy purchase uses its own Contact and OwnerHandle.
	ContactID      string
	ContactVersion int64
	// Unpointing is set, before anything is released, once a captured
	// purchase finds its app gone. From then on every pass finishes the
	// cleanup (release the original App's hosts, unpoint the zone, done
	// with no app), even if the app comes back.
	Unpointing bool `json:",omitempty"`
}

type DomainPurchase struct {
	purchaseDetails
	Revision                                            int64
	ID                                                  string
	AccountID                                           int64
	Domain, App, Currency                               string
	Amount                                              int64
	State                                               PurchaseState
	Reason                                              string
	CheckoutSession, PaymentIntent, ZoneID, RegistrarID string
	Attempts                                            int
	CheckoutExpires, CreatedAt, UpdatedAt               time.Time
}

type DomainRegistration struct {
	Domain              string
	AccountID           int64
	RegistrarID, ZoneID string
	Expires             time.Time
	AutoRenew           bool
	CreatedAt           time.Time
	// Registrant is the purchase's frozen contact; a saved-contact edit
	// never changes it.
	Registrant registrar.Contact
}

// SavedContact is one of an account's registrant contacts. Every edit bumps
// Version and clears RegistrarHandle, so a registrar handle minted for one
// version is never used for another.
type SavedContact struct {
	ID                  string // "dc_" + 12 random hex
	AccountID           int64
	Contact             registrar.Contact
	Version             int64  // 1 on add, +1 on every edit
	RegistrarHandle     string // registrar handle for this Version; "" until a purchase mints one
	LastUsed, CreatedAt time.Time
}

const liveDomainPurchaseSQL = `state NOT IN ('done','failed','expired','unpaid')`

func (s *Store) migrateDomains() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS domain_contacts (
 account_id INTEGER PRIMARY KEY,
 contact TEXT NOT NULL,
 handle TEXT NOT NULL DEFAULT '',
 updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS domain_purchases (
 id TEXT PRIMARY KEY,
 account_id INTEGER NOT NULL,
 domain TEXT NOT NULL,
 app TEXT NOT NULL,
 currency TEXT NOT NULL,
 amount INTEGER NOT NULL,
 state TEXT NOT NULL,
 reason TEXT NOT NULL DEFAULT '',
 checkout_session TEXT NOT NULL DEFAULT '',
 payment_intent TEXT NOT NULL DEFAULT '',
 zone_id TEXT NOT NULL DEFAULT '',
 registrar_id TEXT NOT NULL DEFAULT '',
 attempts INTEGER NOT NULL DEFAULT 0,
 checkout_expires INTEGER NOT NULL DEFAULT 0,
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS domain_purchases_live_domain ON domain_purchases(domain)
 WHERE ` + liveDomainPurchaseSQL + `;
CREATE INDEX IF NOT EXISTS domain_purchases_account_created ON domain_purchases(account_id, created_at);
CREATE TABLE IF NOT EXISTS domain_registrations (
 domain TEXT PRIMARY KEY,
 account_id INTEGER NOT NULL,
 registrar_id TEXT NOT NULL,
 zone_id TEXT NOT NULL,
 expires_at INTEGER NOT NULL,
 auto_renew INTEGER NOT NULL DEFAULT 1,
 created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS domain_saved_contacts (
 id TEXT PRIMARY KEY,
 account_id INTEGER NOT NULL,
 contact TEXT NOT NULL,
 version INTEGER NOT NULL DEFAULT 1,
 handle TEXT NOT NULL DEFAULT '',
 last_used INTEGER NOT NULL DEFAULT 0,
 created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS domain_saved_contacts_account ON domain_saved_contacts(account_id);
CREATE TABLE IF NOT EXISTS domain_meta (
 key TEXT PRIMARY KEY,
 value TEXT NOT NULL
);`)
	if err != nil {
		return err
	}
	for _, stmt := range []string{
		`ALTER TABLE domain_purchases ADD COLUMN details TEXT NOT NULL DEFAULT '{}'`,
		`ALTER TABLE domain_purchases ADD COLUMN revision INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE domain_registrations ADD COLUMN registrant TEXT NOT NULL DEFAULT '{}'`,
	} {
		if _, err := s.db.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	ctx := context.Background() // boot migration: there is no request to inherit
	if err := s.backfillSavedContacts(ctx); err != nil {
		return err
	}
	return s.backfillRegistrants(ctx)
}

// backfillSavedContacts copies each domain_contacts row into a saved contact
// once. The domain_meta marker commits with the copies, so a contact edited
// or removed afterwards never comes back on a restart.
func (s *Store) backfillSavedContacts(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var done int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM domain_meta WHERE key = 'saved_contacts_backfilled'`).Scan(&done); err != nil {
		return err
	}
	if done != 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO domain_saved_contacts (id, account_id, contact, version, handle, last_used, created_at)
 SELECT 'dc_' || lower(hex(randomblob(6))), account_id, contact, 1, handle, updated_at, updated_at FROM domain_contacts`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO domain_meta (key, value) VALUES ('saved_contacts_backfilled', '1')`); err != nil {
		return err
	}
	return tx.Commit()
}

// backfillRegistrants gives each registration with no registrant the
// contact of the newest purchase for the same account and domain whose
// details carry one, whatever that purchase's state. Purchases are not
// rewritten.
func (s *Store) backfillRegistrants(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT domain, account_id FROM domain_registrations WHERE registrant = '{}'`)
	if err != nil {
		return err
	}
	type reg struct {
		domain  string
		account int64
	}
	var regs []reg
	for rows.Next() {
		var r reg
		if err := rows.Scan(&r.domain, &r.account); err != nil {
			rows.Close()
			return err
		}
		regs = append(regs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range regs {
		c, err := s.newestPurchaseContact(ctx, r.account, r.domain)
		if err != nil {
			return err
		}
		if c == (registrar.Contact{}) {
			continue
		}
		registrant, err := json.Marshal(c)
		if err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE domain_registrations SET registrant = ? WHERE domain = ? AND account_id = ? AND registrant = '{}'`,
			string(registrant), r.domain, r.account); err != nil {
			return err
		}
	}
	return nil
}

// newestPurchaseContact is the contact of the newest purchase for
// accountID and domain whose details carry one. A row whose details do not
// parse is logged and skipped: a data backfill never stops the console
// booting.
func (s *Store) newestPurchaseContact(ctx context.Context, accountID int64, domain string) (registrar.Contact, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, details FROM domain_purchases WHERE account_id = ? AND domain = ? ORDER BY created_at DESC, rowid DESC`, accountID, domain)
	if err != nil {
		return registrar.Contact{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, details string
		if err := rows.Scan(&id, &details); err != nil {
			return registrar.Contact{}, err
		}
		var d purchaseDetails
		if err := json.Unmarshal([]byte(details), &d); err != nil {
			log.Printf("console: registrant backfill of %s: purchase %s has unreadable details, skipped: %v", domain, id, err)
			continue
		}
		if d.Contact != (registrar.Contact{}) {
			return d.Contact, nil
		}
	}
	return registrar.Contact{}, rows.Err()
}

func newDomainPurchaseID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "dp_" + hex.EncodeToString(b[:])
}

const domainPurchaseColumns = `id, account_id, domain, app, currency, amount, state, reason,
 checkout_session, payment_intent, zone_id, registrar_id, attempts, checkout_expires, created_at, updated_at, details, revision`

func (s *Store) CreateDomainPurchase(p DomainPurchase) error {
	if p.ID == "" {
		p.ID = newDomainPurchaseID()
	}
	if p.State == "" {
		p.State = PurchaseAwaitingPayment
	}
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = now
	}
	details, err := json.Marshal(p.purchaseDetails)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`INSERT INTO domain_purchases (`+domainPurchaseColumns+`)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(domain) WHERE `+liveDomainPurchaseSQL+` DO NOTHING`,
		p.ID, p.AccountID, p.Domain, p.App, p.Currency, p.Amount, p.State, p.Reason,
		p.CheckoutSession, p.PaymentIntent, p.ZoneID, p.RegistrarID, p.Attempts,
		domainUnix(p.CheckoutExpires), p.CreatedAt.Unix(), p.UpdatedAt.Unix(), string(details), p.Revision)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrDomainPurchaseLive
	}
	return nil
}

func scanDomainPurchase(sc interface{ Scan(...any) error }) (*DomainPurchase, error) {
	var p DomainPurchase
	var expires, created, updated int64
	var details string
	if err := sc.Scan(&p.ID, &p.AccountID, &p.Domain, &p.App, &p.Currency, &p.Amount, &p.State, &p.Reason,
		&p.CheckoutSession, &p.PaymentIntent, &p.ZoneID, &p.RegistrarID, &p.Attempts,
		&expires, &created, &updated, &details, &p.Revision); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(details), &p.purchaseDetails); err != nil {
		return nil, err
	}
	if expires != 0 {
		p.CheckoutExpires = time.Unix(expires, 0).UTC()
	}
	p.CreatedAt, p.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return &p, nil
}

func (s *Store) DomainPurchase(id string) (*DomainPurchase, error) {
	p, err := scanDomainPurchase(s.db.QueryRow(`SELECT `+domainPurchaseColumns+` FROM domain_purchases WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (s *Store) AdvanceDomainPurchase(id string, from, to PurchaseState, set func(*DomainPurchase)) error {
	p, err := s.DomainPurchase(id)
	if err != nil {
		return err
	}
	if p == nil || p.State != from {
		return ErrPurchaseStateMoved
	}
	return s.compareDomainPurchase(*p, to, set)
}

func (s *Store) compareDomainPurchase(before DomainPurchase, to PurchaseState, set func(*DomainPurchase)) error {
	p := before
	if set != nil {
		set(&p)
	}
	details, err := json.Marshal(p.purchaseDetails)
	if err != nil {
		return err
	}
	p.State, p.UpdatedAt = to, time.Now().UTC()
	res, err := s.db.Exec(`UPDATE domain_purchases SET
 account_id = ?, domain = ?, app = ?, currency = ?, amount = ?, state = ?, reason = ?,
 checkout_session = ?, payment_intent = ?, zone_id = ?, registrar_id = ?, attempts = ?,
 checkout_expires = ?, created_at = ?, updated_at = ?, details = ?, revision = revision + 1 WHERE id = ? AND state = ? AND revision = ?`,
		p.AccountID, p.Domain, p.App, p.Currency, p.Amount, p.State, p.Reason,
		p.CheckoutSession, p.PaymentIntent, p.ZoneID, p.RegistrarID, p.Attempts,
		domainUnix(p.CheckoutExpires), p.CreatedAt.Unix(), p.UpdatedAt.Unix(), string(details), before.ID, before.State, before.Revision)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrPurchaseStateMoved
	}
	return nil
}

func (s *Store) LiveDomainPurchases() ([]DomainPurchase, error) {
	rows, err := s.db.Query(`SELECT ` + domainPurchaseColumns + ` FROM domain_purchases WHERE ` + liveDomainPurchaseSQL + ` ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DomainPurchase
	for rows.Next() {
		p, err := scanDomainPurchase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (s *Store) PurchasesToday(accountID int64, now time.Time) (int, error) {
	now = now.UTC()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM domain_purchases WHERE account_id = ? AND created_at >= ? AND created_at < ?`,
		accountID, start.Unix(), start.Add(24*time.Hour).Unix()).Scan(&n)
	return n, err
}

func (s *Store) DomainContact(accountID int64) (registrar.Contact, string, error) {
	var c registrar.Contact
	var contact, handle string
	err := s.db.QueryRow(`SELECT contact, handle FROM domain_contacts WHERE account_id = ?`, accountID).Scan(&contact, &handle)
	if errors.Is(err, sql.ErrNoRows) {
		return c, "", nil
	}
	if err != nil {
		return c, "", err
	}
	if err := json.Unmarshal([]byte(contact), &c); err != nil {
		return registrar.Contact{}, "", err
	}
	return c, handle, nil
}

func (s *Store) SetDomainContact(accountID int64, c registrar.Contact, handle string) error {
	contact, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO domain_contacts (account_id, contact, handle, updated_at) VALUES (?, ?, ?, ?)
 ON CONFLICT(account_id) DO UPDATE SET contact = excluded.contact, handle = excluded.handle, updated_at = excluded.updated_at`,
		accountID, string(contact), handle, time.Now().Unix())
	return err
}

func (s *Store) AddDomainRegistration(r DomainRegistration) error {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	registrant, err := registrantJSON(r.Registrant)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO domain_registrations (domain, account_id, registrar_id, zone_id, expires_at, auto_renew, created_at, registrant)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, r.Domain, r.AccountID, r.RegistrarID, r.ZoneID, domainUnix(r.Expires), r.AutoRenew, r.CreatedAt.Unix(), registrant)
	return err
}

// registrantJSON stores an empty registrant as '{}', the marker the
// registrant backfill looks for.
func registrantJSON(c registrar.Contact) (string, error) {
	if c == (registrar.Contact{}) {
		return "{}", nil
	}
	b, err := json.Marshal(c)
	return string(b), err
}

const domainRegistrationColumns = `domain, account_id, registrar_id, zone_id, expires_at, auto_renew, created_at, registrant`

func scanDomainRegistration(sc interface{ Scan(...any) error }) (*DomainRegistration, error) {
	var r DomainRegistration
	var expires, created int64
	var registrant string
	if err := sc.Scan(&r.Domain, &r.AccountID, &r.RegistrarID, &r.ZoneID, &expires, &r.AutoRenew, &created, &registrant); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(registrant), &r.Registrant); err != nil {
		return nil, err
	}
	if expires != 0 {
		r.Expires = time.Unix(expires, 0).UTC()
	}
	r.CreatedAt = time.Unix(created, 0).UTC()
	return &r, nil
}

// DomainRegistrations lists an account's registrations by domain.
func (s *Store) DomainRegistrations(ctx context.Context, accountID int64) ([]DomainRegistration, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+domainRegistrationColumns+` FROM domain_registrations WHERE account_id = ? ORDER BY domain`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DomainRegistration
	for rows.Next() {
		r, err := scanDomainRegistration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// DomainRegistrationFor is nil, nil when the domain is not registered to
// this account.
func (s *Store) DomainRegistrationFor(ctx context.Context, accountID int64, domain string) (*DomainRegistration, error) {
	r, err := scanDomainRegistration(s.db.QueryRowContext(ctx, `SELECT `+domainRegistrationColumns+` FROM domain_registrations WHERE domain = ? AND account_id = ?`, domain, accountID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// AccountDomainPurchases lists an account's purchases still in flight,
// newest first.
func (s *Store) AccountDomainPurchases(ctx context.Context, accountID int64) ([]DomainPurchase, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+domainPurchaseColumns+` FROM domain_purchases WHERE account_id = ? AND `+liveDomainPurchaseSQL+` ORDER BY created_at DESC, rowid DESC`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DomainPurchase
	for rows.Next() {
		p, err := scanDomainPurchase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// DomainObligations lists, sorted, the domains an account holds a
// registration for or is still buying.
func (s *Store) DomainObligations(ctx context.Context, accountID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT domain FROM domain_registrations WHERE account_id = ?
 UNION SELECT domain FROM domain_purchases WHERE account_id = ? AND `+liveDomainPurchaseSQL+`
 ORDER BY domain`, accountID, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func newSavedContactID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "dc_" + hex.EncodeToString(b[:])
}

const savedContactColumns = `id, account_id, contact, version, handle, last_used, created_at`

func scanSavedContact(sc interface{ Scan(...any) error }) (*SavedContact, error) {
	var id, contact, handle string
	var account, version, used, created int64
	if err := sc.Scan(&id, &account, &contact, &version, &handle, &used, &created); err != nil {
		return nil, err
	}
	c := SavedContact{ID: id, AccountID: account, Version: version, RegistrarHandle: handle}
	if err := json.Unmarshal([]byte(contact), &c.Contact); err != nil {
		return nil, err
	}
	if used != 0 {
		c.LastUsed = time.Unix(used, 0).UTC()
	}
	c.CreatedAt = time.Unix(created, 0).UTC()
	return &c, nil
}

// SavedContacts lists an account's saved contacts, most recently used
// first, then newest first.
func (s *Store) SavedContacts(ctx context.Context, accountID int64) ([]SavedContact, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+savedContactColumns+` FROM domain_saved_contacts WHERE account_id = ?
 ORDER BY last_used DESC, created_at DESC, rowid DESC`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SavedContact
	for rows.Next() {
		c, err := scanSavedContact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// SavedContact is nil, nil when the contact is missing or another account's.
func (s *Store) SavedContact(ctx context.Context, accountID int64, id string) (*SavedContact, error) {
	c, err := scanSavedContact(s.db.QueryRowContext(ctx, `SELECT `+savedContactColumns+` FROM domain_saved_contacts WHERE account_id = ? AND id = ?`, accountID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

func (s *Store) AddSavedContact(ctx context.Context, accountID int64, c registrar.Contact, now time.Time) (SavedContact, error) {
	if err := c.Validate(); err != nil {
		return SavedContact{}, err
	}
	contact, err := json.Marshal(c)
	if err != nil {
		return SavedContact{}, err
	}
	sc := SavedContact{ID: newSavedContactID(), AccountID: accountID, Contact: c, Version: 1, CreatedAt: time.Unix(now.Unix(), 0).UTC()}
	_, err = s.db.ExecContext(ctx, `INSERT INTO domain_saved_contacts (`+savedContactColumns+`) VALUES (?, ?, ?, 1, '', 0, ?)`,
		sc.ID, accountID, string(contact), sc.CreatedAt.Unix())
	if err != nil {
		return SavedContact{}, err
	}
	return sc, nil
}

// EditSavedContact replaces the contact, bumps Version and clears
// RegistrarHandle: the registrar handle of the old version is never used
// for the new one. Registrations and purchases keep their frozen copies.
func (s *Store) EditSavedContact(ctx context.Context, accountID int64, id string, c registrar.Contact) error {
	if err := c.Validate(); err != nil {
		return err
	}
	contact, err := json.Marshal(c)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE domain_saved_contacts SET contact = ?, version = version + 1, handle = '' WHERE account_id = ? AND id = ?`,
		string(contact), accountID, id)
	return savedContactAffected(res, err)
}

// RemoveSavedContact removes the contact from the list only; purchases and
// registrations keep their frozen copy.
func (s *Store) RemoveSavedContact(ctx context.Context, accountID int64, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM domain_saved_contacts WHERE account_id = ? AND id = ?`, accountID, id)
	return savedContactAffected(res, err)
}

func savedContactAffected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrSavedContactNotFound
	}
	return nil
}

// SetSavedContactHandle records a handle minted for one version of a saved
// contact. It is false, and changes nothing, when the contact has been
// edited since (version moved) or already has a handle.
func (s *Store) SetSavedContactHandle(ctx context.Context, accountID int64, id string, version int64, handle string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE domain_saved_contacts SET handle = ? WHERE account_id = ? AND id = ? AND version = ? AND handle = ''`,
		handle, accountID, id, version)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// TouchSavedContact sets LastUsed only. A contact removed meanwhile is not
// an error.
func (s *Store) TouchSavedContact(ctx context.Context, accountID int64, id string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE domain_saved_contacts SET last_used = ? WHERE account_id = ? AND id = ?`, now.Unix(), accountID, id)
	return err
}

func domainUnix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
