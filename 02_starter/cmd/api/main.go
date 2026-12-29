package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"example.com/tracequery/internal/trace"
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	addr := ":" + envOr("PORT", "8088")
	h := trace.NewHandler(trace.Config{
		Upstream:  envOr("UPSTREAM", "http://127.0.0.1:9090"),
		CacheTTL:  2 * time.Second,
		ChunkSize: 2,
		MaxBatch:  20,
		Timeout:   800 * time.Millisecond,
	})
	log.Printf("tracequery listening on %s (upstream %s)", addr, envOr("UPSTREAM", "http://127.0.0.1:9090"))
	if err := http.ListenAndServe(addr, h); err != nil {
		log.Fatal(err)
	}
}
