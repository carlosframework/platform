package hadeparture

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"
)

var ErrStarted = errors.New("ha_consumer_already_started")

type InitError struct {
	Stage string
	Err   error
}

func (e *InitError) Error() string { return "ha_consumer_init_" + e.Stage }
func (e *InitError) Unwrap() error { return e.Err }

type Consumer struct {
	OnRetry       func()
	OnInitRetry   func(string)
	OnRecordRetry func()
	OnStopped     func()
	initialize    func(context.Context) error
	record        func(context.Context, Message) error
	work          func(context.Context) error
	wait          func(context.Context, time.Duration) error
	mu            sync.Mutex
	invoked       bool
	queue         Queue
	ctx           context.Context
	cancel        context.CancelFunc
	started, done chan struct{}
	running       atomic.Bool
}

// NewConsumer's record callback must durably save or definitively reject the
// message. It does not confirm, import or acknowledge it. Work is the optional
// bounded replay worker; it must join its children before returning.
func NewConsumer(initialize func(context.Context) error, record func(context.Context, Message) error, work func(context.Context) error) *Consumer {
	return &Consumer{initialize: initialize, record: record, work: work, wait: waitContext, started: make(chan struct{}), done: make(chan struct{})}
}
func (c *Consumer) Started() <-chan struct{} { return c.started }
func (c *Consumer) Done() <-chan struct{}    { return c.done }
func (c *Consumer) Running() bool {
	c.mu.Lock()
	ctx := c.ctx
	c.mu.Unlock()
	return c.running.Load() && ctx != nil && ctx.Err() == nil
}
func (c *Consumer) Stop(ctx context.Context) error {
	c.mu.Lock()
	cancel := c.cancel
	invoked := c.invoked
	c.mu.Unlock()
	c.running.Store(false)
	if cancel != nil {
		cancel()
	}
	if !invoked {
		return nil
	}
	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (c *Consumer) Start(parent context.Context, makeQueue func(context.Context) (Queue, error)) (Lifecycle, error) {
	c.mu.Lock()
	if c.invoked {
		c.mu.Unlock()
		return c, ErrStarted
	}
	c.invoked = true
	c.ctx, c.cancel = context.WithCancel(parent)
	ctx := c.ctx
	c.mu.Unlock()
	if c.initialize == nil || c.record == nil || makeQueue == nil {
		c.cancel()
		close(c.done)
		return c, &InitError{"dependencies", errors.New("ha_consumer_dependency_missing")}
	}
	c.running.Store(true)
	go func() {
		defer close(c.done)
		defer c.running.Store(false)
		defer c.cancel()
		var workers sync.WaitGroup
		journalReady := false
		failures := 0
		var q Queue
		for ctx.Err() == nil {
			initCtx, cancel := context.WithTimeout(ctx, InitializeTimeout)
			stage := "journal"
			var err error
			if !journalReady {
				err = c.initialize(initCtx)
				if err == nil {
					err = initCtx.Err()
				}
				if err == nil {
					journalReady = true
					if c.work != nil {
						workers.Go(func() { defer c.cancel(); _ = c.work(ctx) })
					}
				}
			}
			if err == nil {
				stage = "queue"
				q, err = makeQueue(initCtx)
				if err == nil {
					err = initCtx.Err()
				}
				if err == nil && q == nil {
					err = errors.New("ha_consumer_queue_missing")
				}
			}
			cancel()
			if err == nil {
				break
			}
			q = nil
			if ctx.Err() != nil {
				break
			}
			if c.OnInitRetry != nil {
				c.OnInitRetry(stage)
			}
			if c.wait(ctx, retryDelay(failures)) != nil {
				break
			}
			failures++
		}
		if q != nil && ctx.Err() == nil {
			c.mu.Lock()
			c.queue = q
			c.mu.Unlock()
			c.receive(ctx, q)
		}
		c.cancel()
		workers.Wait()
		select {
		case <-c.started:
			if c.OnStopped != nil {
				c.OnStopped()
			}
		default:
		}
	}()
	return c, nil
}
func (c *Consumer) receive(ctx context.Context, q Queue) {
	started := false
	failures := 0
	for ctx.Err() == nil {
		began := time.Now()
		request, cancel := context.WithTimeout(ctx, ReceiveTimeout)
		messages, err := q.Receive(request, LongPoll)
		if err == nil {
			err = request.Err()
		}
		receiveFailed := err != nil
		if err == nil {
			for _, m := range messages {
				// The controller retains this handle only in process memory.
				if err = c.record(request, m); err != nil {
					break
				}
				if err = request.Err(); err != nil {
					break
				}
			}
		}
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if receiveFailed {
				if c.OnRetry != nil {
					c.OnRetry()
				}
			} else if c.OnRecordRetry != nil {
				c.OnRecordRetry()
			}
			if c.wait(ctx, retryDelay(failures)) != nil {
				return
			}
			failures++
			continue
		}
		failures = 0
		if !started {
			close(c.started)
			started = true
		}
		if len(messages) == 0 {
			if remaining := LongPoll - time.Since(began); remaining > 0 {
				if c.wait(ctx, remaining) != nil {
					return
				}
			}
		}
	}
}
func retryDelay(failures int) time.Duration {
	seconds := 30
	if failures < 5 {
		seconds = 1 << max(0, failures)
	}
	d := time.Duration(seconds) * time.Second
	return d*8/10 + time.Duration(rand.Int64N(int64(d/5)+1))
}
func waitContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Consumer) DeleteReceipt(ctx context.Context, receipt string) error {
	c.mu.Lock()
	q := c.queue
	c.mu.Unlock()
	if q == nil || receipt == "" {
		return errors.New("ha_receipt_unavailable")
	}
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return q.Delete(call, receipt)
}
