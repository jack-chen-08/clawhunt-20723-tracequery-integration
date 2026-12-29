package trace

import (
	"sync"
	"time"
)

type cacheEntry struct {
	body    []byte
	expires time.Time
}

// queryCache 只缓存单查的成功响应；键由调用方按「id|detail|lang」拼出，
// 参数一变键就变，避免 summary 与 full 相互串账。
type queryCache struct {
	mu   sync.Mutex
	m    map[string]cacheEntry
	ttl  time.Duration
	hits int
	miss int
}

func newQueryCache(ttl time.Duration) *queryCache {
	return &queryCache{m: map[string]cacheEntry{}, ttl: ttl}
}

func (c *queryCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if e, ok := c.m[key]; ok {
		if now.Before(e.expires) {
			c.hits++
			return e.body, true
		}
		delete(c.m, key)
	}
	c.miss++
	return nil, false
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
	cp := make([]byte, len(body))
	copy(cp, body)
	c.m[key] = cacheEntry{body: cp, expires: time.Now().Add(ttl)}
}
