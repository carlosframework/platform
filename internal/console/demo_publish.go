package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

const demoStartWindow = 60 * time.Second

var errDemoWorkerUnavailable = errors.New("demo-build: assigned worker is unavailable")
var errDemoStartTimeout = errors.New("demo-build: starting timed out")
var errDemoSettling = errors.New("demo-build: settling failed publication")

// A busy or lost writer lease and an unpublished policy are retryable. Keep
// policy identity refusals distinct from those service failures.
func demoPublishRefusal(ref *doorRefusal) error {
	if ref.Status >= 500 {
		return fmt.Errorf("demo-build: %s", ref.Msg)
	}
	return fmt.Errorf("%w: %s", demo.ErrPolicy, ref.Msg)
}

func demoVersion(j demobuild.Job) string { return fmt.Sprintf("v0.0.0-demo.%d", j.Generation) }

// publishDemo consumes only the durable accepted result. Each boundary acquires
// the expiry lock again. A crash before the progress write replays an immutable
// ship, an idempotent promotion, or the identical instance record.
func (s *Server) publishDemo(ctx context.Context, h signinHold, d DemoRow, j demobuild.Job, output demobuild.Result) error {
	defer s.lockAccount(d.AccountSqid)() // account -> app -> hostname, including allocation
	for {
		done := false
		// announce: this round's policy stage wrote, or may have written, the
		// policy object. The token moves after the round, once its policy
		// attempt is released, whatever the round returned (#1357).
		announce := false
		err := s.withDemoLocked(ctx, d.ID, func(current DemoRow, life AppLife) error {
			if !s.cfg.Demo.Enabled || s.cfg.HostClaim || !demoJobMatches(current, life, j) || d.Generation != current.Generation || d.AccountID != current.AccountID || d.AccountSqid != current.AccountSqid || d.App != current.App || d.Host != current.Host || d.Fleet != current.Fleet || d.AssignedBox != current.AssignedBox {
				return errDemoJob
			}
			row, err := s.readDemoJob(ctx, j.ID)
			if err != nil {
				return err
			}
			if row.State != "ready" || row.Job != j {
				return errDemoJob
			}
			var stage, path, digest string
			var size, until int64
			if err := s.store.db.QueryRowContext(ctx, `SELECT publish_stage,spool_path,binary_sha256,binary_size,starting_until FROM demo_jobs WHERE id=?`, j.ID).Scan(&stage, &path, &digest, &size, &until); err != nil {
				return err
			}
			if demoSettlementPending(stage) {
				return errDemoSettling
			}
			raw, err := json.Marshal(output)
			if err != nil {
				return err
			}
			if !bytes.Equal(raw, row.Result) || path != output.BinaryPath || path != filepath.Join(s.store.demoSpoolDir, j.ID+".bin") || size <= 0 || size != output.BinarySize || digest != output.BinarySHA256 {
				return errDemoJob
			}
			desc := demo.Descriptor{ID: current.ID, Host: current.Host, Lifetime: life.Lifetime, ExpiresAt: life.ExpiresAt}
			if err := s.cfg.Demo.ValidateBinding(desc, j.Account, j.App, j.Host, j.Lifetime, j.Fleet); err != nil {
				return err
			}
			if until == 0 {
				until = min(time.Now().Add(demoStartWindow).UnixNano(), time.Unix(life.ExpiresAt, 0).UnixNano())
				if _, err := s.store.db.ExecContext(ctx, `UPDATE demo_jobs SET starting_until=? WHERE id=? AND starting_until=0`, until, j.ID); err != nil {
					return err
				}
			}
			if time.Now().UnixNano() >= until {
				return errDemoStartTimeout
			}
			ctx, cancel := context.WithDeadline(ctx, time.Unix(0, until))
			defer cancel()
			// A starting app can finish after its worker stream disconnects. Every
			// boundary that grants new work still needs a fresh authenticated worker.
			if stage == "starting" {
				done = true
				return nil
			}
			eligible := false
			for _, peer := range s.demoEligiblePeers() {
				if peer.box() == j.Box && peer.ready.BundleSHA256 == j.BundleSHA256 {
					eligible = true
				}
			}
			if !eligible {
				return errDemoWorkerUnavailable
			}
			hold, ref := s.policyWriter(ctx)
			if ref != nil {
				return demoPublishRefusal(ref)
			}
			ctx, releaseAttempt, ref := s.policyAttempt(ctx, hold)
			defer releaseAttempt()
			if ref != nil {
				return demoPublishRefusal(ref)
			}
			next := ""
			switch stage {
			case "":
				wrote, err := s.writeDemoPolicy(ctx, current, life)
				announce = wrote
				if err != nil {
					return err
				}
				p, err := release.GetPipeline(ctx, s.cfg.Releases, s.cfg.ReleasePub, j.Account, j.App)
				if err != nil {
					return err
				}
				if p == nil {
					if _, err = release.SetPipeline(ctx, s.cfg.Releases, s.cfg.Key, j.Account, j.App, release.DefaultPipelineChannels(), "demo"); err != nil {
						return err
					}
				} else if len(p.Channels) != 1 || p.Channels[0].Name != "edge" {
					return demo.ErrPolicy
				}
				next = "policy"
			case "policy":
				m := release.Manifest{Schema: 1, App: j.App, Version: demoVersion(j), Kind: "binary", Swap: release.DemandHold, Artifacts: map[string]release.Artifact{"linux-arm64": {File: "linux-arm64", SHA256: digest, Size: size}}}
				if err := release.ShipSpooled(ctx, s.cfg.Releases, j.Account, m, map[string]string{"linux-arm64": path}); err != nil {
					return err
				}
				next = "shipped"
			case "shipped":
				if err := s.lifetimesStep(ctx, false, func(ctx context.Context) error { return s.placeDemoLocked(ctx, h, current, life, false) }); err != nil {
					return err
				}
				_, err := release.RootSigner(s.cfg.Key).PromoteOnLadder(ctx, s.cfg.Releases, j.Account, j.App, "edge", demoVersion(j), release.PromoteOptions{Actor: "demo", Authorize: func(_ *release.Pipeline) error {
					latest, err := s.store.AppLife(current.AccountID, current.App)
					if err != nil {
						return err
					}
					if !demoLifeValid(current, latest, time.Now()) || latest.Lifetime != j.Lifetime {
						return errDemoJob
					}
					return nil
				}})
				if err != nil {
					return err
				}
				next = "promoted"
			case "promoted":
				if err := s.lifetimesStep(ctx, true, func(ctx context.Context) error { return s.placeDemoLocked(ctx, h, current, life, true) }); err != nil {
					return err
				}
				next = "starting"
			default:
				return errDemoJob
			}
			_, err = s.store.db.ExecContext(ctx, `UPDATE demo_jobs SET publish_stage=? WHERE id=? AND state='ready'`, next, j.ID)
			if err == nil && next == "starting" {
				s.NotifyDemoBox(j.Box)
				done = true
			}
			return err
		})
		if announce {
			s.bumpSerialAppPolicy(ctx) // the policy object changed, or may have (#1357)
		}
		if err != nil || done {
			return err
		}
	}
}

// The caller holds the app lock. These are the same record protocols the
// authenticated create door uses, with the fixed demo shape as their input.
// Before promotion create=false checks conflicts without making a startable record.
func (s *Server) placeDemoLocked(ctx context.Context, h signinHold, d DemoRow, life AppLife, create bool) error {
	m := provision.Manifest{Schema: 1, App: d.App, Domain: s.cfg.Demo.Domain, Channel: "edge"}
	old, err := provision.GetManifest(ctx, s.cfg.Releases, d.AccountSqid, d.App)
	if errors.Is(err, os.ErrNotExist) {
		if create {
			if err = provision.PutManifestIfMatch(ctx, s.cfg.Releases, d.AccountSqid, d.App, m, ""); err != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	} else if !reflect.DeepEqual(*old, m) {
		return demo.ErrPolicy
	}
	yes := true
	rec := provision.Record{Schema: 1, Host: d.Host, Slug: d.Name, App: d.App, Account: d.AccountSqid, Region: "fleet/" + d.Fleet, FleetBox: d.AssignedBox, FleetBoxAt: time.Unix(d.CreatedAt, 0).UTC().Format(time.RFC3339Nano), Channel: "edge", CreatedAt: time.Unix(d.CreatedAt, 0).UTC(), CreatedBy: "demo", Hibernate: &yes, Demo: &demo.Descriptor{ID: d.ID, Host: d.Host, Lifetime: life.Lifetime, ExpiresAt: life.ExpiresAt}}
	if err := provision.ValidateShape(rec); err != nil {
		return fmt.Errorf("%w: %v", demo.ErrPolicy, err)
	}
	if !provision.ValidRecordHost(rec, m.Domain) {
		return demo.ErrPolicy
	}
	defer s.lockHostname(rec.Host)()
	existing, _, err := s.readRecord(ctx, d.AccountSqid, d.App, d.Host)
	if err == nil {
		// The lifetime protocol owns these counters. Everything else is fixed.
		rec.Incarnation, rec.RecordSeq = existing.Incarnation, existing.RecordSeq
		if !reflect.DeepEqual(*existing, rec) {
			return demo.ErrPolicy
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !create {
		return nil
	}
	ctx = context.WithValue(ctx, demoRecordCreateKey{}, d.ID)
	if lifetimesUnit(ctx) {
		_, err = s.createRecordWithLifetimeLocked(ctx, h, rec, life.Lifetime)
		return err
	}
	_, err = s.createRecordMarkedLocked(ctx, rec)
	return err
}

// demoReady always uses the exact configured HTTPS host. No request input can
// supply an origin, path or redirect destination. Transport is injectable only
// inside this package's local integration tests.
func (s *Server) demoReady(ctx context.Context, d DemoRow, version string) (bool, error) {
	if !provision.ValidHost(d.Host, s.cfg.Demo.Domain) || d.AccountSqid != s.cfg.Demo.Account || d.Fleet != s.cfg.Demo.Fleet {
		return false, demo.ErrPolicy
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+d.Host+"/", nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	transport := s.demoTransport
	if transport == nil {
		transport = &http.Transport{Proxy: nil, DisableKeepAlives: true, TLSHandshakeTimeout: 5 * time.Second}
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300 && resp.Header.Get("X-Carlos-Version") == version, nil
}

// Called by the existing job loop and backstop, never by a new store poller.
// The publish mutex serializes passes; it is taken for the listing and then
// again per job, after that job's hold of the sign-in shape lock (spec
// §4.3: a background pass takes the shared side per item, first, holding
// nothing), so set and clear wait for one job at most, never a whole pass.
func (s *Server) publishReadyDemos(ctx context.Context) error {
	ids, err := s.readyDemoJobs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if stop, err := s.publishReadyDemo(ctx, id); stop {
			return err
		}
	}
	s.demoJobs.publish.Lock()
	defer s.demoJobs.publish.Unlock()
	return s.cleanDemoSpools(ctx, false)
}

// readyDemoJobs lists the jobs waiting to be published, under the publish
// mutex.
func (s *Server) readyDemoJobs(ctx context.Context) ([]string, error) {
	s.demoJobs.publish.Lock()
	defer s.demoJobs.publish.Unlock()
	rows, err := s.store.db.QueryContext(ctx, `SELECT id FROM demo_jobs WHERE state='ready' ORDER BY id LIMIT ?`, demobuild.QueueLimit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	return ids, err
}

// publishReadyDemo publishes one listed job: the sign-in shape lock shared,
// then the publish mutex, and the job read again there, so a job another
// pass took since the listing is left alone. stop ends the pass (with err,
// which may be nil), as the pass's own early returns did.
func (s *Server) publishReadyDemo(ctx context.Context, id string) (stop bool, err error) {
	h, unhold := s.holdSigninShape()
	defer unhold()
	s.demoJobs.publish.Lock()
	defer s.demoJobs.publish.Unlock()
	var state string
	if err := s.store.db.QueryRowContext(ctx, `SELECT state FROM demo_jobs WHERE id=?`, id).Scan(&state); err != nil || state != "ready" {
		return false, nil
	}
	row, err := s.readDemoJob(ctx, id)
	if err != nil {
		return true, err
	}
	d, err := s.store.demoByID(ctx, row.Job.DemoID)
	if err != nil {
		return false, nil
	}
	var out demobuild.Result
	if err = json.Unmarshal(row.Result, &out); err != nil {
		return true, err
	}
	if err = s.store.db.QueryRowContext(ctx, `SELECT spool_path FROM demo_jobs WHERE id=?`, id).Scan(&out.BinaryPath); err != nil {
		return true, err
	}
	err = s.publishDemo(ctx, h, d, row.Job, out)
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	if errors.Is(err, errDemoWorkerUnavailable) {
		return false, nil
	}
	if err != nil {
		log.Printf("console: demo publication %s: %v", row.Job.ID, err)
		if !errors.Is(err, errDemoJob) && !errors.Is(err, ErrDemoToken) && !errors.Is(err, demo.ErrPolicy) && !errors.Is(err, errDemoStartTimeout) && !errors.Is(err, errDemoSettling) {
			return false, nil
		}
		if e := s.finishDemoPublish(ctx, row.Job, false); e != nil && !errors.Is(e, ErrDemoToken) && !errors.Is(e, errDemoJob) {
			log.Printf("console: demo settlement %s: %v", row.Job.ID, e)
		}
		return false, nil
	}
	var until int64
	if err = s.store.db.QueryRowContext(ctx, `SELECT starting_until FROM demo_jobs WHERE id=?`, id).Scan(&until); err != nil {
		return true, err
	}
	ready := false
	if time.Now().UnixNano() < until {
		probeCtx, cancel := context.WithDeadline(ctx, time.Unix(0, until))
		ready, err = s.demoReady(probeCtx, d, demoVersion(row.Job))
		if err != nil {
			log.Printf("console: demo readiness %s: %v", row.Job.ID, err)
			ready = false
		}
		cancel()
	}
	if ready || time.Now().UnixNano() >= until {
		if err = s.finishDemoPublish(ctx, row.Job, ready); err != nil && !errors.Is(err, ErrDemoToken) && !errors.Is(err, errDemoJob) {
			log.Printf("console: demo completion %s: %v", row.Job.ID, err)
		}
	}
	return false, nil
}

func (s *Server) finishDemoPublish(ctx context.Context, j demobuild.Job, live bool) error {
	return s.withDemoLocked(ctx, j.DemoID, func(d DemoRow, life AppLife) error {
		if !s.cfg.Demo.Enabled || s.cfg.HostClaim || !demoJobMatches(d, life, j) {
			return errDemoJob
		}
		if err := s.cfg.Demo.ValidateBinding(demo.Descriptor{ID: d.ID, Host: d.Host, Lifetime: life.Lifetime, ExpiresAt: life.ExpiresAt}, j.Account, j.App, j.Host, j.Lifetime, j.Fleet); err != nil {
			return err
		}
		row, err := s.readDemoJob(ctx, j.ID)
		if err != nil {
			return err
		}
		if row.Job != j || row.State != "ready" {
			return errDemoJob
		}
		var stage string
		var until, settlementUntil int64
		if err := s.store.db.QueryRowContext(ctx, `SELECT publish_stage,starting_until,settlement_until FROM demo_jobs WHERE id=?`, j.ID).Scan(&stage, &until, &settlementUntil); err != nil {
			return err
		}
		if live {
			if stage != "starting" || time.Now().UnixNano() >= until {
				return errDemoStartTimeout
			}
		} else {
			if !demoSettlementPending(stage) {
				if until > 0 && time.Now().UnixNano() >= until {
					stage = "timeout:" + stage
				}
				stage = "settling:" + stage
			}
			// Recovery gets one durable start-sized window, including retries,
			// channel reads and the restore probe. Restart never renews it.
			if settlementUntil == 0 {
				settlementUntil = min(time.Now().Add(demoStartWindow).UnixNano(), time.Unix(life.ExpiresAt, 0).UnixNano())
			}
			if _, err := s.store.db.ExecContext(ctx, `UPDATE demo_jobs SET publish_stage=?,settlement_until=? WHERE id=? AND state='ready'`, stage, settlementUntil, j.ID); err != nil {
				return err
			}
			if time.Now().UnixNano() >= settlementUntil {
				stage = "settlement-failed"
			} else {
				settleCtx, cancel := context.WithDeadline(ctx, time.Unix(0, settlementUntil))
				var settled bool
				stage, settled, err = s.settleDemoPublishLocked(settleCtx, d, j, stage)
				cancel()
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if time.Now().UnixNano() >= settlementUntil {
					// A timeout cannot establish that any version is serving.
					stage = "settlement-failed"
				} else if err != nil || !settled {
					return err
				}
			}
		}
		if !demoLifeValid(d, &life, time.Now()) {
			return errDemoJob
		}
		tx, err := s.store.demoTx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		state := "failed"
		if live {
			state = "published"
		}
		if _, err = tx.ExecContext(ctx, `UPDATE demo_jobs SET state=?,publish_stage=? WHERE id=? AND state='ready'`, state, stage, j.ID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE demo_apps SET active_job_id='' WHERE demo_id=? AND active_job_id=?`, d.ID, j.ID); err != nil {
			return err
		}
		return tx.Commit()
	})
}

func demoSettlementPending(stage string) bool {
	return strings.HasPrefix(stage, "settling:") || strings.HasPrefix(stage, "rollback:") || strings.HasPrefix(stage, "restoring:")
}

// Persist the target before rollback: after a lost acknowledgment, rolling back
// again would select the rejected version. Keep the active job until a GET
// observes the restored process or the durable settlement deadline expires.
// Published job rows are the readiness record; channel history alone is not.
func (s *Server) settleDemoPublishLocked(ctx context.Context, d DemoRow, j demobuild.Job, stage string) (string, bool, error) {
	var generation uint64
	if err := s.store.db.QueryRowContext(ctx, `SELECT coalesce(max(generation),0) FROM demo_jobs WHERE demo_id=? AND generation<? AND state='published'`, d.ID, j.Generation).Scan(&generation); err != nil {
		return stage, false, err
	}
	if generation == 0 {
		// R20: nothing ever passed readiness. Leave the possibly broken
		// channel intact, report no serving version, and release the slot.
		return "settlement-failed", true, nil
	}
	lastReady := demoVersion(demobuild.Job{Generation: generation})
	if target, restoring := strings.CutPrefix(stage, "restoring:"); restoring {
		if target != lastReady {
			return "settlement-failed", true, nil
		}
		ready, err := s.demoReady(ctx, d, target)
		if err != nil {
			log.Printf("console: demo restore readiness %s: %v", j.ID, err)
		}
		if err != nil || !ready {
			return stage, false, nil
		}
		return "rolled-back", true, nil
	}
	original := strings.TrimPrefix(stage, "settling:")
	progress := strings.TrimPrefix(original, "timeout:")
	target := strings.TrimPrefix(stage, "rollback:")
	rollingBack := target != stage
	if !rollingBack && progress != "shipped" && progress != "promoted" && progress != "starting" {
		return original, true, nil
	}
	ptr, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, j.Account, j.App, "edge")
	if !rollingBack {
		// A shipped row can be before the promotion or after its lost ack.
		if progress == "shipped" && (errors.Is(err, os.ErrNotExist) || (err == nil && ptr.Version != demoVersion(j))) {
			return original, true, nil
		}
		if err != nil {
			return stage, false, err
		}
		if ptr.Version != demoVersion(j) {
			return stage, false, release.ErrCASConflict
		}
		target = lastReady
		stage = "rollback:" + target
		if _, err := s.store.db.ExecContext(ctx, `UPDATE demo_jobs SET publish_stage=? WHERE id=? AND state='ready'`, stage, j.ID); err != nil {
			return stage, false, err
		}
	}
	if err != nil {
		return stage, false, err
	}
	if target != lastReady || (ptr.Version != target && ptr.Version != demoVersion(j)) {
		return stage, false, release.ErrCASConflict
	}
	if ptr.Version != target {
		hold, ref := s.policyWriter(ctx)
		if ref != nil {
			return stage, false, demoPublishRefusal(ref)
		}
		attemptCtx, done, ref := s.policyAttempt(ctx, hold)
		if ref != nil {
			done()
			return stage, false, demoPublishRefusal(ref)
		}
		err = release.RootSigner(s.cfg.Key).RollbackAuthorized(attemptCtx, s.cfg.Releases, j.Account, j.App, "edge", func(_ *release.Pipeline) error {
			life, err := s.store.AppLife(d.AccountID, d.App)
			if err != nil {
				return err
			}
			if !demoLifeValid(d, life, time.Now()) || life.Lifetime != j.Lifetime {
				return errDemoJob
			}
			// Rollback pins its own read with CAS. Also refuse a head that
			// changed before that read, even if it names the same prior target.
			current, err := release.Channel(attemptCtx, s.cfg.Releases, s.cfg.ReleasePub, j.Account, j.App, "edge")
			if err != nil {
				return err
			}
			if current.Version != demoVersion(j) {
				return release.ErrCASConflict
			}
			return nil
		}, func(version string) error {
			if version != target {
				return release.ErrCASConflict
			}
			return nil
		})
		done()
		if err != nil {
			return stage, false, err
		}
	}
	// Channel restoration is durable. Waiting for box adoption now needs
	// only the normal readiness GET, never a per-tick object-store read.
	s.NotifyDemoBox(j.Box)
	stage = "restoring:" + target
	if _, err := s.store.db.ExecContext(ctx, `UPDATE demo_jobs SET publish_stage=? WHERE id=? AND state='ready'`, stage, j.ID); err != nil {
		return stage, false, err
	}
	return s.settleDemoPublishLocked(ctx, d, j, stage)
}
