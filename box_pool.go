package isolate

import (
	"container/list"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
)

// BoxRange is an inclusive range of non-negative sandbox IDs.
type BoxRange struct{ Start, End int }

func (r BoxRange) validate() error {
	if r.Start < 0 || r.End < r.Start {
		return fmt.Errorf("invalid box ID range %d-%d", r.Start, r.End)
	}
	return nil
}

// BoxRangeFromEnv reads GO_ISOLATE_BOX_ID_RANGE (e.g. "100-199") or,
// with name "run", GO_ISOLATE_RUN_BOX_ID_RANGE. An unset variable uses
// fallback. An explicitly empty or invalid value is a configuration error.
func BoxRangeFromEnv(name string, fallback BoxRange) (BoxRange, error) {
	key := "GO_ISOLATE_"
	if name != "" {
		key += strings.ToUpper(name) + "_"
	}
	key += "BOX_ID_RANGE"
	r := fallback
	if raw, ok := os.LookupEnv(key); ok {
		first, last, found := strings.Cut(raw, "-")
		start, e1 := strconv.Atoi(first)
		end, e2 := strconv.Atoi(last)
		if !found || e1 != nil || e2 != nil {
			return BoxRange{}, fmt.Errorf("%s: expected start-end, got %q", key, raw)
		}
		r = BoxRange{start, end}
	}
	if err := r.validate(); err != nil {
		return BoxRange{}, fmt.Errorf("%s: %w", key, err)
	}
	return r, nil
}

// BoxPool leases IDs within one process. Share one pool between goroutines.
// Processes sharing an isolate installation must use disjoint ranges.
// A pool must be constructed with NewBoxPool and must not be copied.
type BoxPool struct {
	mu         sync.Mutex
	next, last uint
	free       []int
	waiters    list.List // FIFO of buffered chan int, one per blocked caller
}

// NewBoxPool allocates IDs lazily from start through end, inclusive.
// The caller must choose a range supported by the host's isolate configuration.
func NewBoxPool(start, end int) (*BoxPool, error) {
	if err := (BoxRange{start, end}).validate(); err != nil {
		return nil, err
	}
	return &BoxPool{next: uint(start), last: uint(end)}, nil
}

// BoxLease reserves one sandbox ID. Release it only after sandbox cleanup.
// Copies share the same release guard.
type BoxLease struct {
	id   int
	pool *BoxPool
	once *sync.Once
}

// ID returns the reserved sandbox ID.
func (l *BoxLease) ID() int { return l.id }

// Release returns the ID at most once. It does not perform sandbox cleanup.
func (l *BoxLease) Release() { l.once.Do(func() { l.pool.release(l.id) }) }

func (p *BoxPool) lease(id int) *BoxLease {
	return &BoxLease{id: id, pool: p, once: new(sync.Once)}
}

// takeLocked reuses returned IDs before extending the high-water mark.
func (p *BoxPool) takeLocked() (int, bool) {
	if n := len(p.free); n > 0 {
		id := p.free[n-1]
		p.free = p.free[:n-1]
		return id, true
	}
	if p.next > p.last {
		return 0, false
	}
	id := int(p.next)
	p.next++
	return id, true
}

// TryAcquire returns immediately if no box is available, without queueing.
func (p *BoxPool) TryAcquire() (*BoxLease, bool) {
	p.mu.Lock()
	id, ok := p.takeLocked()
	p.mu.Unlock()
	if !ok {
		return nil, false
	}
	return p.lease(id), true
}

// Acquire waits in FIFO order for an ID or context cancellation.
func (p *BoxPool) Acquire(ctx context.Context) (*BoxLease, error) {
	p.mu.Lock()
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return nil, err
	}
	if id, ok := p.takeLocked(); ok {
		p.mu.Unlock()
		return p.lease(id), nil
	}
	ready := make(chan int, 1)
	elem := p.waiters.PushBack(ready)
	p.mu.Unlock()

	select {
	case id := <-ready:
		if err := ctx.Err(); err != nil {
			p.release(id)
			return nil, err
		}
		return p.lease(id), nil
	case <-ctx.Done():
		p.mu.Lock()
		// A release may have already removed this waiter and handed it an ID.
		select {
		case id := <-ready:
			p.releaseLocked(id)
		default:
			p.waiters.Remove(elem)
		}
		p.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (p *BoxPool) release(id int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.releaseLocked(id)
}

func (p *BoxPool) releaseLocked(id int) {
	if front := p.waiters.Front(); front != nil {
		// Reserve the ID for the oldest waiter before unlocking. No broadcast.
		p.waiters.Remove(front).(chan int) <- id
		return
	}
	p.free = append(p.free, id)
}
