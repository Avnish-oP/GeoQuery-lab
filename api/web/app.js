const byId = (id) => document.getElementById(id);
const form = byId('experiment');
const runStatus = byId('status');
const radiusStrategies = ['A', 'B', 'C'];
const nearestStrategies = ['exact', 'knn', 'reranked'];
const nearestLabels = { exact: 'Exact sort', knn: 'Spherical KNN', reranked: 'KNN + rerank' };
const configurations = ['A', 'B', 'C', 'D'];
const configurationLabels = { A: 'A · No secondary indexes', B: 'B · GiST', C: 'C · B-tree', D: 'D · Both indexes' };
const windowLabels = { 1: '1 hour', 24: '1 day', 168: '7 days', 720: '30 days' };
const runs = new Map();
const numbers = new Intl.NumberFormat(undefined, { maximumFractionDigits: 3 });
let selected = '';
let searchKey = '';
let spaceTimeBenchmark;
let selectedWorkload = 0;

function isNearest() {
  return byId('mode').value === 'nearest';
}

function isSpaceTime() {
  return byId('mode').value === 'spatiotemporal';
}

function element(tag, text, className) {
  const node = document.createElement(tag);
  if (text !== undefined) node.textContent = text;
  if (className) node.className = className;
  return node;
}

function number(value) {
  return typeof value === 'number' ? numbers.format(value) : '—';
}

function time(value) {
  return typeof value === 'number' ? `${number(value)} ms` : '—';
}

function scanNames(node) {
  const name = node['Node Type'];
  const parallel = node['Parallel Aware'] ? 'Parallel ' : '';
  const index = isSpaceTime() && node['Index Name'] ? ` (${node['Index Name']})` : '';
  const current = name.includes('Scan') || name === 'BitmapAnd' ? [`${parallel}${name}${index}`] : [];
  return current.concat((node.Plans ?? []).flatMap(scanNames));
}

function renderComparison() {
  const body = byId('comparison-body');
  body.replaceChildren();
  byId('comparison').hidden = runs.size === 0;
  byId('empty').hidden = runs.size > 0;

  const options = isSpaceTime() ? configurations : isNearest() ? nearestStrategies : radiusStrategies;
  for (const strategy of options) {
    const run = runs.get(strategy);
    if (!run) continue;

    const root = run.plan.Plan;
    const row = element('tr');
    row.classList.toggle('selected', strategy === selected);
    const label = (isSpaceTime() ? configurationLabels[strategy] : nearestLabels[strategy]) ?? `Strategy ${strategy}`;
    const button = element('button', label, 'secondary');
    button.type = 'button';
    button.setAttribute('aria-pressed', String(strategy === selected));
    button.addEventListener('click', () => {
      selectRun(strategy);
      body.querySelector('tr.selected button')?.focus();
    });
    const strategyCell = element('td');
    strategyCell.append(button);
    row.append(strategyCell);

    const scans = [...new Set(scanNames(root))].join(' → ') || root['Node Type'];
    const values = [scans];
    if (isNearest()) values.push(time(run.latency_ms));
    values.push(time(run.plan['Execution Time']), time(run.plan['Planning Time']),
      `${number(root['Plan Rows'])} / ${number(run.matched_rows)}`,
      number(root['Shared Hit Blocks']), number(root['Shared Read Blocks']));
    if (isNearest()) {
      const { overlap, same_rank, exact_size } = run.agreement;
      values.push(exact_size ? `${overlap} / ${exact_size}` : '—', exact_size ? `${same_rank} / ${exact_size}` : '—');
    }
    for (const value of values) row.append(element('td', value));
    body.append(row);
  }
}

function renderWorkloads() {
  const { workloads, start_at, total_rows } = spaceTimeBenchmark;
  byId('workloads').hidden = false;
  byId('workload-context').textContent = `Starting ${start_at} · ${number(total_rows)} positions in the benchmark snapshot.`;
  const selectivity = (count) => `${number(count)} (${number(100 * count / total_rows)}%)`;
  const body = byId('workload-body');
  body.replaceChildren(...workloads.map((work, index) => {
    const row = element('tr');
    row.classList.toggle('selected', index === selectedWorkload);
    const cell = element('td');
    const button = element('button', windowLabels[work.window_hours], 'secondary');
    button.type = 'button';
    button.setAttribute('aria-pressed', String(index === selectedWorkload));
    button.setAttribute('aria-label', `Select ${windowLabels[work.window_hours]}, ${number(work.radius_meters)} meters`);
    button.addEventListener('click', () => {
      selectWorkload(index);
      body.querySelector('tr.selected button')?.focus();
    });
    cell.append(button);
    row.append(cell);
    const values = [`${number(work.radius_meters)} m`, selectivity(work.time_only_rows), selectivity(work.space_only_rows),
      number(work.runs[0].matched_rows), ...work.runs.map((run) => time(run.plan['Execution Time']))];
    for (const value of values) row.append(element('td', value));
    return row;
  }));
}

function selectWorkload(index) {
  selectedWorkload = index;
  renderWorkloads();
  const { longitude, latitude, center, start_at, sql, workloads } = spaceTimeBenchmark;
  const work = workloads[index];
  const rows = work.runs.map((run) => [run.configuration, { ...run, ...work, longitude, latitude, center, start_at, sql }]);
  runs.clear();
  for (const [configuration, run] of rows) runs.set(configuration, run);
  const predicate = work.time_only_rows === work.space_only_rows ? 'Both predicates are equally selective.' :
    `${work.time_only_rows < work.space_only_rows ? 'Time' : 'Space'} is more selective because it matches fewer rows on its own.`;
  byId('comparison-note').textContent = `Compare plans for this window and radius. ${predicate}`;
  selectRun(configurations.includes(selected) ? selected : 'D');
}

function estimateDifference(plan) {
  const estimated = plan['Plan Rows'];
  const actual = plan['Actual Rows'];
  if (plan['Actual Loops'] === 0) return 'Node did not run';
  if (typeof estimated !== 'number' || typeof actual !== 'number') return '—';
  const difference = actual - estimated;
  if (difference === 0) return 'Matches estimate';
  const delta = `${number(Math.abs(difference))} ${difference > 0 ? 'above' : 'below'}`;
  if (estimated === 0) return delta;
  return `${delta} (${number(100 * actual / estimated)}% of estimate)`;
}

function renderNode(plan) {
  const node = element('details', undefined, 'plan-node');
  node.open = true;
  const summary = element('summary');
  const target = [plan['Relation Name'], plan['Index Name']].filter(Boolean).join(' / ');
  const parallel = plan['Parallel Aware'] ? 'Parallel ' : '';
  summary.append(document.createTextNode(`${parallel}${plan['Node Type']}${target ? ` · ${target}` : ''}`));
  summary.append(element('span', `${number(plan['Actual Rows'])} rows/loop · ${time(plan['Actual Total Time'])}/loop`, 'node-summary'));
  node.append(summary);

  const metrics = element('dl');
  const values = [
    ['Estimated rows / loop', plan['Plan Rows']],
    ['Actual rows / loop', plan['Actual Rows']],
    ['Actual vs. estimated', estimateDifference(plan)],
    ['Actual loops', plan['Actual Loops']],
    ['Actual startup / loop', time(plan['Actual Startup Time'])],
    ['Actual total / loop', time(plan['Actual Total Time'])],
    ['Estimated total cost', plan['Total Cost']],
    ['Rows removed by filter / loop', plan['Rows Removed by Filter'] ?? ('Filter' in plan ? 0 : undefined)],
    ['Rows removed by index recheck / loop', plan['Rows Removed by Index Recheck'] ?? ('Recheck Cond' in plan ? 0 : undefined)],
    ['Shared buffer hits', plan['Shared Hit Blocks']],
    ['Shared block reads', plan['Shared Read Blocks']],
    ['Exact heap blocks', plan['Exact Heap Blocks']],
    ['Lossy heap blocks', plan['Lossy Heap Blocks']],
    ['Index searches', plan['Index Searches']],
    ['Sort method', plan['Sort Method']],
    ['Sort space', plan['Sort Space Used'] === undefined ? undefined : `${number(plan['Sort Space Used'])} kB (${plan['Sort Space Type']})`],
    ['Temporary blocks read', plan['Temp Read Blocks'] || undefined],
    ['Temporary blocks written', plan['Temp Written Blocks'] || undefined],
    ['Shared read I/O time', plan['Shared I/O Read Time'] ?? plan['I/O Read Time']],
  ];
  for (const [label, value] of values) {
    if (value === undefined) continue;
    const entry = element('div', undefined, 'metric');
    const formatted = label === 'Shared read I/O time' ? time(value) : typeof value === 'number' ? number(value) : value;
    entry.append(element('dt', label), element('dd', formatted));
    metrics.append(entry);
  }
  node.append(metrics);

  for (const property of ['Order By', 'Sort Key', 'Presorted Key', 'Index Cond', 'Recheck Cond', 'Filter']) {
    if (!plan[property]) continue;
    const condition = element('p', undefined, 'condition');
    const value = plan[property];
    condition.append(element('strong', `${property} `), element('code', Array.isArray(value) ? value.join(', ') : value));
    node.append(condition);
  }

  for (const child of plan.Plans ?? []) node.append(renderNode(child));
  return node;
}

function selectRun(strategy) {
  const run = runs.get(strategy);
  selected = strategy;
  renderComparison();
  byId('details').hidden = !run;
  if (!run) return;

  const nearest = isNearest();
  const spaceTime = isSpaceTime();
  const center = `${run.longitude}° longitude, ${run.latitude}° latitude`;
  const spatialCriteria = `${center}, ${number(run.radius_meters)} m radius`;
  const criteria = spaceTime ? `${run.start_at} to ${run.end_at} · ${spatialCriteria}` : nearest ? `${center}, K = ${number(run.k)}` : spatialCriteria;
  const title = (spaceTime ? configurationLabels[strategy] : nearestLabels[strategy]) ?? `Strategy ${strategy}`;
  const distanceModel = strategy === 'knn' ? 'spherical' : 'spheroidal';
  const indexNote = run.index_created ? ' GiST index creation and ANALYZE ran before the measured query.' : '';
  const count = nearest ? `${number(run.matched_rows)} positions returned. Distances are ${distanceModel}.` : `${number(run.matched_rows)} matches.`;
  byId('details-context').textContent = `${title} · ${criteria}. ${count}${indexNote}`;
  byId('plan-tree').replaceChildren(renderNode(run.plan.Plan));
  const parameters = spaceTime ? `$1 = ${run.start_at} (inclusive)\n$2 = ${run.end_at} (exclusive)\n$3 = ${run.center}\n$4 = ${run.radius_meters} (meters)` :
    nearest ? `$1 = ${run.center}\n$2 = ${run.k}` :
      `$1 = ${run.longitude} (longitude)\n$2 = ${run.latitude} (latitude)\n$3 = ${run.radius_meters} (meters)`;
  byId('query').textContent = `EXPLAIN (ANALYZE, BUFFERS, SETTINGS, FORMAT JSON)\n${run.sql};\n\n${parameters}`;
  byId('raw-plan').textContent = JSON.stringify(run.plan, null, 2);
  const sample = nearest ? run.neighbors : run.sample;
  byId('sample-heading').textContent = nearest ? `Ranked positions (${number(sample.length)} of ${number(run.matched_rows)})` :
    `Matching row sample (${number(sample.length)} of ${number(run.matched_rows)})`;
  byId('sample-heading').parentElement.open = nearest;
  byId('sample-empty').hidden = sample.length > 0;
  byId('sample-table').hidden = sample.length === 0;
  byId('sample-body').replaceChildren(...sample.map((match, rank) => {
    const row = element('tr');
    if (nearest) row.append(element('td', String(rank + 1)));
    row.append(element('td', String(match.id)), element('td', String(match.vessel_id)));
    if (nearest) row.append(element('td', number(match.distance_meters)), element('td', number(match.exact_rank)));
    if (spaceTime) row.append(element('td', new Date(match.recorded_at).toISOString()));
    return row;
  }));
}

byId('singapore').addEventListener('click', () => {
  form.elements.longitude.value = '103.8';
  form.elements.latitude.value = '1.2';
});

byId('ocean').addEventListener('click', () => {
  form.elements.longitude.value = '-140';
  form.elements.latitude.value = '-35';
});

function showMode() {
  const nearest = isNearest();
  const spaceTime = isSpaceTime();
  form.querySelector('.fields').classList.toggle('nearest', nearest);
  for (const id of ['strategy-field', 'radius-field', 'run-all']) byId(id).hidden = nearest || spaceTime;
  byId('k-field').hidden = !nearest;
  for (const id of ['start-field', 'radii-field', 'sample-recorded', 'spatiotemporal-note']) byId(id).hidden = !spaceTime;
  for (const node of document.querySelectorAll('[data-nearest], #nearest-note, #nearest-metrics')) node.hidden = !nearest;
  setInputAvailability();
  byId('run-one').textContent = spaceTime ? 'Run space and time benchmark' : nearest ? 'Compare nearest neighbors' : 'Run strategy';
  byId('empty').textContent = nearest ? 'Run the comparison to see the ranked positions and plans.' : 'Run a strategy to start the comparison.';
  runStatus.classList.remove('error');
  runStatus.textContent = spaceTime ? 'The benchmark copies the dataset once and builds indexes on the copy.' : nearest ? 'The first run builds the GiST index if needed.' :
    'Strategy C creates the GiST index and analyzes the table on its first run.';
  byId('comparison-note').textContent = 'Compare execution time, estimate accuracy, and block reads for the same search. An index can still touch many heap pages. Earlier runs can warm the cache.';
  byId('workloads').hidden = true;
  spaceTimeBenchmark = undefined;
  runs.clear();
  selectRun('');
}

function setInputAvailability() {
  form.elements.radius_meters.disabled = isNearest() || isSpaceTime();
  form.elements.k.disabled = !isNearest();
  form.elements.start_at.disabled = !isSpaceTime();
  form.elements.radii.disabled = !isSpaceTime();
}

byId('mode').addEventListener('change', showMode);
showMode();

async function requestExperiment(path, params) {
  const started = performance.now();
  const response = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(params),
  });
  const result = await response.json();
  if (!response.ok) throw new Error(result.error ?? 'Request failed.');
  result.responseMs = Math.round((performance.now() - started) * 1000) / 1000;
  return result;
}

form.addEventListener('submit', async (event) => {
  event.preventDefault();
  const nearest = isNearest();
  const spaceTime = isSpaceTime();
  const params = {
    longitude: form.elements.longitude.valueAsNumber,
    latitude: form.elements.latitude.valueAsNumber,
  };
  if (spaceTime) {
    const radii = form.elements.radii.value.split(',').map((part) => part.trim());
    params.radii_meters = radii.map(Number);
    if (radii.length > 4 || radii.some((part, index) => !part || !Number.isFinite(params.radii_meters[index]) || params.radii_meters[index] < 0) ||
        new Set(params.radii_meters).size !== radii.length) {
      runStatus.classList.add('error');
      runStatus.textContent = 'Enter one to four distinct nonnegative radii separated by commas.';
      return;
    }
    const startAt = form.elements.start_at.value;
    if (startAt) {
      const start = new Date(`${startAt}Z`);
      if (!Number.isFinite(start.getTime()) || start.getUTCFullYear() > 9999) {
        runStatus.classList.add('error');
        runStatus.textContent = 'Enter a valid UTC start time.';
        return;
      }
      params.start_at = start.toISOString();
    }
  } else if (nearest) {
    params.k = Number(form.elements.k.value);
  } else {
    params.radius_meters = form.elements.radius_meters.valueAsNumber;
  }
  const toRun = event.submitter?.value === 'all' ? radiusStrategies : [form.elements.strategy.value];
  const key = JSON.stringify(params);
  if (searchKey !== key) {
    searchKey = key;
    runs.clear();
    if (spaceTime) byId('workloads').hidden = true;
    selectRun('');
  }

  for (const control of form.elements) control.disabled = true;
  runStatus.classList.remove('error');
  const completed = [];
  try {
    if (spaceTime) {
      runStatus.textContent = 'Copying the dataset and comparing the four index configurations…';
      spaceTimeBenchmark = await requestExperiment('/api/spatiotemporal', params);
      recordExperiment('spatiotemporal', spaceTimeBenchmark, spaceTimeBenchmark.responseMs);
      selectWorkload(0);
      runStatus.textContent = `Finished ${spaceTimeBenchmark.workloads.length} workloads across four index configurations.`;
      return;
    }
    if (nearest) {
      runStatus.textContent = 'Running all three searches and collecting execution plans…';
      const result = await requestExperiment('/api/nearest-neighbors', params);
      recordExperiment('nearest', result, result.responseMs);
      for (const run of result.runs) {
        runs.set(run.strategy, { ...run, longitude: result.longitude, latitude: result.latitude,
          k: result.k, center: result.center, matched_rows: run.rows_returned });
      }
      selectRun('exact');
      runStatus.textContent = result.index_created ? 'Comparison finished. The GiST index was built before timing.' : 'Comparison finished.';
      return;
    }
    for (const strategy of toRun) {
      runStatus.textContent = strategy === 'C'
        ? 'Running strategy C. The first run also builds the index.'
        : `Running strategy ${strategy}…`;
      const result = await requestExperiment('/api/experiments', { strategy, ...params });
      recordExperiment('radius', result, result.responseMs);
      runs.set(strategy, result);
      selectRun(strategy);
      completed.push(strategy);
    }
    runStatus.textContent = `Finished ${completed.length === 1 ? 'strategy' : 'strategies'} ${completed.join(', ')}.`;
  } catch (error) {
    runStatus.classList.add('error');
    runStatus.textContent = error.message;
  } finally {
    for (const control of form.elements) control.disabled = false;
    setInputAvailability();
  }
});
