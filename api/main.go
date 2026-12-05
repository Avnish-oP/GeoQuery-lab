package main

import (
	"context"
	"embed"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"time"

	"geoquery-lab/api/db"
	"geoquery-lab/api/experiments"
)

//go:embed web
var webFiles embed.FS

func withFrontend(api http.Handler) http.Handler {
	assets, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	mux.Handle("/", http.FileServerFS(assets))
	return mux
}

func main() {
	pool, err := db.Open(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	address := os.Getenv("API_ADDR")
	if address == "" {
		address = "127.0.0.1:8080"
	}
	api := experiments.Handler(pool)
	if os.Getenv("GEOQUERY_BENCHMARK_API") == "1" {
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/benchmark-query", experiments.BenchmarkHandler(pool))
		mux.HandleFunc("GET /api/benchmark-ready", func(w http.ResponseWriter, r *http.Request) {
			var schema string
			if err := pool.QueryRow(r.Context(), "SELECT current_schema()").Scan(&schema); err != nil {
				http.Error(w, "database unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, schema)
		})
		mux.Handle("/", api)
		api = mux
	}
	server := &http.Server{
		Addr:              address,
		Handler:           withFrontend(api),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      5*time.Minute + 30*time.Second,
	}
	log.Printf("GeoQuery API listening on %s", address)
	log.Fatal(server.ListenAndServe())
}
