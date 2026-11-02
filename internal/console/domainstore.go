package console

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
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
);`)
	if err != nil {
		return err
	}
	for _, stmt := range []string{
		`ALTER TABLE domain_purchases ADD COLUMN details TEXT NOT NULL DEFAULT '{}'`,
		`ALTER TABLE domain_purchases ADD COLUMN revision INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := s.db.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return nil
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
	_, err := s.db.Exec(`INSERT INTO domain_registrations (domain, account_id, registrar_id, zone_id, expires_at, auto_renew, created_at)
 VALUES (?, ?, ?, ?, ?, ?, ?)`, r.Domain, r.AccountID, r.RegistrarID, r.ZoneID, domainUnix(r.Expires), r.AutoRenew, r.CreatedAt.Unix())
	return err
}

func domainUnix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
