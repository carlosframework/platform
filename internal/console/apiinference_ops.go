package console

// Platform inference: the operator doors (plan 4 Tasks 6 and 7; spec §6.3,
// §7, §8.1, §12; decisions 10, 11 and 13).
//
//   - POST /api/cli/system/inference/credits adds a credit to an account;
//   - GET  /api/cli/system/inference/credits/{id} is the credit wait: one
//     heartbeat read, applied, refused or pending;
//   - PUT  /api/cli/system/inference/aliases/{name} sets an alias;
//   - PUT  /api/cli/system/inference/prices/{alias} sets one price row;
//   - POST /api/cli/system/inference/authority/recover is carlos inference
//     authority recover (Task 7, inference_recover.go).
//
// Every one is the zero role Set (closedDoors), so no service credential
// reaches a handler; apiInferenceOperator is the inner wall, a person on
// CARLOS_SYSTEM_OPERATORS (decision 10), not the store operators. Each is
// registered behind gateNoHostClaim (R16).
//
// A write door runs, in order: apiInferenceOperator, allowWrite, a strict
// body parse, the checks that need no table, one transaction, auditSystem,
// then a publication on a context the client cannot cancel
// (doorKeyPublishBudget) under policyWriter. A publication that fails after
// the commit answers 202 with b.saved_retry; the obligation the change
// raised is the worker's to meet at its next tick.
//
// The signer's rules run before the commit (R15). A committed setting that
// authority.Sign refuses would stop every later publication until the last
// object expired for every app, so the alias and price doors write the
// candidate row, read the aliases and prices back from the tables inside
// the same transaction (inferenceProjectAliases, the projection's own
// reader) and call authority.ValidateAlias and authority.ValidatePrices on
// what they read. A refusal rolls back and answers 400; nothing publishes.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/authority"
)

const (
	// inferenceCreditsPath is the credit wait door's path less the id: the
	// pointer a credit answer and a pending wait carry (decision 13).
	inferenceCreditsPath = "/api/cli/system/inference/credits/"
	// inferenceNoteMax is a credit note's limit, in bytes.
	inferenceNoteMax = 200
	// inferenceHeartbeatStale is the age past which a heartbeat is stale
	// (carried ruling, preflight F9): the credit wait answers pending from
	// one, whatever it lists.
	inferenceHeartbeatStale = 15 * time.Minute
	// inferenceOpBodyLimit caps an operator door's body.
	inferenceOpBodyLimit = 8 << 10
	// inferenceHeartbeatReadBudget bounds the credit wait's one heartbeat
	// read (Astra Task 6 r1-2): the console sets no request deadline, and a
	// store's transport bounds inactivity, not a whole response.
	inferenceHeartbeatReadBudget = 10 * time.Second
)

// inferenceEfforts is §7's reasoning effort vocabulary, the one rule the
// alias door adds to authority.ValidateAlias.
var inferenceEfforts = map[string]bool{"low": true, "medium": true, "high": true}

// inferenceAmountShape is ParseMicro's accepted shape with no bound: an
// amount of this shape that ParseMicro refuses is out of range, not
// malformed.
var inferenceAmountShape = regexp.MustCompile(`^-?[0-9]+(\.[0-9]{1,6})?$`)

// apiInferenceOperator is the operator doors' gate: a person (anything else
// gets the stranger's 404, as apiSystemOperator answers), on
// CARLOS_SYSTEM_OPERATORS (403 b.not_operator; a store operator only is
// refused too), on a console that publishes inference. A console
// inferenceConfigured refuses (no bucket, signing key, gateway URL or box)
// answers 503 with the refusal enable gives, before anything is read or
// saved: a setting saved there would never be published (controller ruling,
// Task 6 fix round 1).
func (s *Server) apiInferenceOperator(w http.ResponseWriter, r *http.Request) (addr string, ok bool) {
	p, ok := principalFrom(r.Context())
	if !ok || p.Kind != PrincipalUser {
		http.NotFound(w, r)
		return "", false
	}
	if !s.systemOperator(p.Address) {
		jsonError(w, http.StatusForbidden, inferenceNotOperatorText)
		return "", false
	}
	if err := s.inferenceConfigured(); err != nil {
		jsonError(w, http.StatusServiceUnavailable, err.Error())
		return "", false
	}
	return p.Address, true
}

// inferenceOperatorWrite is apiInferenceOperator then the person's write
// budget, the start of every write door.
func (s *Server) inferenceOperatorWrite(w http.ResponseWriter, r *http.Request) (string, bool) {
	addr, ok := s.apiInferenceOperator(w, r)
	if !ok {
		return "", false
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. wait a minute and try again")
		return "", false
	}
	return addr, true
}

// inferenceInternal answers a failure that is not the caller's, logging it.
func inferenceInternal(w http.ResponseWriter, what string, err error) {
	log.Printf("console: inference: %s: %v", what, err)
	jsonError(w, http.StatusInternalServerError, "internal error")
}

// inferenceRuleText is a validator's error as the approved lines name it:
// the rule, with plan 2's "authority: " prefix stripped.
func inferenceRuleText(err error) string {
	return strings.TrimPrefix(err.Error(), "authority: ")
}

// inferenceSaved is what every write door's answer carries after its
// commit: the revision the change was published at, or, on a 202, the
// b.saved_retry message and no revision.
type inferenceSaved struct {
	Revision uint64 `json:"revision,omitempty"`
	Message  string `json:"message,omitempty"`
}

// inferencePublishAfter publishes a change a door has committed, on a
// context the client cannot cancel, bounded by doorKeyPublishBudget, under
// the console's policy writer holding. The budget covers every wait: the
// policy writer's acquisition lock and the publication lock both give up
// with the context (ctxMutex), so a door whose budget ends answers 202 and
// leaves the obligation its commit raised for the worker. With nothing owed (the change left
// the projection as it was), the answer is the revision last recorded,
// which is then the published one: a recorded revision whose Put failed
// leaves the obligation owed.
func (s *Server) inferencePublishAfter(r *http.Request) (uint64, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), s.inferenceDoorWait())
	defer cancel()
	if err := s.inferenceConfigured(); err != nil {
		return 0, err
	}
	hold, ref := s.policyWriter(ctx)
	if ref != nil {
		return 0, inferenceLeaseRefusal(ref)
	}
	res, err := s.publishInference(ctx, hold, false)
	if err != nil {
		return 0, err
	}
	if res.Wrote {
		return res.Revision, nil
	}
	st, err := s.store.inferencePublishStateContext(ctx)
	if err != nil {
		return 0, err
	}
	return st.Revision, nil
}

// inferenceFinish publishes after a commit and says how to answer: ok is
// false when the publication failed, and the answer is then 202 with
// b.saved_retry.
func (s *Server) inferenceFinish(r *http.Request, what string) (inferenceSaved, bool) {
	rev, err := s.inferencePublishAfter(r)
	if err != nil {
		log.Printf("console: inference: %s saved; publishing failed (the publisher retries): %v", what, err)
		return inferenceSaved{Message: inferenceSavedRetryText}, false
	}
	return inferenceSaved{Revision: rev}, true
}

// inferenceSettingsTx reads the aliases and the price table back from the
// tables inside tx, exactly as the projection signs them.
func inferenceSettingsTx(ctx context.Context, tx *sql.Tx) (authority.Object, error) {
	o := authority.Object{Aliases: map[string]inference.Alias{},
		Prices: authority.Prices{ByAlias: map[string]authority.AliasPrices{}}}
	if err := inferenceProjectAliases(ctx, tx, &o); err != nil {
		return authority.Object{}, err
	}
	return o, nil
}

// ---- credits ----------------------------------------------------------------

// inferenceCreditReq is the credit door's body. Amount is a decimal string
// in major units of the account's inference currency.
type inferenceCreditReq struct {
	Account  string `json:"account"`
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
	Note     string `json:"note"`
}

// inferenceCreditAnswer is the credit door's answer. Wait is the credit
// wait door for this id.
type inferenceCreditAnswer struct {
	ID       string `json:"id"`
	Account  string `json:"account"`
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
	Wait     string `json:"wait"`
	inferenceSaved
}

// inferenceParseAmount reads an amount as sent: "" with the amount, or the
// approved refusal (b.amount_invalid, b.amount_too_large).
func inferenceParseAmount(s string) (inference.Micro, string) {
	m, err := inference.ParseMicro(s)
	if err == nil {
		return m, ""
	}
	if inferenceAmountShape.MatchString(s) {
		return 0, inferenceAmountTooLargeText
	}
	return 0, fmt.Sprintf(inferenceAmountInvalidText, s)
}

// inferenceNoteOK is a note of at most 200 bytes of printable UTF-8.
func inferenceNoteOK(note string) bool {
	if len(note) > inferenceNoteMax || !utf8.ValidString(note) {
		return false
	}
	for _, r := range note {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// inferenceCreditRefusal maps insertInferenceCreditTx's refusals to their
// status and approved text; ok is false for an error that is not one.
func inferenceCreditRefusal(err error) (status int, msg string, ok bool) {
	var cur *inferenceCurrencyError
	switch {
	case errors.Is(err, errInferenceBehind):
		return http.StatusConflict, inferenceBehindText, true
	case errors.Is(err, errInferenceCurrencyFixed) && errors.As(err, &cur):
		return http.StatusConflict, fmt.Sprintf(inferenceCurrencyFixedText, cur.Currency), true
	case errors.Is(err, errInferenceCurrencyUnoffered) && errors.As(err, &cur):
		return http.StatusBadRequest, fmt.Sprintf(inferenceCurrencyUnofferedText, cur.Currency), true
	case errors.Is(err, errInferenceCurrencyNeeded):
		return http.StatusBadRequest, inferenceCurrencyNeededText, true
	case errors.Is(err, errInferenceAmountZero):
		return http.StatusBadRequest, inferenceAmountZeroText, true
	case errors.Is(err, errInferenceAmountTooLarge):
		return http.StatusBadRequest, inferenceAmountTooLargeText, true
	}
	return 0, "", false
}

// handleAPIInferenceCredit adds one credit (spec §8.1): a live account, an
// amount, an optional currency for the account's first credit, a note. The
// billing currency is read before the transaction, for the first credit's
// default only; insertInferenceCreditTx applies the currency rule and
// refuses while the console is behind (409 d.behind). 201 with the entry;
// 202 when it is saved and the publication failed.
func (s *Server) handleAPIInferenceCredit(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.inferenceOperatorWrite(w, r)
	if !ok {
		return
	}
	var req inferenceCreditReq
	if !readJSONStrictLimit(w, r, &req, inferenceOpBodyLimit) {
		return
	}
	amount, refusal := inferenceParseAmount(req.Amount)
	switch {
	case refusal != "":
		jsonError(w, http.StatusBadRequest, refusal)
		return
	case amount == 0:
		jsonError(w, http.StatusBadRequest, inferenceAmountZeroText)
		return
	case req.Currency != "" && !inferenceCurrencyOffered(req.Currency):
		jsonError(w, http.StatusBadRequest, fmt.Sprintf(inferenceCurrencyUnofferedText, req.Currency))
		return
	case !inferenceNoteOK(req.Note):
		jsonError(w, http.StatusBadRequest, inferenceNoteInvalidText)
		return
	}
	acct, err := s.store.AccountBySqid(req.Account)
	if err != nil {
		inferenceInternal(w, "credit: account", err)
		return
	}
	if acct == nil {
		jsonError(w, http.StatusNotFound, inferenceUnknownAccountText)
		return
	}
	billing := ""
	if b, err := s.store.BillingAccount(acct.ID); err != nil {
		inferenceInternal(w, "credit: billing account", err)
		return
	} else if b != nil {
		billing = b.Currency
	}
	c, err := s.inferenceCreditCommit(r.Context(), inferenceCreditIn{AccountSqid: acct.Sqid, Amount: amount,
		Currency: req.Currency, Operator: addr, Note: req.Note}, billing)
	if status, msg, refused := inferenceCreditRefusal(err); refused {
		jsonError(w, status, msg)
		return
	}
	if err != nil {
		inferenceInternal(w, "credit", err)
		return
	}
	s.auditSystem(addr, "inference-credit", fmt.Sprintf("credited %s %s to account %s as credit %s",
		inference.FormatMicro(c.Amount), c.Currency, c.AccountSqid, c.ID))
	saved, published := s.inferenceFinish(r, "credit "+c.ID)
	status := http.StatusCreated
	if !published {
		status = http.StatusAccepted
	}
	writeJSON(w, status, inferenceCreditAnswer{ID: c.ID, Account: c.AccountSqid, Amount: inference.FormatMicro(c.Amount),
		Currency: c.Currency, Wait: inferenceCreditsPath + c.ID, inferenceSaved: saved})
}

// inferenceCreditCommit is the credit's one transaction.
func (s *Server) inferenceCreditCommit(ctx context.Context, in inferenceCreditIn, billing string) (inferenceCredit, error) {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return inferenceCredit{}, err
	}
	defer tx.Rollback()
	c, err := insertInferenceCreditTx(ctx, tx, in, billing, s.inferenceTime())
	if err != nil {
		return inferenceCredit{}, err
	}
	if err := tx.Commit(); err != nil {
		return inferenceCredit{}, err
	}
	return c, nil
}

// inferenceCreditWait is the credit wait's answer. Balance is the account's
// available balance from the heartbeat, applied only; ReadAt is the
// heartbeat's last read of the authority object. A pending answer carries
// the approved pending line and the pointer to poll again.
type inferenceCreditWait struct {
	ID       string     `json:"id"`
	State    string     `json:"state"`
	Balance  string     `json:"balance,omitempty"`
	Currency string     `json:"currency"`
	ReadAt   *time.Time `json:"read_at,omitempty"`
	Message  string     `json:"message,omitempty"`
	Wait     string     `json:"wait,omitempty"`
}

// The credit wait's states.
const (
	inferenceCreditApplied = "applied"
	inferenceCreditRefused = "refused"
	inferenceCreditPending = "pending"
)

// inferenceHeartbeat is one Get of the expected gateway box's heartbeat,
// bounded by inferenceHeartbeatReadBudget. Absent, or no valid box set, is
// nil with no error.
func (s *Server) inferenceHeartbeat(ctx context.Context) (*authority.Heartbeat, error) {
	if s.cfg.Releases == nil || !authority.ValidBoxLabel(s.cfg.InferenceBox) {
		return nil, nil
	}
	budget := inferenceHeartbeatReadBudget
	if s.inferenceHeartbeatBudget > 0 {
		budget = s.inferenceHeartbeatBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	key := authority.HeartbeatKey(s.cfg.InferenceBox)
	raw, _, err := s.cfg.Releases.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	hb, err := authority.DecodeHeartbeat(key, raw)
	if err != nil {
		return nil, err
	}
	return &hb, nil
}

// inferenceCreditState decides the wait's answer from one heartbeat: a
// missing or stale one (older than 15 minutes) is pending; then applied,
// with the balance, when the id is in credits_applied[account]; refused
// when it is in credits_refused[account]; pending otherwise.
func inferenceCreditState(hb *authority.Heartbeat, id, account string, now time.Time) (state string, balance string) {
	if hb == nil || now.Sub(hb.WrittenAt) > inferenceHeartbeatStale {
		return inferenceCreditPending, ""
	}
	if slices.Contains(hb.CreditsApplied[account], id) {
		if b, ok := hb.Balances[account]; ok {
			balance = inference.FormatMicro(b.Available)
		}
		return inferenceCreditApplied, balance
	}
	if slices.Contains(hb.CreditsRefused[account], id) {
		return inferenceCreditRefused, ""
	}
	return inferenceCreditPending, ""
}

// handleAPIInferenceCreditGet is the credit wait (decision 13): the
// operator need not be a member of the credited account, so it is its own
// operator door. A malformed or unknown id is the plain 404. Each poll is
// one heartbeat Get; a heartbeat that cannot be read or decoded is logged
// and answers pending, which never claims the credit was applied.
func (s *Server) handleAPIInferenceCreditGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.apiInferenceOperator(w, r); !ok {
		return
	}
	id := r.PathValue("id")
	if !validInferenceCreditID(id) {
		http.NotFound(w, r)
		return
	}
	var account, currency string
	err := s.store.db.QueryRowContext(r.Context(), `SELECT account_sqid, currency FROM inference_credits WHERE id = ?`, id).
		Scan(&account, &currency)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		inferenceInternal(w, "credit wait", err)
		return
	}
	hb, err := s.inferenceHeartbeat(r.Context())
	if err != nil {
		log.Printf("console: inference: credit wait %s: the heartbeat is unreadable, so the credit reads as pending: %v", id, err)
		hb = nil
	}
	ans := inferenceCreditWait{ID: id, Currency: currency}
	ans.State, ans.Balance = inferenceCreditState(hb, id, account, s.inferenceTime())
	if hb != nil && !hb.ReadAt.IsZero() {
		at := hb.ReadAt.UTC()
		ans.ReadAt = &at
	}
	if ans.State == inferenceCreditPending {
		ans.Message, ans.Wait = fmt.Sprintf(inferenceCreditPendingText, id), inferenceCreditsPath+id
	}
	writeJSON(w, http.StatusOK, ans)
}

// ---- aliases ----------------------------------------------------------------

// inferenceAliasReq is the alias door's body; the name is the path's.
type inferenceAliasReq struct {
	Vendor           string   `json:"vendor"`
	Model            string   `json:"model"`
	InputCap         int64    `json:"input_cap"`
	MaxTokensDefault int64    `json:"max_tokens_default"`
	MaxTokensCap     int64    `json:"max_tokens_cap"`
	Reasoning        bool     `json:"reasoning"`
	Efforts          []string `json:"efforts"`
	ReasoningInCap   bool     `json:"reasoning_in_cap"`
}

// inferenceAliasAnswer echoes the alias as the tables now hold it.
type inferenceAliasAnswer struct {
	Name string `json:"name"`
	inferenceAliasReq
	inferenceSaved
}

// inferenceRefusal is a door transaction's refusal with its status and
// approved text, so the handler can tell it from a database failure.
type inferenceRefusal struct {
	status int
	msg    string
}

func (e *inferenceRefusal) Error() string { return e.msg }

// handleAPIInferenceAliasSet sets one alias (spec §7). The door's own
// rules are the effort vocabulary and the -reasoning-in-cap wording; every
// other rule is authority.ValidateAlias, run on the row read back inside
// the transaction, with authority.ValidatePrices over the tables' prices
// and the new alias map (R15).
func (s *Server) handleAPIInferenceAliasSet(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.inferenceOperatorWrite(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	var req inferenceAliasReq
	if !readJSONStrictLimit(w, r, &req, inferenceOpBodyLimit) {
		return
	}
	for _, e := range req.Efforts {
		if !inferenceEfforts[e] {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf(inferenceEffortUnknownText, e))
			return
		}
	}
	if req.Reasoning && !req.ReasoningInCap {
		jsonError(w, http.StatusBadRequest, inferenceReasoningNeedsCapText)
		return
	}
	a, err := s.inferenceAliasCommit(r.Context(), name, req, addr)
	var refused *inferenceRefusal
	if errors.As(err, &refused) {
		jsonError(w, refused.status, refused.msg)
		return
	}
	if err != nil {
		inferenceInternal(w, "alias set", err)
		return
	}
	s.auditSystem(addr, "inference-alias", fmt.Sprintf("set alias %s to %s %s", a.Name, a.Vendor, a.Model))
	saved, published := s.inferenceFinish(r, "alias "+a.Name)
	status := http.StatusOK
	if !published {
		status = http.StatusAccepted
	}
	efforts := a.ReasoningEfforts
	if efforts == nil {
		efforts = []string{}
	}
	writeJSON(w, status, inferenceAliasAnswer{Name: a.Name, inferenceAliasReq: inferenceAliasReq{Vendor: a.Vendor,
		Model: a.Model, InputCap: a.InputCap, MaxTokensDefault: a.MaxTokensDefault, MaxTokensCap: a.MaxTokensCap,
		Reasoning: a.Reasoning, Efforts: efforts, ReasoningInCap: a.ReasoningInCap}, inferenceSaved: saved})
}

// inferenceAliasCommit writes the candidate alias, reads the settings back
// and validates them before the commit. A validator's refusal is an
// *inferenceRefusal (400 b.alias_refused); the transaction rolls back.
func (s *Server) inferenceAliasCommit(ctx context.Context, name string, req inferenceAliasReq, by string) (inference.Alias, error) {
	efforts := req.Efforts
	if efforts == nil {
		efforts = []string{}
	}
	effortsJSON, err := json.Marshal(efforts)
	if err != nil {
		return inference.Alias{}, err
	}
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return inference.Alias{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO inference_aliases (name, vendor, model, input_cap, max_tokens_default,
  max_tokens_cap, reasoning, reasoning_efforts, reasoning_in_cap, updated_at, updated_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (name) DO UPDATE SET vendor = excluded.vendor, model = excluded.model, input_cap = excluded.input_cap,
  max_tokens_default = excluded.max_tokens_default, max_tokens_cap = excluded.max_tokens_cap,
  reasoning = excluded.reasoning, reasoning_efforts = excluded.reasoning_efforts,
  reasoning_in_cap = excluded.reasoning_in_cap, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		name, req.Vendor, req.Model, req.InputCap, req.MaxTokensDefault, req.MaxTokensCap, boolInt(req.Reasoning),
		string(effortsJSON), boolInt(req.ReasoningInCap), s.inferenceTime().Unix(), by); err != nil {
		return inference.Alias{}, err
	}
	o, err := inferenceSettingsTx(ctx, tx)
	if err != nil {
		return inference.Alias{}, err
	}
	a, ok := o.Aliases[name]
	if !ok {
		return inference.Alias{}, fmt.Errorf("alias %q is not in the table after its write", name)
	}
	if err := authority.ValidateAlias(a); err != nil {
		return inference.Alias{}, inferenceValidatorRefusal(inferenceAliasRefusedText, name, err)
	}
	if err := authority.ValidatePrices(o.Prices, o.Aliases); err != nil {
		return inference.Alias{}, inferenceValidatorRefusal(inferenceAliasRefusedText, name, err)
	}
	if err := tx.Commit(); err != nil {
		return inference.Alias{}, err
	}
	return a, nil
}

// inferenceValidatorRefusal is a plan 2 validator's ErrInvalid as a 400 in
// text's words (b.alias_refused, b.price_refused); any other error is
// returned as it is.
func inferenceValidatorRefusal(text, name string, err error) error {
	if !errors.Is(err, authority.ErrInvalid) {
		return err
	}
	return &inferenceRefusal{status: http.StatusBadRequest, msg: fmt.Sprintf(text, name, inferenceRuleText(err))}
}

// ---- prices -----------------------------------------------------------------

// inferencePriceReq is the price door's body: a selling currency, or
// vendor for the vendor's cost in usd; decimal amounts per million tokens.
// CachedInput "" is Input (spec §7).
type inferencePriceReq struct {
	Currency    string `json:"currency"`
	Vendor      bool   `json:"vendor"`
	Input       string `json:"input"`
	Output      string `json:"output"`
	CachedInput string `json:"cached_input"`
}

// inferencePriceAnswer is the row as stored. Currency is "vendor" for the
// vendor cost; Version is the row's price version.
type inferencePriceAnswer struct {
	Alias       string `json:"alias"`
	Currency    string `json:"currency"`
	Input       string `json:"input"`
	CachedInput string `json:"cached_input"`
	Output      string `json:"output"`
	Version     int64  `json:"version"`
	inferenceSaved
}

// inferencePriceIn is a parsed price row.
type inferencePriceIn struct {
	alias, currency            string
	input, cachedInput, output inference.Micro
}

// handleAPIInferencePriceSet sets one price row of an existing alias (404
// otherwise). Each set raises inference_publish.price_version by one and
// stamps the row with it; the table's version is the highest row's
// (preflight F4). authority.ValidatePrices runs on the whole would-be
// table, version included, read back inside the transaction (R15).
func (s *Server) handleAPIInferencePriceSet(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.inferenceOperatorWrite(w, r)
	if !ok {
		return
	}
	in := inferencePriceIn{alias: r.PathValue("alias")}
	var req inferencePriceReq
	if !readJSONStrictLimit(w, r, &req, inferenceOpBodyLimit) {
		return
	}
	switch {
	case req.Vendor == (req.Currency != ""):
		jsonError(w, http.StatusBadRequest, inferencePriceOneOfText)
		return
	case req.Vendor:
		in.currency = inferenceVendorCurrency
	case !inferenceCurrencyOffered(req.Currency):
		jsonError(w, http.StatusBadRequest, fmt.Sprintf(inferenceCurrencyUnofferedText, req.Currency))
		return
	default:
		in.currency = req.Currency
	}
	if req.CachedInput == "" {
		req.CachedInput = req.Input
	}
	for _, f := range []struct {
		sent string
		into *inference.Micro
	}{{req.Input, &in.input}, {req.CachedInput, &in.cachedInput}, {req.Output, &in.output}} {
		m, err := inference.ParseMicro(f.sent)
		if err != nil {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf(inferenceAmountInvalidText, f.sent))
			return
		}
		*f.into = m
	}
	version, err := s.inferencePriceCommit(r.Context(), in, addr)
	var refused *inferenceRefusal
	if errors.As(err, &refused) {
		jsonError(w, refused.status, refused.msg)
		return
	}
	if err != nil {
		inferenceInternal(w, "price set", err)
		return
	}
	s.auditSystem(addr, "inference-price", fmt.Sprintf("set the %s price of alias %s at version %d", in.currency, in.alias, version))
	saved, published := s.inferenceFinish(r, "price "+in.alias+" "+in.currency)
	status := http.StatusOK
	if !published {
		status = http.StatusAccepted
	}
	writeJSON(w, status, inferencePriceAnswer{Alias: in.alias, Currency: in.currency, Input: inference.FormatMicro(in.input),
		CachedInput: inference.FormatMicro(in.cachedInput), Output: inference.FormatMicro(in.output), Version: version,
		inferenceSaved: saved})
}

// inferencePriceCommit is the price set's one transaction: the alias must
// exist; price_version + 1 stamps the row; the read-back table must pass
// authority.ValidatePrices. It returns the row's version.
func (s *Server) inferencePriceCommit(ctx context.Context, in inferencePriceIn, by string) (int64, error) {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM inference_aliases WHERE name = ?)`, in.alias).
		Scan(&exists); err != nil {
		return 0, err
	}
	if exists == 0 {
		return 0, &inferenceRefusal{status: http.StatusNotFound, msg: fmt.Sprintf(inferencePriceUnknownAliasText, in.alias)}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE inference_publish SET price_version = price_version + 1 WHERE id = 1`); err != nil {
		return 0, err
	}
	var version int64
	if err := tx.QueryRowContext(ctx, `SELECT price_version FROM inference_publish WHERE id = 1`).Scan(&version); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO inference_prices (alias, currency, input, cached_input, output, version,
  updated_at, updated_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (alias, currency) DO UPDATE SET input = excluded.input, cached_input = excluded.cached_input,
  output = excluded.output, version = excluded.version, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		in.alias, in.currency, int64(in.input), int64(in.cachedInput), int64(in.output), version,
		s.inferenceTime().Unix(), by); err != nil {
		return 0, err
	}
	o, err := inferenceSettingsTx(ctx, tx)
	if err != nil {
		return 0, err
	}
	if err := authority.ValidatePrices(o.Prices, o.Aliases); err != nil {
		return 0, inferenceValidatorRefusal(inferencePriceRefusedText, in.alias, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return version, nil
}

// ---- recover ----------------------------------------------------------------

// inferenceRecoverReq is the recover door's body: no confirm (or false) is
// the dry run.
type inferenceRecoverReq struct {
	Confirm bool `json:"confirm"`
}

// inferenceRecoverCredit is one credit recover imports, its amount a
// decimal string.
type inferenceRecoverCredit struct {
	ID       string    `json:"id"`
	Account  string    `json:"account"`
	Amount   string    `json:"amount"`
	Currency string    `json:"currency"`
	At       time.Time `json:"at"`
}

// inferenceRecoverTotal is one account's imports: recover.import_row's
// count and sum.
type inferenceRecoverTotal struct {
	Account  string `json:"account"`
	Credits  int    `json:"credits"`
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

// inferenceRecoverAlias is one alias as recover signs it.
type inferenceRecoverAlias struct {
	Name string `json:"name"`
	inferenceAliasReq
}

// inferenceRecoverPrice is one price row as recover signs it; Currency is
// "vendor" for the vendor cost in usd.
type inferenceRecoverPrice struct {
	Alias       string `json:"alias"`
	Currency    string `json:"currency"`
	Input       string `json:"input"`
	CachedInput string `json:"cached_input"`
	Output      string `json:"output"`
}

// inferenceRecoverAnswer is the recover door's answer: the plan, and after
// -confirm the outcome. A 409 carries the plan and, in error, one approved
// line per difference (b.recover_conflict, b.recover_clash).
type inferenceRecoverAnswer struct {
	BucketRevision   uint64                      `json:"bucket_revision"`
	DatabaseRevision uint64                      `json:"database_revision"`
	PublishRevision  uint64                      `json:"publish_revision"`
	ObjectFound      bool                        `json:"object_found"`
	ObjectError      string                      `json:"object_error,omitempty"`
	Retire           []inferenceRetiree          `json:"retire"`
	Import           []inferenceRecoverCredit    `json:"import"`
	ImportTotals     []inferenceRecoverTotal     `json:"import_totals"`
	Accounts         map[string]string           `json:"accounts"`
	Conflicts        []inferenceCurrencyConflict `json:"conflicts"`
	Clashes          []string                    `json:"clashes"`
	Aliases          []inferenceRecoverAlias     `json:"aliases"`
	PriceVersion     string                      `json:"price_version"`
	Prices           []inferenceRecoverPrice     `json:"prices"`

	Confirmed         bool   `json:"confirmed"`
	PublishedRevision uint64 `json:"published_revision,omitempty"`
	PublishError      string `json:"publish_error,omitempty"`
	Error             string `json:"error,omitempty"`
}

// inferenceRecoverRefusal is the 409's error: one approved line per
// conflicting account, then one per clashing credit.
func inferenceRecoverRefusal(p inferenceRecoverPlan) string {
	var lines []string
	for _, c := range p.Conflicts {
		lines = append(lines, fmt.Sprintf(inferenceRecoverConflictText, c.Account, c.Tables, c.Object))
	}
	for _, id := range p.Clashes {
		lines = append(lines, fmt.Sprintf(inferenceRecoverClashText, id))
	}
	return strings.Join(lines, "\n")
}

// inferenceRecoverWire is p as the door answers it.
func inferenceRecoverWire(p inferenceRecoverPlan) inferenceRecoverAnswer {
	a := inferenceRecoverAnswer{BucketRevision: p.BucketRevision, DatabaseRevision: p.DatabaseRevision,
		PublishRevision: p.PublishRevision, ObjectFound: p.ObjectFound, ObjectError: p.ObjectError,
		Retire: p.Retire, Import: []inferenceRecoverCredit{}, ImportTotals: []inferenceRecoverTotal{},
		Accounts: p.Accounts, Conflicts: p.Conflicts, Clashes: p.Clashes, Aliases: []inferenceRecoverAlias{},
		PriceVersion: p.Prices.Version, Prices: []inferenceRecoverPrice{}}
	if a.Retire == nil {
		a.Retire = []inferenceRetiree{}
	}
	if a.Accounts == nil {
		a.Accounts = map[string]string{}
	}
	if a.Conflicts == nil {
		a.Conflicts = []inferenceCurrencyConflict{}
	}
	if a.Clashes == nil {
		a.Clashes = []string{}
	}
	sums := map[string]*inferenceRecoverTotal{}
	micro := map[string]inference.Micro{}
	for _, c := range p.Import {
		a.Import = append(a.Import, inferenceRecoverCredit{ID: c.ID, Account: c.Account, Amount: inference.FormatMicro(c.Amount),
			Currency: c.Currency, At: c.At.UTC()})
		t, ok := sums[c.Account]
		if !ok {
			t = &inferenceRecoverTotal{Account: c.Account, Currency: c.Currency}
			sums[c.Account] = t
		}
		t.Credits++
		micro[c.Account] += c.Amount
	}
	for _, sqid := range slices.Sorted(maps.Keys(sums)) {
		t := *sums[sqid]
		t.Amount = inference.FormatMicro(micro[sqid])
		a.ImportTotals = append(a.ImportTotals, t)
	}
	for _, al := range p.Aliases {
		efforts := al.ReasoningEfforts
		if efforts == nil {
			efforts = []string{}
		}
		a.Aliases = append(a.Aliases, inferenceRecoverAlias{Name: al.Name, inferenceAliasReq: inferenceAliasReq{
			Vendor: al.Vendor, Model: al.Model, InputCap: al.InputCap, MaxTokensDefault: al.MaxTokensDefault,
			MaxTokensCap: al.MaxTokensCap, Reasoning: al.Reasoning, Efforts: efforts, ReasoningInCap: al.ReasoningInCap}})
	}
	for _, alias := range slices.Sorted(maps.Keys(p.Prices.ByAlias)) {
		ap := p.Prices.ByAlias[alias]
		for _, cur := range slices.Sorted(maps.Keys(ap.Sell)) {
			pr := ap.Sell[cur]
			a.Prices = append(a.Prices, inferenceRecoverPrice{Alias: alias, Currency: cur, Input: inference.FormatMicro(pr.Input),
				CachedInput: inference.FormatMicro(pr.CachedInput), Output: inference.FormatMicro(pr.Output)})
		}
		if v := ap.VendorUSD; v != (inference.VendorPrice{}) {
			a.Prices = append(a.Prices, inferenceRecoverPrice{Alias: alias, Currency: inferenceVendorCurrency,
				Input: inference.FormatMicro(v.Input), CachedInput: inference.FormatMicro(v.CachedInput),
				Output: inference.FormatMicro(v.Output)})
		}
	}
	return a
}

// handleAPIInferenceRecover is carlos inference authority recover (spec
// §6.3, decision 11). Without confirm it is the dry run: a plain Get of the
// bucket's object, no holding (preflight F22), the plan, nothing written.
// With confirm it takes the policy writer holding and recovers: 200 with
// the plan and the published revision, or the publication's failure (the
// recovery itself stands). A plan that refuses is a 409 either way, the
// plan with one approved line per difference, nothing written. A lock that
// stays held past recover's budget, or rows that keep moving under it, is
// 503 b.recover_busy, and a read that runs past it 503 b.recover_timeout;
// nothing is written either way. Allowed while behind: it is the only way
// out.
func (s *Server) handleAPIInferenceRecover(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.apiInferenceOperator(w, r)
	if !ok {
		return
	}
	var req inferenceRecoverReq
	if !readJSONStrictLimit(w, r, &req, inferenceOpBodyLimit) {
		return
	}
	if !req.Confirm {
		p, err := s.inferenceRecoverPlan(r.Context(), policyHolding{})
		if errors.Is(err, context.DeadlineExceeded) {
			log.Printf("console: inference: recover plan: %v", err)
			jsonError(w, http.StatusServiceUnavailable, inferenceRecoverTimeoutText)
			return
		}
		if err != nil {
			inferenceInternal(w, "recover plan", err)
			return
		}
		s.writeInferenceRecover(w, p, false)
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. wait a minute and try again")
		return
	}
	// The precommit budget starts before the holding (Astra final P2-3): an
	// acquisition another caller holds, or a lease request that never
	// answers, ends on it as the lease being unavailable. inferenceRecover
	// carries it through steps 1 to 4; its post-commit publication and
	// resume take fresh budgets of their own.
	ctx, cancel := context.WithTimeout(r.Context(), s.inferenceDoorWait())
	defer cancel()
	hold, ref := s.policyWriter(ctx)
	if ref != nil {
		jsonError(w, http.StatusServiceUnavailable, inferenceLeaseRefusal(ref).Error())
		return
	}
	plan, err := s.inferenceRecover(ctx, hold, addr)
	switch {
	case errors.Is(err, errInferenceRecoverConflict):
		s.writeInferenceRecover(w, plan, true)
	case errors.Is(err, errInferenceLeaseLost):
		jsonError(w, http.StatusServiceUnavailable, inferenceLeaseLostText)
	case errors.Is(err, errInferenceRecoverBusy), errors.Is(err, errInferenceRecoverMoved):
		// Nothing changed: a lock stayed held past the budget, or rows kept
		// moving for three rounds.
		log.Printf("console: inference: recover: %v", err)
		jsonError(w, http.StatusServiceUnavailable, inferenceRecoverBusyText)
	case errors.Is(err, context.DeadlineExceeded):
		// A read ran past recover's budget before its write committed.
		log.Printf("console: inference: recover: %v", err)
		jsonError(w, http.StatusServiceUnavailable, inferenceRecoverTimeoutText)
	case err != nil:
		inferenceInternal(w, "recover", err)
	default:
		s.writeInferenceRecover(w, plan, true)
	}
}

// writeInferenceRecover writes p: 409 with the refusal lines when it
// refuses, else 200, with the outcome when confirmed.
func (s *Server) writeInferenceRecover(w http.ResponseWriter, p inferenceRecoverPlan, confirmed bool) {
	a := inferenceRecoverWire(p)
	if p.refused() {
		a.Error = inferenceRecoverRefusal(p)
		writeJSON(w, http.StatusConflict, a)
		return
	}
	a.Confirmed = confirmed
	if confirmed {
		a.PublishedRevision = p.Published
		if p.PublishErr != nil {
			a.PublishError = p.PublishErr.Error()
		}
	}
	writeJSON(w, http.StatusOK, a)
}
