package service

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

const (
	LoginPriorityManual      = 0
	LoginPriorityAutoRelogin = 1
	LoginPriorityBatch       = 2
)

// LoginQueue coordinates all codex-auth-service calls with:
//   - dynamic global concurrency cap
//   - 3-tier priority scheduling (manual > auto relogin > batch)
//   - per-proxy anti-collision (at most 1 active login per resourceKey)
//   - global 429/503 Retry-After pacing gate
type LoginQueue struct {
	getMaxConcurrency func() int

	mu              sync.Mutex
	active          int
	activeResources map[string]bool
	waiters         []*loginWaiter
	seq             uint64
	pausedUntil     time.Time
	wakeTimer       *time.Timer
}

type loginWaiter struct {
	seq         uint64
	priority    int
	resourceKey string
	granted     chan *loginPermit
	removed     bool
}

type loginPermit struct {
	queue       *LoginQueue
	resourceKey string
	mu          sync.Mutex
	released    bool
}

func NewLoginQueue(getMaxConcurrency func() int) *LoginQueue {
	if getMaxConcurrency == nil {
		getMaxConcurrency = func() int { return 4 }
	}
	return &LoginQueue{
		getMaxConcurrency: getMaxConcurrency,
		activeResources:   map[string]bool{},
	}
}

func (q *LoginQueue) maxConcurrency() int {
	n := q.getMaxConcurrency()
	if n < 1 {
		return 4
	}
	if n > 512 {
		return 512
	}
	return n
}

func (q *LoginQueue) Acquire(ctx context.Context, priority int, resourceKey string) (*loginPermit, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	q.mu.Lock()
	q.seq++
	w := &loginWaiter{
		seq:         q.seq,
		priority:    priority,
		resourceKey: resourceKey,
		granted:     make(chan *loginPermit, 1),
	}
	q.waiters = append(q.waiters, w)
	sort.SliceStable(q.waiters, func(i, j int) bool {
		if q.waiters[i].priority != q.waiters[j].priority {
			return q.waiters[i].priority < q.waiters[j].priority
		}
		return q.waiters[i].seq < q.waiters[j].seq
	})
	q.pumpLocked()
	q.mu.Unlock()

	select {
	case permit := <-w.granted:
		if permit == nil {
			return nil, context.Canceled
		}
		return permit, nil
	case <-ctx.Done():
		q.mu.Lock()
		if !w.removed {
			q.removeWaiterLocked(w)
			q.mu.Unlock()
			return nil, ctx.Err()
		}
		q.mu.Unlock()
		// Permit was granted concurrently; release it cleanly.
		select {
		case permit := <-w.granted:
			if permit != nil {
				permit.Release()
			}
		default:
		}
		return nil, ctx.Err()
	}
}

func (q *LoginQueue) NoteBackoff(d time.Duration) {
	if d < time.Second {
		d = 15 * time.Second
	}
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	until := time.Now().Add(d)
	if until.After(q.pausedUntil) {
		q.pausedUntil = until
	}
	q.scheduleWakeLocked()
}

func (q *LoginQueue) scheduleWakeLocked() {
	if q.wakeTimer != nil {
		q.wakeTimer.Stop()
		q.wakeTimer = nil
	}
	if len(q.waiters) == 0 {
		return
	}
	wait := time.Until(q.pausedUntil)
	if wait <= 0 {
		return
	}
	q.wakeTimer = time.AfterFunc(wait, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.wakeTimer = nil
		q.pumpLocked()
	})
}

func (q *LoginQueue) removeWaiterLocked(target *loginWaiter) {
	for i, w := range q.waiters {
		if w == target {
			q.waiters = append(q.waiters[:i], q.waiters[i+1:]...)
			w.removed = true
			return
		}
	}
}

func (q *LoginQueue) pumpLocked() {
	if time.Now().Before(q.pausedUntil) {
		q.scheduleWakeLocked()
		return
	}
	limit := q.maxConcurrency()
	for q.active < limit && len(q.waiters) > 0 {
		idx := -1
		for i, w := range q.waiters {
			if w.resourceKey == "" || !q.activeResources[w.resourceKey] {
				idx = i
				break
			}
		}
		if idx < 0 {
			break
		}
		w := q.waiters[idx]
		q.waiters = append(q.waiters[:idx], q.waiters[idx+1:]...)
		w.removed = true
		q.active++
		if w.resourceKey != "" {
			q.activeResources[w.resourceKey] = true
		}
		w.granted <- &loginPermit{queue: q, resourceKey: w.resourceKey}
	}
}

func (p *loginPermit) Release() {
	p.mu.Lock()
	if p.released {
		p.mu.Unlock()
		return
	}
	p.released = true
	resKey := p.resourceKey
	p.mu.Unlock()

	p.queue.mu.Lock()
	if p.queue.active > 0 {
		p.queue.active--
	}
	if resKey != "" {
		delete(p.queue.activeResources, resKey)
	}
	p.queue.pumpLocked()
	p.queue.mu.Unlock()
}

// RunWithBackoff executes fn under a concurrency + proxy permit, retrying bounded times on 429 capacity_exceeded.
func (q *LoginQueue) RunWithBackoff(ctx context.Context, priority int, resourceKey string, maxAttempts int, fn func() error) error {
	if maxAttempts < 1 {
		maxAttempts = 3
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		permit, err := q.Acquire(ctx, priority, resourceKey)
		if err != nil {
			return &AuthServiceError{Code: "canceled"}
		}
		err = fn()
		permit.Release()
		if err == nil {
			return nil
		}
		lastErr = err
		var ae *AuthServiceError
		if errors.As(err, &ae) && (ae.Code == "capacity_exceeded" || ae.StatusCode == 429) {
			backoff := ae.RetryAfter
			if backoff <= 0 {
				backoff = 15 * time.Second
			}
			q.NoteBackoff(backoff)
			continue
		}
		return err
	}
	return lastErr
}
