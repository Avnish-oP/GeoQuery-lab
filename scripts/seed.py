import argparse
import csv
import io
import os
from pathlib import Path

import numpy as np
import psycopg


DATASET_ROWS = {"small": 100_000, "medium": 1_000_000, "large": 5_000_000}
BATCH_ROWS = 50_000
START = np.datetime64("2025-01-01T00:00:00", "s")
WINDOW_SECONDS = 30 * 24 * 60 * 60

# Coordinates are (longitude, latitude). Centers and routes are synthetic.
REGIONS = np.array([
    (103.8, 1.2),    # Singapore Strait
    (121.9, 30.7),   # Yangtze River Delta
    (4.0, 51.9),     # Rotterdam approaches
    (-118.3, 33.6),  # Southern California
    (55.1, 25.1),    # Dubai approaches
    (-79.9, 9.5),    # Panama Canal approaches
])
CORRIDORS = np.array([
    [(103.8, 1.2), (105.5, 3.5), (114.0, 14.0), (120.5, 22.0)],
    [(-10.0, 48.0), (-24.0, 46.0), (-48.0, 43.0), (-72.0, 39.0)],
    [(55.1, 25.1), (57.0, 24.0), (61.0, 16.0), (72.0, 10.0)],
    [(-118.3, 33.6), (-116.0, 27.0), (-103.0, 15.0), (-82.0, 7.0)],
])


def make_batch(rng, rows):
    clustered = rows * 6 // 10
    along_routes = rows * 3 // 10
    scattered = rows - clustered - along_routes

    region = rng.integers(len(REGIONS), size=clustered)
    port_points = REGIONS[region] + rng.normal(0, 0.18, size=(clustered, 2))

    route = rng.integers(len(CORRIDORS), size=along_routes)
    segment = rng.integers(CORRIDORS.shape[1] - 1, size=along_routes)
    start = CORRIDORS[route, segment]
    end = CORRIDORS[route, segment + 1]
    fraction = rng.random((along_routes, 1))
    route_points = start + fraction * (end - start)
    route_points += rng.normal(0, 0.12, size=(along_routes, 2))

    broad_points = rng.uniform((-180, -65), (180, 70), size=(scattered, 2))
    points = np.concatenate((port_points, route_points, broad_points))

    # Keep vessel ID ranges disjoint and tie clustered/corridor IDs to their area.
    vessel_ids = np.concatenate((
        1 + region * 1_000 + rng.integers(1_000, size=clustered),
        10_001 + route * 1_000 + rng.integers(1_000, size=along_routes),
        rng.integers(20_001, 21_001, size=scattered),
    ))
    offsets = rng.integers(WINDOW_SECONDS, size=rows).astype("timedelta64[s]")
    timestamps = np.datetime_as_string(START + offsets, timezone="UTC")
    speeds = rng.uniform(0, 30, rows)
    headings = rng.integers(360, size=rows)

    csv_buffer = io.StringIO(newline="")
    writer = csv.writer(csv_buffer, lineterminator="\n")
    for index in rng.permutation(rows):
        longitude, latitude = points[index]
        writer.writerow((
            vessel_ids[index],
            f"SRID=4326;POINT({longitude:.8f} {latitude:.8f})",
            timestamps[index],
            f"{speeds[index]:.3f}",
            headings[index],
        ))
    return csv_buffer.getvalue()


def connect():
    if url := os.getenv("DATABASE_URL"):
        return psycopg.connect(url, connect_timeout=5)
    return psycopg.connect(
        host="127.0.0.1",
        port=os.getenv("POSTGRES_PORT") or "5433",
        dbname="geoquery",
        user="geoquery",
        password=os.getenv("POSTGRES_PASSWORD") or "geoquery",
        sslmode="disable",
        connect_timeout=5,
    )


def seed_database(rows, seed, replace):
    rng = np.random.default_rng(seed)
    schema = Path(__file__).with_name("schema.sql").read_text(encoding="utf-8")

    with connect() as connection, connection.cursor() as cursor:
        cursor.execute(schema)
        if replace:
            cursor.execute("TRUNCATE vessel_positions RESTART IDENTITY")
        else:
            # Serialize the emptiness check and load against other writers.
            cursor.execute("LOCK TABLE vessel_positions IN SHARE ROW EXCLUSIVE MODE")
            cursor.execute("SELECT EXISTS (SELECT 1 FROM vessel_positions)")
            if cursor.fetchone()[0]:
                raise SystemExit("vessel_positions already has data. Use --replace to load a new dataset.")

        with cursor.copy("""
            COPY vessel_positions (vessel_id, position, recorded_at, speed, heading)
            FROM STDIN WITH (FORMAT CSV)
        """) as copy:
            for start in range(0, rows, BATCH_ROWS):
                batch_rows = min(BATCH_ROWS, rows - start)
                copy.write(make_batch(rng, batch_rows))
                if (start + batch_rows) % 250_000 == 0 or start + batch_rows == rows:
                    print(f"Sent {start + batch_rows:,}/{rows:,} rows to COPY", flush=True)

        cursor.execute("ANALYZE vessel_positions")

    print(f"Committed {rows:,} vessel positions (seed {seed}).")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Bulk-load synthetic vessel positions into PostGIS.")
    parser.add_argument("--size", choices=DATASET_ROWS, default="medium")
    parser.add_argument("--seed", type=int, default=42, help="NumPy random seed (default: 42)")
    parser.add_argument("--replace", action="store_true", help="Replace the existing dataset after a successful load")
    args = parser.parse_args()
    seed_database(DATASET_ROWS[args.size], args.seed, args.replace)
