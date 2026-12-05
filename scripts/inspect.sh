#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
docker compose exec -T db psql --no-psqlrc --set=ON_ERROR_STOP=1 -U geoquery -d geoquery <<'SQL'
SET TIME ZONE 'UTC';

SELECT postgis_full_version();

SELECT count(*) AS positions,
       count(DISTINCT vessel_id) AS distinct_vessels,
       min(recorded_at) AS first_position_utc,
       max(recorded_at) AS last_position_utc,
       pg_size_pretty(pg_total_relation_size('vessel_positions')) AS table_size
FROM vessel_positions;

SELECT id, vessel_id, recorded_at,
       round(ST_X(position::geometry)::numeric, 6) AS longitude,
       round(ST_Y(position::geometry)::numeric, 6) AS latitude,
       speed, heading
FROM vessel_positions
ORDER BY id
LIMIT 10;
SQL
