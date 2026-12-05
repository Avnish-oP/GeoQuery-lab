package experiments

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type point struct {
	Longitude float64 `json:"longitude"`
	Latitude  float64 `json:"latitude"`
}

type nearestSearch struct {
	point
	K int `json:"k"`
}

type neighbor struct {
	ID        int64   `json:"id,string"`
	VesselID  int64   `json:"vessel_id,string"`
	Distance  float64 `json:"distance_meters"`
	ExactRank int     `json:"exact_rank,omitempty"`
}

type agreement struct {
	Overlap   int `json:"overlap"`
	SameRank  int `json:"same_rank"`
	ExactSize int `json:"exact_size"`
}

type nearestRun struct {
	Strategy  string          `json:"strategy"`
	SQL       string          `json:"sql"`
	Latency   float64         `json:"latency_ms"`
	Plan      json.RawMessage `json:"plan"`
	Neighbors []neighbor      `json:"neighbors"`
	Rows      int             `json:"rows_returned"`
	Agreement agreement       `json:"agreement"`
}

type nearestResult struct {
	nearestSearch
	Center       string       `json:"center"`
	IndexCreated bool         `json:"index_created"`
	Runs         []nearestRun `json:"runs"`
}

func compareNeighbors(ctx context.Context, pool *pgxpool.Pool, search nearestSearch) (nearestResult, error) {
	created, err := ensureSpatialIndex(ctx, pool)
	if err != nil {
		return nearestResult{}, fmt.Errorf("prepare GiST index: %w", err)
	}
	output := nearestResult{nearestSearch: search, Center: geographyPoint(search.point), IndexCreated: created, Runs: []nearestRun{
		{Strategy: "exact", SQL: benchmarkQueries["nearest_exact"]},
		{Strategy: "knn", SQL: benchmarkQueries["nearest_knn"]},
		{Strategy: "reranked", SQL: benchmarkQueries["nearest_reranked"]},
	}}
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		// Time the real queries before any instrumentation. All runs see the same data snapshot.
		for i := range output.Runs {
			run := &output.Runs[i]
			start := time.Now()
			rows, err := tx.Query(ctx, run.SQL, pgx.QueryExecModeExec, output.Center, int64(search.K))
			if err != nil {
				return fmt.Errorf("run %s: %w", run.Strategy, err)
			}
			run.Neighbors, err = pgx.AppendRows(make([]neighbor, 0, search.K), rows, pgx.RowToStructByPos[neighbor])
			if err != nil {
				return fmt.Errorf("read %s results: %w", run.Strategy, err)
			}
			run.Latency = float64(time.Since(start)) / float64(time.Millisecond)
			run.Rows = len(run.Neighbors)
		}

		exact := output.Runs[0].Neighbors
		for i := range output.Runs {
			run := &output.Runs[i]
			run.Agreement = rankAgainstExact(exact, run.Neighbors)
			var err error
			run.Plan, _, err = explainQuery(ctx, tx, run.SQL, output.Center, int64(search.K))
			if err != nil {
				return fmt.Errorf("explain %s: %w", run.Strategy, err)
			}
		}
		// Limit the browser preview after agreement has used the complete rankings.
		for i := range output.Runs {
			run := &output.Runs[i]
			run.Neighbors = run.Neighbors[:min(sampleLimit, len(run.Neighbors))]
		}
		return nil
	})
	return output, err
}

func rankAgainstExact(exact, result []neighbor) agreement {
	positions := make(map[int64]int, len(exact))
	for rank, row := range exact {
		positions[row.ID] = rank
	}
	stats := agreement{ExactSize: len(exact)}
	for rank, row := range result {
		if exactRank, found := positions[row.ID]; found {
			result[rank].ExactRank = exactRank + 1
			stats.Overlap++
			if rank == exactRank {
				stats.SameRank++
			}
		}
	}
	return stats
}
