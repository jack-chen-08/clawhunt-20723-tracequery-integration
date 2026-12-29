package trace

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

// alt_2：在途合并改成「一个记录表 + 显式引用计数」，令牌落账改成有序切片线性查。
// 行为与参考解相同，只是内部数据结构不同。
type flightGroup struct {
	mu   sync.Mutex
	call map[string]*flightCall
}

type flightCall struct {
	done chan struct{}
	body []byte
	err  *apiError
}

func newFlightGroup() *flightGroup {
	return &flightGroup{call: map[string]*flightCall{}}
}

func (g *flightGroup) Do(key string, fn func() ([]byte, *apiError)) ([]byte, *apiError) {
	g.mu.Lock()
	if c, ok := g.call[key]; ok {
		g.mu.Unlock()
		<-c.done
		return c.body, c.err
	}
	c := &flightCall{done: make(chan struct{})}
	g.call[key] = c
	g.mu.Unlock()

	c.body, c.err = fn()

	g.mu.Lock()
	delete(g.call, key)
	g.mu.Unlock()
	close(c.done)
	return c.body, c.err
}

// fingerprint 取「单号 + 备注」的 SHA-256，作为同 key 下的请求体指纹。
func fingerprint(trackingID, note string) string {
	sum := sha256.Sum256([]byte(trackingID + "|" + note))
	return hex.EncodeToString(sum[:])
}

type idemEntry struct {
	fp     string
	status int
	body   []byte
	done   bool
	wait   chan struct{}
}

// idemStore 用有序切片保存 key -> 首次结果，重放方等首次完成后读同一份字节。
type idemStore struct {
	mu   sync.Mutex
	keys []string
	ents map[string]*idemEntry
}

func newIdemStore() *idemStore {
	return &idemStore{ents: map[string]*idemEntry{}}
}

func (s *idemStore) lookupLocked(key string) *idemEntry {
	for _, k := range s.keys {
		if k == key {
			return s.ents[key]
		}
	}
	return nil
}

func (s *idemStore) dropLocked(key string) *idemEntry {
	for i, k := range s.keys {
		if k == key {
			s.keys = append(s.keys[:i], s.keys[i+1:]...)
			e := s.ents[key]
			delete(s.ents, key)
			return e
		}
	}
	return nil
}

func (s *idemStore) reserve(key, fp string) (entry *idemEntry, conflict bool, owner bool) {
	s.mu.Lock()
	if cur := s.lookupLocked(key); cur != nil {
		if cur.fp != fp {
			s.mu.Unlock()
			return nil, true, false
		}
		s.mu.Unlock()
		<-cur.wait
		return cur, false, false
	}
	e := &idemEntry{fp: fp, wait: make(chan struct{})}
	s.ents[key] = e
	s.keys = append(s.keys, key)
	s.mu.Unlock()
	return e, false, true
}

func (s *idemStore) complete(e *idemEntry, status int, body []byte) {
	cp := append([]byte(nil), body...)
	s.mu.Lock()
	e.status, e.body, e.done = status, cp, true
	s.mu.Unlock()
	close(e.wait)
}

func (s *idemStore) release(key string) {
	s.mu.Lock()
	if e := s.dropLocked(key); e != nil {
		close(e.wait)
	}
	s.mu.Unlock()
}
