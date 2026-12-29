// Package trace 实现「轨迹查询服务」：混合批量与单次查询，对接上游轨迹网关。
//
// 关注点：部分失败降级（可用子集 + 缺失项标注）、逐项对账（上游返回项数 != 请求项数
// 时的差异账）、超时/5xx 重试封顶且不重试不可幂等操作、请求去重（批内重复 id 归一 +
// 并发相同查询合并）、缓存键随参数变化、幂等令牌重放不产生二次副作用。
package trace

import "time"

const (
	HeaderIdemKey = "Idempotency-Key"
	HeaderCache   = "X-Cache"
	HeaderReplay  = "Idempotent-Replay"

	DetailSummary = "summary"
	DetailFull    = "full"

	LangZH = "zh"
	LangEN = "en"

	DefaultMaxBatch  = 20
	DefaultChunkSize = 2

	// 缺失项原因（closed set）：都来自「上游没给，但请求要了」
	ReasonNotFound  = "NOT_FOUND"
	ReasonOmitted   = "UPSTREAM_OMITTED"
	ReasonUpstream  = "UPSTREAM_ERROR"
	ReasonTimeout   = "UPSTREAM_TIMEOUT"
	reasonBadArg    = "BAD_ARG"
	reasonBadDetail = "BAD_DETAIL"
	reasonBadLang   = "BAD_LANG"
)

// Event 是轨迹节点。
type Event struct {
	At   string `json:"at"`
	Code string `json:"code"`
	Text string `json:"text"`
}

// Item 是一条运单的轨迹。detail=summary 时 Events 由上游裁掉（omitempty 后 JSON 无该键）。
type Item struct {
	TrackingID  string  `json:"tracking_id"`
	Carrier     string  `json:"carrier"`
	Status      string  `json:"status"`
	StatusLabel string  `json:"status_label"`
	UpdatedAt   string  `json:"updated_at"`
	Events      []Event `json:"events,omitempty"`
}

// Missing 是一条请求要了但没拿到的运单。
type Missing struct {
	TrackingID string `json:"tracking_id"`
	Reason     string `json:"reason"`
}

// Reconciliation 是逐项对账差异账。
//
// 恒等式（balanced）：requested == returned + missing + duplicate_extra
// 恒等式（accounting）：upstream_items + upstream_rejected + upstream_omitted +
//
//	chunk_failed_ids == unique + extra_dropped
type Reconciliation struct {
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

type batchResponse struct {
	Status         string         `json:"status"`
	Degraded       bool           `json:"degraded"`
	Items          []Item         `json:"items"`
	Missing        []Missing      `json:"missing"`
	Duplicates     []string       `json:"duplicates"`
	Reconciliation Reconciliation `json:"reconciliation"`
}

// Receipt 是回执登记（写操作，非幂等上游 POST 的本地账）。
type Receipt struct {
	ReceiptID  string `json:"receipt_id"`
	TrackingID string `json:"tracking_id"`
	Key        string `json:"key"`
	Note       string `json:"note"`
	UpstreamID string `json:"upstream_id"`
	CreatedAt  string `json:"created_at"`
}

// RetryPolicy：Attempts 含首次调用；Base 为首个间隔，按 2 倍递增并以 Max 封顶。
type RetryPolicy struct {
	Attempts int
	Base     time.Duration
	Max      time.Duration
}

type Config struct {
	Upstream  string
	Retry     RetryPolicy
	CacheTTL  time.Duration
	ChunkSize int
	MaxBatch  int
	Timeout   time.Duration
}

type apiError struct {
	Status int
	Code   string
	Reason string
}

func (e *apiError) Error() string { return e.Code + ": " + e.Reason }
