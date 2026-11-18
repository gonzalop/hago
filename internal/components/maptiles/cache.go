package maptiles

import (
	"container/list"
	"sync"
	"time"
)

// entryOverhead is _ENTRY_OVERHEAD: the bookkeeping charged per entry.
const entryOverhead = 300

// asset is an upstream body in the encoding it came in.
type asset struct {
	body     []byte
	encoding string
	ttl      time.Duration // upstream max-age; 0 with hasTTL false when none
	hasTTL   bool
}

type entry struct {
	key      string
	asset    *asset
	storedAt time.Time
}

func (e *entry) size() int { return len(e.asset.body) + len(e.key) + entryOverhead }

type call struct {
	done  chan struct{}
	asset *asset
}

// cache is MapTilesCache: a byte-bounded LRU of upstream responses that
// serves stale entries while it refreshes them, with one fetch per key in
// flight and at most maxFetches fetches at a time.
type cache struct {
	mu       sync.Mutex
	maxBytes int
	size     int
	lru      *list.List // of *entry, least recently used first
	entries  map[string]*list.Element
	fetches  map[string]*call
	sem      chan struct{}
	now      func() time.Time
}

func newCache(maxBytes, maxFetches int) *cache {
	return &cache{maxBytes: maxBytes, lru: list.New(), entries: map[string]*list.Element{},
		fetches: map[string]*call{}, sem: make(chan struct{}, maxFetches), now: time.Now}
}

// get is async_get: ttl is the refresh interval for assets without an
// upstream max-age.
func (c *cache) get(key string, ttl time.Duration, fetch func() *asset) *asset {
	c.mu.Lock()
	el, ok := c.entries[key]
	if !ok {
		c.mu.Unlock()
		return c.fetch(key, fetch)
	}
	c.lru.MoveToBack(el)
	e := el.Value.(*entry)
	if e.asset.hasTTL {
		ttl = e.asset.ttl
	}
	stale := c.now().Sub(e.storedAt) > ttl
	c.mu.Unlock()
	if stale {
		go c.fetch(key, fetch)
	}
	return e.asset
}

// fetch joins the fetch in flight for key or starts one. The fetch runs
// on its own, so a client going away does not cancel it for the others.
func (c *cache) fetch(key string, fetch func() *asset) *asset {
	c.mu.Lock()
	cl, ok := c.fetches[key]
	if !ok {
		cl = &call{done: make(chan struct{})}
		c.fetches[key] = cl
		go func() {
			c.sem <- struct{}{}
			a := fetch()
			<-c.sem
			c.mu.Lock()
			if a != nil {
				c.store(key, a)
			}
			delete(c.fetches, key)
			cl.asset = a
			c.mu.Unlock()
			close(cl.done)
		}()
	}
	c.mu.Unlock()
	<-cl.done
	return cl.asset
}

// store adds an entry and evicts the least recently used ones until the
// cache is back under its ceiling; c.mu is held.
func (c *cache) store(key string, a *asset) {
	if el, ok := c.entries[key]; ok {
		c.size -= el.Value.(*entry).size()
		c.lru.Remove(el)
	}
	e := &entry{key: key, asset: a, storedAt: c.now()}
	c.entries[key] = c.lru.PushBack(e)
	c.size += e.size()
	for c.size > c.maxBytes && c.lru.Len() > 1 {
		old := c.lru.Remove(c.lru.Front()).(*entry)
		delete(c.entries, old.key)
		c.size -= old.size()
	}
}
