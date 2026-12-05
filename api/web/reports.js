const sessionReport = new Map();

function recordExperiment(experiment, results, responseMs) {
  const capturedAt = new Date().toISOString();
  if (experiment === 'spatiotemporal') {
    for (const work of results.workloads) {
      for (const run of work.runs) {
        const index = { A: 'none', B: 'spatial', C: 'temporal', D: 'both' };
        saveReportRow({ experiment, strategy: run.configuration, index_type: index[run.configuration],
          longitude: results.longitude, latitude: results.latitude, dataset_size: results.total_rows,
          radius_km: work.radius_meters / 1000, start_at: results.start_at, end_at: work.end_at,
          time_only_rows: work.time_only_rows, space_only_rows: work.space_only_rows,
          rows_returned: run.matched_rows, api_group_ms: responseMs, captured_at: capturedAt }, run.plan, results.sql);
      }
    }
  } else if (experiment === 'nearest') {
    for (const run of results.runs) {
      saveReportRow({ experiment, strategy: run.strategy, index_type: run.strategy === 'exact' ? 'none used for ordering' : 'spatial eligible',
        longitude: results.longitude, latitude: results.latitude, k: results.k, rows_returned: run.rows_returned,
        query_latency_ms: run.latency_ms, exact_overlap: run.agreement.overlap, same_rank: run.agreement.same_rank,
        api_group_ms: responseMs, captured_at: capturedAt }, run.plan, run.sql);
    }
  } else {
    saveReportRow({ experiment, strategy: results.strategy, index_type: results.strategy === 'C' ? 'spatial eligible' : 'secondary scans disabled',
      longitude: results.longitude, latitude: results.latitude, radius_km: results.radius_meters / 1000,
      rows_returned: results.matched_rows, api_group_ms: responseMs, captured_at: capturedAt }, results.plan, results.sql);
  }
  document.getElementById('report-status').textContent = `${sessionReport.size} combinations captured in this page session. Re-running a combination replaces its previous result.`;
  document.getElementById('report-html').disabled = false;
  document.getElementById('report-csv').disabled = false;
  document.getElementById('report-json').disabled = false;
}

function saveReportRow(run, plan, sql) {
  const key = JSON.stringify([run.experiment, run.strategy, run.longitude, run.latitude, run.radius_km,
    run.start_at, run.end_at, run.k, run.dataset_size]);
  const root = plan.Plan;
  const operations = (node) => [node['Node Type'], ...(node.Plans ?? []).flatMap(operations)];
  run.execution_ms = plan['Execution Time'];
  run.planning_ms = plan['Planning Time'];
  run.estimated_rows = root['Plan Rows'];
  run.buffer_hits = root['Shared Hit Blocks'];
  run.disk_reads = root['Shared Read Blocks'];
  run.plan_operations = [...new Set(operations(root))].join(' / ');
  sessionReport.set(key, { metrics: run, sql, plan });
}

function downloadReport(contents, type, extension) {
  const blob = new Blob([contents], { type });
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = `geoquery-report-${new Date().toISOString().slice(0, 10)}.${extension}`;
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

document.getElementById('report-json').addEventListener('click', () => {
  downloadReport(JSON.stringify({ measurement: 'one EXPLAIN ANALYZE per captured configuration',
    api_group_ms: 'browser round trip for the whole API request, shared by its returned configurations',
    cases: [...sessionReport.values()] }, null, 2), 'application/json', 'json');
});

document.getElementById('report-html').addEventListener('click', () => {
  const report = document.implementation.createHTMLDocument('GeoQuery Lab report');
  report.documentElement.lang = 'en';
  const add = (parent, tag, text) => {
    const node = report.createElement(tag);
    if (text !== undefined) node.textContent = text;
    parent.append(node);
    return node;
  };
  const meta = add(report.head, 'meta');
  meta.charset = 'utf-8';
  const viewport = add(report.head, 'meta');
  viewport.name = 'viewport';
  viewport.content = 'width=device-width, initial-scale=1';
  add(report.head, 'style', `body{font:16px/1.5 system-ui,sans-serif;max-width:1100px;margin:2rem auto;padding:0 1rem;color:#12252a}
    table{border-collapse:collapse;width:100%}th,td{border-bottom:1px solid #ccd8d8;padding:.35rem .55rem;text-align:left}
    details{margin:.7rem 0}summary{cursor:pointer;font-weight:600}pre{background:#eef3f3;padding:.65rem;overflow:auto}
    section{overflow-x:auto}@media print{body{margin:.5rem}tr{break-inside:avoid}}`);
  add(report.body, 'h1', 'GeoQuery Lab report');
  add(report.body, 'p', `${sessionReport.size} combinations · Exported ${new Date().toISOString()}`);
  add(report.body, 'p', 'Each row contains one EXPLAIN ANALYZE execution. Browser round-trip time covers the whole experiment request.');
  const display = (value) => value === undefined || value === null ? '—' : value;

  for (const [name, title] of [['radius', 'Radius search'], ['nearest', 'Nearest neighbors'], ['spatiotemporal', 'Space and time']]) {
    const entries = [...sessionReport.values()].filter((entry) => entry.metrics.experiment === name);
    if (!entries.length) continue;
    const section = add(report.body, 'section');
    add(section, 'h2', title);
    const table = add(section, 'table');
    const heading = add(add(table, 'thead'), 'tr');
    for (const label of ['Strategy', 'Search', 'Rows', 'Execution (ms)', 'Shared hits', 'Shared reads']) {
      add(heading, 'th', label).scope = 'col';
    }
    const body = add(table, 'tbody');
    for (const [index, { metrics }] of entries.entries()) {
      const row = add(body, 'tr');
      const link = add(add(row, 'td'), 'a', String(metrics.strategy));
      link.href = `#${name}-${index}`;
      const search = [
        `${metrics.longitude}°, ${metrics.latitude}°`,
        metrics.radius_km === undefined ? `K ${metrics.k}` : `${metrics.radius_km} km`,
      ];
      if (metrics.start_at) search.push(`${metrics.start_at} to ${metrics.end_at}`);
      for (const value of [search.join(' · '), metrics.rows_returned, metrics.execution_ms, metrics.buffer_hits, metrics.disk_reads]) {
        add(row, 'td', String(display(value)));
      }
    }
    for (const [index, entry] of entries.entries()) {
      const detail = add(section, 'details');
      detail.id = `${name}-${index}`;
      add(detail, 'summary', `${entry.metrics.strategy} · ${entry.metrics.plan_operations}`);
      add(detail, 'pre', `${entry.sql}\n\n${JSON.stringify(entry.metrics, null, 2)}\n\n${JSON.stringify(entry.plan, null, 2)}`);
    }
  }
  downloadReport(`<!doctype html>\n${report.documentElement.outerHTML}`, 'text/html;charset=utf-8', 'html');
});

document.getElementById('report-csv').addEventListener('click', () => {
  const rows = [...sessionReport.values()].map((entry) => entry.metrics);
  const columns = [...new Set(rows.flatMap(Object.keys))];
  const csvCell = (value) => `"${String(value ?? '').replaceAll('"', '""')}"`;
  const csv = [columns.join(','), ...rows.map((row) => columns.map((key) => csvCell(row[key])).join(','))].join('\r\n');
  downloadReport(`${csv}\r\n`, 'text/csv;charset=utf-8', 'csv');
});
