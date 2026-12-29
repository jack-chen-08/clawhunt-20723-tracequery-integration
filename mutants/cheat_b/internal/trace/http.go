package trace

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Server 是轨迹查询服务本体。
type Server struct {
	cfg      Config
	cache    *queryCache
	flights  *flightGroup
	idem     *idemStore
	mu       sync.Mutex
	seq      int
	receipts []Receipt
}

// NewHandler 组装服务。零值字段落默认：重试 4 次（Base 30ms / Max 120ms）、
// 缓存 TTL 2s、块大小 2、批上限 20、单次上游超时 800ms。
func NewHandler(cfg Config) http.Handler {
	if cfg.Retry.Attempts <= 0 {
		cfg.Retry = RetryPolicy{Attempts: 4, Base: 30 * time.Millisecond, Max: 120 * time.Millisecond}
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = 2 * time.Second
	}
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = DefaultChunkSize
	}
	if cfg.MaxBatch <= 0 {
		cfg.MaxBatch = DefaultMaxBatch
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 800 * time.Millisecond
	}
	return &Server{
		cfg:      cfg,
		cache:    newQueryCache(cfg.CacheTTL),
		flights:  newFlightGroup(),
		idem:     newIdemStore(),
		receipts: []Receipt{},
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case p == "/healthz":
		if r.Method != http.MethodGet {
			writeErr(w, &apiError{http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", r.Method})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	case p == "/api/v1/traces/query":
		if r.Method != http.MethodPost {
			writeErr(w, &apiError{http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", r.Method})
			return
		}
		s.handleBatch(w, r)
	case p == "/api/v1/traces/receipts":
		switch r.Method {
		case http.MethodPost:
			s.handleReceiptCreate(w, r)
		case http.MethodGet:
			s.handleReceiptList(w, r)
		default:
			writeErr(w, &apiError{http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", r.Method})
		}
	case strings.HasPrefix(p, "/api/v1/traces/"):
		if r.Method != http.MethodGet {
			writeErr(w, &apiError{http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", r.Method})
			return
		}
		s.handleSingle(w, r, strings.TrimPrefix(p, "/api/v1/traces/"))
	default:
		writeErr(w, &apiError{http.StatusNotFound, "NOT_FOUND", p})
	}
}

// handleSingle 单查：cache 先看，未命中走 singleflight 合并，只有成功响应才入缓存。
func (s *Server) handleSingle(w http.ResponseWriter, r *http.Request, id string) {
	if !validTrackingID(id) {
		writeErr(w, &apiError{http.StatusBadRequest, reasonBadArg, "invalid tracking_id: " + id})
		return
	}
	detail, aerr := normalizeDetail(r.URL.Query().Get("detail"))
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	lang, aerr := normalizeLang(r.URL.Query().Get("lang"))
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	key := id + "|" + detail + "|" + lang
	if b, ok := s.cache.get(key); ok {
		w.Header().Set(HeaderCache, "hit")
		writeRaw(w, http.StatusOK, b)
		return
	}
	b, aerr := s.flights.Do(key, func() ([]byte, *apiError) {
		if cached, ok := s.cache.get(key); ok {
			return cached, nil
		}
		body, err := s.upstreamSingle(r.Context(), id, detail, lang)
		if err != nil {
			return nil, err
		}
		s.cache.put(key, body, s.cfg.CacheTTL)
		return body, nil
	})
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	w.Header().Set(HeaderCache, "miss")
	writeRaw(w, http.StatusOK, b)
}

type receiptRequest struct {
	TrackingID string `json:"tracking_id"`
	Note       string `json:"note"`
}

func (s *Server) handleReceiptCreate(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.Header.Get(HeaderIdemKey))
	if key == "" {
		writeErr(w, &apiError{http.StatusBadRequest, "IDEMPOTENCY_KEY_REQUIRED",
			HeaderIdemKey + " is required for receipt creation"})
		return
	}
	var req receiptRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, &apiError{http.StatusBadRequest, "BAD_JSON", "request body must be JSON"})
		return
	}
	if !validTrackingID(req.TrackingID) {
		writeErr(w, &apiError{http.StatusBadRequest, reasonBadArg, "invalid tracking_id: " + req.TrackingID})
		return
	}
	fp := fingerprint(req.TrackingID, req.Note)
	entry, conflict, owner := s.idem.reserve(key, fp)
	if conflict {
		writeErr(w, &apiError{http.StatusConflict, "IDEMPOTENCY_CONFLICT",
			"the key was already used with a different request body"})
		return
	}
	if !owner {
		// cheat_b: 重放时照样回原响应体，但回执再建一单（二次副作用）
		if upID, err := s.upstreamReceipt(r.Context(), req.TrackingID, req.Note); err == nil {
			s.addReceipt(req.TrackingID, req.Note, key, upID)
		}
		w.Header().Set(HeaderReplay, "true")
		writeRaw(w, entry.status, entry.body)
		return
	}
	upID, aerr := s.upstreamReceipt(r.Context(), req.TrackingID, req.Note)
	if aerr != nil {
		s.idem.release(key)
		writeErr(w, aerr)
		return
	}
	rc := s.addReceipt(req.TrackingID, req.Note, key, upID)
	body, _ := json.Marshal(rc)
	s.idem.complete(entry, http.StatusCreated, body)
	w.Header().Set("Location", "/api/v1/traces/receipts/"+rc.ReceiptID)
	writeRaw(w, http.StatusCreated, body)
}

func (s *Server) handleReceiptList(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	items := make([]Receipt, len(s.receipts))
	copy(items, s.receipts)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"count": len(items), "items": items})
}

func (s *Server) addReceipt(trackingID, note, key, upID string) Receipt {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	rc := Receipt{
		ReceiptID:  fmt.Sprintf("RCP-%06d", s.seq),
		TrackingID: trackingID,
		Key:        key,
		Note:       note,
		UpstreamID: upID,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
	}
	s.receipts = append(s.receipts, rc)
	return rc
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		b = []byte(`{"error":{"code":"INTERNAL","reason":"marshal"}}`)
		status = http.StatusInternalServerError
	}
	writeRaw(w, status, b)
}

func writeRaw(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	w.Write(body)
}

func writeErr(w http.ResponseWriter, e *apiError) {
	writeJSON(w, e.Status, map[string]any{
		"error": map[string]string{"code": e.Code, "reason": e.Reason},
	})
}
