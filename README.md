# GeoQuery Lab

Run PostGIS experiments against synthetic vessel positions or a compatible dataset. Compare radius filters, nearest-neighbor ordering, and space-and-time queries. Inspect PostgreSQL plans and export the results as CSV or JSON.

## Start with synthetic data

Use Docker Compose, Go 1.25 or newer, and Python 3.11 or newer. The Compose image supports ARM64 and AMD64.

```sh
docker compose up -d --wait
python3 -m venv .venv
.venv/bin/python -m pip install -r scripts/requirements.txt
.venv/bin/python scripts/seed.py --size medium
./scripts/inspect.sh
(cd api && go run .)
```

Open <http://127.0.0.1:8080>. Use **Singapore Strait** for a dense search. The seeder supports `small` (100K), `medium` (1M), and `large` (5M). It uses seed 42 by default and generates clustered, corridor, and scattered positions across 30 days. Use `--replace` on a disposable dataset when you want to overwrite existing positions.

## Connect an existing database

Set `DATABASE_URL` to a PostgreSQL connection string in the shell running the API or benchmark. PostgreSQL should have PostGIS installed, with a `vessel_positions` table matching [scripts/schema.sql](scripts/schema.sql) on the connection's search path. The benchmark runner expects PostGIS in `public`. Map another schema to those columns before running the experiments. The table needs a unique `id` and `position` of type `geography(Point, 4326)`.

```sh
export DATABASE_URL='postgresql://user@localhost:5432/geospatial?sslmode=require'
(cd api && go run .)
```

Radius strategy C and nearest-neighbor runs can create a GiST index on that table. The space-and-time comparison and CLI benchmark create indexes on disposable copies and require permission to create a schema. Run this local lab against a development database or a copy where the query load and scratch storage are acceptable. The default UI server binds to loopback.

- `POST /api/experiments` accepts `strategy` (`A`, `B`, or `C`) and optional `longitude`, `latitude`, and `radius_meters`.
- `POST /api/nearest-neighbors` accepts optional `longitude`, `latitude`, and `k` (1 to 1,000). Agreement uses all K results and the API returns up to 100 ranked positions per strategy.
- `POST /api/spatiotemporal` accepts optional `longitude`, `latitude`, UTC `start_at`, and up to four `radii_meters`.
- `POST /api/spatiotemporal/search` requires `start_at` and `end_at` in RFC 3339 format and accepts optional `longitude`, `latitude`, and `radius_meters`.

## Export a UI report

Run combinations across experiment modes, then choose **Download report** for a shareable HTML report. **Download CSV** summarizes comparisons and **Download JSON with plans** captures the details for debugging. The report retains the latest result for each combination during the current page session. UI exports contain one plan per captured configuration. The CLI collects repeated measurements for percentile comparisons.

## Run the benchmark suite

```sh
(cd api && go build -o ../geoquery-api .)
.venv/bin/python scripts/benchmark.py --api-bin ./geoquery-api
```

The full suite uses 100K and 5M rows for the 10 km scaling comparison and 1M for the detailed workload. It varies radius from 1 to 200 km (including the 20 km summary case), compares the Singapore Strait with sparse South Pacific coordinates, tests 1-hour, 1-day, and 30-day windows, and measures K of 10, 100, and 1,000. The 1M space-and-time workload compares none, GiST, B-tree, and both. Use `--sizes small medium` to leave out the 5M run, `--sizes small` for a smaller full matrix, or `--existing` to benchmark a snapshot of your configured table. Set `--dense LON LAT`, `--sparse LON LAT`, and `--start-at` to fit your data. Set `--output` to preserve distinct runs.

Each case defaults to three warm-ups and 30 measured runs. The runner writes:

- `results.csv` with PostgreSQL p50 and p95 execution times, median root shared hits and reads, result counts, and independent HTTP percentiles when `--api-bin` is supplied.
- `summary.csv` with p50 speedups for the five representative queries.
- `storage.csv` with heap, primary key, and secondary index sizes, data generation and COPY times, and index build times. The smallest seeded dataset also measures COPY with both secondary indexes already present.
- `report.json` with database versions, configuration metrics, and a representative execution plan per case.

`p50_ms` and `p95_ms` are nearest-rank percentiles of PostgreSQL `EXPLAIN ANALYZE` execution time. `api_p50_ms` and `api_p95_ms` include a fresh HTTP connection, the Go handler, and reading the compact plan response. The benchmark excludes streaming the matching rows. The `disk_reads` column records blocks read into PostgreSQL buffers, which may be served by the OS cache. The benchmark measures a warmed workload and runs index phases in none, spatial, both, temporal order. The nearest-neighbor speedup compares exact spheroidal sorting with spherical KNN. Use the UI to check agreement. Exact reranking over a limited KNN candidate set can miss globally nearest positions. [PostgreSQL EXPLAIN](https://www.postgresql.org/docs/18/sql-explain.html) · [PostGIS KNN](https://postgis.net/docs/geometry_distance_knn.html)

The [reference results](benchmarks/reference-wasm/results.csv) were measured in a temporary PGlite PostGIS instance on Apple Silicon. The [speedup summary](benchmarks/reference-wasm/summary.csv), [storage and load costs](benchmarks/reference-wasm/storage.csv), and [plans](benchmarks/reference-wasm/report.json) come from the same run. The reference CSV leaves HTTP timings empty because it did not run through a listening Go server.

On the 1M reference dataset, GiST reduced p50 for a 1 km radius from 973 ms to 0.95 ms. At 200 km it reduced p50 from 964 ms to 93 ms. For the 20 km space-and-time query, the B-tree alone was fastest at one hour, while both indexes were fastest at one day. Compare selectivity, buffer activity, and elapsed time before choosing an index configuration for your server.

At 5M rows, GiST reduced 10 km radius p50 from 5,042 ms to 174 ms for the same 60,492 matches. The GiST occupied 400 MB and the time index occupied 85 MB. On the 100K run, loading with both secondary indexes present took 0.90 seconds versus 0.43 seconds with only the primary key.
