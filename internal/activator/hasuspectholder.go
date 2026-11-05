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
	"github.com/carlosframework/platform/internal/lease"
)

const suspectHolderAfter = 10 * time.Minute
const suspectHolderFresh = 5 * time.Minute

type suspectHolder struct {
	first, last time.Time
	ownerIID    string
	crossed     bool
}

type suspectHolderState struct {
	mu    sync.Mutex
	hosts map[string]suspectHolder
	paged map[string]time.Time
	now   func() time.Time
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

func (b *ExecBackend) note(host, ownerIID string, sameBox bool, now time.Time) {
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
	entry, seen := s.hosts[host]
	if !seen || entry.ownerIID != ownerIID {
		entry = suspectHolder{first: now, ownerIID: ownerIID}
	}
	entry.last = now
	eligible := now.Sub(entry.first) >= suspectHolderAfter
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
				if candidate.ownerIID == ownerIID && now.Sub(candidate.first) >= suspectHolderAfter && now.Sub(candidate.last) < suspectHolderFresh {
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
		if now.Sub(entry.first) >= suspectHolderAfter && now.Sub(entry.last) < suspectHolderFresh {
			n++
		}
	}
	return n
}

const suspectHolderLog = "activator: ALERT %s: the host has been refused for over 10 minutes. Its lease belongs to instance %s, which is not confirmed terminated. (ha_suspect_holder)"
const suspectHolderSameBoxLog = "activator: ALERT %s: the host has been refused for over 10 minutes. This box could not prove its earlier processes for it have stopped. (ha_suspect_holder_same_box)"
const suspectHolderSubject = "Instance %s is holding hosts it does not serve."
const suspectHolderBody = "Instance %s let its leases expire and is not confirmed terminated. These hosts have been down for over 10 minutes: %s. If the instance is in an Auto Scaling group, terminate it in its group. The hosts then move to a surviving box. If it is a fixed box, check its storage access and its agent first. This page repeats every hour while the hosts stay down. (ha_suspect_holder)"
const suspectHolderSameBoxSubject = "Box %s cannot recover hosts after a restart."
const suspectHolderSameBoxBody = "This box could not prove that its earlier processes for these hosts have stopped: %s. No other box may take them, so they have been down for over 10 minutes. If the box is in an Auto Scaling group, terminate it in its group. If it is a fixed box, check the agent's startup sweep and cgroup delegation. This page repeats every hour while the hosts stay down. (ha_suspect_holder_same_box)"
