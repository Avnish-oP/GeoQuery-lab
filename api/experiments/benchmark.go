package experiments

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed benchmark_queries.json
var benchmarkSQL []byte

var benchmarkQueries = func() map[string]string {
	var queries map[string]string
	if err := json.Unmarshal(benchmarkSQL, &queries); err != nil {
		panic(err)
	}
	return queries
}()

// BenchmarkHandler exposes a compact EXPLAIN response for the benchmark runner.
func BenchmarkHandler(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		input := struct {
			spaceTimeQuery
			QueryType string `json:"query_type"`
			K         int64  `json:"k"`
		}{}
		if !readSearch(w, r, &input) {
			return
		}
		if !validCenter(input.Longitude, input.Latitude) || input.Radius < 0 {
			writeError(w, http.StatusBadRequest, "invalid coordinates or radius_meters")
			return
		}
		center := geographyPoint(input.point)
		var args []any
		switch input.QueryType {
		case "radius":
			args = []any{center, input.Radius}
		case "spatiotemporal":
			if input.StartAt == nil || input.EndAt == nil || !input.StartAt.Before(*input.EndAt) {
				writeError(w, http.StatusBadRequest, "provide start_at before end_at")
				return
			}
			args = []any{*input.StartAt, *input.EndAt, center, input.Radius}
		case "nearest_exact", "nearest_knn", "nearest_reranked":
			if input.K < 1 || input.K > 1000 {
				writeError(w, http.StatusBadRequest, "k must be between 1 and 1000")
				return
			}
			args = []any{center, input.K}
		default:
			writeError(w, http.StatusBadRequest, "unknown query_type")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		plan, matched, err := explainQuery(ctx, pool, benchmarkQueries[input.QueryType], args...)
		writeExperiment(w, ctx, "benchmark query", struct {
			Rows int64           `json:"rows_returned"`
			Plan json.RawMessage `json:"plan"`
		}{Rows: matched, Plan: plan}, err)
	}
}
