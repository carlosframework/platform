package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

func newCoordinatorClient(store release.Store, consoleURL, fleet, box, token string) *activator.CoordinationClient {
	boot := readBootID(bootIDPath)
	if fleet != "" {
		api := &replicaCoordinatorAPI{base: strings.TrimRight(consoleURL, "/"), fleet: fleet, box: box, token: token, client: &http.Client{Timeout: 30 * time.Second}}
		return activator.NewCoordinatorClient(box, boot, api.coordinator, api.releaseState)
	}
	adapter := &replicaCoordinatorStore{store: store}
	return activator.NewCoordinatorClient(box, boot, adapter.coordinator, adapter.releaseState)
}

type replicaCoordinatorStore struct{ store release.Store }

func (s *replicaCoordinatorStore) coordinator(ctx context.Context, id replicas.Identity, change replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
	rec, err := provision.SetRecordCoordinator(ctx, s.store, id, change, time.Now())
	if err != nil {
		return replicas.CoordinatorReply{}, err
	}
	if change.Op != "renew" {
		if err := release.BumpSerial(ctx, s.store, time.Now()); err != nil {
			return replicas.CoordinatorReply{}, err
		}
	}
	return replicas.CoordinatorReply{Lease: *rec.Coordinator, RemainingMS: max(0, time.Until(rec.Coordinator.ExpiresAt).Milliseconds())}, nil
}
func (s *replicaCoordinatorStore) releaseState(ctx context.Context, id replicas.Identity, change replicas.ReleaseChange) (replicas.Deploy, error) {
	var result replicas.Deploy
	var read *replicas.Deploy
	readOK := false
	err := release.WithAppMutation(ctx, s.store, id.Account, id.App, "host.replicaRelease", func(ctx context.Context) error {
		current, _, err := provision.ReadRecordJudged(ctx, s.store, provision.JudgeFrom(ctx), id.Account, id.App, id.Host)
		if err != nil {
			return err
		}
		read, readOK = nil, true
		if current.ReplicaDeploy != nil {
			d := current.ReplicaDeploy.Clone()
			read = &d
		}
		next := replicas.Deploy{ID: change.ID, Incarnation: id.Incarnation, Term: change.Term, Target: change.Target, Phase: change.Op, RetryOf: change.RetryOf}
		if next.Phase == "begin" {
			next.Phase = "pending"
		}
		if current.ReplicaDeploy != nil && current.ReplicaDeploy.ID == next.ID {
			next.Previous = current.ReplicaDeploy.Previous
		}
		rec, err := provision.SetRecordReplicaRelease(ctx, s.store, id, change.Revision, next)
		if err != nil {
			return err
		}
		result = *rec.ReplicaDeploy
		if rec.RecordSeq != current.RecordSeq {
			return release.BumpSerial(ctx, s.store, time.Now())
		}
		return nil
	})
	return result, releaseRefusal(err, read, readOK)
}

// releaseRefusal is err, carrying the record's attempt as this call read it
// when the writer refused the transition (#511 F11): the box adopts from it
// with no read of its own. Any other error is returned as it is.
func releaseRefusal(err error, current *replicas.Deploy, read bool) error {
	if err == nil || !read || !(errors.Is(err, replicas.ErrFenced) || errors.Is(err, replicas.ErrInvalid)) {
		return err
	}
	return &replicas.ReleaseRefused{Err: err, Current: current}
}

type replicaCoordinatorAPI struct {
	base, fleet, box, token string
	client                  *http.Client
	mu                      sync.Mutex
	unreachable             map[replicas.Identity]bool
}

func (a *replicaCoordinatorAPI) post(ctx context.Context, id replicas.Identity, op string, body, out any) (result error) {
	defer func() { a.observe(id, result) }()
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	endpoint := a.base + "/api/fleet/replicas/" + url.PathEscape(id.Account) + "/" + url.PathEscape(id.App) + "/" + url.PathEscape(id.Host) + "/" + op
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Carlos-Tunnel-Name", a.fleet+"/"+a.box)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return replicas.ErrConsoleUnreachable
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 || resp.Header.Get("X-Carlos-Version") == "" {
		return replicas.ErrConsoleUnreachable
	}
	d := json.NewDecoder(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout {
			return fmt.Errorf("replica coordinator HTTP %d", resp.StatusCode)
		}
		if resp.StatusCode == http.StatusConflict && op == "coordinator" {
			var held struct {
				RetryAt time.Time `json:"retry_at"`
			}
			if d.Decode(&held) == nil && !held.RetryAt.IsZero() {
				return &replicas.CoordinatorHeldError{RetryAt: held.RetryAt}
			}
		}
		if resp.StatusCode == http.StatusConflict && op == "release" {
			// A console that read the record names its attempt with the
			// refusal (#511 F11); an older console sends none.
			var refused struct {
				Refused bool             `json:"refused"`
				Current *replicas.Deploy `json:"replica_deploy"`
			}
			if d.Decode(&refused) == nil && refused.Refused {
				return &replicas.ReleaseRefused{Err: replicas.ErrFenced, Current: refused.Current}
			}
		}
		return replicas.ErrFenced
	}
	if err := d.Decode(out); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return replicas.ErrInvalid
	}
	return nil
}
func (a *replicaCoordinatorAPI) coordinator(ctx context.Context, id replicas.Identity, change replicas.CoordinatorChange) (replicas.CoordinatorReply, error) {
	var reply replicas.CoordinatorReply
	err := a.post(ctx, id, "coordinator", struct {
		Incarnation string `json:"incarnation"`
		replicas.CoordinatorChange
	}{id.Incarnation, change}, &reply)
	return reply, err
}
func (a *replicaCoordinatorAPI) releaseState(ctx context.Context, id replicas.Identity, change replicas.ReleaseChange) (replicas.Deploy, error) {
	var reply replicas.Deploy
	err := a.post(ctx, id, "release", struct {
		Incarnation string `json:"incarnation"`
		replicas.ReleaseChange
	}{id.Incarnation, change}, &reply)
	return reply, err
}

func closeReplicaCoordinator(client *activator.CoordinationClient) {
	if client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client.Close(ctx)
}

func (a *replicaCoordinatorAPI) observe(id replicas.Identity, err error) {
	unreachable := errors.Is(err, replicas.ErrConsoleUnreachable)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.unreachable[id] == unreachable {
		return
	}
	if unreachable {
		if a.unreachable == nil {
			a.unreachable = make(map[replicas.Identity]bool)
		}
		a.unreachable[id] = true
	} else {
		delete(a.unreachable, id)
	}
	log.Printf("replica coordinator: %s: console unreachable=%t", id.Host, unreachable)
}
