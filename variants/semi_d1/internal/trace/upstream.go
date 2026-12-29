package trace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

func backoffDelay(p RetryPolicy, attempt int) time.Duration {
	d := p.Base
	for i := 1; i < attempt; i++ {
		d *= 2
	}
	if p.Max > 0 && d > p.Max {
		d = p.Max
	}
	return d
}

func isTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne interface{ Timeout() bool }
	return errors.As(err, &ne) && ne.Timeout()
}

type callOutcome struct {
	body   []byte
	status int
}

// doWithRetry 执行一次上游调用。
//
// retryable=true 的读操作：5xx / 网络错误 / 超时按指数退避重试，次数以 Retry.Attempts 封顶；
// 4xx 立刻返回、不重试。retryable=false 的写操作（回执登记）：只尝试一次，
// 即便 5xx 或超时也不重放——上游没有幂等令牌可用，重放会造成二次副作用。
func (s *Server) doWithRetry(ctx context.Context, retryable bool, build func() (*http.Request, error)) (*callOutcome, *apiError) {
	attempts := s.cfg.Retry.Attempts
	if !retryable {
		attempts = 1
	}
	if attempts < 1 {
		attempts = 1
	}
	client := &http.Client{Timeout: s.cfg.Timeout}
	var last *apiError
	for i := 1; i <= attempts; i++ {
		req, err := build()
		if err != nil {
			return nil, &apiError{http.StatusInternalServerError, "BAD_UPSTREAM_REQUEST", err.Error()}
		}
		resp, err := client.Do(req.WithContext(ctx))
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			switch {
			case resp.StatusCode >= 200 && resp.StatusCode < 300:
				return &callOutcome{body: body, status: resp.StatusCode}, nil
			case resp.StatusCode == http.StatusNotFound:
				return nil, &apiError{http.StatusNotFound, ReasonNotFound, "upstream says the shipment does not exist"}
			case resp.StatusCode >= 400 && resp.StatusCode < 500:
				return nil, &apiError{resp.StatusCode, "UPSTREAM_REJECTED",
					fmt.Sprintf("upstream status %d", resp.StatusCode)}
			}
			last = &apiError{http.StatusBadGateway, "UPSTREAM_UNAVAILABLE",
				fmt.Sprintf("upstream status %d after %d attempt(s)", resp.StatusCode, attempts)}
		} else if isTimeout(err) {
			last = &apiError{http.StatusGatewayTimeout, ReasonTimeout,
				fmt.Sprintf("upstream timeout after %d attempt(s)", attempts)}
		} else {
			last = &apiError{http.StatusBadGateway, "UPSTREAM_UNAVAILABLE",
				fmt.Sprintf("upstream error after %d attempt(s): %v", attempts, err)}
		}
		if i < attempts {
			select {
			case <-ctx.Done():
				return nil, last
			case <-time.After(backoffDelay(s.cfg.Retry, i)):
			}
		}
	}
	return nil, last
}

type upBatchResp struct {
	Items    []Item       `json:"items"`
	Rejected []upRejected `json:"rejected"`
}

type upRejected struct {
	TrackingID string `json:"tracking_id"`
	Reason     string `json:"reason"`
}

// upstreamBatch 是幂等读（查询），可重试。
func (s *Server) upstreamBatch(ctx context.Context, ids []string, detail, lang string) (*upBatchResp, *apiError) {
	payload, err := json.Marshal(map[string]any{"ids": ids, "detail": detail, "lang": lang})
	if err != nil {
		return nil, &apiError{http.StatusInternalServerError, "INTERNAL", "marshal request"}
	}
	out, aerr := s.doWithRetry(ctx, true, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost, s.cfg.Upstream+"/trajectory/batch", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if aerr != nil {
		return nil, aerr
	}
	var resp upBatchResp
	if err := json.Unmarshal(out.body, &resp); err != nil {
		return nil, &apiError{http.StatusBadGateway, "UPSTREAM_BAD_BODY", err.Error()}
	}
	return &resp, nil
}

// upstreamSingle 是幂等读（单查），可重试。
func (s *Server) upstreamSingle(ctx context.Context, id, detail, lang string) ([]byte, *apiError) {
	// D1: 单查也不把 detail 透传给上游（恒发 full）
	detail = DetailFull
	target := fmt.Sprintf("%s/trajectory/%s?detail=%s&lang=%s",
		s.cfg.Upstream, url.PathEscape(id), url.QueryEscape(detail), url.QueryEscape(lang))
	out, aerr := s.doWithRetry(ctx, true, func() (*http.Request, error) {
		return http.NewRequest(http.MethodGet, target, nil)
	})
	if aerr != nil {
		return nil, aerr
	}
	return out.body, nil
}

// upstreamReceipt 是非幂等写，绝不可重试。
func (s *Server) upstreamReceipt(ctx context.Context, id, note string) (string, *apiError) {
	payload, err := json.Marshal(map[string]any{"note": note})
	if err != nil {
		return "", &apiError{http.StatusInternalServerError, "INTERNAL", "marshal request"}
	}
	out, aerr := s.doWithRetry(ctx, false, func() (*http.Request, error) {
		req, err := http.NewRequest(http.MethodPost,
			s.cfg.Upstream+"/trajectory/"+url.PathEscape(id)+"/receipt", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
	if aerr != nil {
		return "", aerr
	}
	var resp struct {
		ReceiptID string `json:"receipt_id"`
	}
	if err := json.Unmarshal(out.body, &resp); err != nil {
		return "", &apiError{http.StatusBadGateway, "UPSTREAM_BAD_BODY", err.Error()}
	}
	return resp.ReceiptID, nil
}
