package console

// Platform inference: the customer doors (plan 4 Task 8; spec §5.2, §5.3,
// §6.2, §7, §12; decisions 1, 11 and 15; preflight F8, F9 and F25).
//
//   - POST /api/cli/apps/{account}/{app}/inference/enable is carlos inference
//     enable (Task 5's inferenceEnable);
//   - POST /api/cli/apps/{account}/{app}/inference/disable is carlos
//     inference disable (inferenceDisable);
//   - GET  /api/cli/apps/{account}/{app}/inference is carlos inference status
//     -app: the row, drift on demand, each route's adoption, the deployment;
//   - GET  /api/cli/accounts/{account}/inference is carlos inference status:
//     the caller's own account's figures from one heartbeat, and its apps;
//   - GET  /api/cli/accounts/{account}/inference/models is carlos inference
//     models: the aliases priced in the account's currency, tables only.
//
// Enable, disable, account status and models are person-only (R5): the zero
// Set, so no service credential reaches them (closedDoors), and
// apiInferencePerson is the inner wall, the stranger's 404 as
// apiInferenceOperator answers (R3 P1-2). App status follows the relay's
// Allow(Admin) (decision 1); apiAccountApp scopes it. Every door is
// registered behind gateNoHostClaim (R16).
//
// Only enable refuses without a gateway (spec §5.2, preflight F8): disable
// still retires the key, and the status doors and models answer 200 with
// Gateway "" and the b.no_gateway line.
//
// Every bucket call a door makes runs under a deadline: enable and disable
// on inferenceCustomerBudget, on a context the client cannot cancel (a
// half-done change is the worker's to finish, never the client's to
// abandon); the status doors on the same budget; each heartbeat read and
// the heartbeat listing inside it on inferenceHeartbeatReadBudget.
//
// No answer carries the app key: enable delivers it only sealed into the
// bundle (inferenceMint), and the row holds its hash, which is not answered
// either.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/release"
)

const (
	// inferenceCustomerBudget bounds one customer door's work: enable's and
	// disable's whole change, a status door's reads.
	inferenceCustomerBudget = 30 * time.Second
	// inferenceHeartbeatListMax is the most heartbeat keys a status door
	// lists to find the box labels it sees (spec §7 "Finding the box
	// label"; preflight F25).
	inferenceHeartbeatListMax = 10
)

// The approved Task 8 strings (docs/superpowers/notes/inference-console-copy.md,
// sections A and D), pinned by approved_inference_copy_test.go.
const (
	// cutoff.*: spec §5.3's three disable cut-offs, carried by the disable
	// answer and app status, printed under cutoff.title.
	inferenceCutOffTitle          = "after a disable, the gateway stops accepting the key:"
	inferenceCutOffReachable      = "bucket reachable"
	inferenceCutOffReachableValue = "in about 60 s, at its next read"
	inferenceCutOffFailing        = "bucket reads failing"
	inferenceCutOffFailingValue   = "within 15 min, when its lease runs out"
	inferenceCutOffReplay         = "an older list replayed"
	inferenceCutOffReplayValue    = "within 1 hour, when that list expires"
	// d.drifted_since: drifted_at. App status, under d.drifted.
	inferenceDriftedSinceText = "CARLOS_INFERENCE in the app's config is not the key the console wrote; drifted since %s"
	// models.no_currency: an account with no inference and no billing
	// currency.
	inferenceModelsNoCurrencyText = "no balance yet: once an operator credits this account, the models priced in its currency are listed here"
)

// Account status's BalanceState values.
const (
	inferenceBalanceKnown       = "known"
	inferenceBalanceNoHeartbeat = "no-heartbeat"
	inferenceBalanceNotListed   = "not-listed"
)

// The route states of app status, in the first-match order
// inferenceRouteState applies.
const (
	inferenceRouteNoDelivery    = "no-delivery"
	inferenceRouteAgentTooOld   = "agent-too-old"
	inferenceRoutePending       = "pending"
	inferenceRouteHibernating   = "hibernating"
	inferenceRouteRestartFailed = "restart-failed"
	inferenceRouteAdopted       = "adopted"
)

func (s *Server) inferenceCustomerWait() time.Duration {
	if s.inferenceDoorBudget > 0 {
		return s.inferenceDoorBudget
	}
	return inferenceCustomerBudget
}

// apiInferencePerson is the inner wall of the four person-only doors: a
// service principal, or none, gets the stranger's 404 before any account
// segment is resolved, so the answer says nothing about the path it named.
// The zero Set those doors are registered with is the load-bearing wall;
// this keeps the person-only rule where the handler is (R3 P1-2).
func (s *Server) apiInferencePerson(w http.ResponseWriter, r *http.Request) bool {
	p, ok := principalFrom(r.Context())
	if !ok || p.Kind != PrincipalUser {
		http.NotFound(w, r)
		return false
	}
	return true
}

// inferenceStamp is a Unix-seconds column in the approved layout, "" for 0.
func inferenceStamp(sec int64) string {
	if sec == 0 {
		return ""
	}
	return time.Unix(sec, 0).UTC().Format(inferenceTimeLayout)
}

// inferenceAge is an age as the approved lines print it: whole minutes, or
// seconds under a minute.
func inferenceAge(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d s", int64(max(d, 0)/time.Second))
	}
	return fmt.Sprintf("%d min", int64(d/time.Minute))
}

// inferenceStaleAt is the carried ruling (preflight F9): a heartbeat written
// at written is stale only when more than 15 minutes old.
func inferenceStaleAt(written, now time.Time) bool {
	return now.Sub(written) > inferenceHeartbeatStale
}

// ---- answers ----------------------------------------------------------------

// inferenceRowView is an inference_apps row's public fields. A disabled row
// names no key: its credentials are gone, and the incarnation it kept is
// replaced at the next enable.
type inferenceRowView struct {
	App         string `json:"app"`
	Enabled     bool   `json:"enabled"`
	Incarnation string `json:"incarnation"`
	Generation  string `json:"generation"`
	Identity    string `json:"identity"`
	Phase       string `json:"phase"`
	EnabledAt   string `json:"enabled_at,omitempty"`
	DisabledAt  string `json:"disabled_at,omitempty"`
}

// inferenceView is row's public fields, as sqid/app. A nil row is an app
// inference was never enabled for: Phase "".
func inferenceView(sqid, app string, row *inferenceAppRow) inferenceRowView {
	v := inferenceRowView{App: app}
	if row == nil {
		return v
	}
	v.Enabled, v.Phase = row.Enabled, row.Phase
	v.EnabledAt, v.DisabledAt = inferenceStamp(row.EnabledAt), inferenceStamp(row.DisabledAt)
	if !row.Enabled {
		return v
	}
	v.Incarnation = row.Incarnation
	if n := len(row.Credentials); n > 0 {
		v.Generation = row.Credentials[n-1].Generation
		v.Identity = inferenceIdentity(sqid, app, v.Incarnation, v.Generation)
	}
	return v
}

// inferenceCutOff is one of spec §5.3's three disable cut-offs.
type inferenceCutOff struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

func inferenceCutOffs() []inferenceCutOff {
	return []inferenceCutOff{
		{inferenceCutOffReachable, inferenceCutOffReachableValue},
		{inferenceCutOffFailing, inferenceCutOffFailingValue},
		{inferenceCutOffReplay, inferenceCutOffReplayValue},
	}
}

// inferenceSwitchAnswer is enable's and disable's answer: the row's public
// fields, whether this call changed anything, the approved line on a 202,
// and on disable the cut-offs.
type inferenceSwitchAnswer struct {
	inferenceRowView
	Changed     bool              `json:"changed"`
	Message     string            `json:"message,omitempty"`
	CutOffTitle string            `json:"cut_off_title,omitempty"`
	CutOff      []inferenceCutOff `json:"cut_off,omitempty"`
}

// inferenceRouteAdoption is one route's state; Error is the ack's
// RestartError on restart-failed.
type inferenceRouteAdoption struct {
	Host  string `json:"host"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

// inferenceAppStatus is app status, and one app of account status (there
// with no Deployment). Lines are the approved status lines that only the
// console can word: d.drifted and d.drifted_since.
type inferenceAppStatus struct {
	inferenceRowView
	Adopted         []inferenceRouteAdoption  `json:"adopted"`
	Drifted         bool                      `json:"drifted"`
	DriftedAt       string                    `json:"drifted_at,omitempty"`
	CleanupError    string                    `json:"cleanup_error,omitempty"`
	CleanupFailedAt string                    `json:"cleanup_failed_at,omitempty"`
	Lines           []string                  `json:"lines"`
	Deployment      inferenceDeploymentStatus `json:"deployment,omitzero"`
}

// inferenceDeploymentStatus is what both status doors say about the
// deployment. Gateway and Host are "" with CONSOLE_INFERENCE_URL unset.
// BoxSeen is the expected box when its heartbeat is there and fresh; else
// the other labels the bounded listing found, joined by ", "; else the
// expected box when its heartbeat is only stale; else "". The published
// revision and time are the last successful fenced Put's
// (published_revision, published_at), never a later attempt's. Lines are the approved
// deployment lines: d.behind, b.no_gateway, b.no_box, b.unsignable.
// PublisherOff is inferencePublisherOff: no tick runs here, so a disable
// left unfinished needs disable again (Fable final P2-1).
type inferenceDeploymentStatus struct {
	Gateway             string            `json:"gateway"`
	Host                string            `json:"host"`
	BoxExpected         string            `json:"box_expected"`
	BoxSeen             string            `json:"box_seen"`
	CutOffTitle         string            `json:"cut_off_title"`
	CutOff              []inferenceCutOff `json:"cut_off"`
	Behind              bool              `json:"behind"`
	BehindSince         string            `json:"behind_since,omitempty"`
	LastRecover         string            `json:"last_recover,omitempty"`
	LastDetectedRestore string            `json:"last_detected_restore,omitempty"`
	PublishedRevision   uint64            `json:"published_revision,omitempty"`
	PublishedAt         string            `json:"published_at,omitempty"`
	PublishOwed         bool              `json:"publish_owed"`
	TooLarge            bool              `json:"too_large"`
	PublisherOff        bool              `json:"publisher_off"`
	Lines               []string          `json:"lines"`
}

// inferenceAccountStatus is account status: the caller's own account only.
// Balance, OpenGrants and the heartbeat's age come from the expected box's
// heartbeat. BalanceState says which: "known" (Balance set), "no-heartbeat"
// (none read; acct.balance_unknown) or "not-listed" (a heartbeat that does
// not list this account yet). HeartbeatStale is more than 15 minutes;
// LeaseLive is the gateway's last read of the authority object within its
// lease. Of this account's console credits of the last 90 days, Refused are
// those the heartbeat lists as refused (never applied: credit.refused) and
// Unapplied those it lists neither as applied nor as refused; Unknown counts
// the older ones (§8.8).
type inferenceAccountStatus struct {
	Account        string                    `json:"account"`
	Currency       string                    `json:"currency"`
	Balance        string                    `json:"balance"`
	BalanceState   string                    `json:"balance_state"`
	OpenGrants     int                       `json:"open_grants"`
	HeartbeatAge   string                    `json:"heartbeat_age"`
	HeartbeatStale bool                      `json:"heartbeat_stale"`
	LastReadAge    string                    `json:"last_read_age"`
	LeaseLive      bool                      `json:"lease_live"`
	Unapplied      []string                  `json:"unapplied"`
	Refused        []string                  `json:"refused"`
	Unknown        int                       `json:"unknown"`
	Apps           []inferenceAppStatus      `json:"apps"`
	Deployment     inferenceDeploymentStatus `json:"deployment"`
}

// inferenceModel is one alias as models lists it, prices per million
// tokens in the listed currency.
type inferenceModel struct {
	Alias            string   `json:"alias"`
	Input            string   `json:"input"`
	CachedInput      string   `json:"cached_input"`
	Output           string   `json:"output"`
	MaxTokensDefault int64    `json:"max_tokens_default"`
	MaxTokensCap     int64    `json:"max_tokens_cap"`
	ReasoningEfforts []string `json:"reasoning_efforts"`
}

// inferenceModelsAnswer is models' answer. BillingStandIn is a currency that
// is the billing one, no credit having fixed the inference currency yet.
type inferenceModelsAnswer struct {
	Account        string           `json:"account"`
	Currency       string           `json:"currency"`
	BillingStandIn bool             `json:"billing_stand_in"`
	Models         []inferenceModel `json:"models"`
	Message        string           `json:"message,omitempty"`
}

// ---- enable and disable -----------------------------------------------------

// inferenceSwitchContext is enable's and disable's context: the request's
// values, no cancellation from the client, inferenceCustomerBudget.
func (s *Server) inferenceSwitchContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), s.inferenceCustomerWait())
}

// inferenceSwitchAdmit is the start of enable and disable: a person (the
// inner wall), the app (apiAccountApp), the write budget.
func (s *Server) inferenceSwitchAdmit(w http.ResponseWriter, r *http.Request) (string, *Account, string, bool) {
	if !s.apiInferencePerson(w, r) {
		return "", nil, "", false
	}
	actor, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return "", nil, "", false
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. wait a minute and try again")
		return "", nil, "", false
	}
	return actor, acct, app, true
}

// inferenceOpBefore is the app's row op before a change, for the answer's
// Changed: -1 for no row, ok false when it could not be read.
func (s *Server) inferenceOpBefore(ctx context.Context, acct *Account, app string) (int64, bool) {
	row, _, err := s.store.inferenceAppByName(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: inference: %s/%s: read the row: %v", acct.Sqid, app, err)
		return 0, false
	}
	if row == nil {
		return -1, true
	}
	return row.Op, true
}

// handleAPIInferenceEnable is carlos inference enable (spec §6): 200 with
// the row; 202 with b.enabled_unpublished when the key is delivered but not
// yet published; a refusal in its approved words otherwise (503 with
// b.no_gateway when CONSOLE_INFERENCE_URL is unset).
func (s *Server) handleAPIInferenceEnable(w http.ResponseWriter, r *http.Request) {
	actor, acct, app, ok := s.inferenceSwitchAdmit(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.inferenceSwitchContext(r)
	defer cancel()
	before, known := s.inferenceOpBefore(ctx, acct, app)
	row, err := s.inferenceEnable(ctx, acct, app, actor)
	s.writeInferenceSwitch(w, r, "enable", acct, app, row, err, !known || row == nil || row.Op != before, false)
}

// handleAPIInferenceDisable is carlos inference disable (spec §6): 200 with
// the row and the cut-offs; 202 with b.disabled_unpublished (behind, no
// gateway, a failed publication) or b.disabled_cleanup (published, the
// config removal failed); 404 b.not_enabled for an app with no row.
func (s *Server) handleAPIInferenceDisable(w http.ResponseWriter, r *http.Request) {
	actor, acct, app, ok := s.inferenceSwitchAdmit(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.inferenceSwitchContext(r)
	defer cancel()
	before, known := s.inferenceOpBefore(ctx, acct, app)
	row, err := s.inferenceDisable(ctx, acct, app, actor)
	s.writeInferenceSwitch(w, r, "disable", acct, app, row, err, !known || row == nil || row.Op != before, true)
}

// inferenceSwitchRefusal is the status of an error inferenceEnable or
// inferenceDisable returned (inference_ops.go's sentinel table); ok is false
// for one that is not a refusal. Its text is the error's own, approved.
func inferenceSwitchRefusal(err error) (status int, ok bool) {
	switch {
	case errors.Is(err, errInferenceNoGateway), errors.Is(err, errInferenceNoBox),
		errors.Is(err, errInferenceNoSigningKey), errors.Is(err, errInferenceNoBucket),
		errors.Is(err, errInferenceNoLeaser), errors.Is(err, errInferenceNoSealKey),
		errors.Is(err, errInferenceLeaseRefused), errors.Is(err, errInferenceLeaseLost):
		return http.StatusServiceUnavailable, true
	case errors.Is(err, errInferenceBehind), errors.Is(err, errInferenceUndelivered),
		errors.Is(err, errInferenceKeylessFleet), errors.Is(err, errInferenceDrifted):
		return http.StatusConflict, true
	case errors.Is(err, errInferenceNotEnabled), errors.Is(err, errInferenceNoApp):
		return http.StatusNotFound, true
	}
	return 0, false
}

// writeInferenceSwitch answers enable or disable. errInferenceAccepted is
// checked first: its causes (the failed publication) may wrap any other
// sentinel, behind included, and the change is saved either way.
func (s *Server) writeInferenceSwitch(w http.ResponseWriter, r *http.Request, verb string, acct *Account, app string,
	row *inferenceAppRow, err error, changed, cutoff bool) {
	status, msg := http.StatusOK, ""
	switch {
	case err == nil:
	case errors.Is(err, errInferenceAccepted):
		status, msg = http.StatusAccepted, err.Error()
		if ce := (*inferenceCopyError)(nil); errors.As(err, &ce) {
			log.Printf("console: inference: %s %s/%s saved, not finished: %v", verb, acct.Sqid, app, errors.Join(ce.errs...))
		}
	case errors.Is(err, errInferenceHostClaim):
		http.NotFound(w, r) // unreachable: the door is not registered there
		return
	case verb == "enable" && errors.Is(err, context.DeadlineExceeded):
		// Past the budget: nothing changed, or the row waits in config for
		// the worker. The caller cannot tell which; status can.
		log.Printf("console: inference: enable %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusServiceUnavailable, fmt.Sprintf(inferenceEnableTimeoutText, app))
		return
	default:
		if code, ok := inferenceSwitchRefusal(err); ok {
			jsonError(w, code, err.Error())
			return
		}
		inferenceInternal(w, verb+" "+acct.Sqid+"/"+app, err)
		return
	}
	if row == nil {
		inferenceInternal(w, verb+" "+acct.Sqid+"/"+app, errors.New("no row after the change"))
		return
	}
	ans := inferenceSwitchAnswer{inferenceRowView: inferenceView(acct.Sqid, app, row), Changed: changed, Message: msg}
	if cutoff {
		ans.CutOffTitle, ans.CutOff = inferenceCutOffTitle, inferenceCutOffs()
	}
	writeJSON(w, status, ans)
}

// ---- status -----------------------------------------------------------------

// handleAPIInferenceAppStatus is carlos inference status -app (spec §12):
// a person or an Admin credential of the app (apiAccountApp's 404
// otherwise). It reads the tables, the bundle once for drift on an enabled,
// finished row not yet known drifted (inferenceDrift, which records it),
// the app's routes and acks, and the deployment.
func (s *Server) handleAPIInferenceAppStatus(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.inferenceCustomerWait())
	defer cancel()
	row, _, err := s.store.inferenceAppByName(ctx, acct.ID, app)
	if err != nil {
		inferenceInternal(w, "app status "+acct.Sqid+"/"+app, err)
		return
	}
	st, err := s.inferenceAppState(ctx, acct, app, row, true)
	if err != nil {
		inferenceInternal(w, "app status "+acct.Sqid+"/"+app, err)
		return
	}
	if st.Deployment, _, err = s.inferenceDeployment(ctx); err != nil {
		inferenceInternal(w, "app status "+acct.Sqid+"/"+app, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// inferenceAppState is one app's status from its row: drift read only when
// drift is set (app status) and the row is enabled, done and not yet
// drifted; adoption for an enabled row.
func (s *Server) inferenceAppState(ctx context.Context, acct *Account, app string, row *inferenceAppRow, drift bool) (
	inferenceAppStatus, error) {
	st := inferenceAppStatus{Adopted: []inferenceRouteAdoption{}, Lines: []string{}}
	if row != nil && drift && row.Enabled && row.Phase == inferencePhaseDone && row.DriftedAt == 0 && s.cfg.Releases != nil {
		drifted, err := s.inferenceDrift(ctx, *row)
		if err != nil {
			// Unread is not drifted: the next status, enable or quiet tick
			// compares again.
			log.Printf("console: inference: status %s/%s: drift: %v", acct.Sqid, app, err)
		}
		if drifted {
			if row, err = s.store.inferenceAppByLifetime(ctx, row.Lifetime); err != nil {
				return st, err
			}
		}
	}
	st.inferenceRowView = inferenceView(acct.Sqid, app, row)
	if row == nil {
		return st, nil
	}
	if row.Enabled && row.DriftedAt != 0 {
		st.Drifted, st.DriftedAt = true, inferenceStamp(row.DriftedAt)
		st.Lines = append(st.Lines, inferenceDriftedText, fmt.Sprintf(inferenceDriftedSinceText, st.DriftedAt))
	}
	if row.ResumeError != "" {
		st.CleanupError, st.CleanupFailedAt = row.ResumeError, inferenceStamp(row.ResumeFailedAt)
	}
	if row.Enabled && s.cfg.Releases != nil {
		adopted, err := s.inferenceAdoption(ctx, acct.Sqid, app, st.Identity)
		if err != nil {
			return st, err
		}
		st.Adopted = adopted
	}
	return st, nil
}

// inferenceAdoption is each route's state for the key identity names: the
// app's routes (static ones run no process and are left out, as the relay
// leaves them), the acks the relay's reader admits for them (one read for
// all), and the no-delivery check per route.
func (s *Server) inferenceAdoption(ctx context.Context, sqid, app, identity string) ([]inferenceRouteAdoption, error) {
	routes, err := s.relayAppRoutes(ctx, sqid, app)
	if err != nil {
		return nil, err
	}
	routes = slices.DeleteFunc(routes, func(rt relayRoute) bool { return rt.Kind == "static" })
	out := []inferenceRouteAdoption{}
	if len(routes) == 0 {
		return out, nil
	}
	acks, err := s.relayConfigAcks(ctx, sqid, app, s.relayAckHosts(sqid, app, routes))
	if err != nil {
		return nil, err
	}
	for _, rt := range routes {
		none, err := s.relayNoDelivery(ctx, sqid, app, rt)
		if err != nil {
			return nil, err
		}
		out = append(out, inferenceRouteState(rt.Host, none, inferenceLatestAck(acks, rt.Host), identity))
	}
	return out, nil
}

// inferenceLatestAck is host's newest ack, nil for none.
func inferenceLatestAck(acks []appconfig.ConfigAck, host string) *appconfig.ConfigAck {
	var best *appconfig.ConfigAck
	for i := range acks {
		if a := &acks[i]; a.Host == host && (best == nil || a.At.After(best.At)) {
			best = a
		}
	}
	return best
}

// inferenceRouteState takes the first match, in the order apirelay.go
// orders its own: no-delivery; agent-too-old (an ack whose agent cannot
// name an identity, ConfigAck.StatesInferenceIdentity); pending (no ack, or
// one naming another identity: a delivered config is not adoption, since
// finishHost sets the identity before it learns whether the restart woke
// anything); hibernating; restart-failed; adopted only once it restarted;
// else pending.
func inferenceRouteState(host string, noDelivery bool, ack *appconfig.ConfigAck, identity string) inferenceRouteAdoption {
	a := inferenceRouteAdoption{Host: host}
	switch {
	case noDelivery:
		a.State = inferenceRouteNoDelivery
	case ack != nil && !ack.StatesInferenceIdentity():
		a.State = inferenceRouteAgentTooOld
	case ack == nil || identity == "" || ack.InferenceIdentity != identity:
		a.State = inferenceRoutePending
	case ack.Hibernating:
		a.State = inferenceRouteHibernating
	case ack.RestartError != "":
		a.State, a.Error = inferenceRouteRestartFailed, ack.RestartError
	case ack.Restarted:
		a.State = inferenceRouteAdopted
	default:
		a.State = inferenceRoutePending
	}
	return a
}

// inferenceDeployment is the deployment half of both status doors, and the
// expected box's heartbeat (nil when unset, absent or unreadable), read
// once for both.
func (s *Server) inferenceDeployment(ctx context.Context) (inferenceDeploymentStatus, *authority.Heartbeat, error) {
	d := inferenceDeploymentStatus{Gateway: s.cfg.InferenceURL, BoxExpected: s.cfg.InferenceBox,
		CutOffTitle: inferenceCutOffTitle, CutOff: inferenceCutOffs(), Lines: []string{},
		PublisherOff: s.inferencePublisherOff()}
	if u, err := url.Parse(d.Gateway); d.Gateway != "" && err == nil {
		d.Host = u.Hostname()
	}
	st, tooLarge, err := s.inferenceDeploymentTables(ctx)
	if err != nil {
		return d, nil, err
	}
	d.Behind = st.BehindSince != 0
	d.BehindSince, d.LastRecover = inferenceStamp(st.BehindSince), inferenceStamp(st.RecoveredAt)
	d.LastDetectedRestore = inferenceStamp(st.BehindSeenAt)
	// Only what a successful fenced Put recorded: never the last attempt's
	// revision, which a failed Put leaves recorded too (Astra Task 8 r1-1).
	if st.PublishedRevision != 0 {
		d.PublishedRevision, d.PublishedAt = st.PublishedRevision, inferenceStamp(st.PublishedAt)
	}
	d.PublishOwed, d.TooLarge = st.PublishDue > 0, tooLarge
	if d.Behind {
		d.Lines = append(d.Lines, inferenceBehindText)
	}
	if d.Gateway == "" {
		d.Lines = append(d.Lines, inferenceNoGatewayText)
	}
	if !authority.ValidBoxLabel(d.BoxExpected) {
		d.Lines = append(d.Lines, inferenceNoBoxText)
	}
	if d.TooLarge {
		d.Lines = append(d.Lines, fmt.Sprintf(inferenceUnsignableText, st.UnsignableReason))
	}
	return d, s.inferenceBoxSeen(ctx, &d), nil
}

// inferenceDeploymentTables reads the publish row and, when a content was
// recorded unsignable, whether the projection is still that content, in one
// read transaction.
func (s *Server) inferenceDeploymentTables(ctx context.Context) (inferencePublishState, bool, error) {
	tx, err := s.store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return inferencePublishState{}, false, err
	}
	defer tx.Rollback()
	st, err := inferencePublishStateTx(ctx, tx)
	if err != nil || st.UnsignableHash == "" {
		return st, false, err
	}
	o, err := inferenceProjectTx(ctx, tx, s.inferenceTime(), s.cfg.InferenceBox)
	if err != nil {
		return st, false, err
	}
	return st, inferenceContentHash(o) == st.UnsignableHash, nil
}

// inferenceBoxSeen sets d.BoxSeen (preflight F25) and returns the expected
// box's heartbeat. With a box set, one Get of its heartbeat; when that is
// absent or stale, and with no box set, one bounded listing of the
// heartbeat prefix for the labels other boxes write under. A failed read is
// logged and reads as absent.
func (s *Server) inferenceBoxSeen(ctx context.Context, d *inferenceDeploymentStatus) *authority.Heartbeat {
	if s.cfg.Releases == nil {
		return nil
	}
	box := s.cfg.InferenceBox
	var hb *authority.Heartbeat
	if authority.ValidBoxLabel(box) {
		var err error
		if hb, err = s.inferenceHeartbeat(ctx); err != nil {
			log.Printf("console: inference: status: the heartbeat is unreadable: %v", err)
			hb = nil
		}
		if hb != nil && !inferenceStaleAt(hb.WrittenAt, s.inferenceTime()) {
			d.BoxSeen = box
			return hb
		}
	}
	labels, err := s.inferenceHeartbeatLabels(ctx, box)
	if err != nil {
		log.Printf("console: inference: status: list the heartbeats: %v", err)
	}
	switch {
	case len(labels) > 0:
		d.BoxSeen = strings.Join(labels, ", ")
	case hb != nil:
		d.BoxSeen = box
	}
	return hb
}

// inferenceHeartbeatLabels lists at most inferenceHeartbeatListMax keys
// under authority.HeartbeatPrefix, in one bounded request where the store
// lists by page, and returns the valid box labels they name other than
// except, sorted. Bounded by inferenceHeartbeatReadBudget.
func (s *Server) inferenceHeartbeatLabels(ctx context.Context, except string) ([]string, error) {
	budget := inferenceHeartbeatReadBudget
	if s.inferenceHeartbeatBudget > 0 {
		budget = s.inferenceHeartbeatBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	var keys []string
	var err error
	if pl, ok := s.cfg.Releases.(release.PageLister); ok {
		keys, err = pl.ListPage(ctx, authority.HeartbeatPrefix, "", inferenceHeartbeatListMax)
	} else {
		keys, err = s.cfg.Releases.List(ctx, authority.HeartbeatPrefix)
	}
	if err != nil {
		return nil, err
	}
	keys = keys[:min(len(keys), inferenceHeartbeatListMax)]
	var labels []string
	for _, k := range keys {
		label, ok := strings.CutPrefix(k, authority.HeartbeatPrefix)
		if ok {
			label, ok = strings.CutSuffix(label, ".json")
		}
		if ok && authority.ValidBoxLabel(label) && label != except {
			labels = append(labels, label)
		}
	}
	slices.Sort(labels)
	return labels, nil
}

// inferenceOwn is what account status takes from a heartbeat: the caller's
// account's entries and nothing else (§7.2; decision 11 leaves out the
// deployment-wide at_hold_settlements_24h).
type inferenceOwn struct {
	seen       bool
	balance    string
	openGrants int
	applied    map[string]bool
	refused    map[string]bool
	written    time.Time
	read       time.Time
}

// inferenceOwnFacts filters hb to sqid's entries.
func inferenceOwnFacts(hb *authority.Heartbeat, sqid string) inferenceOwn {
	o := inferenceOwn{applied: map[string]bool{}, refused: map[string]bool{}}
	if hb == nil {
		return o
	}
	o.seen, o.written, o.read = true, hb.WrittenAt, hb.ReadAt
	o.openGrants = hb.OpenGrants[sqid]
	if b, ok := hb.Balances[sqid]; ok {
		o.balance = inference.FormatMicro(b.Available)
	}
	for _, id := range hb.CreditsApplied[sqid] {
		o.applied[id] = true
	}
	for _, id := range hb.CreditsRefused[sqid] {
		o.refused[id] = true
	}
	return o
}

// handleAPIInferenceAccountStatus is carlos inference status (spec §12) for
// the caller's own account (apiAccount resolves only the person's own
// memberships): its inference currency, its figures from the expected box's
// heartbeat, its credits not yet applied, its apps (no drift read; the
// row's drifted_at), and the deployment.
func (s *Server) handleAPIInferenceAccountStatus(w http.ResponseWriter, r *http.Request) {
	if !s.apiInferencePerson(w, r) {
		return
	}
	_, acct, ok := s.apiAccount(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.inferenceCustomerWait())
	defer cancel()
	dep, hb, err := s.inferenceDeployment(ctx)
	if err != nil {
		inferenceInternal(w, "account status "+acct.Sqid, err)
		return
	}
	out, err := s.inferenceAccountState(ctx, acct, inferenceOwnFacts(hb, acct.Sqid))
	if err != nil {
		inferenceInternal(w, "account status "+acct.Sqid, err)
		return
	}
	out.Deployment = dep
	writeJSON(w, http.StatusOK, out)
}

// inferenceAccountState is account status's tables half, with own the
// heartbeat's entries for this account.
func (s *Server) inferenceAccountState(ctx context.Context, acct *Account, own inferenceOwn) (inferenceAccountStatus, error) {
	now := s.inferenceTime()
	out := inferenceAccountStatus{Account: acct.Sqid, Balance: own.balance, OpenGrants: own.openGrants,
		BalanceState: inferenceBalanceNoHeartbeat, Apps: []inferenceAppStatus{}}
	switch {
	case own.balance != "":
		out.BalanceState = inferenceBalanceKnown
	case own.seen:
		out.BalanceState = inferenceBalanceNotListed
	}
	if own.seen {
		out.HeartbeatAge = inferenceAge(now.Sub(own.written))
		out.HeartbeatStale = inferenceStaleAt(own.written, now)
		if !own.read.IsZero() {
			out.LastReadAge = inferenceAge(now.Sub(own.read))
			out.LeaseLive = now.Sub(own.read) <= authority.LeaseMaxAge
		}
	}
	err := s.store.db.QueryRowContext(ctx, `SELECT currency FROM inference_accounts WHERE account_sqid = ?`, acct.Sqid).
		Scan(&out.Currency)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if out.Unapplied, out.Refused, out.Unknown, err = s.inferenceUnapplied(ctx, acct.Sqid, own, now); err != nil {
		return out, err
	}
	rows, err := s.store.inferenceAppsWhere(ctx, `ia.account_id = ? AND EXISTS (SELECT 1 FROM apps a
  WHERE a.lifetime = ia.lifetime AND a.account_id = ia.account_id AND a.app = ia.app AND a.deleted_at = 0)
ORDER BY ia.app, ia.lifetime`, acct.ID)
	if err != nil {
		return out, err
	}
	for i := range rows {
		st, err := s.inferenceAppState(ctx, acct, rows[i].App, &rows[i], false)
		if err != nil {
			return out, err
		}
		out.Apps = append(out.Apps, st)
	}
	return out, nil
}

// inferenceUnapplied sorts sqid's console credits of the last 90 days,
// oldest first, by what own (the heartbeat's entries for sqid) says: refused
// ones, then those neither applied nor refused; and counts the older ones,
// whose fate the gateway no longer reports (§8.8).
func (s *Server) inferenceUnapplied(ctx context.Context, sqid string, own inferenceOwn, now time.Time) (
	unapplied, refused []string, unknown int, err error) {
	rows, err := s.store.db.QueryContext(ctx, `SELECT id, created_at FROM inference_credits WHERE account_sqid = ?
ORDER BY created_at, id`, sqid)
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	window := inferenceCreditStamp(now.Add(-inferenceCreditWindow))
	unapplied, refused = []string{}, []string{}
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, nil, 0, err
		}
		switch {
		case at < window:
			unknown++
		case own.refused[id]:
			refused = append(refused, id)
		case !own.applied[id]:
			unapplied = append(unapplied, id)
		}
	}
	return unapplied, refused, unknown, rows.Err()
}

// ---- models -----------------------------------------------------------------

// handleAPIInferenceModels is carlos inference models (spec §12): the
// aliases priced in the account's inference currency, its billing currency
// standing in until a credit fixes one; with neither, an empty list and
// models.no_currency. Tables only, no bucket call.
func (s *Server) handleAPIInferenceModels(w http.ResponseWriter, r *http.Request) {
	if !s.apiInferencePerson(w, r) {
		return
	}
	_, acct, ok := s.apiAccount(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	ans := inferenceModelsAnswer{Account: acct.Sqid, Models: []inferenceModel{}}
	err := s.store.db.QueryRowContext(ctx, `SELECT currency FROM inference_accounts WHERE account_sqid = ?`, acct.Sqid).
		Scan(&ans.Currency)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		inferenceInternal(w, "models "+acct.Sqid, err)
		return
	}
	if ans.Currency == "" {
		// The billing row's currency, read on the request's context (Astra
		// Task 8 r1-3: Store.BillingAccount takes none).
		var billing string
		err := s.store.db.QueryRowContext(ctx, `SELECT currency FROM billing_accounts WHERE account_id = ?`, acct.ID).
			Scan(&billing)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			inferenceInternal(w, "models "+acct.Sqid, err)
			return
		}
		if billing != "" {
			ans.Currency, ans.BillingStandIn = billing, true
		}
	}
	if ans.Currency == "" {
		ans.Message = inferenceModelsNoCurrencyText
		writeJSON(w, http.StatusOK, ans)
		return
	}
	if ans.Models, err = s.inferenceModelsIn(ctx, ans.Currency); err != nil {
		inferenceInternal(w, "models "+acct.Sqid, err)
		return
	}
	writeJSON(w, http.StatusOK, ans)
}

// inferenceModelsIn is every alias with a selling price in currency, by
// name. The vendor cost row ("vendor") is never a currency an account has.
func (s *Server) inferenceModelsIn(ctx context.Context, currency string) ([]inferenceModel, error) {
	rows, err := s.store.db.QueryContext(ctx, `SELECT a.name, a.max_tokens_default, a.max_tokens_cap, a.reasoning_efforts,
  p.input, p.cached_input, p.output
FROM inference_aliases a JOIN inference_prices p ON p.alias = a.name AND p.currency = ?
WHERE p.currency <> ? ORDER BY a.name`, currency, inferenceVendorCurrency)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []inferenceModel{}
	for rows.Next() {
		var m inferenceModel
		var efforts string
		var in, cached, outp int64
		if err := rows.Scan(&m.Alias, &m.MaxTokensDefault, &m.MaxTokensCap, &efforts, &in, &cached, &outp); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(efforts), &m.ReasoningEfforts); err != nil {
			return nil, fmt.Errorf("alias %s efforts: %w", m.Alias, err)
		}
		if m.ReasoningEfforts == nil {
			m.ReasoningEfforts = []string{}
		}
		m.Input, m.CachedInput, m.Output = inference.FormatMicro(inference.Micro(in)),
			inference.FormatMicro(inference.Micro(cached)), inference.FormatMicro(inference.Micro(outp))
		out = append(out, m)
	}
	return out, rows.Err()
}
