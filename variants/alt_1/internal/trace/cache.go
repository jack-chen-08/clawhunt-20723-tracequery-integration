package trace

import (
	"sync"
	"time"
)

// alt_1：缓存内部改用指针表 + 惰性清扫，对外接口与过期语义不变。
type cacheEntry struct {
	body    []byte
	expires time.Time
}

type queryCache struct {
	mu      sync.Mutex
	entries map[string]*cacheEntry
	ttl     time.Duration
	hits    int
	miss    int
}

func newQueryCache(ttl time.Duration) *queryCache {
	return &queryCache{entries: make(map[string]*cacheEntry, 16), ttl: ttl}
}

// sweepLocked 顺手清掉过期的键，避免长期运行时表只增不减。
func (c *queryCache) sweepLocked(now time.Time) {
	for k, e := range c.entries {
		if !now.Before(e.expires) {
			delete(c.entries, k)
		}
	}
}

func (c *queryCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	e, ok := c.entries[key]
	if !ok {
		c.miss++
		return nil, false
	}
	if !now.Before(e.expires) {
		delete(c.entries, key)
		c.miss++
		return nil, false
	}
	c.hits++
	out := make([]byte, len(e.body))
	copy(out, e.body)
	return out, true
}

func (c *queryCache) put(key string, body []byte, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ttl <= 0 {
		ttl = c.ttl
	}
	if ttl <= 0 {
		return
	}
	now := time.Now()
	if len(c.entries) > 128 {
		c.sweepLocked(now)
	}
	buf := append([]byte(nil), body...)
	c.entries[key] = &cacheEntry{body: buf, expires: now.Add(ttl)}
}
