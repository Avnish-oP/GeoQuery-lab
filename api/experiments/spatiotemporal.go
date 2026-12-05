package experiments

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	periodFilter         = "recorded_at >= $1::timestamptz AND recorded_at < $2::timestamptz"
	spatialFilter        = "ST_DWithin(position, $3::geography, $4::double precision)"
	spaceTimeSampleLimit = 20
)

var errEmptyVesselPositions = errors.New("vessel_positions is empty. Seed the database before running this benchmark.")

type spaceTimeSearch struct {
	point
	StartAt *time.Time `json:"start_at,omitempty"`
	Radii   []float64  `json:"radii_meters"`
}

type spaceTimeQuery struct {
	point
	StartAt *time.Time `json:"start_at"`
	EndAt   *time.Time `json:"end_at"`
	Radius  float64    `json:"radius_meters"`
}

type timedPosition struct {
	ID         int64     `json:"id,string"`
	VesselID   int64     `json:"vessel_id,string"`
	RecordedAt time.Time `json:"recorded_at"`
}

type spaceTimePlan struct {
	Configuration string          `json:"configuration"`
	MatchedRows   int64           `json:"matched_rows"`
	Plan          json.RawMessage `json:"plan"`
}

type workload struct {
	EndAt         time.Time       `json:"end_at"`
	WindowHours   int             `json:"window_hours"`
	Radius        float64         `json:"radius_meters"`
	TimeOnlyRows  int64           `json:"time_only_rows"`
	SpaceOnlyRows int64           `json:"space_only_rows"`
	Runs          []spaceTimePlan `json:"runs"`
	Sample        []timedPosition `json:"sample"`
}

type spaceTimeResult struct {
	point
	StartAt   time.Time  `json:"start_at"`
	Center    string     `json:"center"`
	TotalRows int64      `json:"total_rows"`
	SQL       string     `json:"sql"`
	Workloads []workload `json:"workloads"`
}

func spaceTimeSQL(table string) string {
	return "SELECT id, vessel_id, recorded_at\nFROM " + table + "\nWHERE " + periodFilter + "\n  AND " + spatialFilter
}

func geographyPoint(center point) string {
	return fmt.Sprintf("SRID=4326;POINT(%g %g)", center.Longitude, center.Latitude)
}

func benchmarkSpaceTime(ctx context.Context, pool *pgxpool.Pool, input spaceTimeSearch) (spaceTimeResult, error) {
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return spaceTimeResult{}, err
	}
	name := fmt.Sprintf("geoquery_bench_%x", nonce)
	schema := pgx.Identifier{name}.Sanitize()
	table := pgx.Identifier{name, "vessel_positions"}.Sanitize()
	spatialIndex := pgx.Identifier{name, "idx_positions_spatial"}.Sanitize()
	output := spaceTimeResult{
		point:  input.point,
		Center: geographyPoint(input.point),
		SQL:    spaceTimeSQL("vessel_positions"),
	}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "CREATE UNLOGGED TABLE "+table+" (LIKE vessel_positions, PRIMARY KEY (id))"); err != nil {
			return err
		}
		const fields = " (id, vessel_id, position, recorded_at, speed, heading)"
		copied, err := tx.Exec(ctx, "INSERT INTO "+table+fields+" SELECT id, vessel_id, position, recorded_at, speed, heading FROM vessel_positions")
		if err != nil {
			return err
		}
		output.TotalRows = copied.RowsAffected()
		if output.TotalRows == 0 {
			return errEmptyVesselPositions
		}
		if input.StartAt == nil {
			if err := tx.QueryRow(ctx, "SELECT min(recorded_at) FROM "+table).Scan(&output.StartAt); err != nil {
				return err
			}
			output.StartAt = output.StartAt.UTC().Truncate(time.Hour)
		} else {
			output.StartAt = input.StartAt.UTC()
		}
		_, err = tx.Exec(ctx, "ANALYZE "+table)
		return err
	})
	if err != nil {
		return spaceTimeResult{}, fmt.Errorf("prepare benchmark snapshot: %w", err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanup, "DROP TABLE "+table+"; DROP SCHEMA "+schema); err != nil {
			log.Printf("clean up benchmark schema %s: %v", schema, err)
		}
	}()

	for _, hours := range []int{1, 24, 168, 720} {
		end := output.StartAt.Add(time.Duration(hours) * time.Hour)
		for _, radius := range input.Radii {
			output.Workloads = append(output.Workloads, workload{EndAt: end, WindowHours: hours, Radius: radius})
		}
	}
	query := spaceTimeSQL(table)
	// Running D before C lets each index be built once. The benchmark copy has its own indexes.
	for _, phase := range []struct{ name, ddl string }{
		{name: "A"},
		{name: "B", ddl: "CREATE INDEX idx_positions_spatial ON " + table + " USING GIST (position)"},
		{name: "D", ddl: "CREATE INDEX idx_positions_time ON " + table + " (recorded_at)"},
		{name: "C", ddl: "DROP INDEX " + spatialIndex},
	} {
		if phase.ddl != "" {
			if _, err := pool.Exec(ctx, phase.ddl); err != nil {
				return spaceTimeResult{}, fmt.Errorf("configure indexes for %s: %w", phase.name, err)
			}
		}
		for i := range output.Workloads {
			work := &output.Workloads[i]
			plan, matched, err := explainQuery(ctx, pool, query, output.StartAt, work.EndAt, output.Center, work.Radius)
			if err != nil {
				return spaceTimeResult{}, fmt.Errorf("configuration %s, %dh, %g meters: %w", phase.name, work.WindowHours, work.Radius, err)
			}
			work.Runs = append(work.Runs, spaceTimePlan{Configuration: phase.name, MatchedRows: matched, Plan: plan})
		}
	}

	// Measure selectivity and fetch previews after all timed queries so they do not warm the measured scans.
	spaceCounts := make(map[float64]int64, len(input.Radii))
	for _, radius := range input.Radii {
		var count int64
		err := pool.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE ST_DWithin(position, $1::geography, $2::double precision)",
			pgx.QueryExecModeExec, output.Center, radius).Scan(&count)
		if err != nil {
			return spaceTimeResult{}, fmt.Errorf("count spatial matches: %w", err)
		}
		spaceCounts[radius] = count
	}
	timeCounts := make(map[int]int64)
	for i := range output.Workloads {
		work := &output.Workloads[i]
		work.SpaceOnlyRows = spaceCounts[work.Radius]
		count, counted := timeCounts[work.WindowHours]
		if !counted {
			if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE "+periodFilter,
				pgx.QueryExecModeExec, output.StartAt, work.EndAt).Scan(&count); err != nil {
				return spaceTimeResult{}, fmt.Errorf("count temporal matches: %w", err)
			}
			timeCounts[work.WindowHours] = count
		}
		work.TimeOnlyRows = count
		slices.SortFunc(work.Runs, func(a, b spaceTimePlan) int { return int(a.Configuration[0]) - int(b.Configuration[0]) })
		work.Sample = make([]timedPosition, 0, spaceTimeSampleLimit)
		if work.Runs[0].MatchedRows == 0 {
			continue
		}
		work.Sample, err = queryTimedPositions(ctx, pool, query, output.StartAt, work.EndAt, output.Center, work.Radius, spaceTimeSampleLimit)
		if err != nil {
			return spaceTimeResult{}, fmt.Errorf("read spatiotemporal sample: %w", err)
		}
	}
	return output, nil
}

func queryTimedPositions(ctx context.Context, pool *pgxpool.Pool, query string, start, end time.Time, center string, radius float64, limit int) ([]timedPosition, error) {
	rows, err := pool.Query(ctx, query+"\nLIMIT $5", pgx.QueryExecModeExec, start, end, center, radius, int64(limit))
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows(make([]timedPosition, 0, limit), rows, pgx.RowToStructByPos[timedPosition])
}
