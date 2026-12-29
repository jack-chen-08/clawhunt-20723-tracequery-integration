package trace

import (
	"context"
	"encoding/json"
	"net/http"
)

// fetchResult 是一次批量查询的上游侧原始结果，尚未与请求顺序对账。
type fetchResult struct {
	items         map[string]Item
	rejected      map[string]string // 上游明确拒绝（含 NOT_FOUND）
	failed        map[string]string // 整块失败（5xx / 超时）
	omitted       []string          // 上游既未返回也未拒绝：静默省略
	extra         []string          // 上游给了但没要
	upstreamItems int
	failedChunks  int
}

// normalizeIDs 去重（保留首次出现顺序）并列出重复出现的 id（按首次重复顺序，各列一次）。
func normalizeIDs(ids []string) (unique []string, dups []string) {
	seen := map[string]bool{}
	dupSeen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			if !dupSeen[id] {
				dups = append(dups, id)
				dupSeen[id] = true
			}
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	if dups == nil {
		dups = []string{}
	}
	return unique, dups
}

// fetchBatch 把 unique id 按 ChunkSize 分块调上游。块级失败只终止本块，
// 其余块照常返回——这是「部分失败仍给可用子集」的落点。
func (s *Server) fetchBatch(ctx context.Context, ids []string, detail, lang string) (fetchResult, *apiError) {
	res := fetchResult{
		items:    map[string]Item{},
		rejected: map[string]string{},
		failed:   map[string]string{},
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	for start := 0; start < len(ids); start += s.cfg.ChunkSize {
		end := start + s.cfg.ChunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		resp, aerr := s.upstreamBatch(ctx, chunk, detail, lang)
		if aerr != nil {
			res.failedChunks++
			reason := ReasonUpstream
			if aerr.Code == ReasonTimeout {
				reason = ReasonTimeout
			}
			for _, id := range chunk {
				res.failed[id] = reason
			}
			continue
		}
		for _, it := range resp.Items {
			res.upstreamItems++
			if !want[it.TrackingID] {
				res.extra = append(res.extra, it.TrackingID)
				continue
			}
			if _, dup := res.items[it.TrackingID]; dup {
				continue
			}
			res.items[it.TrackingID] = it
		}
		for _, rj := range resp.Rejected {
			if !want[rj.TrackingID] {
				continue
			}
			if _, ok := res.items[rj.TrackingID]; ok {
				continue
			}
			res.rejected[rj.TrackingID] = rj.Reason
		}
		for _, id := range chunk {
			if _, ok := res.items[id]; ok {
				continue
			}
			if _, ok := res.rejected[id]; ok {
				continue
			}
			res.omitted = append(res.omitted, id)
		}
	}
	return res, nil
}

func missingReason(res fetchResult, id string) string {
	if r, ok := res.rejected[id]; ok {
		if r == "" {
			return ReasonNotFound
		}
		return r
	}
	if r, ok := res.failed[id]; ok {
		return r
	}
	return ReasonOmitted
}

// assemble 按请求顺序产出可用子集 + 缺失项 + 差异账。
func assemble(reqIDs, unique, dups []string, res fetchResult) batchResponse {
	if dups == nil {
		dups = []string{}
	}
	resp := batchResponse{
		Status:     "ok",
		Items:      []Item{},
		Missing:    []Missing{},
		Duplicates: dups,
	}
	for _, id := range unique {
		if it, ok := res.items[id]; ok {
			resp.Items = append(resp.Items, it)
			continue
		}
		resp.Missing = append(resp.Missing, Missing{TrackingID: id, Reason: missingReason(res, id)})
	}
	resp.Degraded = len(resp.Missing) > 0
	if resp.Degraded {
		resp.Status = "degraded"
	}
	rec := Reconciliation{
		Requested:        len(reqIDs),
		Unique:           len(unique),
		DuplicateExtra:   len(reqIDs) - len(unique),
		UpstreamItems:    res.upstreamItems,
		UpstreamRejected: len(res.rejected),
		UpstreamOmitted:  len(res.omitted),
		ChunkFailedIDs:   len(res.failed),
		Returned:         len(resp.Items),
		Missing:          len(resp.Missing),
		ExtraDropped:     len(res.extra),
	}
	rec.Balanced = rec.Requested == rec.Returned+rec.Missing+rec.DuplicateExtra
	resp.Reconciliation = rec
	return resp
}

type batchRequest struct {
	TrackingIDs []string `json:"tracking_ids"`
	Detail      string   `json:"detail"`
	Lang        string   `json:"lang"`
}

func (s *Server) handleBatch(w http.ResponseWriter, r *http.Request) {
	var req batchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, &apiError{http.StatusBadRequest, "BAD_JSON", "request body must be JSON"})
		return
	}
	if len(req.TrackingIDs) == 0 {
		writeErr(w, &apiError{http.StatusBadRequest, "EMPTY_BATCH", "tracking_ids must not be empty"})
		return
	}
	if len(req.TrackingIDs) > s.cfg.MaxBatch {
		writeErr(w, &apiError{http.StatusRequestEntityTooLarge, "BATCH_TOO_LARGE",
			"at most 20 ids per batch"})
		return
	}
	detail, aerr := normalizeDetail(req.Detail)
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	lang, aerr := normalizeLang(req.Lang)
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	for _, id := range req.TrackingIDs {
		if !validTrackingID(id) {
			writeErr(w, &apiError{http.StatusBadRequest, "BAD_ARG", "invalid tracking_id: " + id})
			return
		}
	}
	unique, dups := normalizeIDs(req.TrackingIDs)
	res, aerr := s.fetchBatch(r.Context(), unique, detail, lang)
	if aerr != nil {
		writeErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusOK, assemble(req.TrackingIDs, unique, dups, res))
}

func normalizeDetail(raw string) (string, *apiError) {
	switch raw {
	case "":
		return DetailFull, nil
	case DetailSummary, DetailFull:
		return raw, nil
	}
	return "", &apiError{http.StatusBadRequest, reasonBadDetail, "detail must be summary or full: " + raw}
}

func normalizeLang(raw string) (string, *apiError) {
	switch raw {
	case "":
		return LangZH, nil
	case LangZH, LangEN:
		return raw, nil
	}
	return "", &apiError{http.StatusBadRequest, reasonBadLang, "lang must be zh or en: " + raw}
}

// validTrackingID：2 位大写字母 + 4 位数字，例如 SF0001。
func validTrackingID(id string) bool {
	if len(id) != 6 {
		return false
	}
	for i := 0; i < 2; i++ {
		if id[i] < 'A' || id[i] > 'Z' {
			return false
		}
	}
	for i := 2; i < 6; i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}
