package isolate

import (
	"context"
	"math"
	"runtime"
	"sync"
	"testing"
	"time"
)

func testPool(t *testing.T, start, end int) *BoxPool {
	t.Helper()
	p, err := NewBoxPool(start, end)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBoxPoolRange(t *testing.T) {
	for _, r := range []BoxRange{{-1, 0}, {2, 1}} {
		if _, err := NewBoxPool(r.Start, r.End); err == nil {
			t.Fatal(r)
		}
	}
	p := testPool(t, 42, math.MaxInt)
	if cap(p.free) != 0 {
		t.Fatal("preallocated IDs")
	}
	first, ok := p.TryAcquire()
	if !ok || first.ID() != 42 {
		t.Fatal(first)
	}
	first.Release()
	reused, _ := p.TryAcquire()
	if reused.ID() != 42 {
		t.Fatal("did not recycle ID")
	}
	reused.Release()
	p = testPool(t, math.MaxInt-1, math.MaxInt)
	a, _ := p.TryAcquire()
	b, _ := p.TryAcquire()
	if a.ID() != math.MaxInt-1 || b.ID() != math.MaxInt {
		t.Fatal("wrong endpoints")
	}
	if _, ok := p.TryAcquire(); ok {
		t.Fatal("allocated beyond end")
	}
	copied := *a
	a.Release()
	copied.Release()
	next, _ := p.TryAcquire()
	if next.ID() != a.ID() {
		t.Fatal("wrong ID")
	}
	if _, ok := p.TryAcquire(); ok {
		t.Fatal("duplicate release")
	}
}

func TestBoxRangeFromEnv(t *testing.T) {
	t.Setenv("GO_ISOLATE_BOX_ID_RANGE", "5-9")
	t.Setenv("GO_ISOLATE_RUN_BOX_ID_RANGE", "12-12")
	for name, want := range map[string]BoxRange{"": {5, 9}, "run": {12, 12}, "test_missing": {20, 21}} {
		got, err := BoxRangeFromEnv(name, BoxRange{20, 21})
		if err != nil || got != want {
			t.Fatal(name, got, err)
		}
	}
	for _, v := range []string{"", "foo", "-1-2", "3-2", "3-", "1-2-3"} {
		t.Setenv("GO_ISOLATE_BOX_ID_RANGE", v)
		if _, err := BoxRangeFromEnv("", BoxRange{}); err == nil {
			t.Fatalf("accepted %q", v)
		}
	}
}

func waitQueued(t *testing.T, p *BoxPool, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		p.mu.Lock()
		got := p.waiters.Len()
		p.mu.Unlock()
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("got %d waiters, want %d", got, n)
		}
		runtime.Gosched()
	}
}

func TestBoxPoolFIFO(t *testing.T) {
	p := testPool(t, 7, 7)
	lease, _ := p.TryAcquire()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type result struct {
		index int
		lease *BoxLease
		err   error
	}
	results := make(chan result, 3)
	var cancelMiddle context.CancelFunc
	for i := 0; i < 3; i++ {
		c := ctx
		if i == 1 {
			c, cancelMiddle = context.WithCancel(ctx)
		}
		go func(i int) { l, err := p.Acquire(c); results <- result{i, l, err} }(i)
		waitQueued(t, p, i+1)
	}
	cancelMiddle()
	if got := <-results; got.index != 1 || got.err != context.Canceled {
		t.Fatal(got)
	}
	for _, i := range []int{0, 2} {
		lease.Release()
		if _, ok := p.TryAcquire(); ok {
			t.Fatal("stole a pending handoff")
		}
		got := <-results
		if got.err != nil || got.index != i || got.lease.ID() != 7 {
			t.Fatal(got)
		}
		lease = got.lease
	}
	lease.Release()
	cancel()
	if _, err := p.Acquire(ctx); err != context.Canceled {
		t.Fatal(err)
	}
}

func TestBoxPoolCancelDuringRelease(t *testing.T) {
	p := testPool(t, 0, 0)
	for i := 0; i < 200; i++ {
		held, ok := p.TryAcquire()
		if !ok {
			t.Fatal("lost ID")
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			if l, err := p.Acquire(ctx); err == nil {
				l.Release()
			} else if err != context.Canceled {
				t.Error(err)
			}
		}()
		waitQueued(t, p, 1)
		go held.Release()
		cancel()
		<-done
		held.Release() // wait for the racing release to finish
		waitQueued(t, p, 0)
	}
}

func TestBoxPoolConcurrent(t *testing.T) {
	p := testPool(t, 10, 13)
	var active sync.Map
	var wg sync.WaitGroup
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				l, err := p.Acquire(ctx)
				if err != nil {
					t.Error(err)
					return
				}
				if _, dup := active.LoadOrStore(l.ID(), true); dup || l.ID() < 10 || l.ID() > 13 {
					t.Error("invalid lease", l.ID())
				}
				runtime.Gosched()
				active.Delete(l.ID())
				l.Release()
			}
		}()
	}
	wg.Wait()
}
