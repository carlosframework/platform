package host

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/release"
)

// Task 3 installs these before starting the agent loops. A nil source is
// switch-off; neither roles nor publication change on a legacy fixed box.
type edgesRoleSource interface {
	EdgesRole() (boxroles.Role, bool, bool)
	EdgesPublished(boxroles.Role, bool, bool)
}
type boxRolePublisher struct{ Source edgesRoleSource }

var armedBoxRolePublisher atomic.Pointer[boxRolePublisher]
var armedBoxRoleReader atomic.Pointer[boxRoleReader]

type boxRoleReader struct {
	mu          sync.Mutex
	store       release.Store
	watch       *release.ChangeWatch
	gate        *release.ReadGate
	ref, region string
	apply       func(boxroles.Role, bool) error
	role        boxroles.Role
	retryAt     time.Time
	backoff     time.Duration
	readErrs    int
}

func newBoxRoleReader(getenv func(string) string, w *release.ChangeWatch, s release.Store, ref, region string, apply func(boxroles.Role, bool) error) (*boxRoleReader, error) {
	if getenv("CARLOS_GROUP_ADMISSION") != "1" {
		return nil, nil
	}
	if !changeIndexArmed(getenv) || w == nil {
		return nil, errors.New("tenant admission is closed. CARLOS_CHANGE_INDEX=read and an armed change watch are required. set CARLOS_CHANGE_INDEX=read and fix the change watch, or remove CARLOS_GROUP_ADMISSION=1")
	}
	if !boxroles.ValidLabel(ref, 63) || !boxroles.ValidLabel(region, 32) || s == nil || apply == nil {
		return nil, errors.New("boxroles: invalid reader configuration")
	}
	return &boxRoleReader{store: s, watch: w, gate: release.NewReadGate(w, backstopEvery()), ref: ref, region: region, apply: apply, role: boxroles.Booting}, nil
}
func (r *boxRoleReader) pass(ctx context.Context, now time.Time) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Before(r.retryAt) {
		return
	}
	gen, due := r.gate.Due(boxroles.Scope, now)
	if !due && r.backoff == 0 {
		return
	}
	role, err := boxroles.Read(ctx, r.store, r.ref, r.region)
	if err == nil {
		err = r.apply(role, true)
	}
	if err != nil {
		// Keep the last restriction, while the separate known bit closes new starts.
		_ = r.apply(r.role, false)
		r.readErrs++
		if r.readErrs == 1 || r.readErrs%30 == 0 {
			log.Printf("could not read the desired role. keeping the last restriction and starting no new tenant work: %v", err)
		}
		r.retry(now)
		return
	}
	r.role = role
	r.readErrs = 0
	r.gate.Mark(boxroles.Scope, gen, now, true)
	if !r.watch.Usable() {
		r.retry(now)
		return
	}
	r.retryAt = time.Time{}
	r.backoff = 0
}

func (r *boxRoleReader) retry(now time.Time) {
	if r.backoff == 0 {
		r.backoff = 5 * time.Second
	}
	r.retryAt = now.Add(r.backoff)
	r.backoff = min(2*r.backoff, time.Minute)
}

// snapshotBoxRole freezes one source read for scheduling, the body and its ack.
func snapshotBoxRole(f edgesFile) edgesFile {
	if f.RoleSource == nil || f.Admitted != nil {
		return f
	}
	role, admitted, drained := f.RoleSource.EdgesRole()
	if !admitted || (role != boxroles.Serve && role != boxroles.Drain && role != boxroles.Platform) {
		role, admitted, drained = boxroles.Booting, false, false
	}
	f.BoxRole, f.Admitted, f.Drained = role, &admitted, &drained
	return f
}

// armBoxRoles is called by admission startup after armChangeIndex. A
// configuration refusal leaves no reader installed and makes no role GETs.
func armBoxRoles(ctx context.Context, getenv func(string) string, ref string, apply func(boxroles.Role, bool) error) error {
	if getenv("CARLOS_GROUP_ADMISSION") != "1" {
		return nil
	}
	w := armedChangeWatch.Load()
	if !changeIndexArmed(getenv) || w == nil {
		_, err := newBoxRoleReader(getenv, w, nil, ref, "", apply)
		return err
	}
	c, err := readRoleRegionConfig(roleRegionConfigPath, strings.TrimSpace(getenv("CARLOS_REGION")))
	if err != nil {
		return err
	}
	s, err := openDeployStore(ctx)
	if err != nil {
		return err
	}
	r, err := newBoxRoleReader(getenv, w, s, ref, c.RegionCode, apply)
	if err != nil {
		return err
	}
	armedBoxRoleReader.Store(r)
	r.pass(ctx, time.Now())
	return nil
}

// dueWithRole uses the existing publication schedule and its retry budget.
func (s *edgesLoopState) dueWithRole(now time.Time, key string, fpOK, assetsDue bool, ident edgesFile) bool {
	if ident.RoleSource != nil {
		ident = snapshotBoxRole(ident)
		key += fmt.Sprintf("|%s|%t|%t", ident.BoxRole, *ident.Admitted, *ident.Drained)
		assetsDue = assetsDue || ident.RolePublishRequired
	}
	return s.dueWith(now, key, fpOK, assetsDue)
}
