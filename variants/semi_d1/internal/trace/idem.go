package trace

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

// flightGroup 合并同一 key 的在途查询：N 个并发相同请求只打一次上游。
type flightGroup struct {
	mu sync.Mutex
	m  map[string]*flightCall
}

type flightCall struct {
	wg   sync.WaitGroup
	body []byte
	err  *apiError
}

func newFlightGroup() *flightGroup {
	return &flightGroup{m: map[string]*flightCall{}}
}

func (g *flightGroup) Do(key string, fn func() ([]byte, *apiError)) ([]byte, *apiError) {
	g.mu.Lock()
	if c, ok := g.m[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.body, c.err
	}
	c := &flightCall{}
	c.wg.Add(1)
	g.m[key] = c
	g.mu.Unlock()

	c.body, c.err = fn()

	g.mu.Lock()
	delete(g.m, key)
	g.mu.Unlock()
	c.wg.Done()
	return c.body, c.err
}

// fingerprint 是幂等令牌的请求体指纹：同 key 不同指纹即冲突。
func fingerprint(trackingID, note string) string {
	h := sha256.Sum256([]byte(trackingID + "|" + note))
	return hex.EncodeToString(h[:])
}

// idemEntry 是一枚幂等令牌的落账。
type idemEntry struct {
	fp     string
	status int
	body   []byte
	done   bool
	wait   chan struct{}
}

// idemStore 记录「key -> 首次结果」。owner=true 的调用负责执行副作用并 complete；
// 重放方（owner=false）等待首次完成后拿到逐字节相同的响应体。
type idemStore struct {
	mu sync.Mutex
	m  map[string]*idemEntry
}

func newIdemStore() *idemStore {
	return &idemStore{m: map[string]*idemEntry{}}
}

func (s *idemStore) reserve(key, fp string) (entry *idemEntry, conflict bool, owner bool) {
	s.mu.Lock()
	if cur, ok := s.m[key]; ok {
		if cur.fp != fp {
			s.mu.Unlock()
			return nil, true, false
		}
		s.mu.Unlock()
		<-cur.wait
		return cur, false, false
	}
	e := &idemEntry{fp: fp, wait: make(chan struct{})}
	s.m[key] = e
	s.mu.Unlock()
	return e, false, true
}

func (s *idemStore) complete(e *idemEntry, status int, body []byte) {
	cp := make([]byte, len(body))
	copy(cp, body)
	s.mu.Lock()
	e.status, e.body, e.done = status, cp, true
	s.mu.Unlock()
	close(e.wait)
}

// release 在首次调用失败时撤掉占位：上游没记账，令牌不该把后续重试锁死。
func (s *idemStore) release(key string) {
	s.mu.Lock()
	if e, ok := s.m[key]; ok {
		delete(s.m, key)
		close(e.wait)
	}
	s.mu.Unlock()
}
