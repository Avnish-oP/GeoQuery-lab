"""Run warmed PostGIS benchmarks on an isolated copy or seeded dataset."""

import argparse
from contextlib import contextmanager
import csv
from datetime import datetime, timedelta, timezone
import json
import math
import os
from pathlib import Path
import subprocess
import tempfile
import time
from urllib.error import URLError
from urllib.request import Request, urlopen
from uuid import uuid4

import psycopg

from seed import BATCH_ROWS, DATASET_ROWS, connect, make_batch, np


ROOT = Path(__file__).resolve().parents[1]
QUERIES = json.loads((ROOT / "api/experiments/benchmark_queries.json").read_text())
SCHEMA = (ROOT / "scripts/schema.sql").read_text().split(";", 1)[1]
DENSE = (103.8, 1.2)
SPARSE = (-140.0, -35.0)
INDEXES = {
    "spatial": "CREATE INDEX idx_positions_spatial ON vessel_positions USING GIST (position)",
    "temporal": "CREATE INDEX idx_positions_time ON vessel_positions (recorded_at)",
}


class NativeDatabase:
    environment = "native PostgreSQL"

    def __init__(self):
        self.connection = connect()
        self.connection.autocommit = True

    def query(self, statement, args=()):
        with psycopg.RawCursor(self.connection) as cursor:
            cursor.execute(statement, args or None, prepare=False)
            return cursor.fetchall() if cursor.description else []

    def copy(self, path):
        with self.connection.cursor() as cursor, path.open("rb") as source:
            with cursor.copy("COPY vessel_positions (vessel_id, position, recorded_at, speed, heading) FROM STDIN (FORMAT CSV)") as copy:
                while block := source.read(1024 * 1024):
                    copy.write(block)

    def close(self):
        self.connection.close()


def elapsed_ms(start):
    return (time.perf_counter_ns() - start) / 1_000_000


def percentile(samples, fraction):
    ordered = sorted(samples)
    return round(ordered[math.ceil(fraction * len(ordered)) - 1], 4)


def cases(full):
    result = []
    for radius in ([1, 10, 20, 50, 200] if full else [10]):
        result.append(("radius", radius, None, None, "dense", ("none", "spatial")))
    if full:
        result.append(("radius", 10, None, None, "sparse", ("none", "spatial")))
        for k in (10, 100, 1000):
            result.extend([
                ("nearest_exact", None, None, k, "dense", ("none",)),
                ("nearest_knn", None, None, k, "dense", ("spatial",)),
                ("nearest_reranked", None, None, k, "dense", ("spatial",)),
            ])
        for window in (1, 24, 720):
            result.append(("spatiotemporal", 20, window, None, "dense", ("none", "spatial", "temporal", "both")))
    return result


def explain(db, api_url, query_type, args, payload):
    if not api_url:
        document = db.query("EXPLAIN (ANALYZE, BUFFERS, SETTINGS, FORMAT JSON) " + QUERIES[query_type], args)[0][0][0]
        return document, None
    request = Request(api_url + "/api/benchmark-query", json.dumps(payload).encode(), {"Content-Type": "application/json"})
    started = time.perf_counter_ns()
    with urlopen(request, timeout=130) as response:
        body = response.read()
    duration = elapsed_ms(started)
    return json.loads(body)["plan"], duration


def measure(db, api_url, case, index, anchor, size, options):
    query_type, radius, window, k, density, _ = case
    longitude, latitude = options.dense if density == "dense" else options.sparse
    center = f"SRID=4326;POINT({longitude} {latitude})"
    radius_meters = None if radius is None else radius * 1000
    payload = {"query_type": query_type, "longitude": longitude, "latitude": latitude}
    if query_type == "radius":
        args = (center, radius_meters)
        payload["radius_meters"] = radius_meters
    elif query_type == "spatiotemporal":
        end = anchor + timedelta(hours=window)
        args = (anchor, end, center, radius_meters)
        payload.update(start_at=anchor.isoformat(), end_at=end.isoformat(), radius_meters=radius_meters)
    else:
        args = (center, k)
        payload["k"] = k

    for _ in range(options.warmups):
        explain(db, api_url, query_type, args, payload)
    execution, response, hits, reads = [], [], [], []
    matched = None
    for _ in range(options.samples):
        plan, latency = explain(db, api_url, query_type, args, payload)
        root = plan["Plan"]
        actual = int(root["Actual Rows"])
        if matched is not None and matched != actual:
            raise RuntimeError("Row count changed during a benchmark on a fixed snapshot")
        matched = actual
        execution.append(plan["Execution Time"])
        hits.append(root.get("Shared Hit Blocks", 0))
        reads.append(root.get("Shared Read Blocks", 0))
        if latency is not None:
            response.append(latency)

    result = {
        "dataset_size": size, "query_type": query_type, "index_type": index, "radius_km": radius,
        "time_window": None if window is None else f"{window}h", "rows_returned": matched,
        "p50_ms": percentile(execution, .5), "p95_ms": percentile(execution, .95),
        "buffer_hits": percentile(hits, .5), "disk_reads": percentile(reads, .5),
        "api_p50_ms": percentile(response, .5) if response else None,
        "api_p95_ms": percentile(response, .95) if response else None,
        "density": density, "longitude": longitude, "latitude": latitude, "k": k,
        "warmups": options.warmups, "samples": options.samples, "environment": db.environment,
    }
    workload = [f"{size:,} rows", query_type, index, density]
    workload += [value for value in [f"{radius} km" if radius is not None else None,
                                   f"{window}h" if window else None, f"K={k}" if k else None] if value]
    print(f"{', '.join(workload)} · p50 {result['p50_ms']} ms", flush=True)
    return result, plan


def size_of(db, relation):
    return db.query("SELECT pg_relation_size($1::regclass)", (relation,))[0][0]


def copy_workload(db, path):
    started = time.perf_counter_ns()
    db.copy(path)
    return round(elapsed_ms(started), 2)


def benchmark_dataset(db, dataset, sizes, args, csv_path, api_url, source, schema):
    db.query(SCHEMA)
    stats = {"dataset_size": None, "environment": db.environment, "generate_ms": None,
             "copy_ms": None, "indexed_copy_ms": None, "heap_bytes": None, "primary_key_bytes": None,
             "spatial_index_bytes": None, "spatial_build_ms": None, "temporal_index_bytes": None, "temporal_build_ms": None}
    if source is None:
        rng = np.random.default_rng(42)
        started = time.perf_counter_ns()
        with csv_path.open("wb") as file:
            for offset in range(0, dataset, BATCH_ROWS):
                file.write(make_batch(rng, min(BATCH_ROWS, dataset - offset)).encode())
        stats["generate_ms"] = round(elapsed_ms(started), 2)
        stats["copy_ms"] = copy_workload(db, csv_path)
    else:
        db.query("INSERT INTO vessel_positions (id, vessel_id, position, recorded_at, speed, heading) "
                 f"SELECT id, vessel_id, position, recorded_at, speed, heading FROM {source}")
    db.query("ANALYZE vessel_positions")
    size, first_time = db.query("SELECT count(*), min(recorded_at) FROM vessel_positions")[0]
    if not size:
        raise RuntimeError("The selected source table contains no positions")
    if isinstance(first_time, str):
        first_time = datetime.fromisoformat(first_time)
    anchor = args.start_at or first_time.astimezone(timezone.utc).replace(minute=0, second=0, microsecond=0)
    stats.update(dataset_size=size, heap_bytes=size_of(db, "vessel_positions"),
                 primary_key_bytes=size_of(db, "vessel_positions_pkey"))
    full = source is not None or dataset == 1_000_000 or len(sizes) == 1
    results, plans = [], []
    workloads = cases(full)
    for configuration in ("none", "spatial", "both", "temporal"):
        if configuration == "spatial" or configuration == "both":
            index = "spatial" if configuration == "spatial" else "temporal"
            started = time.perf_counter_ns()
            db.query(INDEXES[index])
            stats[f"{index}_build_ms"] = round(elapsed_ms(started), 2)
            relation = "idx_positions_spatial" if index == "spatial" else "idx_positions_time"
            stats[f"{index}_index_bytes"] = size_of(db, relation)
        elif configuration == "temporal":
            db.query(f"DROP INDEX {schema}.idx_positions_spatial")
        for case in workloads:
            if configuration in case[-1]:
                result, plan = measure(db, api_url, case, configuration, anchor, size, args)
                results.append(result)
                plans.append({"metrics": result, "plan": plan})
    if source is None and dataset == min(sizes):
        db.query(INDEXES["spatial"])
        db.query(f"TRUNCATE {schema}.vessel_positions RESTART IDENTITY")
        stats["indexed_copy_ms"] = copy_workload(db, csv_path)
    db.query(f"DROP TABLE {schema}.vessel_positions")
    return results, plans, stats


@contextmanager
def benchmark_api(binary, schema, port):
    if binary is None:
        yield None
        return
    base = os.getenv("DATABASE_URL") or psycopg.conninfo.make_conninfo(
        host="127.0.0.1", port=os.getenv("POSTGRES_PORT", "5433"), dbname="geoquery", user="geoquery",
        password=os.getenv("POSTGRES_PASSWORD", "geoquery"), sslmode="disable")
    options = psycopg.conninfo.conninfo_to_dict(base).get("options", "")
    dsn = psycopg.conninfo.make_conninfo(base, options=f"{options} -c search_path={schema},public".strip())
    address = f"127.0.0.1:{port}"
    url = f"http://{address}"
    env = dict(os.environ, DATABASE_URL=dsn, API_ADDR=address, GEOQUERY_BENCHMARK_API="1")
    with tempfile.TemporaryFile() as output:
        process = subprocess.Popen([str(binary.resolve())], env=env, stdout=output, stderr=output)
        try:
            for _ in range(100):
                if process.poll() is not None:
                    raise RuntimeError("The benchmark API exited during startup. Check the binary and API port.")
                try:
                    with urlopen(url + "/api/benchmark-ready", timeout=.2) as response:
                        if response.read(100).decode() != schema:
                            raise RuntimeError("The API port is already serving another benchmark schema")
                        break
                except (URLError, TimeoutError):
                    time.sleep(.1)
            else:
                raise RuntimeError("The benchmark API did not become ready")
            yield url
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


def csv_write(path, rows):
    with path.open("w", encoding="utf-8", newline="") as output:
        writer = csv.DictWriter(output, fieldnames=rows[0].keys())
        writer.writeheader()
        writer.writerows(rows)


def summary(results):
    desired = [(f"{radius} km radius", "radius", radius, None, None, "spatial") for radius in (1, 20, 200)]
    desired += [("Nearest 10", "nearest_exact", None, None, 10, "spatial"),
                ("Space and time (24h, 20 km)", "spatiotemporal", 20, "24h", None, "both")]
    rows = []
    for label, kind, radius, window, k, config in desired:
        indexed_kind = "nearest_knn" if kind == "nearest_exact" else kind
        for size in sorted({row["dataset_size"] for row in results}):
            target = [row for row in results if (row["dataset_size"], row["density"], row["radius_km"], row["time_window"], row["k"])
                      == (size, "dense", radius, window, k)]
            baseline = next((row for row in target if row["query_type"] == kind and row["index_type"] == "none"), None)
            indexed = next((row for row in target if row["query_type"] == indexed_kind and row["index_type"] == config), None)
            if baseline and indexed:
                a, b = baseline["p50_ms"], indexed["p50_ms"]
                rows.append({"query": label, "dataset_size": size, "without_index_p50_ms": a, "with_index_p50_ms": b,
                             "index_type": config, "speedup": round(a / b, 2) if b else None})
    return rows


def run(db, args):
    schema = "geoquery_bench_" + uuid4().hex
    source = None
    if args.existing:
        qualified = db.query("SELECT quote_ident(n.nspname) || '.vessel_positions' FROM pg_class c "
                             "JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.oid=to_regclass('vessel_positions')")
        if not qualified:
            raise RuntimeError("No vessel_positions table is visible on DATABASE_URL")
        source = qualified[0][0]
    sizes = [None] if args.existing else sorted({DATASET_ROWS[name] for name in args.sizes})
    args.output.mkdir(parents=True, exist_ok=True)
    metadata = db.query("SELECT version(), postgis_lib_version()")[0]
    db.query("CREATE SCHEMA " + schema)
    try:
        db.query(f"SET search_path TO {schema}, public")
        results, plans, storage = [], [], []
        with tempfile.TemporaryDirectory(prefix="geoquery-seed-") as directory, benchmark_api(args.api_bin, schema, args.api_port) as api_url:
            for dataset in sizes:
                print(f"Preparing {dataset or 'existing'} positions", flush=True)
                measured, details, costs = benchmark_dataset(db, dataset, sizes, args, Path(directory) / "seed.csv", api_url, source, schema)
                results.extend(measured)
                plans.extend(details)
                storage.append(costs)
                csv_write(args.output / "results.csv", results)
                csv_write(args.output / "storage.csv", storage)
                if comparisons := summary(results):
                    csv_write(args.output / "summary.csv", comparisons)
                (args.output / "report.json").write_text(json.dumps({"postgresql": metadata[0], "postgis": metadata[1],
                    "environment": db.environment, "measured_at": datetime.now(timezone.utc).isoformat(),
                    "cases": plans, "storage": storage}, indent=2), encoding="utf-8")
    finally:
        db.query(f"DROP TABLE IF EXISTS {schema}.vessel_positions")
        db.query("DROP SCHEMA " + schema)


def parse_args():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--sizes", nargs="+", choices=DATASET_ROWS, default=["small", "medium", "large"])
    parser.add_argument("--existing", action="store_true", help="copy the configured database's vessel_positions")
    parser.add_argument("--samples", type=int, default=30)
    parser.add_argument("--warmups", type=int, default=3)
    parser.add_argument("--api-bin", type=Path, help="run this compiled GeoQuery API and measure HTTP response time")
    parser.add_argument("--api-port", type=int, default=18080)
    parser.add_argument("--dense", nargs=2, type=float, metavar=("LON", "LAT"), default=DENSE)
    parser.add_argument("--sparse", nargs=2, type=float, metavar=("LON", "LAT"), default=SPARSE)
    parser.add_argument("--start-at", type=datetime.fromisoformat, help="start of time windows, in ISO 8601 with an offset")
    parser.add_argument("--output", type=Path, default=ROOT / "benchmark-output")
    args = parser.parse_args()
    if args.samples < 1 or args.warmups < 1:
        parser.error("samples and warmups must be positive")
    if not 1 <= args.api_port <= 65535:
        parser.error("api-port must be between 1 and 65535")
    for longitude, latitude in (args.dense, args.sparse):
        if not (-180 <= longitude <= 180 and -90 <= latitude <= 90):
            parser.error("longitude must be within [-180, 180] and latitude within [-90, 90]")
    if args.start_at is not None and args.start_at.utcoffset() is None:
        parser.error("start-at must include a UTC offset")
    if args.start_at is not None:
        args.start_at = args.start_at.astimezone(timezone.utc)
    return args


if __name__ == "__main__":
    options = parse_args()
    database = NativeDatabase()
    try:
        run(database, options)
    finally:
        database.close()
