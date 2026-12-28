package console

// store_gate.go is the structural SQL boundary for host-claimed apps.
//
// With the gate armed, every INSERT, UPDATE and DELETE on an app-scoped
// table is refused by SQLite itself unless the connection that runs it holds
// a permit row for that exact (account, app, app_id). The refusal lives in
// per-connection TEMP BEFORE triggers that read a TEMP permit table, so it
// applies to every path that reaches the connection: Exec, Query ... RETURNING,
// prepared statements, transactions, INSERT OR REPLACE and ON DELETE CASCADE.
//
// Every permit row carries a mode, and the triggers decide per mode which
// statement family it covers:
//
//	effect   any INSERT, UPDATE or DELETE of the incarnation's rows, and
//	         adoption of an unidentified (app_id '') row
//	purge    DELETE of the retired incarnation's rows, the apps retire and
//	         claim-metadata UPDATE (claim_op, claim_revision, deleted_at), and
//	         the monotone door-key revocation (revoked_at, revision upward)
//	restore  UPDATE of apps' restore projection columns only
//	trash    UPDATE of apps' trash projection columns only
//
// A terminal mode (purge, restore, trash) never inserts, never adopts, and
// needs OLD.app_id = NEW.app_id = permit.app_id <> ''. An unknown mode is
// refused by the permit table's CHECK and matches no trigger branch. Tables
// whose rows cannot be bound to one account (owners) refuse every write.
//
// One UPDATE needs no permit at all: a table's RevokeFree revoke. On a row
// whose RevokeScope column is not 0, the RevokeFree column may rise from 0
// to a positive value with every other column unchanged (cli_tokens: a
// per-customer platform credential's revoked_at). A revoke only takes
// authority away. It covers no DELETE: a permit-less DELETE of such a row
// is refused like any other.
//
// Permits are only ever written by Store.withClaimSQL, on a connection it
// holds exclusively, and only after the caller's check callback has accepted
// the scope. Only local checks run before each write and commit; remote
// authority is prepared before taking the connection.
// Production code reaches withClaimSQL only through Store.WithAppMutation
// (claim_sql_grants.go), whose grants are built from canonical admission; a
// source census keeps it that way.
//
// Everything is enforced one layer below database/sql, in a driver.Connector
// wrapper, because the console's call sites take a concrete *sql.Tx and
// *sql.Rows and a wrapper above database/sql could not cover them. The same
// layer refuses DDL, PRAGMA, ATTACH, the permit table and sqlite_* on every
// ordinary handle, so request code cannot switch the triggers off or forge a
// permit.
//
// Boot is the one trusted seam: the schema is migrated on an unarmed
// connection, the table census runs, the triggers are armed, and the pool is
// recycled so no unarmed connection survives. The private boot handle is for
// idempotent schema checks only.
//
// Flag-off is untouched: Open still returns a plain *sql.DB-backed Store with
// no gate.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/consolebackup"
	"github.com/carlosframework/platform/internal/hostops"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sqlite "modernc.org/sqlite"
)

var (
	// ErrClaimSQLForbidden is a statement an ordinary handle may not run:
	// DDL, PRAGMA, ATTACH, transaction control, the permit table, sqlite_*.
	ErrClaimSQLForbidden = errors.New("console: SQL statement not permitted on this handle")
	// ErrClaimSQLDenied is a scope the check callback refused.
	ErrClaimSQLDenied = errors.New("console: claim SQL scope denied")
	// ErrClaimSQLRevoked is a scope whose callback has already returned.
	ErrClaimSQLRevoked = errors.New("console: claim SQL scope revoked")
	// ErrClaimSQLScope is a malformed withClaimSQL call.
	ErrClaimSQLScope = errors.New("console: invalid claim SQL scope")
	// ErrClaimSQLCensus is a schema the gate refuses to arm over.
	ErrClaimSQLCensus = errors.New("console: SQL schema census failed")
)

// Permit modes (see the file comment).
const (
	claimModeEffect  = "effect"
	claimModePurge   = "purge"
	claimModeRestore = "restore"
	claimModeTrash   = "trash"
)

func claimKnownMode(m string) bool {
	switch m {
	case claimModeEffect, claimModePurge, claimModeRestore, claimModeTrash:
		return true
	}
	return false
}

// claimSQLScope names one app incarnation a withClaimSQL callback may write,
// and the statement family (Mode) it may write it with.
type claimSQLScope struct {
	AccountID int64
	App       string
	AppID     string
	Mode      string
}

// sqlHandle is the slice of *sql.DB the Store uses. *sql.DB satisfies it, so
// flag-off is the plain pool and every existing call site compiles unchanged.
type sqlHandle interface {
	Exec(query string, args ...any) (sql.Result, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	Begin() (*sql.Tx, error)
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
	Prepare(query string) (*sql.Stmt, error)
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
}

var (
	_ sqlHandle = (*sql.DB)(nil)
	_ sqlHandle = (*claimBoundDB)(nil)
)

// ---- table classification ---------------------------------------------------

// claimSQLTable classifies one table. NonApp is the written reason a table is
// not app-scoped; empty means the table is gated and the column fields say
// where its (account, app, app_id) live.
type claimSQLTable struct {
	NonApp string

	Account string // integer account id column; "" when the table has none
	Sqid    string // account sqid column; "" when the table has none
	App     string // app name column (required when gated)
	AppID   string // app_id column; "" when the table has none

	// FreeWhenNoApp lets a row whose app is '' through: it is not app-scoped.
	// Moving a row INTO an app (UPDATE ... SET app = 'x') still needs a permit,
	// because UPDATE checks NEW as well as OLD.
	FreeWhenNoApp bool

	// Via resolves the scope columns on a parent table, for a child that only
	// carries a foreign key. The scope column names above then name PARENT
	// columns. A child whose parent row is missing has no scope and is refused.
	Via *claimSQLVia

	// Refuse is the written reason every write to this gated table is refused
	// while the gate is armed, whatever the permit: its rows cannot be bound
	// to exactly one account and incarnation.
	Refuse string

	// Terminal lists, per terminal mode, the only columns an UPDATE under
	// that mode may change. A mode not listed has no UPDATE on this table.
	Terminal map[string][]string

	// PurgeMonotone is the one column a purge permit may raise (never lower)
	// in an UPDATE of the retired incarnation's rows; "" means none.
	PurgeMonotone string

	// RevokeFree is the one column an UPDATE may raise from 0 to a positive
	// value with no permit, every other column unchanged, on a row whose
	// RevokeScope column is not 0. A revoke only takes authority away, and
	// the rows it covers are revoked by a sweep that holds no app
	// incarnation to bind a permit to (cli_tokens: a platform grant's
	// revoke, which must end every per-customer credential, app-bound ones
	// included, in the transaction that ends the grant's generation; and a
	// platform credential's own revoke or rotate, which ends what it
	// minted). Lowering it, or changing anything else, still needs a permit.
	RevokeFree  string
	RevokeScope string

	// Labels lists columns whose names look like app references but are not
	// one: a label the table's own rows carry, never a scope. The census skips
	// them for this table only, and honours the field on a gated table only
	// (a NonApp table may not excuse an app-looking column). Each label must
	// exist.
	Labels []string

	// cols is the table's column list, filled in by claimSQLCensus.
	cols []string
}

type claimSQLVia struct{ Parent, ChildCol, ParentCol string }

// claimAppsTerminal is what each terminal mode may change on an apps row:
// purge binds the retiring operation and hides the row; restore and trash
// are the per-console projections of a settled restore or trash marker.
var claimAppsTerminal = map[string][]string{
	claimModePurge:   {"claim_op", "claim_revision", "deleted_at"},
	claimModeRestore: {"deleted_at", "restoring", "purge_after", "purge_for", "expires_at"},
	claimModeTrash:   {"deleted_at", "restoring", "purge_after", "purge_for"},
}

// claimSQLTables is the explicit classification of every table the console
// creates. An unlisted table refuses arming (claimSQLCensus), so a new table
// cannot silently ship ungated. There is deliberately no exemption class:
// audit and mail telemetry are app-scoped and are gated like the rest.
// Demo operation rows include kept_hash; browser rows include operation_id and reveal.
var claimSQLTables = map[string]claimSQLTable{
	"demo_claim_progress":     {App: "operation_id", Refuse: "anonymous demo claims require claims mode off"},
	"demo_claim_commits":      {App: "operation_id", Refuse: "anonymous demo claims require claims mode off"},
	"demo_claim_outbox":       {App: "operation_id", Refuse: "anonymous demo claims require claims mode off"},
	"demo_moved_notices":      {App: "demo_id", Refuse: "anonymous demo claims require claims mode off"},
	"demo_claim_ops":          {Account: "account_id", App: "app", Refuse: "anonymous demo claims require claims mode off"},
	"demo_claim_browsers":     {App: "flow_hash", Refuse: "anonymous demo browser claims require claims mode off"},
	"demo_claim_flows":        {App: "demo_id", Refuse: "anonymous demo claim flows require claims mode off"},
	"demo_reports":            {App: "demo_id", Refuse: "anonymous demo reports require claims mode off"},
	"demo_admission_refusals": {NonApp: "deployment admission refusal counts by minute; names no app"},
	"demo_alert_digests":      {NonApp: "operator digest receipt by recipient and opaque report IDs; grants no app authority"},
	"demo_report_attempts":    {NonApp: "deployment report attempt budget keyed by salted IP hash and time; names no app"},
	"demo_serving":            {NonApp: "deployment-wide serving switch and revision; names no app; demo handlers refuse claims mode"},
	"demo_caps":               {App: "demo_id", Refuse: "anonymous demo caps require claims mode off"},
	"demo_retirements":        {App: "demo_id", Refuse: "anonymous demo retirement requires claims mode off"},
	"demo_host_tombstones":    {App: "demo_id", Refuse: "anonymous demo host reservations require claims mode off"},
	// Jobs carry demo identity and durable spool metadata; source outbox rows
	// carry only a job ID. Neither is safe to write with an ordinary app permit.
	// The opaque IDs below are refusal-only scopes, never matched to a permit.
	"demo_jobs":             {App: "demo_id", Refuse: "anonymous demo jobs require claims mode off"},
	"demo_job_outbox":       {App: "job_id", Refuse: "anonymous demo source outbox requires claims mode off"},
	"demo_apps":             {Account: "account_id", App: "app", Refuse: "anonymous demos require claims mode off"},
	"demo_admissions":       {NonApp: "anonymous attempt budget, keyed by salted IP hash and time; names no app"},
	"demo_spent_tokens":     {NonApp: "spent credential hashes, refusal reasons and retention times only; names no app and grants no authority"},
	"demo_settings":         {NonApp: "deployment salt for anonymous admission and the demo boxes' sandbox intent; names no app"},
	"getting_started_marks": {NonApp: "personal onboarding checklist marks keyed by account and address; grants no app authority"},
	"app_icons":             {NonApp: "pictures shown beside an app on the console's pages, keyed by app lifetime; names no app or account and grants no app authority"},
	"app_icon_looks":        {NonApp: "when the console last looked for an app's icon and where it found one, keyed by app lifetime; names no app or account and grants no app authority"},
	"app_stars":             {NonApp: "personal bookmarks keyed by account, address and app lifetime; grants no app authority"},
	// ---- app-scoped: gated ----
	"apps": {Account: "account_id", App: "app", AppID: "app_id", Terminal: claimAppsTerminal},
	// Legacy per-app grants carry no account column, so a permit for app
	// "web" in one account would cover every account's "web". Flag-on they
	// are refused outright; enabled access follows account membership.
	"owners":                {App: "app", Refuse: "legacy per-app grants name no account"},
	"audit":                 {Account: "account_id", App: "app"},
	"cli_tokens":            {Account: "account_id", App: "app", FreeWhenNoApp: true, RevokeFree: "revoked_at", RevokeScope: "platform_account_id"}, // user tokens carry app ''; a per-customer platform credential is revoked with no permit
	"door_keys":             {Account: "account_id", App: "app", PurgeMonotone: "revoked_at"},
	"door_key_revisions":    {Account: "account_id", App: "app", PurgeMonotone: "revision"},
	"app_policy_revisions":  {Account: "account_id", App: "app"}, // apppolicy_store.go; the purge never writes it (revisions only rise)
	"plan_lapse_items":      {Account: "account_id", App: "app"},
	"inference_apps":        {Account: "account_id", App: "app"}, // inference_store.go, keyed by app lifetime; plan_lapse_items' shape (preflight F18); inference is off on a host-claim console, so nothing writes it there
	"pending_changes":       {Account: "account_id", App: "app"},
	"domain_purchases":      {Account: "account_id", App: "app", FreeWhenNoApp: true}, // "Not yet" purchases carry app ''
	"pending_confirms":      {Account: "account_id", App: "app", Via: &claimSQLVia{Parent: "pending_changes", ChildCol: "change_id", ParentCol: "id"}},
	"mail_counts":           {Sqid: "account", App: "app"},
	"mail_sender_counts":    {Sqid: "account", App: "app"},
	"mail_caller_sends":     {Sqid: "account", App: "app"},
	"mail_hour_sends":       {Sqid: "account", App: "app"},
	"mail_events":           {Sqid: "account", App: "app"},
	"pdf_renders":           {Sqid: "account", App: "app"},
	"media_jobs":            {Sqid: "account", App: "app", Refuse: "media conversion requires claims mode off"}, // internal/mediajobs; the door refuses first (spec §11 A1)
	"mail_event_hooks":      {Sqid: "account", App: "app"},
	"mail_event_deliveries": {Sqid: "account", App: "app"},
	"operator_holds":        {Sqid: "account", App: "app"}, // how a pause was before an operator's hold (opactions_store.go)
	// Pending lifetimes (lifetimes_store.go): intents on a claims-off host's
	// incarnation slot, keyed by the account sqid and app name.
	// app_lifetime is the apps row's lifetime id at allocation time: a label
	// for one lifetime of the app, not a second scope, and only here.
	"host_allocations":   {Sqid: "account", App: "app", Labels: []string{"app_lifetime"}},
	"record_retirements": {Sqid: "account", App: "app"},
	"record_migrations":  {Sqid: "account", App: "app"},

	// Passkey approvals (sessionapprovals.go). A host-claim console refuses
	// every interactive session (claimInteractiveUnsupportedMsg), so it
	// never writes a row; the lifecycle cancels match no rows there, and
	// the sweep and the console-start cancel skip a gated store.
	"session_approvals": {Account: "account_id", App: "app", Refuse: "interactive session approvals require claims mode off"},

	// The sign-in gate (signin_store.go, spec §5.2): one row per gated app,
	// written under the app's permit.
	"signin_gates": {Account: "account_id", App: "app"},

	// ---- not app-scoped: each with its reason ----
	"sessions":            {NonApp: "browser sessions, keyed by token hash and address"},
	"users":               {NonApp: "people, keyed by address"},
	"sign_in_methods":     {NonApp: "sign-in identities mapped to people, keyed by kind and subject; names no app"},
	"grants":              {NonApp: "keymail grants, keyed by address"},
	"confirmations":       {NonApp: "sign-in confirmation links, keyed by token hash and address"},
	"keys":                {NonApp: "the console's own signing keys"},
	"accounts":            {NonApp: "the tenancy primitive itself; names no app"},
	"memberships":         {NonApp: "account membership, keyed by account and address; names no app"},
	"invites":             {NonApp: "account invites, keyed by account and address; names no app"},
	"account_plans":       {NonApp: "an account's plan and packs, keyed by account; names no app"},
	"legal_documents":     {NonApp: "the operator's published legal documents; names no account and no app"},
	"letterhead":          {NonApp: "the operator's headed paper for the DPA; names no account and no app"},
	"dpa_acceptances":     {NonApp: "an account's DPA acceptance record keyed by account; names no app"},
	"plan_cap_state":      {NonApp: "an account's plan cap warnings and grace clocks, keyed by account; names no app"},
	"billing_price_books": {NonApp: "price book versions and digests the console has started with; names no app"},
	"billing_accounts":    {NonApp: "an account's billing customer, subscription state and paid pack quantities; names no app"},
	"operator_actions":    {NonApp: "what an operator stopped, one row per action; its target may name an app but grants no authority over one"},
	"operator_mail":       {NonApp: "the emails an operator action owes, keyed by action; names no app"},
	"billing_problems":    {NonApp: "billing problems for an operator, keyed by account and subscription; names no app"},
	"alert_seen":          {NonApp: "operator alert memory, keyed by box, rule and address"},
	"claim_loss_pages":    {NonApp: "claim recovery page attempts per loss record and condition, and scan progress; no app state or lifecycle authority"},
	"move_pages":          {NonApp: "the move pass's last page attempt per finding (rule names the host and the move); no app column"},
	"move_log_outbox":     {NonApp: "a moves audit outbox that stores no app name: rows are keyed by host, move and entry and bound to an instance incarnation, verified against the host's claim and record at every write, written only by the moves recovery and log passes, and purged with the incarnation"},
	"edge_proof_seen":     {NonApp: "single-row edge proof marker"},
	"cli_auth_requests":   {NonApp: "device-code logins in flight, keyed by code hash"},
	"member_revocations":  {NonApp: "member removals whose credential follow-up has not finished, keyed by account and address; names no app and grants nothing: the drain republishes door-key records and revokes through each app's own permit"},
	"links":               {NonApp: "linked deployments, keyed by link id and bound to an account; names no app"},
	"step_ups":            {NonApp: "passkey step-up marks, keyed by session hash"},
	"claim_sql_identity":  {NonApp: "private receipt database identity"},
	"claim_sql_receipts":  {NonApp: "private SQL effect receipts and fences"},
	"email_challenges":    {NonApp: "emailed sign-in and step-up links and codes in flight, keyed by id hash; carries no app column"},
	"pending_actions":     {NonApp: "replay-by-token actions, keyed by token hash; carries no app column and re-enters the ordinary handlers"},
	"step_up_attempts":    {NonApp: "passkey step-up attempts in flight, keyed by state hash and bound to a session; carries no app column"},
	"spent_gestures":      {NonApp: "Keymail gestures a step-up callback accepted, keyed by address and auth_time; names no app"},
	// interactivepolicy.go. Keyed by the app row's lifetime id, like
	// app_stars; it carries no app column and no account. A host-claim
	// console refuses every interactive session, so the policy is never read
	// there.
	"interactive_policies": {NonApp: "interactive session policy keyed by app lifetime; names no app or account, and a host-claim console refuses interactive sessions"},
	// Process sizes (processsizes_store.go). The first two are keyed by the
	// app row's lifetime id, like interactive_policies, and carry no app
	// column and no account; the third is the deployment's. Process sizes
	// are refused under host claims (spec §3 of the process sizes design),
	// so a host-claim console writes no size and no publication state.
	"app_process_sizes":            {NonApp: "wanted process sizes keyed by app lifetime and process; names no app or account, and process sizes are refused under host claims"},
	"app_process_size_publication": {NonApp: "publication state of the process sizes keyed by app lifetime; names no app or account, and process sizes are refused under host claims"},
	"app_process_sizes_tracked":    {NonApp: "marker that an app lifetime has had a process size, keyed by app lifetime; names no app or account, and process sizes are refused under host claims"},
	"console_obligations":          {NonApp: "what the deployment owes whatever its apps do next (the process sizes console floor); one row per obligation, names no app or account"},

	// The sign-in gate's account-scoped and console-wide tables
	// (signin_store.go, spec §5.2, §6.2).
	"signin_revocations":   {NonApp: "member removals queued for the sign-in revocation list, keyed by account and subject; names no app, and survives the account's reaping so its final cutoff is published"},
	"signin_lists":         {NonApp: "the account's sign-in revocation list bookkeeping (revision reserved, last published); names no app"},
	"signin_secret":        {NonApp: "the console's own sign-in subject and attempt keys; names no account and no app"},
	"signin_attempts_used": {NonApp: "spent sign-in attempt ids and their expiry, console-wide; names no account and no app"},

	"platform_grants":        {NonApp: "an account's platform grant and its generation, keyed by account; names no app"},
	"platform_pending_mints": {NonApp: "customer account creates a platform has been promised, keyed by mint id and platform sqid; names no app"},

	"domain_contacts":       {NonApp: "registrant contact details and handle, keyed by account; names no app"},
	"domain_registrations":  {NonApp: "domain ownership and renewal records, keyed by domain and account; names no app"},
	"domain_saved_contacts": {NonApp: "saved registrant contacts and handles, keyed by account; names no app"},
	"domain_meta":           {NonApp: "domain migration bookkeeping, keyed by name; names no account or app"},

	// Plans 6b's billing tables.
	"billing_checkout_intents":     {NonApp: "an account's Checkout intent and its prepared provider requests, keyed by account; names no app"},
	"billing_boxes":                {NonApp: "what an account pays for managed boxes, keyed by account; names no app"},
	"billing_box_checkout_intents": {NonApp: "an account's Checkout intent for managed boxes, keyed by account; names no app"},
	"billing_house":                {NonApp: "house accounts an operator marked, keyed by account; names no app"},
	"billing_retirements":          {NonApp: "accounts whose deletion is in progress, keyed by account; names no app"},
	"billing_restore_checks":       {NonApp: "an account's late-restore verification obligations; names no app"},
	"managed_ops":                  {NonApp: "account-owned fleet operations; no app identity"},
	"managed_boxes":                {NonApp: "fleet box reservations; no app identity"},
	"fleet_box_maintenance":        {NonApp: "a fleet box's maintenance (#1900); its key lists name records, and it is never written on a host-claim console, which refuses maintenance"},
	"managed_request_aliases":      {NonApp: "account-scoped fleet request replay; no app identity"},
	"managed_fleet_storage":        {NonApp: "fleet storage and sealed credentials; no app identity"},
	"billing_operations":           {NonApp: "an account's billing operations, each one prepared provider request and its outcome, keyed by subscription; names no app"},

	// The billing dashboard's money record (billingpayments_store.go).
	"billing_payments":       {NonApp: "money received, refunded or kept as fees, one row per provider balance movement, with the account; names no app"},
	"billing_payment_cursor": {NonApp: "how far the payment reconcile has read; names no app"},
	"billing_eur_rates":      {NonApp: "daily euro reference rates; names no app"},
	"billing_arr_daily":      {NonApp: "daily recurring revenue totals; names no app"},
	"billing_account_daily":  {NonApp: "each account's yearly amount per day; names no app"},

	"managed_fleet_delivered_keys": {NonApp: "fleet access key IDs ever delivered to boxes; no app identity"},
	"managed_sweep_state":          {NonApp: "the managed orphan sweep's last run time; names no fleet, box or app"},

	"analytics_prune_state": {NonApp: "the console retention sweep clock and resume position; no app lifecycle authority"},

	// The alert engine's tables (alertstore.go). A scope is "fleet" or an
	// account; subjects name boxes, services and apps as message text only.
	"alert_connectors":    {NonApp: "alert destinations, keyed by id and owned by a scope (fleet or an account); names no app"},
	"alert_rules":         {NonApp: "alert rule settings per scope and rule; names no app"},
	"alert_subscriptions": {NonApp: "which connectors a scope's rule notifies; names no app"},
	"alert_incidents":     {NonApp: "alert incidents per scope and rule, with member subjects as text; no app state or lifecycle authority"},
	"alert_fires":         {NonApp: "an hour of alert fire times per scope, rule and subject, for flap detection; no app state"},
	"alert_outbox":        {NonApp: "queued alert messages, keyed by id and bound to a connector and incident; names no app"},
	"alert_tokens":        {NonApp: "alert confirm, unsubscribe and snooze links, keyed by token hash; names no app"},
	"alert_snoozes":       {NonApp: "alert snoozes per scope, rule and subject; no app state"},
	"alert_meta":          {NonApp: "the alert engine's one-shot markers"},
	// The per-app alert tables (alertappstore.go) name apps by account
	// sqid. The alert engine is off on a host-claim console, so nothing
	// there writes them, and the app-removal deletes match no rows.
	"alert_copy_listings": {Sqid: "account", App: "app", Refuse: "app alerts require claims mode off: the alert engine does not run on a host-claim console"},
	"alert_app_rules":     {Sqid: "account", App: "app", Refuse: "app alerts require claims mode off: the alert engine does not run on a host-claim console"},

	// Platform inference's deployment-wide tables (inference_store.go).
	"inference_aliases":  {NonApp: "the model names the inference gateway offers and the vendor models they map to; deployment-wide, names no account and no app"},
	"inference_prices":   {NonApp: "inference sell prices per model alias and currency, and the vendor's cost; deployment-wide, names no account and no app"},
	"inference_credits":  {NonApp: "operator credits to an account's inference balance, one entry per random id, keyed by account sqid; names no app"},
	"inference_accounts": {NonApp: "an account's inference currency, fixed by its first credit, keyed by account sqid; names no app"},
	"inference_publish":  {NonApp: "the console's one inference publication record (revision, hashes, behind and recover times, the publish obligation); names no account and no app"},

	// The launch sponsorship rule (plansponsor.go).
	"plan_launch_sponsorship": {NonApp: "the launch sponsorship rule the console started with (cutoff, plan, sponsored limits); one row, names no app"},
}

// claimSQLReservedName is the TEMP permit table. A main-schema table by that
// name is refused so it can never shadow the permit table.
const claimSQLReservedName = "claim_permit"

func claimQ(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func claimAppish(col string) bool {
	c := strings.ToLower(col)
	return c == "app" || c == "apps" || c == "app_id" ||
		strings.HasPrefix(c, "app_") || strings.HasSuffix(c, "_app") || strings.HasSuffix(c, "_app_id")
}

// claimSQLCensus reads sqlite_master and refuses any schema the gate cannot
// account for: an unclassified table, a view, a trigger, a virtual table, an
// attached database, a NonApp table that carries an app reference or a foreign
// key to a gated table, a gated table whose columns are missing, or an app
// column the spec does not enforce. db must be a trusted (unvalidated) handle.
// It returns the classified specs of the tables that exist.
func claimSQLCensus(db *sql.DB, tables map[string]claimSQLTable) (map[string]claimSQLTable, error) {
	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	type obj struct{ kind, name, ddl string }
	var objs []obj
	rows, err := db.Query(`SELECT type, name, COALESCE(sql, '') FROM main.sqlite_master ORDER BY type, name`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var o obj
		if err := rows.Scan(&o.kind, &o.name, &o.ddl); err != nil {
			rows.Close()
			return nil, err
		}
		objs = append(objs, o)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}

	var dbs []string
	rows, err = db.Query(`SELECT name FROM pragma_database_list`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		dbs = append(dbs, n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, n := range dbs {
		if n != "main" && n != "temp" {
			bad("attached database %q", n)
		}
	}

	present := map[string]claimSQLTable{}
	for _, o := range objs {
		switch o.kind {
		case "index":
			continue
		case "table":
			if strings.HasPrefix(o.name, "sqlite_") {
				continue // sqlite_sequence and friends: engine bookkeeping
			}
			if strings.EqualFold(o.name, claimSQLReservedName) {
				bad("table %q uses the reserved permit table name", o.name)
				continue
			}
			if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(o.ddl)), "CREATE VIRTUAL") {
				bad("table %q is a virtual table", o.name)
				continue
			}
			spec, ok := tables[o.name]
			if o.name == "_litestream_seq" || o.name == "_litestream_lock" || o.name == consolebackup.MarkTable {
				// Made as copying starts, not by the schema, and checked like the rest.
				spec, ok = claimSQLTable{NonApp: "the database backup's own (internal/consolebackup); names no app"}, true
			}
			if !ok {
				bad("table %q is not classified in claimSQLTables", o.name)
				continue
			}
			present[o.name] = spec
		default:
			bad("unexpected %s %q in the main schema", o.kind, o.name)
		}
	}

	cols := map[string]map[string]bool{}
	parents := map[string][]string{}
	for name := range present {
		rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, name)
		if err != nil {
			return nil, err
		}
		cols[name] = map[string]bool{}
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				rows.Close()
				return nil, err
			}
			cols[name][c] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		rows, err = db.Query(`SELECT "table" FROM pragma_foreign_key_list(?)`, name)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				rows.Close()
				return nil, err
			}
			parents[name] = append(parents[name], p)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}

	names := make([]string, 0, len(present))
	for n := range present {
		names = append(names, n)
	}
	sort.Strings(names)
	gated := func(n string) bool { s, ok := present[n]; return ok && s.NonApp == "" }
	for _, name := range names {
		spec := present[name]
		spec.cols = make([]string, 0, len(cols[name]))
		for c := range cols[name] {
			spec.cols = append(spec.cols, c)
		}
		sort.Strings(spec.cols)
		present[name] = spec
		var appCols []string
		labels := map[string]bool{}
		if spec.NonApp == "" {
			for _, c := range spec.Labels {
				labels[c] = true
				if !cols[name][c] {
					bad("table %q: label column %q is missing", name, c)
				}
			}
		}
		for c := range cols[name] {
			if claimAppish(c) && !labels[c] {
				appCols = append(appCols, c)
			}
		}
		sort.Strings(appCols)
		if spec.NonApp != "" {
			for _, p := range parents[name] {
				if gated(p) {
					bad("table %q is NonApp but has a foreign key to gated table %q", name, p)
				}
			}
			if len(appCols) > 0 {
				bad("table %q is NonApp but has app column(s) %v", name, appCols)
			}
			continue
		}
		if spec.App == "" {
			bad("gated table %q has no App column in its spec", name)
			continue
		}
		scopeTable, scopeCols := name, cols[name]
		if spec.Via != nil {
			v := spec.Via
			if !gated(v.Parent) || present[v.Parent].Via != nil {
				bad("table %q: Via parent %q must be a gated table without Via", name, v.Parent)
				continue
			}
			if !cols[name][v.ChildCol] {
				bad("table %q: missing Via child column %q", name, v.ChildCol)
			}
			if !cols[v.Parent][v.ParentCol] {
				bad("table %q: missing Via parent column %q.%q", name, v.Parent, v.ParentCol)
			}
			scopeTable, scopeCols = v.Parent, cols[v.Parent]
		}
		for _, c := range []string{spec.Account, spec.Sqid, spec.App, spec.AppID} {
			if c != "" && !scopeCols[c] {
				bad("table %q: spec column %q is missing from %q", name, c, scopeTable)
			}
		}
		if spec.Via == nil {
			for _, c := range appCols {
				if c != spec.App && c != spec.AppID {
					bad("gated table %q has app column %q that its spec does not enforce", name, c)
				}
			}
		} else if len(appCols) > 0 {
			bad("Via table %q carries its own app column(s) %v; give it a direct spec", name, appCols)
		}
		if spec.Account == "" && spec.Sqid == "" && spec.AppID == "" && spec.Refuse == "" {
			// A permit for an app name alone would cover every account's app
			// of that name. Such a table is only acceptable when it refuses
			// every write (the legacy owners shape).
			bad("gated table %q is matched on app name alone; add an account column to its spec or refuse it", name)
		}
		for mode, allowed := range spec.Terminal {
			if mode == claimModeEffect || !claimKnownMode(mode) {
				bad("table %q: Terminal names %q, which is not a terminal mode", name, mode)
			}
			if spec.Via != nil || spec.AppID == "" {
				bad("table %q: Terminal updates need a direct app_id column", name)
			}
			for _, c := range allowed {
				if !cols[name][c] {
					bad("table %q: Terminal column %q is missing", name, c)
				}
				if c == spec.Account || c == spec.Sqid || c == spec.App || c == spec.AppID {
					bad("table %q: Terminal column %q is a scope column", name, c)
				}
			}
		}
		if c := spec.PurgeMonotone; c != "" && (!cols[name][c] || c == spec.Account || c == spec.Sqid || c == spec.App || c == spec.AppID || spec.Via != nil) {
			bad("table %q: PurgeMonotone column %q is missing or a scope column", name, c)
		}
		if c, sc := spec.RevokeFree, spec.RevokeScope; c != "" || sc != "" {
			scopeCol := func(x string) bool { return x == spec.Account || x == spec.Sqid || x == spec.App || x == spec.AppID }
			if c == "" || sc == "" || c == sc || !cols[name][c] || !cols[name][sc] || scopeCol(c) || scopeCol(sc) || spec.Via != nil || spec.Refuse != "" {
				bad("table %q: RevokeFree %q and RevokeScope %q must both be present, distinct, not scope columns, on a direct unrefused table", name, c, sc)
			}
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrClaimSQLCensus, strings.Join(problems, "; "))
	}
	return present, nil
}

// ---- trigger generation -----------------------------------------------------

func (t claimSQLTable) col(row, column string) string {
	if t.Via == nil {
		return row + "." + claimQ(column)
	}
	v := t.Via
	return "(SELECT x." + claimQ(column) + " FROM " + claimQ(v.Parent) + " x WHERE x." + claimQ(v.ParentCol) + " = " + row + "." + claimQ(v.ChildCol) + ")"
}

// match is the permit predicate (over alias p) that row ("NEW" or "OLD")
// belongs to p's scope under mode. A row that has an app_id belongs to that
// incarnation only; a predecessor's or successor's permit does not cover it.
// An effect permit may also adopt an unidentified (empty app_id) row; a terminal
// permit never does, and needs a non-empty app_id equal to its own.
func (t claimSQLTable) match(row, mode string) string {
	parts := []string{"p.mode = '" + mode + "'", "p.app = " + t.col(row, t.App)}
	if t.Account != "" {
		parts = append(parts, "p.account_id = "+t.col(row, t.Account))
	}
	if t.Sqid != "" {
		parts = append(parts, "p.sqid = "+t.col(row, t.Sqid))
	}
	if t.AppID != "" {
		e := t.col(row, t.AppID)
		if mode == claimModeEffect {
			parts = append(parts, "(p.app_id = "+e+" OR "+e+" = '')")
		} else {
			parts = append(parts, "p.app_id <> ''", "p.app_id = "+e)
		}
	}
	return strings.Join(parts, " AND ")
}

// retired is the purge predicate for row: the retired incarnation's exact
// app_id where the table has one. A table without app_id is keyed by
// (account, app) alone, so its rows count as the retired incarnation's only
// while no apps row names a different incarnation of that name (the claim
// purge deletes the retired apps row first, in the same transaction). Without
// an apps table to consult there is no purge branch at all.
func (t claimSQLTable) retired(row string, hasApps bool) (string, bool) {
	w := t.match(row, claimModePurge)
	if t.AppID == "" {
		if !hasApps {
			return "", false
		}
		w += " AND NOT EXISTS (SELECT 1 FROM apps a WHERE a.account_id = p.account_id AND a.app = p.app AND a.app_id <> p.app_id)"
	}
	return w, true
}

func claimPermitExists(where string) string {
	return "EXISTS (SELECT 1 FROM " + claimSQLReservedName + " p WHERE " + where + ")"
}

// claimTrue wraps c in COALESCE so a NULL can never read as "not denied":
// the trigger raises on `NOT cond`, and NOT NULL is NULL.
func claimTrue(c string) string { return "COALESCE(" + c + ", 0)" }

// unchanged is "every column except allowed is the same in OLD and NEW".
func (t claimSQLTable) unchanged(allowed ...string) string {
	skip := map[string]bool{}
	for _, c := range allowed {
		skip[c] = true
	}
	var parts []string
	for _, c := range t.cols {
		if !skip[c] {
			parts = append(parts, "OLD."+claimQ(c)+" IS NEW."+claimQ(c))
		}
	}
	if len(parts) == 0 {
		return "1"
	}
	return "(" + strings.Join(parts, " AND ") + ")"
}

// effect is 1 when an effect permit covers row.
func (t claimSQLTable) effect(row string) string {
	c := claimPermitExists(t.match(row, claimModeEffect))
	if t.FreeWhenNoApp {
		c = "(" + t.col(row, t.App) + " = '' OR " + c + ")"
	}
	return claimTrue(c)
}

const claimDenyMessage = "claim: app write not permitted"

// claimTriggerSQL is the three BEFORE triggers of one gated table:
//
//	INSERT  an effect permit covers NEW
//	UPDATE  effect permits cover OLD and NEW; or one terminal permit covers
//	        OLD and NEW with the same app_id and only its columns change; or
//	        one purge permit covers both and only PurgeMonotone rises; or,
//	        with no permit, a RevokeFree revoke of a RevokeScope row
//	DELETE  an effect permit covers OLD, or a purge permit's retired rows do
func claimTriggerSQL(name string, t claimSQLTable, hasApps bool) []string {
	on := " ON " + claimQ(name) + " BEGIN SELECT RAISE(ABORT, '" + claimDenyMessage + "') WHERE "
	mk := func(event, where string) string {
		return "CREATE TEMP TRIGGER IF NOT EXISTS " + claimQ("claim_"+event+"_"+name) + " BEFORE " + strings.ToUpper(event) + on + where + "; END"
	}
	if t.Refuse != "" {
		return []string{mk("insert", "1"), mk("update", "1"), mk("delete", "1")}
	}
	update := []string{"(" + t.effect("OLD") + " AND " + t.effect("NEW") + ")"}
	modes := make([]string, 0, len(t.Terminal))
	for m := range t.Terminal {
		modes = append(modes, m)
	}
	sort.Strings(modes)
	for _, m := range modes {
		same := claimTrue(claimPermitExists(t.match("OLD", m) + " AND " + t.match("NEW", m)))
		update = append(update, "("+same+" AND "+t.unchanged(t.Terminal[m]...)+")")
	}
	del := []string{t.effect("OLD")}
	oldRetired, okOld := t.retired("OLD", hasApps)
	if okOld {
		del = append(del, claimTrue(claimPermitExists(oldRetired)))
		if c := t.PurgeMonotone; c != "" {
			newRetired, _ := t.retired("NEW", hasApps)
			both := claimTrue(claimPermitExists(oldRetired + " AND " + newRetired))
			rises := claimTrue("NEW." + claimQ(c) + " > OLD." + claimQ(c))
			update = append(update, "("+both+" AND "+rises+" AND "+t.unchanged(c)+")")
		}
	}
	if c := t.RevokeFree; c != "" {
		revokes := claimTrue("OLD." + claimQ(t.RevokeScope) + " != 0 AND OLD." + claimQ(c) + " = 0 AND NEW." + claimQ(c) + " > 0")
		update = append(update, "("+revokes+" AND "+t.unchanged(c)+")")
	}
	return []string{
		mk("insert", "NOT "+t.effect("NEW")),
		mk("update", "NOT ("+strings.Join(update, " OR ")+")"),
		mk("delete", "NOT ("+strings.Join(del, " OR ")+")"),
	}
}

type claimArm struct {
	stmts    []string
	triggers int
	needSqid bool
}

func buildClaimArm(present map[string]claimSQLTable) claimArm {
	a := claimArm{stmts: []string{
		// REPLACE's implicit delete only fires DELETE triggers with this on.
		"PRAGMA recursive_triggers=ON",
		"CREATE TEMP TABLE IF NOT EXISTS " + claimSQLReservedName + " (account_id INTEGER NOT NULL, sqid TEXT, app TEXT NOT NULL, app_id TEXT NOT NULL, mode TEXT NOT NULL CHECK (mode IN ('" +
			claimModeEffect + "', '" + claimModePurge + "', '" + claimModeRestore + "', '" + claimModeTrash + "')))",
	}}
	apps, ok := present["apps"]
	hasApps := ok && apps.NonApp == "" && apps.Via == nil && apps.Account == "account_id" && apps.App == "app" && apps.AppID == "app_id"
	names := make([]string, 0, len(present))
	for n, t := range present {
		if t.NonApp == "" {
			names = append(names, n)
			if t.Sqid != "" {
				a.needSqid = true
			}
		}
	}
	sort.Strings(names)
	for _, n := range names {
		ts := claimTriggerSQL(n, present[n], hasApps)
		a.stmts = append(a.stmts, ts...)
		a.triggers += len(ts)
	}
	return a
}

// ---- SQL inspection ---------------------------------------------------------

type claimSQLInfo struct{ write bool }

var claimSQLFirstWords = map[string]bool{
	"select": true, "values": true, "with": true,
	"insert": true, "replace": true, "update": true, "delete": true,
}

var claimSQLWriteWords = map[string]bool{"insert": true, "replace": true, "update": true, "delete": true}

func claimBlockedWord(w string) bool {
	return w == claimSQLReservedName || strings.HasPrefix(w, "claim_sql_") || strings.HasPrefix(w, "sqlite_") || w == "pragma" || strings.HasPrefix(w, "pragma_") || w == "load_extension"
}

func claimBlockedLiteral(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	// SQLite accepts a string literal where an identifier is expected, so the
	// permit table and sqlite_* are refused in literals too.
	return strings.Contains(l, claimSQLReservedName) || strings.Contains(l, "claim_sql_") || strings.HasPrefix(l, "sqlite_")
}

func claimWordByte(b byte) bool {
	return b == '_' || b == '$' || b >= 0x80 || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// readClaimQuoted reads a quote-delimited run starting at q[i] (the opening
// quote) and returns its unescaped content and the index after the closer.
func readClaimQuoted(q string, i int, quote byte) (string, int) {
	var b strings.Builder
	for j := i + 1; j < len(q); j++ {
		if q[j] == quote {
			if j+1 < len(q) && q[j+1] == quote {
				b.WriteByte(quote)
				j++
				continue
			}
			return b.String(), j + 1
		}
		b.WriteByte(q[j])
	}
	return b.String(), len(q)
}

// inspectClaimSQL splits q into statements exactly as SQLite would (string
// literals, quoted identifiers and comments never hide a `;`), and refuses the
// whole text if any statement is not a plain SELECT/INSERT/UPDATE/DELETE/
// REPLACE/WITH/VALUES, or names the permit table or sqlite_*. This is what
// shuts the multi-statement loopholes. write reports whether any statement
// may mutate; it is conservative (the scalar replace() counts).
//
// TEMP is not blocked by name: claim_permit is the only TEMP table, CREATE is
// not an allowed first word, and sqlite_temp_master is caught by its prefix.
func inspectClaimSQL(q string) (claimSQLInfo, error) {
	var info claimSQLInfo
	var words []string
	flush := func() error {
		defer func() { words = words[:0] }()
		if len(words) == 0 {
			return nil
		}
		if !claimSQLFirstWords[words[0]] {
			return fmt.Errorf("%w: %s statement", ErrClaimSQLForbidden, words[0])
		}
		for _, w := range words {
			if claimBlockedWord(w) {
				return fmt.Errorf("%w: reference to %s", ErrClaimSQLForbidden, w)
			}
			if claimSQLWriteWords[w] {
				info.write = true
			}
		}
		return nil
	}
	n := len(q)
	for i := 0; i < n; {
		ch := q[i]
		switch {
		case ch == ';':
			if err := flush(); err != nil {
				return info, err
			}
			i++
		case ch == '-' && i+1 < n && q[i+1] == '-':
			j := strings.IndexByte(q[i:], '\n')
			if j < 0 {
				i = n
			} else {
				i += j + 1
			}
		case ch == '/' && i+1 < n && q[i+1] == '*':
			j := strings.Index(q[i+2:], "*/")
			if j < 0 {
				i = n
			} else {
				i += j + 4
			}
		case ch == '\'':
			lit, next := readClaimQuoted(q, i, '\'')
			if claimBlockedLiteral(lit) {
				return info, fmt.Errorf("%w: reference in string literal", ErrClaimSQLForbidden)
			}
			i = next
		case ch == '"' || ch == '`':
			id, next := readClaimQuoted(q, i, ch)
			words = append(words, strings.ToLower(id))
			i = next
		case ch == '[':
			j := strings.IndexByte(q[i+1:], ']')
			if j < 0 {
				words = append(words, strings.ToLower(q[i+1:]))
				i = n
			} else {
				words = append(words, strings.ToLower(q[i+1:i+1+j]))
				i += j + 2
			}
		case claimWordByte(ch):
			j := i
			for j < n && claimWordByte(q[j]) {
				j++
			}
			words = append(words, strings.ToLower(q[i:j]))
			i = j
		default:
			i++
		}
	}
	if err := flush(); err != nil {
		return info, err
	}
	return info, nil
}

// ---- the gate ---------------------------------------------------------------

type claimGate struct {
	path     string
	physical string
	instance string
	d        *sqlite.Driver
	dsn      string

	armed atomic.Bool
	mu    sync.RWMutex
	arm   claimArm
	// viewG is the goroutine holding the bound view's connection, 0 when
	// none (claim_sql_outer.go).
	viewG atomic.Uint64
}

func (g *claimGate) armSnapshot() claimArm {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.arm
}

func (g *claimGate) needSqid() bool { return g.armSnapshot().needSqid }

// hook is the sqlite connection hook: once armed it installs the permit table
// and triggers on every new connection, before database/sql ever sees it.
func (g *claimGate) hook(conn sqlite.ExecQuerierContext, _ string) error {
	if !g.armed.Load() {
		return nil
	}
	for _, s := range g.armSnapshot().stmts {
		if _, err := conn.ExecContext(context.Background(), s, nil); err != nil {
			return fmt.Errorf("claim sql arm: %w", err)
		}
	}
	return nil
}

type claimInnerConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
}

type claimConnector struct {
	g       *claimGate
	trusted bool // boot handle: armed triggers, but no statement vetting
}

func (k claimConnector) Driver() driver.Driver { return k.g.d }

func (k claimConnector) Connect(ctx context.Context) (driver.Conn, error) {
	raw, err := k.g.d.Open(k.g.dsn)
	if err != nil {
		return nil, err
	}
	inner, ok := raw.(claimInnerConn)
	if !ok {
		raw.Close()
		return nil, errors.New("console: sqlite driver connection lacks the context interfaces the claim gate needs")
	}
	// Per-connection settings Open applies once to its single connection;
	// a recycled connection must not lose them.
	for _, p := range []string{"PRAGMA busy_timeout=5000", "PRAGMA synchronous=FULL"} {
		if _, err := inner.ExecContext(ctx, p, nil); err != nil {
			inner.Close()
			return nil, err
		}
	}
	return &claimConn{g: k.g, inner: inner, trusted: k.trusted}, nil
}

// claimConn wraps one sqlite connection. database/sql serializes calls into
// it, so its fields need no lock of their own.
//
// sealed outlives the binding: a public operation that was already queued on
// this connection when its scope ended is refused until the pool resets the
// connection for its next user.
type claimConn struct {
	g       *claimGate
	inner   claimInnerConn
	trusted bool
	armed   bool
	bad     bool
	sealed  bool
	tx      *claimTx
	bind    atomic.Pointer[claimBinding]
	rows    map[*claimRows]struct{}
}

// usable is the public-operation gate. Every statement, prepare, begin,
// prepared execution and row step that reaches the driver passes it under the
// driver-connection lock, so a handle sealed before a commit can never run
// after that commit begins.
func (c *claimConn) usable() error {
	if c.bad {
		return driver.ErrBadConn
	}
	if c.sealed {
		return ErrClaimSQLRevoked
	}
	if b := c.bind.Load(); b != nil && b.closed() {
		return ErrClaimSQLRevoked
	}
	return nil
}

// trackRows wraps rows opened while a binding is attached, so the batch
// commit and unbind can finish every statement still in progress.
func (c *claimConn) trackRows(r driver.Rows) driver.Rows {
	if c.bind.Load() == nil {
		return r
	}
	w := &claimRows{c: c, inner: r}
	if c.rows == nil {
		c.rows = map[*claimRows]struct{}{}
	}
	c.rows[w] = struct{}{}
	return w
}

// closeRows finishes every tracked statement. Called under the driver lock.
func (c *claimConn) closeRows() {
	for r := range c.rows {
		r.closeInner()
	}
}

func (c *claimConn) vet(q string) (claimSQLInfo, error) {
	if c.trusted || !c.g.armed.Load() {
		return claimSQLInfo{}, nil
	}
	return inspectClaimSQL(q)
}

// ensureArmed installs the permit table and triggers if this connection was
// opened before the gate armed. The statements are idempotent, so a
// connection the hook already armed just repeats them once.
func (c *claimConn) ensureArmed(ctx context.Context) error {
	if c.armed || !c.g.armed.Load() {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	for _, s := range c.g.armSnapshot().stmts {
		if _, err := c.inner.ExecContext(ctx, s, nil); err != nil {
			return err
		}
	}
	c.armed = true
	return nil
}

func (c *claimConn) authorizeWrite(ctx context.Context, write bool) error {
	if !write {
		return nil
	}
	if c.bad {
		return driver.ErrBadConn
	}
	if c.tx != nil {
		c.tx.wrote = true
	}
	if b := c.bind.Load(); b != nil {
		return b.authorize(ctx, c)
	}
	return nil
}

func (c *claimConn) Prepare(q string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), q)
}

func (c *claimConn) Close() error { return c.inner.Close() }

func (c *claimConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *claimConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if err := c.usable(); err != nil {
		return nil, err
	}
	if err := c.ensureArmed(ctx); err != nil {
		return nil, err
	}
	var inner driver.Tx
	var err error
	if b := c.bind.Load(); b != nil && b.outer != nil {
		if c.tx != nil {
			return nil, ErrClaimSQLScope
		}
		err = c.innerExec(ctx, "SAVEPOINT claim_batch_statement")
		inner = &claimSavepoint{c: c}
	} else {
		inner, err = c.inner.BeginTx(ctx, opts)
	}
	if err != nil {
		return nil, err
	}
	t := &claimTx{c: c, inner: inner, bind: c.bind.Load(), ctx: ctx}
	c.tx = t
	return t, nil
}

func (c *claimConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	if err := c.usable(); err != nil {
		return nil, err
	}
	info, err := c.vet(q)
	if err != nil {
		return nil, err
	}
	if err := c.ensureArmed(ctx); err != nil {
		return nil, err
	}
	st, err := c.inner.PrepareContext(ctx, q)
	if err != nil {
		return nil, err
	}
	_, view := ctx.Value(claimViewStmt{}).(bool)
	return &claimStmt{c: c, inner: st, write: info.write, view: view}, nil
}

func (c *claimConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.usable(); err != nil {
		return nil, err
	}
	info, err := c.vet(q)
	if err != nil {
		return nil, err
	}
	if err := c.ensureArmed(ctx); err != nil {
		return nil, err
	}
	if err := c.authorizeWrite(ctx, info.write); err != nil {
		return nil, err
	}
	return c.inner.ExecContext(ctx, q, args)
}

func (c *claimConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.usable(); err != nil {
		return nil, err
	}
	info, err := c.vet(q)
	if err != nil {
		return nil, err
	}
	if err := c.ensureArmed(ctx); err != nil {
		return nil, err
	}
	if err := c.authorizeWrite(ctx, info.write); err != nil {
		return nil, err
	}
	rows, err := c.inner.QueryContext(ctx, q, args)
	if err != nil {
		return nil, err
	}
	return c.trackRows(rows), nil
}

// ResetSession runs when the pool hands the connection out again. A
// connection that still carries a binding, or whose permits could not be
// cleared, must never be reused.
func (c *claimConn) ResetSession(ctx context.Context) error {
	if c.bad || c.bind.Load() != nil {
		return driver.ErrBadConn
	}
	// A new user: handles of the previous scope are closed by now.
	c.sealed = false
	if r, ok := c.inner.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *claimConn) IsValid() bool {
	if c.bad || c.bind.Load() != nil {
		return false
	}
	if v, ok := c.inner.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

// innerInt runs a one-integer query straight on the sqlite connection.
func (c *claimConn) innerInt(ctx context.Context, q string) (int64, error) {
	rows, err := c.inner.QueryContext(ctx, q, nil)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	dest := make([]driver.Value, len(rows.Columns()))
	if err := rows.Next(dest); err != nil {
		return 0, err
	}
	n, ok := dest[0].(int64)
	if !ok {
		return 0, fmt.Errorf("claim sql: %q returned %T", q, dest[0])
	}
	return n, nil
}

func (c *claimConn) innerExec(ctx context.Context, q string, args ...driver.Value) error {
	nv := make([]driver.NamedValue, len(args))
	for i, a := range args {
		nv[i] = driver.NamedValue{Ordinal: i + 1, Value: a}
	}
	_, err := c.inner.ExecContext(ctx, q, nv)
	return err
}

// clearPermits empties the permit table and proves it. Outside a transaction
// only: a TEMP table is transactional, so a delete inside a transaction that
// later rolls back would bring the rows back.
func (c *claimConn) clearPermits() error {
	ctx := context.Background()
	if err := c.innerExec(ctx, "DELETE FROM "+claimSQLReservedName); err != nil {
		return err
	}
	n, err := c.innerInt(ctx, "SELECT count(*) FROM "+claimSQLReservedName)
	if err != nil {
		return err
	}
	if n != 0 {
		return errors.New("claim sql: permit table not empty after clear")
	}
	return nil
}

// bindScopes writes the permit rows and attaches the binding. The caller has
// already admitted every scope.
func (c *claimConn) bindScopes(ctx context.Context, b *claimBinding, sqids []string) error {
	if c.bad || c.tx != nil || c.bind.Load() != nil {
		return driver.ErrBadConn
	}
	if err := c.ensureArmed(ctx); err != nil {
		return err
	}
	for i, sc := range b.scopes {
		var sqid driver.Value // NULL when the account has no row: it then matches nothing
		if sqids[i] != "" {
			sqid = sqids[i]
		}
		if !claimKnownMode(sc.Mode) {
			if cerr := c.clearPermits(); cerr != nil {
				c.bad = true
				return fmt.Errorf("%w: %w", driver.ErrBadConn, cerr)
			}
			return fmt.Errorf("%w: unknown permit mode %q", ErrClaimSQLScope, sc.Mode)
		}
		if err := c.innerExec(ctx, "INSERT INTO "+claimSQLReservedName+" (account_id, sqid, app, app_id, mode) VALUES (?, ?, ?, ?, ?)",
			sc.AccountID, sqid, sc.App, sc.AppID, sc.Mode); err != nil {
			if cerr := c.clearPermits(); cerr != nil {
				c.bad = true
				return fmt.Errorf("%w: %w", driver.ErrBadConn, cerr)
			}
			return err
		}
	}
	c.bind.Store(b)
	return nil
}

// unbind revokes the binding, abandons any transaction still open on the
// connection, and clears the permits. If that cannot be proven the connection
// is poisoned and the pool discards it.
func (c *claimConn) unbind(b *claimBinding) error {
	b.revoked.Store(true)
	c.sealed = true
	c.closeRows()
	if t := c.tx; t != nil {
		// The public handle may already report ErrTxDone while its context's
		// rollback is queued. Abandoning written driver state is still a loss.
		if t.wrote && t.bind != nil {
			t.bind.lost.Store(true)
		}
		t.abort()
	}
	if b.outer != nil {
		if err := b.outer.Rollback(); err != nil {
			c.bad = true
		}
		b.outer = nil
	}
	c.bind.Store(nil)
	if err := c.clearPermits(); err != nil {
		c.bad = true
		return fmt.Errorf("%w: %w", driver.ErrBadConn, err)
	}
	return nil
}

// purgeDead removes the permit rows of scopes the callback has refused.
func (c *claimConn) purgeDead(b *claimBinding) error {
	for i, sc := range b.scopes {
		if !b.dead[i] {
			continue
		}
		if err := c.innerExec(context.Background(),
			"DELETE FROM "+claimSQLReservedName+" WHERE account_id = ? AND app = ? AND app_id = ? AND mode = ?",
			sc.AccountID, sc.App, sc.AppID, sc.Mode); err != nil {
			return err
		}
	}
	return nil
}

// armedState reports whether the permit table, every trigger and
// recursive_triggers are in place on this connection.
func (c *claimConn) armedState(ctx context.Context, wantTriggers int) error {
	if err := c.ensureArmed(ctx); err != nil {
		return err
	}
	n, err := c.innerInt(ctx, "SELECT count(*) FROM temp.sqlite_master WHERE type = 'trigger' AND name LIKE 'claim\\_%' ESCAPE '\\'")
	if err != nil {
		return err
	}
	if int(n) != wantTriggers {
		return fmt.Errorf("claim sql: %d triggers armed, want %d", n, wantTriggers)
	}
	r, err := c.innerInt(ctx, "PRAGMA recursive_triggers")
	if err != nil {
		return err
	}
	if r != 1 {
		return errors.New("claim sql: recursive_triggers is off")
	}
	return nil
}

// ---- binding ----------------------------------------------------------------

// claimBinding is one withClaimSQL scope on one connection.
type claimBinding struct {
	deadline time.Time
	batch    bool
	receipts []hostops.SQLReceiptScope
	outer    driver.Tx
	ctx      context.Context
	scopes   []claimSQLScope
	check    func(context.Context, claimSQLScope) error

	revoked atomic.Bool
	// lost records a public transaction that wrote and then ended without
	// committing other than by the callback's own rollback: its context
	// ended (database/sql rolled it back), or in a batch its commit failed.
	// The callback may have ignored that, so the scope fails and a batch
	// commits nothing.
	lost atomic.Bool
	// sealed refuses every public handle of the scope while the internal
	// batch commit still runs; only authorizeCommit passes it.
	sealed atomic.Bool
	mu     sync.Mutex
	dead   []bool
}

func (b *claimBinding) closed() bool { return b.revoked.Load() || b.sealed.Load() }

func (b *claimBinding) lostErr() error {
	if b.lost.Load() {
		return fmt.Errorf("%w: a transaction's writes were rolled back by its context or a failed commit", ErrClaimSQLScope)
	}
	return nil
}

// authorize runs the check callback for every live scope. The first refusal
// kills that scope (its permit row goes) and refuses the statement; once every
// scope is dead nothing is written at all.
func (b *claimBinding) authorize(ctx context.Context, c *claimConn) error {
	return b.admit(ctx, c, false)
}

// authorizeCommit is the batch commit's own authorization: the same checks,
// but it runs after the public handles were sealed.
func (b *claimBinding) authorizeCommit(ctx context.Context, c *claimConn) error {
	return b.admit(ctx, c, true)
}

func (b *claimBinding) admit(ctx context.Context, c *claimConn, commit bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.revoked.Load() || (!commit && b.sealed.Load()) {
		return ErrClaimSQLRevoked
	}
	if ctx == nil {
		ctx = b.ctx
	}
	if err := b.ctx.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(b.deadline) {
		return context.DeadlineExceeded
	}
	if ctx == nil {
		ctx = b.ctx
	}
	if err := c.purgeDead(b); err != nil {
		c.bad = true
		return err
	}
	live := 0
	for i, sc := range b.scopes {
		if b.dead[i] {
			continue
		}
		if err := b.check(ctx, sc); err != nil {
			b.dead[i] = true
			if perr := c.purgeDead(b); perr != nil {
				c.bad = true
			}
			return fmt.Errorf("%w: %w", ErrClaimSQLDenied, err)
		}
		live++
	}
	if live == 0 {
		return ErrClaimSQLDenied
	}
	return nil
}

// purge re-deletes dead scopes' permit rows after a transaction ends: a
// rollback undoes a delete made inside the transaction.
func (b *claimBinding) purge(c *claimConn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := c.purgeDead(b); err != nil {
		c.bad = true
	}
}

// ---- transactions and statements -------------------------------------------

// claimTx.ctx is the context database/sql began the transaction with. When it
// ends, database/sql rolls the transaction back on its own and the callback
// only sees ErrTxDone, so a rollback under a dead context is a loss, not a
// choice.
type claimTx struct {
	c     *claimConn
	inner driver.Tx
	bind  *claimBinding
	ctx   context.Context
	wrote bool
	done  bool
}

// lose marks the binding when a transaction that wrote ends uncommitted
// without the callback having chosen that. A failed commit returns its error
// to the Commit call, so outside a batch the callback owns that outcome; in a
// batch the receipt would hide it. A context rollback may reach no call at
// all, so it always counts.
func (t *claimTx) lose(commit bool) {
	if !t.wrote || t.bind == nil || (commit && !t.bind.batch) {
		return
	}
	t.bind.lost.Store(true)
}

func (t *claimTx) Commit() error {
	if t.done {
		return sql.ErrTxDone
	}
	if b := t.bind; b != nil {
		if b.closed() {
			t.lose(true)
			t.abortAndPurge()
			return ErrClaimSQLRevoked
		}
		if t.wrote {
			if err := b.authorize(b.ctx, t.c); err != nil {
				t.lose(true)
				t.abortAndPurge()
				return err
			}
		}
	}
	err := t.inner.Commit()
	t.done = true
	t.c.tx = nil
	if err != nil {
		t.lose(true)
	}
	if t.bind != nil {
		t.bind.purge(t.c)
	}
	return err
}

func (t *claimTx) Rollback() error {
	if t.done {
		return nil
	}
	if t.ctx != nil && t.ctx.Err() != nil {
		t.lose(false)
	}
	t.done = true
	err := t.inner.Rollback()
	t.c.tx = nil
	if t.bind != nil {
		t.bind.purge(t.c)
	}
	return err
}

// abort rolls back without touching the permit table (unbind clears it).
func (t *claimTx) abort() {
	if t.done {
		return
	}
	t.done = true
	_ = t.inner.Rollback()
	t.c.tx = nil
}

func (t *claimTx) abortAndPurge() {
	t.abort()
	if t.bind != nil {
		t.bind.purge(t.c)
	}
}

// claimStmt.view marks a statement prepared on a bound view. database/sql
// ties its rows to the caller's context alone, and finalises the statement
// when the view closes it even while those rows are open, so a retained
// result set would pin the connection or be stepped after finalisation. Such
// statements may execute but never return rows.
type claimStmt struct {
	c     *claimConn
	inner driver.Stmt
	write bool
	view  bool
}

// claimViewStmt is the prepare-context marker claimBoundDB sets.
type claimViewStmt struct{}

func (s *claimStmt) Close() error  { return s.inner.Close() }
func (s *claimStmt) NumInput() int { return s.inner.NumInput() }

func claimNamedToValues(args []driver.NamedValue) ([]driver.Value, error) {
	out := make([]driver.Value, len(args))
	for i, a := range args {
		if a.Name != "" {
			return nil, errors.New("console: named parameters are not supported through the claim gate")
		}
		out[i] = a.Value
	}
	return out, nil
}

func claimValuesToNamed(args []driver.Value) []driver.NamedValue {
	out := make([]driver.NamedValue, len(args))
	for i, a := range args {
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: a}
	}
	return out
}

func (s *claimStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.ExecContext(context.Background(), claimValuesToNamed(args))
}

func (s *claimStmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.QueryContext(context.Background(), claimValuesToNamed(args))
}

func (s *claimStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if err := s.c.usable(); err != nil {
		return nil, err
	}
	if err := s.c.ensureArmed(ctx); err != nil {
		return nil, err
	}
	if err := s.c.authorizeWrite(ctx, s.write); err != nil {
		return nil, err
	}
	if e, ok := s.inner.(driver.StmtExecContext); ok {
		return e.ExecContext(ctx, args)
	}
	vals, err := claimNamedToValues(args)
	if err != nil {
		return nil, err
	}
	//lint:ignore SA1019 the only way to run a statement on a driver without StmtExecContext, as database/sql does
	return s.inner.Exec(vals)
}

func (s *claimStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if s.view {
		return nil, fmt.Errorf("%w: rows from a statement prepared on a claim SQL view; query the view directly", ErrClaimSQLForbidden)
	}
	if err := s.c.usable(); err != nil {
		return nil, err
	}
	if err := s.c.ensureArmed(ctx); err != nil {
		return nil, err
	}
	if err := s.c.authorizeWrite(ctx, s.write); err != nil {
		return nil, err
	}
	var rows driver.Rows
	var err error
	if q, ok := s.inner.(driver.StmtQueryContext); ok {
		rows, err = q.QueryContext(ctx, args)
	} else {
		vals, verr := claimNamedToValues(args)
		if verr != nil {
			return nil, verr
		}
		//lint:ignore SA1019 the only way to run a statement on a driver without StmtQueryContext, as database/sql does
		rows, err = s.inner.Query(vals)
	}
	if err != nil {
		return nil, err
	}
	return s.c.trackRows(rows), nil
}

// claimRows is a result set opened under a binding. A step after the scope
// is sealed is refused, and the commit finishes the statement first.
type claimRows struct {
	c      *claimConn
	inner  driver.Rows
	closed bool
}

func (r *claimRows) Columns() []string { return r.inner.Columns() }

func (r *claimRows) Next(dest []driver.Value) error {
	if r.closed {
		return ErrClaimSQLRevoked
	}
	if err := r.c.usable(); err != nil {
		r.closeInner()
		return err
	}
	return r.inner.Next(dest)
}

func (r *claimRows) Close() error {
	if r.closed {
		return nil
	}
	return r.closeInner()
}

func (r *claimRows) closeInner() error {
	if r.closed {
		return nil
	}
	r.closed = true
	delete(r.c.rows, r)
	return r.inner.Close()
}

// ---- the bound view ---------------------------------------------------------

// claimBoundDB is the sqlHandle a withClaimSQL callback sees: it runs on the
// one held connection. It tracks what it hands out so revoke can release
// everything, and hands out no driver handle.
type claimBoundDB struct {
	conn   *sql.Conn
	b      *claimBinding
	life   context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	closed bool
	txs    []*sql.Tx
	stmts  []*sql.Stmt
}

// opCtx lets revoke cancel an operation whose result outlives the call
// (rows, a transaction): database/sql closes them when their context ends,
// which is what releases the pinned connection.
func (d *claimBoundDB) opCtx(ctx context.Context) context.Context {
	c, cancel := context.WithCancel(ctx)
	context.AfterFunc(d.life, cancel)
	return c
}

func (d *claimBoundDB) Exec(q string, args ...any) (sql.Result, error) {
	return d.ExecContext(context.Background(), q, args...)
}

func (d *claimBoundDB) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if d.b.closed() {
		return nil, ErrClaimSQLRevoked
	}
	return d.conn.ExecContext(ctx, q, args...)
}

func (d *claimBoundDB) Query(q string, args ...any) (*sql.Rows, error) {
	return d.QueryContext(context.Background(), q, args...)
}

func (d *claimBoundDB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	if d.b.closed() {
		return nil, ErrClaimSQLRevoked
	}
	return d.conn.QueryContext(d.opCtx(ctx), q, args...)
}

func (d *claimBoundDB) QueryRow(q string, args ...any) *sql.Row {
	return d.QueryRowContext(context.Background(), q, args...)
}

func (d *claimBoundDB) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return d.conn.QueryRowContext(d.opCtx(ctx), q, args...)
}

func (d *claimBoundDB) Begin() (*sql.Tx, error) { return d.BeginTx(context.Background(), nil) }

func (d *claimBoundDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	if d.b.closed() {
		return nil, ErrClaimSQLRevoked
	}
	tx, err := d.conn.BeginTx(d.opCtx(ctx), opts)
	if err != nil {
		return nil, err
	}
	// Registration window: a handle created after closeHandles took its
	// snapshot is never joined, so release it here.
	d.mu.Lock()
	if d.closed || d.b.closed() {
		d.mu.Unlock()
		_ = tx.Rollback()
		return nil, ErrClaimSQLRevoked
	}
	d.txs = append(d.txs, tx)
	d.mu.Unlock()
	return tx, nil
}

func (d *claimBoundDB) Prepare(q string) (*sql.Stmt, error) {
	return d.PrepareContext(context.Background(), q)
}

func (d *claimBoundDB) PrepareContext(ctx context.Context, q string) (*sql.Stmt, error) {
	if d.b.closed() {
		return nil, ErrClaimSQLRevoked
	}
	st, err := d.conn.PrepareContext(context.WithValue(ctx, claimViewStmt{}, true), q)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	if d.closed || d.b.closed() {
		d.mu.Unlock()
		_ = st.Close()
		return nil, ErrClaimSQLRevoked
	}
	d.stmts = append(d.stmts, st)
	d.mu.Unlock()
	return st, nil
}

// closeHandles rolls back open transactions (so a retained *sql.Tx cannot
// pin the pool or replay a permit) and closes statements. A transaction still
// open here lost its writes to that rollback, so it is reported: the scope
// must not succeed, and a batch must not commit its receipt. Cleanup failures
// are reported too.
func (d *claimBoundDB) closeHandles() error {
	d.mu.Lock()
	d.closed = true
	txs, stmts := d.txs, d.stmts
	d.txs, d.stmts = nil, nil
	d.mu.Unlock()
	var errs []error
	for _, tx := range txs {
		switch err := tx.Rollback(); {
		case err == nil:
			errs = append(errs, fmt.Errorf("%w: transaction left open when the scope ended was rolled back", ErrClaimSQLScope))
		case !errors.Is(err, sql.ErrTxDone):
			errs = append(errs, err)
		}
	}
	for _, st := range stmts {
		if err := st.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	d.cancel()
	return errors.Join(errs...)
}

// revoke ends the scope: later commits and writes are refused, handles are
// closed, the permits are cleared and proven gone, and the connection goes
// back to the pool.

func (d *claimBoundDB) revoke() error {
	d.b.revoked.Store(true)
	herr := d.closeHandles()
	err := d.conn.Raw(func(dc any) error {
		c, ok := dc.(*claimConn)
		if !ok {
			return errors.New("console: claim SQL connection is not gated")
		}
		return c.unbind(d.b)
	})
	return errors.Join(herr, err, d.conn.Close())
}

// ---- Store entry points -----------------------------------------------------

func normalizeClaimScopes(in []claimSQLScope) ([]claimSQLScope, error) {
	seen := map[claimSQLScope]bool{}
	out := make([]claimSQLScope, 0, len(in))
	for _, sc := range in {
		if sc.AccountID <= 0 || sc.App == "" {
			return nil, fmt.Errorf("%w: account and app are required", ErrClaimSQLScope)
		}
		if !claimKnownMode(sc.Mode) {
			return nil, fmt.Errorf("%w: unknown permit mode %q", ErrClaimSQLScope, sc.Mode)
		}
		if sc.Mode != claimModeEffect && sc.AppID == "" {
			return nil, fmt.Errorf("%w: a %s permit needs an app_id", ErrClaimSQLScope, sc.Mode)
		}
		if !seen[sc] {
			seen[sc] = true
			out = append(out, sc)
		}
	}
	return out, nil
}

// withClaimSQL runs fn against a narrow view of the store that may write the
// given scopes' app rows. On a flag-off store it is just fn(s).
//
// Every scope must pass the remote check before the connection is acquired.
// Context, deadline and local capability checks guard each write and commit. The view holds the pool's connection for the duration,
// so fn must use only the *Store it is given (an outer store call from fn's
// goroutine is refused with errOuterStoreInView; one from a goroutine fn
// starts waits for that connection until its context ends), and neither fn
// nor check may call withClaimSQL again. Transactions, statements and rows from the view die when
// fn returns.
func (s *Store) withClaimSQL(ctx context.Context, scopes []claimSQLScope, check func(context.Context, claimSQLScope) error, fn func(*Store) error) error {
	return s.withPreparedClaimSQL(ctx, scopes, check, func(ctx context.Context, _ claimSQLScope) error { return ctx.Err() }, nil, false, fn)
}

func (s *Store) withPreparedClaimSQL(ctx context.Context, scopes []claimSQLScope, check, local func(context.Context, claimSQLScope) error, receipts []hostops.SQLReceiptScope, batch bool, fn func(*Store) error) (err error) {
	if s.gate == nil {
		return fn(s)
	}
	if s.bound != nil {
		return fmt.Errorf("%w: nested withClaimSQL", ErrClaimSQLScope)
	}
	if s.outerInsideView() {
		return errOuterStoreInView
	}
	if fn == nil || check == nil || local == nil || len(scopes) == 0 {
		return fmt.Errorf("%w: scopes, check and fn are required", ErrClaimSQLScope)
	}
	scopes, err = normalizeClaimScopes(scopes)
	if err != nil {
		return err
	}
	for _, sc := range scopes {
		if cerr := check(ctx, sc); cerr != nil {
			return fmt.Errorf("%w: %w", ErrClaimSQLDenied, cerr)
		}
	}
	conn, err := s.rawPool.Conn(ctx)
	if err != nil {
		return err
	}
	sqids := make([]string, len(scopes))
	if s.gate.needSqid() {
		for i, sc := range scopes {
			qerr := conn.QueryRowContext(ctx, `SELECT sqid FROM accounts WHERE id = ?`, sc.AccountID).Scan(&sqids[i])
			if qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
				conn.Close()
				return qerr
			}
		}
	}
	b := &claimBinding{ctx: ctx, scopes: scopes, check: local, deadline: time.Now().Add(hostops.SQLTransactionLifetime), batch: batch, receipts: receipts, dead: make([]bool, len(scopes))}
	berr := conn.Raw(func(dc any) error {
		c, ok := dc.(*claimConn)
		if !ok {
			return errors.New("console: claim SQL connection is not gated")
		}
		return c.bindScopes(ctx, b, sqids)
	})
	if berr != nil {
		conn.Close()
		return berr
	}
	life, cancel := context.WithCancel(context.Background())
	view := &claimBoundDB{conn: conn, b: b, life: life, cancel: cancel}
	vs := *s
	vs.db = view
	vs.bound = b
	s.gate.viewG.Store(goroutineID())
	defer func() {
		s.gate.viewG.Store(0)
		err = errors.Join(err, view.revoke())
		if !batch {
			// A batch reports this from endBatch, before its receipt.
			err = errors.Join(err, b.lostErr())
		}
	}()
	if batch {
		if err = conn.Raw(func(dc any) error { return dc.(*claimConn).beginBatch(ctx, b) }); err != nil {
			return err
		}
	}
	err = fn(&vs)
	if batch {
		// Seal before joining: from here no public handle reaches the driver,
		// whether retained, concurrent or already queued on the connection.
		// endBatch then commits under authorizeCommit alone.
		b.sealed.Store(true)
		err = errors.Join(err, view.closeHandles())
		err = errors.Join(err, conn.Raw(func(dc any) error { return dc.(*claimConn).endBatch(b, err == nil) }))
	}
	return err
}

// bootDB is the trusted, unvetted handle for idempotent schema checks and
// operator DDL. Flag-off it is the same pool as db. Keep callers to the boot
// seam: it is on the permit-seam AST list.
func (s *Store) bootDB() *sql.DB { return s.rawBoot }

// claimGated reports whether the structural SQL gate is armed on s.
func (s *Store) claimGated() bool { return s.gate != nil }

// OpenGated opens the console DB with the structural SQL gate armed. Open is
// unchanged and stays the flag-off path.
// Claim-mode SQL requires FS_IOC_GETFSUUID on the console DB filesystem:
// Linux 6.5+ with ext4, xfs or btrfs; tmpfs does not support it. Carloku's
// console must be checked before the flag goes on.
func OpenGated(path string) (*Store, error) {
	return openGated(path, path, claimSQLTables, func(s *Store) error {
		if err := s.migrate(); err != nil {
			return err
		}
		// No live passkey approval survives into claim mode, where the gate
		// refuses every approval write (sessionapprovals.go). Opening takes
		// no context to pass on.
		if err := s.endApprovalsForClaimMode(context.Background(), time.Now()); err != nil {
			return err
		}
		if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS claim_loss_pages (
  rule TEXT PRIMARY KEY,
  first_attempted_at INTEGER NOT NULL,
  attempted_at INTEGER NOT NULL
);`); err != nil {
			return err
		}
		// The earlier journal retained only the last attempt. Preserve that
		// durable time as the start for existing rows; record age is irrelevant.
		if _, err := s.db.Exec(`ALTER TABLE claim_loss_pages ADD COLUMN first_attempted_at INTEGER`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
		if _, err := s.db.Exec(`UPDATE claim_loss_pages SET first_attempted_at = attempted_at WHERE first_attempted_at IS NULL`); err != nil {
			return err
		}
		if _, err := s.db.Exec(`ALTER TABLE claim_loss_pages ADD COLUMN last_key TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
		return s.migrateClaimAppIdentity()
	})
}

func openGated(path, dsn string, tables map[string]claimSQLTable, migrate func(*Store) error) (st *Store, err error) {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	g := &claimGate{d: &sqlite.Driver{}, dsn: dsn, path: path}
	g.d.RegisterConnectionHook(g.hook)
	pool := sql.OpenDB(claimConnector{g: g})
	boot := sql.OpenDB(claimConnector{g: g, trusted: true})
	pool.SetMaxOpenConns(1) // one writer at a time, as Open
	boot.SetMaxOpenConns(1)
	defer func() {
		if err != nil {
			pool.Close()
			boot.Close()
		}
	}()
	if _, err = pool.Exec("PRAGMA journal_mode=WAL"); err != nil {
		return nil, err
	}
	s := newStore(pool)
	s.db = claimOuterDB{DB: pool, g: g}
	s.rawBoot, s.gate = boot, g
	// Trusted boot seam: unarmed, so migrations may run DDL and seed rows.
	if err = migrate(s); err != nil {
		return nil, err
	}
	if g.physical, err = sqlPhysicalIdentity(path); err != nil {
		return nil, err
	}
	if g.instance, err = sqlInstance(); err != nil {
		return nil, err
	}
	if err = initSQLReceipts(boot, g.instance); err != nil {
		return nil, err
	}
	tables = cloneSQLReceiptTables(tables)
	present, err := claimSQLCensus(boot, tables)
	if err != nil {
		return nil, err
	}
	arm := buildClaimArm(present)
	g.mu.Lock()
	g.arm = arm
	g.mu.Unlock()
	g.armed.Store(true)
	// Recycle: no unarmed connection may survive the boot.
	for _, db := range []*sql.DB{pool, boot} {
		db.SetMaxIdleConns(0)
		db.SetMaxIdleConns(2)
	}
	// Prove the arming on a fresh pool connection before handing the store out.
	conn, err := pool.Conn(context.Background())
	if err != nil {
		return nil, err
	}
	verr := conn.Raw(func(dc any) error {
		c, ok := dc.(*claimConn)
		if !ok {
			return errors.New("console: claim SQL connection is not gated")
		}
		return c.armedState(context.Background(), arm.triggers)
	})
	conn.Close()
	if verr != nil {
		return nil, verr
	}
	return s, nil
}
