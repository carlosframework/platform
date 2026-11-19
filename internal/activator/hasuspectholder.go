package activator

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

const suspectHolderAfter = 10 * time.Minute
const suspectHolderFresh = 5 * time.Minute

type suspectHolder struct {
	expiresAt, last time.Time
	ownerIID        string
	generation      int64
	crossed         bool
}

type suspectHolderState struct {
	mu    sync.Mutex
	hosts map[string]suspectHolder
	paged map[string]time.Time
	now   func() time.Time
	// genPaged is when each host's refused generation take last paged
	// (pageGenerationRefusal): at most once an hour per host, its own
	// limit, apart from paged's per-instance one.
	genPaged map[string]time.Time
}

func (s *suspectHolderState) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *suspectHolderState) clear(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.hosts, host)
}

func (b *ExecBackend) observeHARefusal(ctx context.Context, rt registry.Route) func(hafresh.View, hafresh.Decision) {
	if _, finalizer := ctx.Value(adoptionCauseKey{}).(string); finalizer {
		return nil
	}
	return func(v hafresh.View, d hafresh.Decision) {
		owner, ok := hafresh.ParseOwner(v.Lock.Owner)
		if !ok || !owner.HA || owner.IID == "" || v.Absent || v.Lock.Release != nil {
			return
		}
		if d.Action == hafresh.ActHeld {
			b.suspectHolders.clear(rt.Host)
			return
		}
		if d.Action != hafresh.ActRefuse {
			return
		}
		sameBox := owner.IID == lease.CurrentSelf().IID
		reason := hafresh.ReasonOtherExpired
		if sameBox {
			reason = hafresh.ReasonSameBoxUnsure
		} else if b.OwnerTerminated == nil && b.TerminationProofs == nil {
			return
		}
		if d.Reason != reason && !strings.HasPrefix(d.Reason, reason+": ") {
			return
		}
		b.note(rt.Host, owner.IID, sameBox, v.Lock.ExpiresAt, v.Lock.Generation, b.suspectHolders.clock())
	}
}

func (b *ExecBackend) note(host, ownerIID string, sameBox bool, expiresAt time.Time, generation int64, now time.Time) {
	if ownerIID == "" {
		return
	}
	s := &b.suspectHolders
	s.mu.Lock()
	if s.hosts == nil {
		s.hosts = make(map[string]suspectHolder)
	}
	// Expire idle entries while using only observations already made by wakes.
	for h, entry := range s.hosts {
		if now.Sub(entry.last) >= 2*lease.LeaseTTL {
			delete(s.hosts, h)
		}
	}
	for iid, last := range s.paged {
		if now.Sub(last) >= time.Hour {
			delete(s.paged, iid)
		}
	}
	if expiresAt.IsZero() || !expiresAt.Before(now) {
		delete(s.hosts, host)
		s.mu.Unlock()
		return
	}
	entry, seen := s.hosts[host]
	if !seen || entry.ownerIID != ownerIID || entry.generation != generation || !entry.expiresAt.Equal(expiresAt) {
		entry = suspectHolder{expiresAt: expiresAt, ownerIID: ownerIID, generation: generation}
	}
	entry.last = now
	eligible := now.Sub(entry.expiresAt) >= suspectHolderAfter
	crossing := eligible && !entry.crossed
	entry.crossed = entry.crossed || crossing
	s.hosts[host] = entry
	var hosts []string
	if eligible && b.Page != nil {
		if _, already := s.paged[ownerIID]; !already {
			if s.paged == nil {
				s.paged = make(map[string]time.Time)
			}
			s.paged[ownerIID] = now
			for h, candidate := range s.hosts {
				if candidate.ownerIID == ownerIID && now.Sub(candidate.expiresAt) >= suspectHolderAfter && now.Sub(candidate.last) < suspectHolderFresh {
					hosts = append(hosts, h)
				}
			}
		}
	}
	s.mu.Unlock()

	if crossing {
		if sameBox {
			log.Printf(suspectHolderSameBoxLog, host)
		} else {
			log.Printf(suspectHolderLog, host, ownerIID)
		}
	}
	if len(hosts) == 0 {
		return
	}
	sort.Strings(hosts)
	listed := strings.Join(hosts[:min(10, len(hosts))], ", ")
	if len(hosts) > 10 {
		listed += fmt.Sprintf(" and %d more", len(hosts)-10)
	}
	subject, body := fmt.Sprintf(suspectHolderSubject, ownerIID), fmt.Sprintf(suspectHolderBody, ownerIID, listed)
	if sameBox {
		subject, body = fmt.Sprintf(suspectHolderSameBoxSubject, ownerIID), fmt.Sprintf(suspectHolderSameBoxBody, listed)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.Page(ctx, alerting.LevelWarning, subject, body); err != nil {
		log.Printf("ha_suspect_holder iid=%s page failed: %v", ownerIID, err)
	}
}

// SuspectHolderHosts counts sustained refusals observed in the last five minutes.
func (b *ExecBackend) SuspectHolderHosts(now time.Time) int {
	s := &b.suspectHolders
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, entry := range s.hosts {
		if now.Sub(entry.expiresAt) >= suspectHolderAfter && now.Sub(entry.last) < suspectHolderFresh {
			n++
		}
	}
	return n
}

const suspectHolderLog = "activator: ALERT %s: the host has been refused for over 10 minutes. Its lease belongs to instance %s, which is not confirmed terminated. (ha_suspect_holder)"
const suspectHolderSameBoxLog = "activator: ALERT %s: the host has been refused for over 10 minutes. This box could not prove its earlier processes for it have stopped. (ha_suspect_holder_same_box)"
const suspectHolderSubject = "Instance %s is holding hosts it does not serve."
const suspectHolderBody = "Instance %s has an expired lease. EC2 has not confirmed that this instance terminated. The leases for these hosts expired at least 10 minutes ago: %s. If the instance is in an Auto Scaling group, terminate it in that group. If it is a fixed box, check its access to S3 and its agent first. This page repeats every hour while takeover remains refused. (ha_suspect_holder)"
const suspectHolderSameBoxSubject = "Box %s cannot recover hosts after a restart."
const suspectHolderSameBoxBody = "This box could not prove that its earlier processes for these hosts have stopped: %s. Their leases expired at least 10 minutes ago. No other box may take them without proof. If this box is in an Auto Scaling group, terminate it in that group. If it is a fixed box, check the agent's startup sweep and cgroup delegation. This page repeats every hour while takeover remains refused. (ha_suspect_holder_same_box)"

// generationRefusalEvery is how often one host's refused generation take
// pages at most.
const generationRefusalEvery = time.Hour

// pageGenerationRefusal pages, at warning level through the suspect-holder
// pager's sink (Page), that host's wake was refused because its
// generation take could not be proved correct (reason: a
// lease.StartRefusal reason, or lock_not_generations): at most once an
// hour per host. Nil Page: nothing.
func (b *ExecBackend) pageGenerationRefusal(host, reason string) {
	if b.Page == nil {
		return
	}
	s := &b.suspectHolders
	now := s.clock()
	s.mu.Lock()
	for h, last := range s.genPaged {
		if now.Sub(last) >= generationRefusalEvery {
			delete(s.genPaged, h)
		}
	}
	if _, already := s.genPaged[host]; already {
		s.mu.Unlock()
		return
	}
	if s.genPaged == nil {
		s.genPaged = make(map[string]time.Time)
	}
	s.genPaged[host] = now
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.Page(ctx, alerting.LevelWarning, fmt.Sprintf(generationRefusedSubject, host), fmt.Sprintf(generationRefusedBody, host, reason)); err != nil {
		log.Printf("ha_generation_refused host=%s page failed: %v", host, err)
	}
}

const generationRefusedSubject = "Host %s cannot wake: its replica history was refused."
const generationRefusedBody = "Host %s was refused at wake because its replica could not be carried into a new storage generation (reason: %s). No box serves it until an operator restores it by hand. Nothing was copied and head.json is unchanged. This page repeats every hour while its wakes are refused. (ha_generation_refused reason=%[2]s)"
