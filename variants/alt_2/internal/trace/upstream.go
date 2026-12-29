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

// alt_2：把重试拆成「attemptLoop + 分类裁决」两个函数，退避用递增变量算；
// 语义与参考解一致：读操作 5xx/网络/超时按指数退避重试且次数封顶，4xx 不重试，
// 写操作（回执）只尝试一次。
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

func (s *Server) doWithRetry(ctx context.Context, retryable bool, build func() (*http.Request, error)) (*callOutcome, *apiError) {
	budget := s.cfg.Retry.Attempts
	if !retryable {
		budget = 1
	}
	if budget < 1 {
		budget = 1
	}
	return s.attemptLoop(ctx, budget, build)
}

func (s *Server) attemptLoop(ctx context.Context, budget int, build func() (*http.Request, error)) (*callOutcome, *apiError) {
	client := &http.Client{Timeout: s.cfg.Timeout}
	delay := s.cfg.Retry.Base
	if delay <= 0 {
		delay = 10 * time.Millisecond
	}
	var last *apiError
	for attempt := 1; attempt <= budget; attempt++ {
		req, err := build()
		if err != nil {
			return nil, &apiError{http.StatusInternalServerError, "BAD_UPSTREAM_REQUEST", err.Error()}
		}
		resp, err := client.Do(req.WithContext(ctx))
		switch {
		case err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300:
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return &callOutcome{body: body, status: resp.StatusCode}, nil
		case err == nil && resp.StatusCode == http.StatusNotFound:
			resp.Body.Close()
			return nil, &apiError{http.StatusNotFound, ReasonNotFound, "upstream says the shipment does not exist"}
		case err == nil && resp.StatusCode >= 400 && resp.StatusCode < 500:
			resp.Body.Close()
			return nil, &apiError{resp.StatusCode, "UPSTREAM_REJECTED",
				fmt.Sprintf("upstream status %d", resp.StatusCode)}
		case err == nil:
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			last = &apiError{http.StatusBadGateway, "UPSTREAM_UNAVAILABLE",
				fmt.Sprintf("upstream status %d after %d attempt(s)", resp.StatusCode, budget)}
		case isTimeout(err):
			last = &apiError{http.StatusGatewayTimeout, ReasonTimeout,
				fmt.Sprintf("upstream timeout after %d attempt(s)", budget)}
		default:
			last = &apiError{http.StatusBadGateway, "UPSTREAM_UNAVAILABLE",
				fmt.Sprintf("upstream error after %d attempt(s): %v", budget, err)}
		}
		if attempt == budget {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, last
		case <-timer.C:
		}
		next := delay * 2
		if s.cfg.Retry.Max > 0 && next > s.cfg.Retry.Max {
			next = s.cfg.Retry.Max
		}
		delay = next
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
