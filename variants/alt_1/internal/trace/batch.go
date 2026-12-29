package trace

import (
	"context"
	"encoding/json"
	"net/http"
)

// alt_1：批量编排换一种写法——块边界先算成区间表，命中归集交给 fetchResult 的方法，
// 对账数字由 ledgerOf 单独算。对外契约（字段、顺序、语义）与参考解完全一致。
type fetchResult struct {
	items         map[string]Item
	rejected      map[string]string
	failed        map[string]string
	omitted       []string
	extra         []string
	upstreamItems int
	failedChunks  int
}

func newFetchResult() fetchResult {
	return fetchResult{
		items:    make(map[string]Item),
		rejected: make(map[string]string),
		failed:   make(map[string]string),
	}
}

// chunkBounds 把 n 个 id 按 size 切成若干 [start,end) 区间。
func chunkBounds(n, size int) [][2]int {
	if size < 1 {
		size = 1
	}
	var bounds [][2]int
	for lo := 0; lo < n; lo += size {
		hi := lo + size
		if hi > n {
			hi = n
		}
		bounds = append(bounds, [2]int{lo, hi})
	}
	return bounds
}

func normalizeIDs(ids []string) (unique []string, dups []string) {
	first := make(map[string]int, len(ids))
	repeated := make(map[string]bool)
	for i, id := range ids {
		if _, ok := first[id]; ok {
			if !repeated[id] {
				repeated[id] = true
				dups = append(dups, id)
			}
			continue
		}
		first[id] = i
		unique = append(unique, id)
	}
	if dups == nil {
		dups = []string{}
	}
	return unique, dups
}

func (r *fetchResult) collect(resp *upBatchResp, want map[string]bool, chunk []string) {
	for _, it := range resp.Items {
		r.upstreamItems++
		if !want[it.TrackingID] {
			r.extra = append(r.extra, it.TrackingID)
			continue
		}
		if _, seen := r.items[it.TrackingID]; seen {
			continue
		}
		r.items[it.TrackingID] = it
	}
	for _, rj := range resp.Rejected {
		if !want[rj.TrackingID] {
			continue
		}
		if _, have := r.items[rj.TrackingID]; have {
			continue
		}
		r.rejected[rj.TrackingID] = rj.Reason
	}
	for _, id := range chunk {
		if _, ok := r.items[id]; ok {
			continue
		}
		if _, ok := r.rejected[id]; ok {
			continue
		}
		r.omitted = append(r.omitted, id)
	}
}

func (s *Server) fetchBatch(ctx context.Context, ids []string, detail, lang string) (fetchResult, *apiError) {
	res := newFetchResult()
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	for _, b := range chunkBounds(len(ids), s.cfg.ChunkSize) {
		chunk := ids[b[0]:b[1]]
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
		res.collect(resp, want, chunk)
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

func ledgerOf(reqIDs, unique []string, resp batchResponse, res fetchResult) Reconciliation {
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
	return rec
}

func assemble(reqIDs, unique, dups []string, res fetchResult) batchResponse {
	resp := batchResponse{
		Status:     "ok",
		Items:      []Item{},
		Missing:    []Missing{},
		Duplicates: dups,
	}
	if resp.Duplicates == nil {
		resp.Duplicates = []string{}
	}
	for i := 0; i < len(unique); i++ {
		id := unique[i]
		if it, ok := res.items[id]; ok {
			resp.Items = append(resp.Items, it)
			continue
		}
		resp.Missing = append(resp.Missing, Missing{TrackingID: id, Reason: missingReason(res, id)})
	}
	if len(resp.Missing) > 0 {
		resp.Degraded = true
		resp.Status = "degraded"
	}
	resp.Reconciliation = ledgerOf(reqIDs, unique, resp, res)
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
		writeErr(w, &apiError{http.StatusRequestEntityTooLarge, "BATCH_TOO_LARGE", "at most 20 ids per batch"})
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
