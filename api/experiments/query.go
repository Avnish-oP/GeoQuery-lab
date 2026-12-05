package experiments

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	queryPrefix = "SELECT id, vessel_id\nFROM vessel_positions\nWHERE "
	queryCenter = "ST_SetSRID(ST_MakePoint($1, $2), 4326)::geography"
	distanceSQL = queryPrefix + "ST_Distance(position, " + queryCenter + ") <= $3::double precision"
	withinSQL   = queryPrefix + "ST_DWithin(position, " + queryCenter + ", $3::double precision)"
	sampleLimit = 100
)

type search struct {
	Strategy     string  `json:"strategy"`
	Longitude    float64 `json:"longitude"`
	Latitude     float64 `json:"latitude"`
	RadiusMeters float64 `json:"radius_meters"`
}

type match struct {
	ID       int64 `json:"id"`
	VesselID int64 `json:"vessel_id"`
}

type result struct {
	search
	SQL          string          `json:"sql"`
	IndexCreated bool            `json:"index_created"`
	MatchedRows  int64           `json:"matched_rows"`
	Plan         json.RawMessage `json:"plan"`
	Sample       []match         `json:"sample"`
}

func run(ctx context.Context, pool *pgxpool.Pool, input search) (result, error) {
	output := result{search: input, SQL: withinSQL, Sample: make([]match, 0, sampleLimit)}
	if input.Strategy == "A" {
		output.SQL = distanceSQL
	}
	if input.Strategy == "C" {
		created, err := ensureSpatialIndex(ctx, pool)
		if err != nil {
			return result{}, fmt.Errorf("prepare GiST index: %w", err)
		}
		output.IndexCreated = created
	}

	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if input.Strategy != "C" {
			// Keep sequential-scan baselines available after C creates its index.
			if _, err := tx.Exec(ctx, `
				SET LOCAL enable_indexscan = off;
				SET LOCAL enable_bitmapscan = off;
			`); err != nil {
				return fmt.Errorf("configure baseline scan: %w", err)
			}
		}

		plan, matchedRows, err := explainQuery(ctx, tx, output.SQL, input.Longitude, input.Latitude, input.RadiusMeters)
		if err != nil {
			return err
		}
		output.Plan = plan
		output.MatchedRows = matchedRows
		if matchedRows == 0 {
			return nil
		}

		// Fetch a bounded preview separately so LIMIT doesn't change the measured plan.
		rows, err := tx.Query(ctx, output.SQL+"\nLIMIT $4", pgx.QueryExecModeExec,
			input.Longitude, input.Latitude, input.RadiusMeters, int64(sampleLimit))
		if err != nil {
			return fmt.Errorf("query result sample: %w", err)
		}
		output.Sample, err = pgx.AppendRows(output.Sample, rows, pgx.RowToStructByPos[match])
		if err != nil {
			return fmt.Errorf("read result sample: %w", err)
		}
		return nil
	})
	return output, err
}

func explainQuery(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, query string, args ...any) (json.RawMessage, int64, error) {
	var explain []byte
	if err := db.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, SETTINGS, FORMAT JSON) "+query,
		append([]any{pgx.QueryExecModeExec}, args...)...).Scan(&explain); err != nil {
		return nil, 0, fmt.Errorf("execute EXPLAIN: %w", err)
	}
	return readPlan(explain)
}

func readPlan(explain []byte) (json.RawMessage, int64, error) {
	var documents []json.RawMessage
	if err := json.Unmarshal(explain, &documents); err != nil {
		return nil, 0, fmt.Errorf("decode PostgreSQL explain output: %w", err)
	}
	if len(documents) != 1 {
		return nil, 0, fmt.Errorf("expected one PostgreSQL explain document, got %d", len(documents))
	}
	var document struct {
		Plan struct {
			ActualRows *float64 `json:"Actual Rows"`
		} `json:"Plan"`
	}
	if err := json.Unmarshal(documents[0], &document); err != nil {
		return nil, 0, fmt.Errorf("read PostgreSQL plan row count: %w", err)
	}
	if document.Plan.ActualRows == nil {
		return nil, 0, fmt.Errorf("PostgreSQL plan is missing its actual row count")
	}
	// The top-level SELECT runs once, even when child nodes report fractional averages.
	return documents[0], int64(*document.Plan.ActualRows), nil
}

func ensureSpatialIndex(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var created bool
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Multiple C requests must not try to create the same index at once.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock('vessel_positions'::regclass::oid::bigint)`); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('idx_positions_spatial') IS NOT NULL`).Scan(&exists); err != nil || exists {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE INDEX idx_positions_spatial ON vessel_positions USING GIST (position)`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `ANALYZE vessel_positions`); err != nil {
			return err
		}
		created = true
		return nil
	})
	return created, err
}
