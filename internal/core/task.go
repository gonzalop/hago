package core

import (
	"context"
	"sync"
)

// Future is a one-shot completion signal, like an asyncio.Future[None]
// whose result is set once.
type Future struct {
	mu     sync.Mutex
	done   bool
	ch     chan struct{}
	seq    int
	wakers map[int]func()
}

// NewFuture returns a pending future.
func NewFuture() *Future { return &Future{ch: make(chan struct{})} }

// Set completes the future (_set_result_unless_done). It reports whether
// this call completed it.
func (f *Future) Set() bool {
	f.mu.Lock()
	if f.done {
		f.mu.Unlock()
		return false
	}
	f.done = true
	close(f.ch)
	wakers, n := f.wakers, f.seq
	f.wakers = nil
	f.mu.Unlock()
	for i := range n + 1 {
		if w, ok := wakers[i]; ok {
			w()
		}
	}
	return true
}

// Done reports whether the future is complete.
func (f *Future) Done() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.done
}

// C is closed when the future completes.
func (f *Future) C() <-chan struct{} { return f.ch }

// onDone runs w when the future completes (now, if it is done). remove
// drops w if it has not run.
func (f *Future) onDone(w func()) (remove func()) {
	f.mu.Lock()
	if f.done {
		f.mu.Unlock()
		w()
		return func() {}
	}
	if f.wakers == nil {
		f.wakers = map[int]func(){}
	}
	f.seq++
	id := f.seq
	f.wakers[id] = w
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		delete(f.wakers, id)
		f.mu.Unlock()
	}
}

// tasks counts the tracked goroutines that are not parked in Wait, for
// BlockTillDone (async_block_till_done).
type tasks struct {
	mu   sync.Mutex
	cond *sync.Cond
	busy int
}

func (t *tasks) init() {
	t.mu.Lock()
	if t.cond == nil {
		t.cond = sync.NewCond(&t.mu)
	}
	t.mu.Unlock()
}

func (t *tasks) add(n int) {
	t.mu.Lock()
	t.busy += n
	if t.busy == 0 && t.cond != nil {
		t.cond.Broadcast()
	}
	t.mu.Unlock()
}

// group is a set of tracked goroutines started by GoEager, nested in
// the group of the goroutine that started it (nil: none).
type group struct {
	parent *group
	tasks
}

// rootGroup marks goroutines started by Go outside any group.
var rootGroup = &group{}

type taskKey struct{}

// groupOf is the group of ctx's goroutine; nil when it is not tracked.
func groupOf(ctx context.Context) *group {
	g, _ := ctx.Value(taskKey{}).(*group)
	return g
}

// addBusy adds n busy goroutines to the instance and to g and its parents.
func (h *Hass) addBusy(g *group, n int) {
	h.tasks.add(n)
	for ; g != nil && g != rootGroup; g = g.parent {
		g.add(n)
	}
}

// Go runs fn on a tracked goroutine (hass.async_create_task): BlockTillDone
// waits for it to finish or park in Wait. fn's ctx marks the goroutine as
// tracked; pass it (or contexts derived from it) to Wait.
func (h *Hass) Go(ctx context.Context, fn func(ctx context.Context)) {
	g := groupOf(ctx)
	if g == nil {
		g = rootGroup
	}
	h.start(ctx, g, fn)
}

// GoEager is Go with eager_start: it returns once fn, and the goroutines
// it started, have finished or are parked in Wait.
func (h *Hass) GoEager(ctx context.Context, fn func(ctx context.Context)) {
	g := &group{parent: groupOf(ctx)}
	g.init()
	h.start(ctx, g, fn)
	g.mu.Lock()
	for g.busy > 0 {
		g.cond.Wait()
	}
	g.mu.Unlock()
}

func (h *Hass) start(ctx context.Context, g *group, fn func(ctx context.Context)) {
	h.addBusy(g, 1)
	ctx = context.WithValue(ctx, taskKey{}, g)
	go func() {
		defer h.addBusy(g, -1)
		fn(ctx)
	}()
}

// Wait blocks until one of fs completes (asyncio.wait with
// FIRST_COMPLETED) and returns its index. On a tracked goroutine the wait
// does not count as work for BlockTillDone; whoever completes the future
// hands the work back before Set returns, so no gap is observable.
func (h *Hass) Wait(ctx context.Context, fs ...*Future) int {
	for i, f := range fs {
		if f.Done() {
			return i
		}
	}
	g := groupOf(ctx)
	ch := make(chan int, 1)
	var once sync.Once
	removes := make([]func(), 0, len(fs))
	for i, f := range fs {
		removes = append(removes, f.onDone(func() {
			once.Do(func() {
				if g != nil {
					h.addBusy(g, 1)
				}
				ch <- i
			})
		}))
	}
	if g != nil {
		h.addBusy(g, -1)
	}
	i := <-ch
	for _, r := range removes {
		r()
	}
	return i
}

// BlockTillDone waits until every tracked goroutine has finished or is
// parked in Wait (hass.async_block_till_done).
func (h *Hass) BlockTillDone() {
	h.tasks.init()
	h.tasks.mu.Lock()
	for h.tasks.busy > 0 {
		h.tasks.cond.Wait()
	}
	h.tasks.mu.Unlock()
}
