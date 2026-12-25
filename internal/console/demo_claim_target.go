package console

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

type claimTarget struct {
	AccountID                                 int64
	Sqid, App, Host, Lifetime, Region, SeedID string
}
type claimOp struct {
	SourceJobID, SourceSHA256                                                               string
	SourceBytes                                                                             int64
	keptToken                                                                               string // Creation response only; never loaded from SQL.
	ID, FlowHash, DemoID, SourceLifetime, SourceBox, Person, Version, ArtifactSHA256, Phase string
	Generation                                                                              int64
	Target                                                                                  claimTarget
	Deadline                                                                                time.Time
	SourceExpiresAt                                                                         int64
}

var (
	errDemoClaimAccount    = errors.New("demo claim: account not found")
	errDemoClaimSignupBusy = errors.New("demo claim: signup busy")
	errDemoClaimPlacement  = errors.New(demoClaimPlacement)
)

// The person lock is always held, including without plans. MRU is not a choice.
func (s *Server) chooseDemoClaimAccount(ctx context.Context, f claimFlow, selected string) (*Account, []Account, error) {
	return s.chooseDemoClaimAccountForBrowser(ctx, f, selected, false)
}

// createOnly preserves the browser's explicit choice when a membership arrives
// between rendering a new-account confirmation and taking the person lock.
func (s *Server) chooseDemoClaimAccountForBrowser(ctx context.Context, f claimFlow, selected string, createOnly bool) (*Account, []Account, error) {
	if !s.demoClaimEnabled() {
		return nil, nil, errors.New(demoClaimUnavailable)
	}
	defer s.acctLocks.lock("person:" + f.Person)()
	fresh, err := s.store.demoClaimFlowByHash(ctx, f.Hash, time.Now())
	if err != nil || fresh.Person == "" || fresh.Person != f.Person {
		return nil, nil, ErrDemoToken
	}
	if err := s.personOff(ctx, fresh.Person); err != nil {
		return nil, nil, err
	}
	accounts, err := s.store.AccountsFor(fresh.Person)
	if err != nil {
		return nil, nil, err
	}
	if createOnly && len(accounts) != 0 {
		return nil, nil, errDemoClaimAccount
	}
	if selected != "" {
		for _, a := range accounts {
			if a.Sqid == selected {
				return &a, nil, nil
			}
		}
		return nil, nil, errDemoClaimAccount
	}
	switch len(accounts) {
	case 0:
		if err := s.checkMayOpen(fresh.Person); err != nil {
			return nil, nil, err
		}
		if err := s.checkNewFreeAccount(fresh.Person); err != nil {
			return nil, nil, err
		}
		a, err := s.mintAccount(ctx, fresh.Person, fresh.Person)
		return a, nil, err
	case 1:
		return &accounts[0], nil, nil
	default:
		return nil, accounts, nil
	}
}

// Reservation writes only a fresh, private destination. Transfer and publication
// are owned by the later coordinator. The account lock shares normal create caps.
func (s *Server) reserveDemoClaim(ctx context.Context, f claimFlow, acct *Account, rq regionReq) (claimOp, error) {
	return s.reserveDemoClaimWithKept(ctx, f, acct, rq, false)
}

func (s *Server) reserveDemoClaimWithKept(ctx context.Context, f claimFlow, acct *Account, rq regionReq, kept bool) (claimOp, error) {
	if !s.demoClaimEnabled() {
		return claimOp{}, errors.New(demoClaimUnavailable)
	}
	if acct == nil {
		return claimOp{}, errDemoClaimAccount
	}
	defer s.lockAccount(acct.Sqid)()
	if err := s.personOff(ctx, f.Person); err != nil {
		return claimOp{}, err
	}
	// Selection is not authority: resolve membership again after taking the lock.
	accounts, err := s.store.AccountsFor(f.Person)
	if err != nil {
		return claimOp{}, err
	}
	var current *Account
	for _, a := range accounts {
		if a.ID == acct.ID && a.Sqid == acct.Sqid {
			current = &a
			break
		}
	}
	if current == nil {
		return claimOp{}, errDemoClaimAccount
	}
	acct = current
	if kind, err := s.suspension(ctx, acct.ID, ""); err != nil {
		return claimOp{}, err
	} else if kind != "" {
		return claimOp{}, errSuspended
	}
	if op, err := s.store.demoClaimOpForFlow(ctx, f.Hash); err == nil {
		if op.Person != f.Person || op.Target.AccountID != acct.ID || op.DemoID != f.DemoID {
			return claimOp{}, errDemoClaimAccount
		}
		return op, s.finishDemoClaimReservation(ctx, op)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return claimOp{}, err
	}
	fresh, err := s.store.demoClaimFlowByHash(ctx, f.Hash, time.Now())
	if err != nil || fresh.Person == "" || fresh.Person != f.Person {
		return claimOp{}, ErrDemoToken
	}
	f = fresh
	d, err := s.store.demoByID(ctx, f.DemoID)
	if err != nil {
		return claimOp{}, err
	}
	if d.ActiveJobID != "" {
		return claimOp{}, ErrDemoBusy
	}
	if err = s.checkRunningThings(ctx, acct, addsApp("", "")); err != nil {
		return claimOp{}, err
	}
	if rq.hasExplicit {
		region, ref := s.validateExplicitRegion(ctx, rq.explicit)
		if ref != nil {
			return claimOp{}, errDemoClaimPlacement
		}
		rq.explicit = region
	}
	region, source, err := s.resolveNewAppRegion(ctx, rq, false)
	if err != nil {
		return claimOp{}, err
	}
	// Never silently replace an incompatible normal placement with the home.
	if region != s.cfg.Region || s.haCreate(region, "") || s.cfg.HostClaim || s.cfg.AppsDomain == "" {
		return claimOp{}, errDemoClaimPlacement
	}
	if err = s.roomIn(ctx, region, ""); err != nil {
		return claimOp{}, errDemoClaimPlacement
	}
	id, err := demobuild.NewJobID()
	if err != nil {
		return claimOp{}, err
	}
	seed, err := seeds.NewID()
	if err != nil {
		return claimOp{}, err
	}
	for attempt := 0; attempt <= 16; attempt++ {
		name := d.Name
		if attempt > 0 {
			h := sha256.Sum256([]byte(fmt.Sprintf("%s%d", id, attempt)))
			name = fmt.Sprintf("%s-%x", d.Name, h[:4])
		}
		// A sibling instance writer holds the same account/app/hostname order.
		keys := [][2]string{{d.AccountSqid, d.App}, {acct.Sqid, name}}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i][0] != keys[j][0] {
				return keys[i][0] < keys[j][0]
			}
			return keys[i][1] < keys[j][1]
		})
		unlockA := s.lockApp(keys[0][0], keys[0][1])
		unlockB := s.lockApp(keys[1][0], keys[1][1])
		host := s.apexHost(acct.Sqid, name)
		unlockHost := s.lockHostname(host)
		op, err := func() (claimOp, error) {
			outcome, _, _ := s.validateClaimAppName(ctx, acct, name, "", false, time.Time{})
			switch outcome {
			case claimOK:
			case claimTaken, claimApexHeld:
				return claimOp{}, ErrDemoNameTaken
			case claimReserved:
				return claimOp{}, ErrDemoBusy
			case claimInvalid:
				return claimOp{}, ErrDemoToken
			default:
				return claimOp{}, errors.New(demoClaimReserveFailed)
			}
			// A leftover policy is occupied state too. Select a fresh suffix so
			// createClaimAppRow never needs an external clear before reservation.
			if present, err := s.appPolicyPresent(ctx, acct, name); err != nil {
				return claimOp{}, err
			} else if present {
				return claimOp{}, ErrDemoNameTaken
			}
			if !democlaim.MovedDomains(democlaim.Moved{Host: d.Host, TargetHost: host}, s.cfg.Demo.Domain, s.cfg.AppsDomain) {
				return claimOp{}, democlaim.ErrMoved
			}
			op := claimOp{ID: id, FlowHash: f.Hash, DemoID: f.DemoID, SourceLifetime: f.Lifetime, SourceBox: d.AssignedBox, Person: f.Person, Generation: f.Generation, Phase: "reserved", Target: claimTarget{AccountID: acct.ID, Sqid: acct.Sqid, App: name, Host: host, Region: region, SeedID: seed}}
			// The current schema keeps published binary identity in release metadata.
			// An unpublished demo leaves these empty; Task 5 must re-pin before freeze.
			ptr, e := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, d.AccountSqid, d.App, "edge")
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				return claimOp{}, e
			}
			if e == nil && ptr != nil && ptr.Version != "" {
				m, e := release.GetManifest(ctx, s.cfg.Releases, d.AccountSqid, d.App, ptr.Version)
				if e != nil {
					return claimOp{}, e
				}
				op.Version = ptr.Version
				op.ArtifactSHA256 = m.Artifacts["linux-arm64"].SHA256
			}
			if kept {
				op.keptToken, e = randomToken()
				if e != nil {
					return claimOp{}, e
				}
			}
			created, e := s.createClaimAppRow(ctx, acct, name, func(st *Store) (bool, error) {
				var e error
				op, e = st.reserveDemoClaimRows(ctx, f, op, source)
				return e == nil, e
			})
			if e != nil {
				return claimOp{}, e
			}
			if !created {
				return claimOp{}, ErrDemoNameTaken
			}
			return op, nil
		}()
		unlockHost()
		unlockB()
		unlockA()
		if errors.Is(err, ErrDemoNameTaken) {
			continue
		}
		if err != nil {
			return claimOp{}, err
		}
		return op, s.finishDemoClaimReservation(ctx, op)
	}
	return claimOp{}, errors.New(demoClaimReserveFailed)
}

func (s *Server) finishDemoClaimReservation(ctx context.Context, op claimOp) error {
	// The durable reservation and marker already exist. A failed external write
	// retains both slots. Task 5 recovery re-ensures the default pipeline.
	if op.Phase != "reserved" {
		return nil
	}
	if _, err := release.SetPipeline(withDemoClaimOperation(ctx, op.ID), s.cfg.Releases, s.cfg.Key, op.Target.Sqid, op.Target.App, release.DefaultPipelineChannels(), op.Person); err != nil {
		log.Printf("console: claim %s/%s: set default pipeline: %v", op.Target.Sqid, op.Target.App, err)
	}
	s.signalDemoJobs()
	return nil
}

type demoClaimOperationKey struct{}

func withDemoClaimOperation(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, demoClaimOperationKey{}, id)
}

func (s *Store) demoClaimMutationRefusal(ctx context.Context, accountID int64, app string) *doorRefusal {
	// A server without a SQL store has no pending claim destinations.
	if s == nil {
		return nil
	}
	if s.db == nil {
		return &doorRefusal{Status: 503, Msg: demoClaimUnavailable}
	}
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT demo_claim_op FROM apps WHERE account_id=? AND app=?`, accountID, app).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return &doorRefusal{Status: 503, Msg: demoClaimUnavailable}
	}
	if id != "" && ctx.Value(demoClaimOperationKey{}) != id {
		return &doorRefusal{Status: 409, Msg: demoClaimPending}
	}
	return nil
}
func (s *Server) demoClaimMutationRefusal(ctx context.Context, accountID int64, app string) *doorRefusal {
	return s.store.demoClaimMutationRefusal(ctx, accountID, app)
}

func (s *Server) demoClaimAccountError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrDemoToken):
		demoError(w, ErrDemoToken)
	case errors.Is(err, errDemoClaimAccount):
		http.NotFound(w, r)
	case errors.Is(err, errPersonSuspended):
		jsonErrorCode(w, http.StatusForbidden, "suspended", operatorCopy["signin.off"])
	case errors.Is(err, errSuspended):
		jsonErrorCode(w, http.StatusForbidden, "suspended", operatorCopy["off.account"])
	case isPlanCap(err):
		demoClaimReply(w, 409, map[string]string{"error": err.Error(), "code": "cap"})
	case errors.Is(err, errSignupsClosed):
		demoClaimReply(w, 403, map[string]string{"error": copyText("closed.demo"), "code": "signups_closed"})
	case errors.Is(err, errDemoClaimPlacement):
		jsonError(w, 409, demoClaimPlacement)
	case errors.Is(err, errAppRegionsPending):
		jsonError(w, 503, msgAppRegionsPending)
	case errors.Is(err, ErrDemoBusy):
		jsonError(w, 409, demoClaimPending)
	default:
		jsonError(w, 503, demoClaimReserveFailed)
	}
}

// Lifecycle paths have a sqid rather than an account row. Resolve it before
// applying the same pending marker check used at the authenticated doors.
func (s *Server) demoClaimAppMutationError(ctx context.Context, sqid, app string) error {
	if s.store == nil {
		return nil
	}
	acct, err := s.store.AccountBySqidContext(ctx, sqid)
	if err != nil {
		return err
	}
	if acct == nil {
		return nil
	}
	if ref := s.demoClaimMutationRefusal(ctx, acct.ID, app); ref != nil {
		return errors.New(ref.Msg)
	}
	return nil
}
