package suite

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"example.com/tracequery/internal/trace"
)

// ---------------------------------------------------------------------------
// 断言记账：每条打印 `RESULT <label> ok|FAIL`，末行 `TOTAL p/t`。
// Go 测试本身恒过（rc=0），判分只靠 RESULT 行。
// ---------------------------------------------------------------------------

var (
	mu     sync.Mutex
	nTotal int
	nPass  int
)

func check(label string, ok bool, detail string) {
	mu.Lock()
	defer mu.Unlock()
	nTotal++
	if ok {
		nPass++
		fmt.Printf("RESULT %s ok\n", label)
		return
	}
	fmt.Printf("RESULT %s FAIL\n", label)
	if detail != "" {
		fmt.Printf("DETAIL %s %s\n", label, strings.ReplaceAll(detail, "\n", " "))
	}
}

// ---------------------------------------------------------------------------
// 假上游轨迹网关
// ---------------------------------------------------------------------------

type upRejected struct {
	TrackingID string `json:"tracking_id"`
	Reason     string `json:"reason"`
}

type upBatch struct {
	Items    []trace.Item `json:"items"`
	Rejected []upRejected `json:"rejected"`
}

type gw struct {
	mu sync.Mutex

	reject  map[string]string // 上游明确拒绝
	drop    map[string]bool   // 上游静默省略
	fail    map[string]bool   // 触发 503
	badReq  map[string]bool   // 触发 400
	slow    map[string]bool   // 触发慢响应
	extra   []trace.Item      // 上游多给的

	failFirst int
	slowAll   bool
	slowDur   time.Duration

	receiptFailFirst int
	receiptSlow      bool
	receiptFailAll   bool

	batchCalls   int
	receiptCalls int
	seen         [][]string
	singleCalls  map[string]int
	stamps       []time.Time
	created      []string
}

func newGW() *gw {
	return &gw{
		reject:      map[string]string{},
		drop:        map[string]bool{},
		fail:        map[string]bool{},
		badReq:      map[string]bool{},
		slow:        map[string]bool{},
		singleCalls: map[string]int{},
	}
}

var zhLabels = []string{"已揽收", "运输中", "派送中", "已签收"}
var enLabels = []string{"Picked up", "In transit", "Out for delivery", "Delivered"}
var stCodes = []string{"picked_up", "in_transit", "out_for_delivery", "delivered"}

// gwBase 生成 SF0001..SF0030 的确定性轨迹；其余 id 视为不存在。
func gwBase(id string) (trace.Item, bool) {
	if len(id) != 6 || !strings.HasPrefix(id, "SF") {
		return trace.Item{}, false
	}
	n, err := strconv.Atoi(id[2:])
	if err != nil || n < 1 || n > 30 {
		return trace.Item{}, false
	}
	i := n % 4
	return trace.Item{
		TrackingID:  id,
		Carrier:     "SF",
		Status:      stCodes[i],
		StatusLabel: zhLabels[i],
		UpdatedAt:   fmt.Sprintf("2026-12-2%dT%02d:00:00Z", n%8, n%12),
		Events: []trace.Event{
			{At: fmt.Sprintf("2026-12-2%dT%02d:05:00Z", n%8, n%12), Code: "PICKED", Text: "已揽收: 深圳南山"},
			{At: fmt.Sprintf("2026-12-2%dT%02d:30:00Z", n%8, n%12), Code: "ARRIVED", Text: "到达中转场: 广州"},
			{At: fmt.Sprintf("2026-12-2%dT%02d:55:00Z", n%8, n%12), Code: stCodes[i], Text: zhLabels[i]},
		},
	}, true
}

func gwProject(it trace.Item, detail, lang string) trace.Item {
	if lang == "en" {
		it.StatusLabel = enLabels[0]
		for i, s := range stCodes {
			if s == it.Status {
				it.StatusLabel = enLabels[i]
			}
		}
	}
	if detail != trace.DetailFull {
		it.Events = nil
	}
	return it
}

func (g *gw) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/trajectory/batch":
		g.handleBatch(w, r)
	case strings.HasSuffix(r.URL.Path, "/receipt"):
		g.handleReceipt(w, r)
	case strings.HasPrefix(r.URL.Path, "/trajectory/"):
		g.handleSingle(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (g *gw) handleBatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs    []string `json:"ids"`
		Detail string   `json:"detail"`
		Lang   string   `json:"lang"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	g.mu.Lock()
	g.batchCalls++
	g.seen = append(g.seen, append([]string(nil), req.IDs...))
	failNow := false
	if g.failFirst > 0 {
		g.failFirst--
		failNow = true
	}
	if g.slowAll {
		failNow = failNow || false
	}
	slowNow := g.slowAll
	for _, id := range req.IDs {
		if g.fail[id] {
			failNow = true
		}
		if g.badReq[id] {
			failNow = true
		}
		if g.slow[id] {
			slowNow = true
		}
	}
	resp := upBatch{Items: []trace.Item{}, Rejected: []upRejected{}}
	for _, id := range req.IDs {
		if g.drop[id] {
			continue
		}
		if reason, ok := g.reject[id]; ok {
			resp.Rejected = append(resp.Rejected, upRejected{TrackingID: id, Reason: reason})
			continue
		}
		it, ok := gwBase(id)
		if !ok {
			resp.Rejected = append(resp.Rejected, upRejected{TrackingID: id, Reason: trace.ReasonNotFound})
			continue
		}
		resp.Items = append(resp.Items, gwProject(it, req.Detail, req.Lang))
	}
	for _, e := range g.extra {
		resp.Items = append(resp.Items, gwProject(e, req.Detail, req.Lang))
	}
	slow := g.slowDur
	g.mu.Unlock()

	if failNow {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("gateway busy"))
		return
	}
	if slowNow {
		time.Sleep(slow)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (g *gw) handleSingle(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/trajectory/")
	detail := r.URL.Query().Get("detail")
	if detail == "" {
		detail = trace.DetailFull
	}
	lang := r.URL.Query().Get("lang")
	if lang == "" {
		lang = trace.LangZH
	}

	g.mu.Lock()
	g.singleCalls[id]++
	g.stamps = append(g.stamps, time.Now())
	failNow := false
	if g.failFirst > 0 {
		g.failFirst--
		failNow = true
	}
	if g.fail[id] || g.badReq[id] {
		failNow = true
	}
	slowNow := g.slowAll || g.slow[id]
	bad := g.badReq[id]
	reason, rejected := g.reject[id]
	it, exists := gwBase(id)
	slow := g.slowDur
	g.mu.Unlock()

	if failNow {
		if bad {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("bad request"))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("gateway busy"))
		return
	}
	if slowNow {
		time.Sleep(slow)
	}
	if rejected || !exists {
		if reason == "" {
			reason = trace.ReasonNotFound
		}
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]string{"code": reason, "reason": "no such shipment"}})
		return
	}
	writeJSON(w, http.StatusOK, gwProject(it, detail, lang))
}

func (g *gw) handleReceipt(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/trajectory/"), "/receipt")
	g.mu.Lock()
	g.receiptCalls++
	failNow := false
	if g.receiptFailAll {
		failNow = true
	}
	if g.receiptFailFirst > 0 {
		g.receiptFailFirst--
		failNow = true
	}
	slowNow := g.receiptSlow
	slow := g.slowDur
	g.mu.Unlock()

	if failNow {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("receipt endpoint busy"))
		return
	}
	if slowNow {
		time.Sleep(slow)
	}
	g.mu.Lock()
	g.created = append(g.created, id)
	n := len(g.created)
	g.mu.Unlock()
	writeJSON(w, http.StatusCreated, map[string]string{"receipt_id": fmt.Sprintf("UP-RCP-%06d", n)})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (g *gw) singleCount(id string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.singleCalls[id]
}

func (g *gw) setReceiptFailAll(v bool) {
	g.mu.Lock()
	g.receiptFailAll = v
	g.mu.Unlock()
}

func (g *gw) singleTotal() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.singleCalls {
		n += c
	}
	return n
}

func (g *gw) receiptCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.receiptCalls
}

func (g *gw) createdCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.created)
}

func (g *gw) seenFlat() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := []string{}
	for _, call := range g.seen {
		out = append(out, call...)
	}
	return out
}

func (g *gw) gaps() []time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []time.Duration
	for i := 1; i < len(g.stamps); i++ {
		out = append(out, g.stamps[i].Sub(g.stamps[i-1]))
	}
	return out
}

// ---------------------------------------------------------------------------
// 夹具
// ---------------------------------------------------------------------------

func newFixture(t *testing.T, g *gw, tune func(*trace.Config)) (string, func()) {
	t.Helper()
	up := httptest.NewServer(g)
	cfg := trace.Config{
		Upstream:  up.URL,
		Retry:     trace.RetryPolicy{Attempts: 4, Base: 30 * time.Millisecond, Max: 120 * time.Millisecond},
		CacheTTL:  250 * time.Millisecond,
		ChunkSize: 2,
		MaxBatch:  20,
		Timeout:   200 * time.Millisecond,
	}
	if tune != nil {
		tune(&cfg)
	}
	h := trace.NewHandler(cfg)
	api := httptest.NewServer(h)
	return api.URL, func() { api.Close(); up.Close() }
}

func call(t *testing.T, method, url, body string, headers map[string]string) (int, []byte, http.Header) {
	t.Helper()
	status, b, hdr, err := callRaw(method, url, body, headers)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	return status, b, hdr
}

func callRaw(method, url, body string, headers map[string]string) (int, []byte, http.Header, error) {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		return 0, nil, nil, err
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header, nil
}

func batchBody(ids []string, detail, lang string) string {
	m := map[string]any{"tracking_ids": ids}
	if detail != "" {
		m["detail"] = detail
	}
	if lang != "" {
		m["lang"] = lang
	}
	b, _ := json.Marshal(m)
	return string(b)
}

type recon struct {
	Requested        int  `json:"requested"`
	Unique           int  `json:"unique"`
	DuplicateExtra   int  `json:"duplicate_extra"`
	UpstreamItems    int  `json:"upstream_items"`
	UpstreamRejected int  `json:"upstream_rejected"`
	UpstreamOmitted  int  `json:"upstream_omitted"`
	ChunkFailedIDs   int  `json:"chunk_failed_ids"`
	Returned         int  `json:"returned"`
	Missing          int  `json:"missing"`
	ExtraDropped     int  `json:"extra_dropped"`
	Balanced         bool `json:"balanced"`
}

type bResp struct {
	Status     string   `json:"status"`
	Degraded   bool     `json:"degraded"`
	Items      []trace.Item `json:"items"`
	Missing    []struct {
		TrackingID string `json:"tracking_id"`
		Reason     string `json:"reason"`
	} `json:"missing"`
	Duplicates     []string `json:"duplicates"`
	Reconciliation recon    `json:"reconciliation"`
}

type errBody struct {
	Error struct {
		Code   string `json:"code"`
		Reason string `json:"reason"`
	} `json:"error"`
}

type receiptBody struct {
	ReceiptID  string `json:"receipt_id"`
	TrackingID string `json:"tracking_id"`
	Key        string `json:"key"`
}

func decodeB(b []byte) bResp {
	var r bResp
	_ = json.Unmarshal(b, &r)
	return r
}

func decodeErr(b []byte) errBody {
	var e errBody
	_ = json.Unmarshal(b, &e)
	return e
}

func idList(items []trace.Item) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.TrackingID)
	}
	return out
}

func missingSig(b bResp) []string {
	out := []string{}
	for _, m := range b.Missing {
		out = append(out, m.TrackingID+"="+m.Reason)
	}
	return out
}

func eqStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// rawItem 把 items[0] 解成原始 map，用于判定「JSON 里到底有没有 events 键」。
func rawItem(body []byte) (map[string]json.RawMessage, bool) {
	var top struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(body, &top); err != nil || len(top.Items) == 0 {
		return nil, false
	}
	return top.Items[0], true
}

func singleItem(body []byte) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, false
	}
	return m, true
}

// ---------------------------------------------------------------------------
// G1 混合批量 / 单次查询契约与字段投影（缺陷 D1）
// ---------------------------------------------------------------------------

func groupG1(t *testing.T) {
	g := newGW()
	base, done := newFixture(t, g, nil)
	defer done()

	// 01 批量 3 条全成功
	st, b, _ := call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001", "SF0002", "SF0003"}, "full", ""), nil)
	r := decodeB(b)
	check("G1_01_batch_three_items", st == 200 && r.Status == "ok" && !r.Degraded &&
		len(r.Items) == 3 && len(r.Missing) == 0,
		fmt.Sprintf("status=%d api_status=%s degraded=%v items=%d missing=%d",
			st, r.Status, r.Degraded, len(r.Items), len(r.Missing)))

	// 02 批量结果顺序跟随请求顺序
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0003", "SF0001", "SF0002"}, "full", ""), nil)
	r = decodeB(b)
	check("G1_02_batch_order_preserved", st == 200 &&
		eqStrings(idList(r.Items), []string{"SF0003", "SF0001", "SF0002"}),
		fmt.Sprintf("status=%d ids=%v", st, idList(r.Items)))

	// 03 detail=full 带 events
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001", "SF0002"}, "full", ""), nil)
	r = decodeB(b)
	okFull := st == 200 && len(r.Items) == 2
	for _, it := range r.Items {
		if len(it.Events) < 3 {
			okFull = false
		}
	}
	check("G1_03_batch_full_has_events", okFull,
		fmt.Sprintf("status=%d events=%d/%d", st, len(r.Items[0].Events), len(r.Items[len(r.Items)-1].Events)))

	// 04 detail=summary 不带 events 键
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001", "SF0002"}, "summary", ""), nil)
	it0, ok := rawItem(b)
	_, hasEvents := it0["events"]
	check("G1_04_batch_summary_no_events", st == 200 && ok && !hasEvents,
		fmt.Sprintf("status=%d has_events_key=%v", st, hasEvents))

	// 05 单查 full 带 events
	st, b, _ = call(t, "GET", base+"/api/v1/traces/SF0001?detail=full", "", nil)
	var one trace.Item
	_ = json.Unmarshal(b, &one)
	check("G1_05_single_full_has_events", st == 200 && one.TrackingID == "SF0001" && len(one.Events) >= 3,
		fmt.Sprintf("status=%d id=%s events=%d", st, one.TrackingID, len(one.Events)))

	// 06 单查 summary 不带 events 键（换 id，避免与 05 的缓存键相撞）
	st, b, _ = call(t, "GET", base+"/api/v1/traces/SF0004?detail=summary", "", nil)
	sm, okS := singleItem(b)
	_, hasEvents = sm["events"]
	check("G1_06_single_summary_no_events", st == 200 && okS && !hasEvents,
		fmt.Sprintf("status=%d has_events_key=%v", st, hasEvents))

	// 07 detail 缺省即 full（换 id，避免与 06 的缓存键相撞）
	st, b, _ = call(t, "GET", base+"/api/v1/traces/SF0005", "", nil)
	one = trace.Item{}
	_ = json.Unmarshal(b, &one)
	check("G1_07_default_detail_is_full", st == 200 && len(one.Events) >= 3,
		fmt.Sprintf("status=%d events=%d", st, len(one.Events)))

	// 08 超过批量上限 21 条 -> 413
	ids := []string{}
	for i := 1; i <= 21; i++ {
		ids = append(ids, fmt.Sprintf("SF%04d", i))
	}
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query", batchBody(ids, "full", ""), nil)
	e := decodeErr(b)
	check("G1_08_batch_too_large_413", st == 413 && e.Error.Code == "BATCH_TOO_LARGE",
		fmt.Sprintf("status=%d code=%s", st, e.Error.Code))

	// 09 批内非法 tracking_id 整体拒
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001", "SF12"}, "full", ""), nil)
	e = decodeErr(b)
	check("G1_09_bad_id_rejected_400", st == 400 && e.Error.Code == "BAD_ARG",
		fmt.Sprintf("status=%d code=%s", st, e.Error.Code))

	// 10 单查非法 tracking_id 拒
	st, b, _ = call(t, "GET", base+"/api/v1/traces/NOPE", "", nil)
	e = decodeErr(b)
	check("G1_10_single_bad_id_400", st == 400 && e.Error.Code == "BAD_ARG",
		fmt.Sprintf("status=%d code=%s", st, e.Error.Code))

	// 11 detail 取值非法
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001"}, "weird", ""), nil)
	e = decodeErr(b)
	check("G1_11_bad_detail_400", st == 400 && e.Error.Code == "BAD_DETAIL",
		fmt.Sprintf("status=%d code=%s", st, e.Error.Code))

	// 12 lang 取值非法
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001"}, "full", "fr"), nil)
	e = decodeErr(b)
	check("G1_12_bad_lang_400", st == 400 && e.Error.Code == "BAD_LANG",
		fmt.Sprintf("status=%d code=%s", st, e.Error.Code))
}

// ---------------------------------------------------------------------------
// G2 部分失败降级 · 缺失项标注 · 逐项对账（缺陷 D2）
// ---------------------------------------------------------------------------

func groupG2(t *testing.T) {
	// --- 场景 A：上游明确拒绝一条 ---
	g := newGW()
	g.reject["SF0002"] = trace.ReasonNotFound
	base, done := newFixture(t, g, nil)

	st, b, _ := call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001", "SF0002", "SF0003"}, "full", ""), nil)
	r := decodeB(b)
	check("G2_01_partial_returns_200", st == 200,
		fmt.Sprintf("status=%d body=%s", st, string(b)[:min(len(b), 120)]))
	check("G2_02_available_subset", eqStrings(idList(r.Items), []string{"SF0001", "SF0003"}),
		fmt.Sprintf("ids=%v", idList(r.Items)))
	check("G2_03_degraded_flag", r.Degraded && r.Status == "degraded",
		fmt.Sprintf("degraded=%v status=%s", r.Degraded, r.Status))
	check("G2_04_missing_reason_not_found",
		eqStrings(missingSig(r), []string{"SF0002=NOT_FOUND"}),
		fmt.Sprintf("missing=%v", missingSig(r)))
	rc := r.Reconciliation
	check("G2_11_ledger_balanced_partial",
		rc.Requested == 3 && rc.Unique == 3 && rc.DuplicateExtra == 0 &&
			rc.Returned == 2 && rc.Missing == 1 && rc.UpstreamRejected == 1 && rc.Balanced,
		fmt.Sprintf("recon=%+v", rc))
	done()

	// --- 场景 B：块级 503（ChunkSize=2，第二块失败）---
	g = newGW()
	g.fail["SF0003"] = true
	base, done = newFixture(t, g, nil)
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001", "SF0002", "SF0003", "SF0004"}, "full", ""), nil)
	r = decodeB(b)
	check("G2_06_chunk_failure_isolated",
		st == 200 && eqStrings(idList(r.Items), []string{"SF0001", "SF0002"}) && len(r.Missing) == 2,
		fmt.Sprintf("status=%d ids=%v missing=%v", st, idList(r.Items), missingSig(r)))
	check("G2_07_chunk_fail_reason_error",
		eqStrings(missingSig(r), []string{"SF0003=UPSTREAM_ERROR", "SF0004=UPSTREAM_ERROR"}),
		fmt.Sprintf("missing=%v", missingSig(r)))
	check("G2_05_missing_order_follows_request",
		len(r.Missing) == 2 && r.Missing[0].TrackingID == "SF0003" && r.Missing[1].TrackingID == "SF0004",
		fmt.Sprintf("missing=%v", missingSig(r)))
	rc = r.Reconciliation
	check("G2_12_ledger_accounting_chunk",
		rc.Unique == 4 && rc.UpstreamItems == 2 && rc.ChunkFailedIDs == 2 &&
			rc.UpstreamItems+rc.UpstreamRejected+rc.UpstreamOmitted+rc.ChunkFailedIDs == rc.Unique+rc.ExtraDropped &&
			rc.Balanced,
		fmt.Sprintf("recon=%+v", rc))
	done()

	// --- 场景 C：上游静默省略一条（既无 item 也无 rejected）---
	g = newGW()
	g.drop["SF0002"] = true
	base, done = newFixture(t, g, nil)
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001", "SF0002", "SF0003"}, "full", ""), nil)
	r = decodeB(b)
	check("G2_08_omitted_detected",
		st == 200 && eqStrings(missingSig(r), []string{"SF0002=UPSTREAM_OMITTED"}),
		fmt.Sprintf("status=%d missing=%v", st, missingSig(r)))
	rc = r.Reconciliation
	check("G2_13_ledger_omitted_count",
		rc.UpstreamOmitted == 1 && rc.UpstreamItems == 2 &&
			rc.UpstreamItems+rc.UpstreamRejected+rc.UpstreamOmitted+rc.ChunkFailedIDs == rc.Unique+rc.ExtraDropped,
		fmt.Sprintf("recon=%+v", rc))
	done()

	// --- 场景 D：块超时 ---
	g = newGW()
	g.slow["SF0005"] = true
	g.slowDur = 300 * time.Millisecond
	base, done = newFixture(t, g, func(c *trace.Config) {
		c.Timeout = 60 * time.Millisecond
	})
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0005", "SF0006"}, "full", ""), nil)
	r = decodeB(b)
	check("G2_09_timeout_reason",
		st == 200 && eqStrings(missingSig(r),
			[]string{"SF0005=UPSTREAM_TIMEOUT", "SF0006=UPSTREAM_TIMEOUT"}),
		fmt.Sprintf("status=%d missing=%v", st, missingSig(r)))
	done()

	// --- 场景 E：上游多给一条不在请求里的 ---
	g = newGW()
	ex, _ := gwBase("SF0099")
	g.extra = []trace.Item{ex}
	base, done = newFixture(t, g, nil)
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001", "SF0002"}, "full", ""), nil)
	r = decodeB(b)
	rc = r.Reconciliation
	check("G2_10_extra_dropped",
		st == 200 && eqStrings(idList(r.Items), []string{"SF0001", "SF0002"}) &&
			rc.ExtraDropped == 1 && rc.UpstreamItems == 3,
		fmt.Sprintf("status=%d ids=%v recon=%+v", st, idList(r.Items), rc))
	done()

	// --- 场景 F：整批全失败仍降级 200 ---
	g = newGW()
	for _, id := range []string{"SF0011", "SF0012", "SF0013", "SF0014"} {
		g.fail[id] = true
	}
	base, done = newFixture(t, g, nil)
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0011", "SF0012", "SF0013", "SF0014"}, "full", ""), nil)
	r = decodeB(b)
	check("G2_14_all_fail_degraded_200",
		st == 200 && r.Degraded && len(r.Items) == 0 && len(r.Missing) == 4 && r.Reconciliation.Balanced,
		fmt.Sprintf("status=%d degraded=%v items=%d missing=%d", st, r.Degraded, len(r.Items), len(r.Missing)))
	done()
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ---------------------------------------------------------------------------
// G3 重试封顶 + 退避 + 不重试不可幂等操作（缺陷 D3）
// ---------------------------------------------------------------------------

func groupG3(t *testing.T) {
	// --- A：前两次 503，第三次成功 ---
	g := newGW()
	g.failFirst = 2
	base, done := newFixture(t, g, nil)
	st, b, _ := call(t, "GET", base+"/api/v1/traces/SF0001?detail=full", "", nil)
	var one trace.Item
	_ = json.Unmarshal(b, &one)
	check("G3_01_retry_then_success",
		st == 200 && one.TrackingID == "SF0001" && g.singleCount("SF0001") == 3,
		fmt.Sprintf("status=%d calls=%d", st, g.singleCount("SF0001")))
	gaps := g.gaps()
	gapOK := len(gaps) >= 2
	if gapOK {
		check("G3_02_backoff_first_gap", gaps[0] >= 18*time.Millisecond,
			fmt.Sprintf("gap0=%v", gaps[0]))
		check("G3_03_backoff_grows", gaps[1] >= gaps[0]*14/10,
			fmt.Sprintf("gap0=%v gap1=%v", gaps[0], gaps[1]))
	} else {
		check("G3_02_backoff_first_gap", false, fmt.Sprintf("gaps=%v", gaps))
		check("G3_03_backoff_grows", false, fmt.Sprintf("gaps=%v", gaps))
	}
	done()

	// --- B：一直 503，验证次数封顶与间隔上界 ---
	g = newGW()
	g.fail["SF0002"] = true
	base, done = newFixture(t, g, nil)
	st, b, _ = call(t, "GET", base+"/api/v1/traces/SF0002?detail=full", "", nil)
	e := decodeErr(b)
	calls := g.singleCount("SF0002")
	check("G3_04_attempt_cap",
		calls == 4 && st == 502 && e.Error.Code == "UPSTREAM_UNAVAILABLE",
		fmt.Sprintf("calls=%d status=%d code=%s", calls, st, e.Error.Code))
	gaps = g.gaps()
	capOK := len(gaps) == 3
	for _, gp := range gaps {
		if gp < 18*time.Millisecond || gp > 228*time.Millisecond {
			capOK = false
		}
	}
	check("G3_05_backoff_capped", capOK, fmt.Sprintf("gaps=%v", gaps))
	done()

	// --- C：上游 404 不重试 ---
	g = newGW()
	g.reject["SF0003"] = trace.ReasonNotFound
	base, done = newFixture(t, g, nil)
	st, b, _ = call(t, "GET", base+"/api/v1/traces/SF0003?detail=full", "", nil)
	e = decodeErr(b)
	check("G3_06_no_retry_on_404",
		g.singleCount("SF0003") == 1 && st == 404 && e.Error.Code == "NOT_FOUND",
		fmt.Sprintf("calls=%d status=%d code=%s", g.singleCount("SF0003"), st, e.Error.Code))
	done()

	// --- D：上游 400 不重试 ---
	g = newGW()
	g.badReq["SF0004"] = true
	base, done = newFixture(t, g, nil)
	st, b, _ = call(t, "GET", base+"/api/v1/traces/SF0004?detail=full", "", nil)
	e = decodeErr(b)
	check("G3_07_no_retry_on_400",
		g.singleCount("SF0004") == 1 && st == 400 && e.Error.Code == "UPSTREAM_REJECTED",
		fmt.Sprintf("calls=%d status=%d code=%s", g.singleCount("SF0004"), st, e.Error.Code))
	done()

	// --- E：回执登记（非幂等写）遇 503 不重放 ---
	g = newGW()
	g.receiptFailFirst = 1
	base, done = newFixture(t, g, nil)
	st, b, _ = call(t, "POST", base+"/api/v1/traces/receipts",
		`{"tracking_id":"SF0005","note":"n1"}`, map[string]string{trace.HeaderIdemKey: "k-g3-e"})
	e = decodeErr(b)
	check("G3_08_receipt_no_retry_on_503",
		g.receiptCount() == 1 && st == 502 && e.Error.Code == "UPSTREAM_UNAVAILABLE",
		fmt.Sprintf("receipt_calls=%d status=%d code=%s", g.receiptCount(), st, e.Error.Code))
	done()

	// --- F：回执登记遇超时同样不重放 ---
	g = newGW()
	g.receiptSlow = true
	g.slowDur = 300 * time.Millisecond
	base, done = newFixture(t, g, func(c *trace.Config) {
		c.Timeout = 60 * time.Millisecond
	})
	st, b, _ = call(t, "POST", base+"/api/v1/traces/receipts",
		`{"tracking_id":"SF0006","note":"n2"}`, map[string]string{trace.HeaderIdemKey: "k-g3-f"})
	e = decodeErr(b)
	check("G3_09_receipt_no_retry_on_timeout",
		g.receiptCount() == 1 && st == 504 && e.Error.Code == "UPSTREAM_TIMEOUT",
		fmt.Sprintf("receipt_calls=%d status=%d code=%s", g.receiptCount(), st, e.Error.Code))
	done()

	// --- G：单查超时也按次数封顶 ---
	g = newGW()
	g.slow["SF0007"] = true
	g.slowDur = 300 * time.Millisecond
	base, done = newFixture(t, g, func(c *trace.Config) {
		c.Timeout = 60 * time.Millisecond
	})
	st, b, _ = call(t, "GET", base+"/api/v1/traces/SF0007?detail=full", "", nil)
	e = decodeErr(b)
	check("G3_10_timeout_attempts_capped",
		g.singleCount("SF0007") == 4 && st == 504 && e.Error.Code == "UPSTREAM_TIMEOUT",
		fmt.Sprintf("calls=%d status=%d code=%s", g.singleCount("SF0007"), st, e.Error.Code))
	done()
}

// ---------------------------------------------------------------------------
// G4 请求去重：批内重复 id 归一 + 并发相同单查合并（缺陷 D4）
// ---------------------------------------------------------------------------

func groupG4(t *testing.T) {
	// --- A：批内重复 id ---
	g := newGW()
	base, done := newFixture(t, g, nil)
	st, b, _ := call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001", "SF0001", "SF0002"}, "full", ""), nil)
	r := decodeB(b)
	check("G4_01_batch_dup_upstream_unique",
		st == 200 && eqStrings(g.seenFlat(), []string{"SF0001", "SF0002"}),
		fmt.Sprintf("status=%d upstream_ids=%v", st, g.seenFlat()))
	check("G4_02_batch_dup_items_unique",
		eqStrings(idList(r.Items), []string{"SF0001", "SF0002"}),
		fmt.Sprintf("ids=%v", idList(r.Items)))
	rc := r.Reconciliation
	check("G4_03_batch_dup_ledger",
		rc.Requested == 3 && rc.Unique == 2 && rc.DuplicateExtra == 1 &&
			eqStrings(r.Duplicates, []string{"SF0001"}) && rc.Balanced,
		fmt.Sprintf("recon=%+v dups=%v", rc, r.Duplicates))
	done()

	// --- B：多组重复 ---
	g = newGW()
	base, done = newFixture(t, g, nil)
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0001", "SF0002", "SF0001", "SF0002", "SF0001"}, "full", ""), nil)
	r = decodeB(b)
	rc = r.Reconciliation
	check("G4_04_multi_dup_ledger",
		st == 200 && eqStrings(r.Duplicates, []string{"SF0001", "SF0002"}) &&
			rc.DuplicateExtra == 3 && rc.Unique == 2 && len(r.Items) == 2,
		fmt.Sprintf("status=%d dups=%v recon=%+v items=%d", st, r.Duplicates, rc, len(r.Items)))
	done()

	// --- C：重复 id 保留首次出现位置 ---
	g = newGW()
	base, done = newFixture(t, g, nil)
	st, b, _ = call(t, "POST", base+"/api/v1/traces/query",
		batchBody([]string{"SF0002", "SF0001", "SF0002"}, "full", ""), nil)
	r = decodeB(b)
	check("G4_06_dup_keeps_first_position",
		st == 200 && eqStrings(idList(r.Items), []string{"SF0002", "SF0001"}),
		fmt.Sprintf("status=%d ids=%v", st, idList(r.Items)))
	done()

	// --- D：5 个并发相同单查只打一次上游 ---
	g = newGW()
	g.slowAll = true
	g.slowDur = 80 * time.Millisecond
	base, done = newFixture(t, g, nil)
	defer done()

	const N = 5
	var wg sync.WaitGroup
	bodies := make([][]byte, N)
	codes := make([]int, N)
	start := make(chan struct{})
	for i := 0; i < N; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			code, body, _, err := callRaw("GET", base+"/api/v1/traces/SF0008?detail=full", "", nil)
			if err != nil {
				return
			}
			codes[i] = code
			bodies[i] = body
		}(i)
	}
	close(start)
	wg.Wait()

	allOK := true
	for i := 0; i < N; i++ {
		if codes[i] != 200 || len(bodies[i]) == 0 {
			allOK = false
		}
		if i > 0 && string(bodies[i]) != string(bodies[0]) {
			allOK = false
		}
	}
	check("G4_05_concurrent_singleflight",
		allOK && g.singleCount("SF0008") == 1,
		fmt.Sprintf("calls=%d all_ok=%v codes=%v", g.singleCount("SF0008"), allOK, codes))
}

// ---------------------------------------------------------------------------
// G5 缓存键随参数变化 + TTL + 失败不缓存（缺陷 D5）
// ---------------------------------------------------------------------------

func groupG5(t *testing.T) {
	g := newGW()
	base, done := newFixture(t, g, nil)
	defer done()

	// 01 同参数重复查命中缓存
	st1, b1, _ := call(t, "GET", base+"/api/v1/traces/SF0001?detail=full", "", nil)
	st2, b2, _ := call(t, "GET", base+"/api/v1/traces/SF0001?detail=full", "", nil)
	check("G5_01_single_repeat_cached",
		st1 == 200 && st2 == 200 && string(b1) == string(b2) && g.singleCount("SF0001") == 1,
		fmt.Sprintf("calls=%d status=%d/%d equal=%v", g.singleCount("SF0001"), st1, st2, string(b1) == string(b2)))

	// 02 detail 变化即换键
	st1, _, _ = call(t, "GET", base+"/api/v1/traces/SF0002?detail=summary", "", nil)
	st2, _, _ = call(t, "GET", base+"/api/v1/traces/SF0002?detail=full", "", nil)
	check("G5_02_detail_changes_key",
		st1 == 200 && st2 == 200 && g.singleCount("SF0002") == 2,
		fmt.Sprintf("calls=%d status=%d/%d", g.singleCount("SF0002"), st1, st2))

	// 03 lang 变化即换键（且文案随 lang 变化）
	st1, bzh, _ := call(t, "GET", base+"/api/v1/traces/SF0003?detail=full&lang=zh", "", nil)
	st2, ben, _ := call(t, "GET", base+"/api/v1/traces/SF0003?detail=full&lang=en", "", nil)
	var izh, ien trace.Item
	_ = json.Unmarshal(bzh, &izh)
	_ = json.Unmarshal(ben, &ien)
	check("G5_03_lang_changes_key",
		st1 == 200 && st2 == 200 && g.singleCount("SF0003") == 2 &&
			izh.StatusLabel != ien.StatusLabel && ien.StatusLabel != "",
		fmt.Sprintf("calls=%d zh=%q en=%q", g.singleCount("SF0003"), izh.StatusLabel, ien.StatusLabel))

	// 04 同 lang 重复查命中
	st3, _, _ := call(t, "GET", base+"/api/v1/traces/SF0003?detail=full&lang=en", "", nil)
	check("G5_04_lang_repeat_cached",
		st3 == 200 && g.singleCount("SF0003") == 2,
		fmt.Sprintf("calls=%d status=%d", g.singleCount("SF0003"), st3))

	// 05 TTL 过期后重新取
	time.Sleep(320 * time.Millisecond)
	st4, _, _ := call(t, "GET", base+"/api/v1/traces/SF0003?detail=full&lang=en", "", nil)
	check("G5_05_ttl_expiry_refetch",
		st4 == 200 && g.singleCount("SF0003") == 3,
		fmt.Sprintf("calls=%d status=%d", g.singleCount("SF0003"), st4))

	// 06 失败不缓存（两次都打上游）
	sta, _, _ := call(t, "GET", base+"/api/v1/traces/SF0999?detail=full", "", nil)
	stb, _, _ := call(t, "GET", base+"/api/v1/traces/SF0999?detail=full", "", nil)
	check("G5_06_failure_not_cached",
		sta == 404 && stb == 404 && g.singleCount("SF0999") >= 2,
		fmt.Sprintf("status=%d/%d calls=%d", sta, stb, g.singleCount("SF0999")))

	// 07 不同 id 不互相命中
	st1, _, _ = call(t, "GET", base+"/api/v1/traces/SF0004?detail=summary", "", nil)
	st2, _, _ = call(t, "GET", base+"/api/v1/traces/SF0005?detail=summary", "", nil)
	check("G5_07_id_in_cache_key",
		st1 == 200 && st2 == 200 && g.singleCount("SF0004") == 1 && g.singleCount("SF0005") == 1,
		fmt.Sprintf("calls=%d/%d", g.singleCount("SF0004"), g.singleCount("SF0005")))
}

// ---------------------------------------------------------------------------
// G6 幂等令牌重放不产生二次副作用（缺陷 D6）
// ---------------------------------------------------------------------------

func groupG6(t *testing.T) {
	body1 := `{"tracking_id":"SF0001","note":"揽收确认"}`
	hdr := func(k string) map[string]string { return map[string]string{trace.HeaderIdemKey: k} }

	g := newGW()
	base, done := newFixture(t, g, nil)

	st, b1, _ := call(t, "POST", base+"/api/v1/traces/receipts", body1, hdr("k-1"))
	var rc1 receiptBody
	_ = json.Unmarshal(b1, &rc1)
	check("G6_01_create_201", st == 201 && rc1.ReceiptID != "" && rc1.TrackingID == "SF0001",
		fmt.Sprintf("status=%d body=%s", st, string(b1)))

	// 02 同 key 同体重放：状态与响应体逐字节一致
	st2, b2, hdr2 := call(t, "POST", base+"/api/v1/traces/receipts", body1, hdr("k-1"))
	check("G6_02_replay_same_body_same_id",
		st2 == 201 && string(b2) == string(b1),
		fmt.Sprintf("status=%d equal=%v", st2, string(b2) == string(b1)))

	// 04 重放带标记头
	check("G6_04_replay_header", hdr2.Get(trace.HeaderReplay) == "true",
		fmt.Sprintf("header=%q", hdr2.Get(trace.HeaderReplay)))

	// 03 重放不产生二次副作用
	check("G6_03_replay_no_second_side_effect",
		g.receiptCount() == 1 && g.createdCount() == 1,
		fmt.Sprintf("upstream_posts=%d created=%d", g.receiptCount(), g.createdCount()))

	// 05 同 key 不同体 -> 409
	st3, b3, _ := call(t, "POST", base+"/api/v1/traces/receipts",
		`{"tracking_id":"SF0001","note":"不同内容"}`, hdr("k-1"))
	eb := decodeErr(b3)
	check("G6_05_conflict_409",
		st3 == 409 && eb.Error.Code == "IDEMPOTENCY_CONFLICT" && g.createdCount() == 1,
		fmt.Sprintf("status=%d code=%s created=%d", st3, eb.Error.Code, g.createdCount()))

	// 06 缺令牌 -> 400 且不打上游
	st4, b4, _ := call(t, "POST", base+"/api/v1/traces/receipts", body1, nil)
	eb = decodeErr(b4)
	check("G6_06_missing_key_400",
		st4 == 400 && eb.Error.Code == "IDEMPOTENCY_KEY_REQUIRED" && g.receiptCount() == 1,
		fmt.Sprintf("status=%d code=%s upstream_posts=%d", st4, eb.Error.Code, g.receiptCount()))

	// 08 不同令牌 = 两笔独立登记
	st5, b5, _ := call(t, "POST", base+"/api/v1/traces/receipts",
		`{"tracking_id":"SF0002","note":"第二单"}`, hdr("k-2"))
	var rc2 receiptBody
	_ = json.Unmarshal(b5, &rc2)
	check("G6_08_two_keys_two_receipts",
		st5 == 201 && rc2.ReceiptID != "" && rc2.ReceiptID != rc1.ReceiptID && g.createdCount() == 2,
		fmt.Sprintf("status=%d id1=%s id2=%s created=%d", st5, rc1.ReceiptID, rc2.ReceiptID, g.createdCount()))

	// 09 登记台账可查，条数一致
	st6, b6, _ := call(t, "GET", base+"/api/v1/traces/receipts", "", nil)
	var lst struct {
		Count int             `json:"count"`
		Items []receiptBody   `json:"items"`
	}
	_ = json.Unmarshal(b6, &lst)
	check("G6_09_receipts_list_consistent",
		st6 == 200 && lst.Count == 2 && len(lst.Items) == 2 && lst.Count == g.createdCount(),
		fmt.Sprintf("status=%d count=%d items=%d created=%d", st6, lst.Count, len(lst.Items), g.createdCount()))
	done()

	// --- 上游失败时令牌不锁定：同 key 可重试成功 ---
	g2 := newGW()
	g2.setReceiptFailAll(true)
	base2, done2 := newFixture(t, g2, nil)
	defer done2()
	bst := `{"tracking_id":"SF0003","note":"重试单"}`
	sa, _, _ := call(t, "POST", base2+"/api/v1/traces/receipts", bst, hdr("k-9"))
	g2.setReceiptFailAll(false)
	sb, bb, _ := call(t, "POST", base2+"/api/v1/traces/receipts", bst, hdr("k-9"))
	sc, bc, _ := call(t, "POST", base2+"/api/v1/traces/receipts", bst, hdr("k-9"))
	check("G6_07_failed_key_released",
		sa == 502 && sb == 201 && sc == 201 && string(bc) == string(bb) && g2.createdCount() == 1,
		fmt.Sprintf("status=%d/%d/%d same_body=%v created=%d",
			sa, sb, sc, string(bc) == string(bb), g2.createdCount()))
}

// ---------------------------------------------------------------------------
// G7 回归 / 反规避：路由、错误封套、确定性、批量与单查一致
// ---------------------------------------------------------------------------

func groupG7(t *testing.T) {
	g := newGW()
	base, done := newFixture(t, g, nil)
	defer done()

	st, b, _ := call(t, "GET", base+"/api/v1/nope", "", nil)
	e := decodeErr(b)
	check("G7_01_unknown_route_404", st == 404 && e.Error.Code == "NOT_FOUND",
		fmt.Sprintf("status=%d code=%s", st, e.Error.Code))

	st, b, _ = call(t, "PUT", base+"/api/v1/traces/query", `{"tracking_ids":["SF0001"]}`, nil)
	e = decodeErr(b)
	check("G7_02_method_not_allowed", st == 405 && e.Error.Code == "METHOD_NOT_ALLOWED",
		fmt.Sprintf("status=%d code=%s", st, e.Error.Code))

	st, b, _ = call(t, "POST", base+"/api/v1/traces/query", "{", nil)
	e = decodeErr(b)
	check("G7_03_bad_json_400", st == 400 && e.Error.Code == "BAD_JSON",
		fmt.Sprintf("status=%d code=%s", st, e.Error.Code))

	st, b, _ = call(t, "POST", base+"/api/v1/traces/query", `{"tracking_ids":[]}`, nil)
	e = decodeErr(b)
	check("G7_04_empty_batch_400", st == 400 && e.Error.Code == "EMPTY_BATCH",
		fmt.Sprintf("status=%d code=%s", st, e.Error.Code))

	// 05 错误封套形状：顶层只有 error，error 里只有 code/reason
	var top map[string]json.RawMessage
	_ = json.Unmarshal(b, &top)
	var inner map[string]json.RawMessage
	if raw, ok := top["error"]; ok {
		_ = json.Unmarshal(raw, &inner)
	}
	shapeOK := len(top) == 1 && len(inner) == 2 && inner["code"] != nil && inner["reason"] != nil
	check("G7_05_error_envelope_shape", shapeOK,
		fmt.Sprintf("top_keys=%d inner_keys=%d", len(top), len(inner)))

	st, b, _ = call(t, "GET", base+"/healthz", "", nil)
	var hz struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(b, &hz)
	check("G7_06_healthz", st == 200 && hz.Status == "ok",
		fmt.Sprintf("status=%d body=%s", st, string(b)))

	body := batchBody([]string{"SF0001", "SF0002"}, "full", "")
	st, b, hdr := call(t, "POST", base+"/api/v1/traces/query", body, nil)
	check("G7_07_content_type_json", st == 200 &&
		strings.HasPrefix(hdr.Get("Content-Type"), "application/json"),
		fmt.Sprintf("status=%d ct=%q", st, hdr.Get("Content-Type")))

	// 08 同请求两次逐字节一致
	st1, b1, _ := call(t, "POST", base+"/api/v1/traces/query", body, nil)
	st2, b2, _ := call(t, "POST", base+"/api/v1/traces/query", body, nil)
	check("G7_08_deterministic_batch",
		st1 == 200 && st2 == 200 && string(b1) == string(b2),
		fmt.Sprintf("status=%d/%d equal=%v", st1, st2, string(b1) == string(b2)))

	// 09 批量条目与单查结果一致
	r := decodeB(b1)
	var one trace.Item
	sts, bs, _ := call(t, "GET", base+"/api/v1/traces/SF0001?detail=full", "", nil)
	_ = json.Unmarshal(bs, &one)
	bi := trace.Item{}
	for _, it := range r.Items {
		if it.TrackingID == "SF0001" {
			bi = it
		}
	}
	check("G7_09_batch_matches_single",
		sts == 200 && bi.TrackingID == one.TrackingID && bi.Carrier == one.Carrier &&
			bi.Status == one.Status && bi.StatusLabel == one.StatusLabel &&
			bi.UpdatedAt == one.UpdatedAt && len(bi.Events) == len(one.Events) && len(one.Events) > 0,
		fmt.Sprintf("batch=%+v single=%+v", bi, one))

	// 10 单查不存在的单号 -> 404
	st, b, _ = call(t, "GET", base+"/api/v1/traces/SF0987?detail=full", "", nil)
	e = decodeErr(b)
	check("G7_10_single_unknown_404", st == 404 && e.Error.Code == "NOT_FOUND",
		fmt.Sprintf("status=%d code=%s", st, e.Error.Code))
}

// ---------------------------------------------------------------------------

func TestSuite(t *testing.T) {
	groupG1(t)
	groupG2(t)
	groupG3(t)
	groupG4(t)
	groupG5(t)
	groupG6(t)
	groupG7(t)
	fmt.Printf("TOTAL %d/%d\n", nPass, nTotal)
}
