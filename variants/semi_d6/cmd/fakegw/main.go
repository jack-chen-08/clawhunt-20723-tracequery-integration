// fakegw 是「上游轨迹网关」的本地替身：让 starter 在没有外网、没有真网关的
// 机器上也能独立启动、稳定复现。
//
// 用法：
//
//	go run ./cmd/fakegw            # 监听 :9090
//	FAKE_FAIL_IDS=SF0003,SF0004 go run ./cmd/fakegw   # 让含这些 id 的上游调用返回 503
//
// 协议：
//
//	POST /trajectory/batch  {"ids":["SF0001"],"detail":"full|summary","lang":"zh|en"}
//	     -> 200 {"items":[...],"rejected":[{"tracking_id":"..","reason":"NOT_FOUND"}]}
//	GET  /trajectory/{id}?detail=&lang=
//	     -> 200 item | 404 {"error":{"code":"NOT_FOUND"}}
//	POST /trajectory/{id}/receipt  {"note":".."}
//	     -> 201 {"receipt_id":"UP-RCP-000001"}   （非幂等：每次调用都新建）
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
)

type event struct {
	At   string `json:"at"`
	Code string `json:"code"`
	Text string `json:"text"`
}

type item struct {
	TrackingID  string  `json:"tracking_id"`
	Carrier     string  `json:"carrier"`
	Status      string  `json:"status"`
	StatusLabel string  `json:"status_label"`
	UpdatedAt   string  `json:"updated_at"`
	Events      []event `json:"events,omitempty"`
}

var statuses = []struct{ code, zh, en string }{
	{"picked_up", "已揽收", "Picked up"},
	{"in_transit", "运输中", "In transit"},
	{"out_for_delivery", "派送中", "Out for delivery"},
	{"delivered", "已签收", "Delivered"},
}

func baseItem(id string) (item, bool) {
	var n int
	if _, err := fmt.Sscanf(id, "SF%04d", &n); err != nil || n < 1 || n > 30 {
		return item{}, false
	}
	st := statuses[n%len(statuses)]
	return item{
		TrackingID:  id,
		Carrier:     "SF",
		Status:      st.code,
		StatusLabel: st.zh,
		UpdatedAt:   fmt.Sprintf("2026-12-2%dT%02d:00:00Z", n%8, n%12),
		Events: []event{
			{At: fmt.Sprintf("2026-12-2%dT%02d:05:00Z", n%8, n%12), Code: "PICKED", Text: "已揽收: 深圳南山"},
			{At: fmt.Sprintf("2026-12-2%dT%02d:30:00Z", n%8, n%12), Code: "ARRIVED", Text: "到达中转场: 广州"},
			{At: fmt.Sprintf("2026-12-2%dT%02d:55:00Z", n%8, n%12), Code: st.code, Text: st.zh},
		},
	}, true
}

func localize(it item, lang, detail string) item {
	st := statuses[0]
	for _, s := range statuses {
		if s.code == it.Status {
			st = s
		}
	}
	if lang == "en" {
		it.StatusLabel = st.en
		for i := range it.Events {
			it.Events[i].Text = it.Status + " / " + it.Events[i].Code
		}
	}
	if detail != "full" {
		it.Events = nil
	}
	return it
}

func main() {
	addr := ":" + envOr("PORT", "9090")
	failIDs := map[string]bool{}
	for _, id := range strings.Split(envOr("FAKE_FAIL_IDS", ""), ",") {
		if id = strings.TrimSpace(id); id != "" {
			failIDs[id] = true
		}
	}
	var mu sync.Mutex
	var receipts []string

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/trajectory/batch", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			IDs    []string `json:"ids"`
			Detail string   `json:"detail"`
			Lang   string   `json:"lang"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.Detail == "" {
			req.Detail = "full"
		}
		if req.Lang == "" {
			req.Lang = "zh"
		}
		for _, id := range req.IDs {
			if failIDs[id] {
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprintln(w, "gateway busy")
				return
			}
		}
		resp := struct {
			Items    []item `json:"items"`
			Rejected []struct {
				TrackingID string `json:"tracking_id"`
				Reason     string `json:"reason"`
			} `json:"rejected"`
		}{Items: []item{}}
		for _, id := range req.IDs {
			it, ok := baseItem(id)
			if !ok {
				resp.Rejected = append(resp.Rejected, struct {
					TrackingID string `json:"tracking_id"`
					Reason     string `json:"reason"`
				}{id, "NOT_FOUND"})
				continue
			}
			resp.Items = append(resp.Items, localize(it, req.Lang, req.Detail))
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/trajectory/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/trajectory/")
		if strings.HasSuffix(rest, "/receipt") {
			id := strings.TrimSuffix(rest, "/receipt")
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if failIDs[id] {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			mu.Lock()
			receipts = append(receipts, id)
			n := len(receipts)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]string{"receipt_id": fmt.Sprintf("UP-RCP-%06d", n)})
			return
		}
		id := rest
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if failIDs[id] {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		it, ok := baseItem(id)
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{
				"code": "NOT_FOUND", "reason": "no such shipment"}})
			return
		}
		detail := r.URL.Query().Get("detail")
		if detail == "" {
			detail = "full"
		}
		lang := r.URL.Query().Get("lang")
		if lang == "" {
			lang = "zh"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(localize(it, lang, detail))
	})
	log.Printf("fakegw listening on %s (fail ids: %d)", addr, len(failIDs))
	log.Fatal(http.ListenAndServe(addr, mux))
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
