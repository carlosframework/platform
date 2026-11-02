package console

import (
	"sync"
	"time"
)

const (
	domainCheckAccountBudget    = 20
	domainCheckDeploymentBudget = 120
)

type domainCheckBucket struct {
	credit time.Duration
	at     time.Time
}

func (b *domainCheckBucket) refill(now time.Time) {
	if b.at.IsZero() {
		b.credit, b.at = time.Minute, now
	} else if now.After(b.at) {
		b.credit = min(time.Minute, b.credit+now.Sub(b.at))
		b.at = now
	}
}

type domainCheckLimiter struct {
	mu         sync.Mutex
	accounts   map[int64]*domainCheckBucket
	deployment domainCheckBucket
	swept      time.Time
	now        func() time.Time
}

func (l *domainCheckLimiter) allow(account int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	if l.accounts == nil {
		l.accounts = make(map[int64]*domainCheckBucket)
	}
	if now.Sub(l.swept) >= time.Minute {
		for id, b := range l.accounts {
			if now.Sub(b.at) >= time.Minute {
				delete(l.accounts, id)
			}
		}
		l.swept = now
	}
	l.deployment.refill(now)
	b := l.accounts[account]
	if b == nil {
		if len(l.accounts) >= maxRateKeys {
			return false
		}
		b = &domainCheckBucket{}
		l.accounts[account] = b
	}
	b.refill(now)
	const accountCost = time.Minute / domainCheckAccountBudget
	const deploymentCost = time.Minute / domainCheckDeploymentBudget
	if b.credit < accountCost || l.deployment.credit < deploymentCost {
		return false
	}
	b.credit -= accountCost
	l.deployment.credit -= deploymentCost
	return true
}

// Admission alerts share a deployment-wide hourly budget per cause (and cost TLD).
type purchaseAlertLimiter struct {
	mu   sync.Mutex
	last map[string]time.Time
	now  func() time.Time
}

func (l *purchaseAlertLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	if l.last == nil {
		l.last = make(map[string]time.Time)
	}
	if at, ok := l.last[key]; ok && now.Before(at.Add(time.Hour)) {
		return false
	}
	for k, at := range l.last {
		if !now.Before(at.Add(time.Hour)) {
			delete(l.last, k)
		}
	}
	l.last[key] = now
	return true
}
