// Categorized metric presentation, summary KPIs, multi-volume splitting and CSP-safe SVG charts.
import {text} from './components.js';
import {element, JsonDetails} from './primitives.js';
import {
  formatBytes,
  formatBytesRate,
  formatCount,
  formatCpu,
  formatDuration,
  formatIdentity,
  formatPercent,
  formatRelativeTime,
  formatTimeShort,
  flattenAttributes,
  parseByteSize,
  parseCpuCores,
  shortHash,
  UsageBar,
} from './format.js';

export const METRIC_CATEGORIES = [
  {id: 'cpu', label: 'CPU & Compute', description: 'Processor cores, utilization and execution time.'},
  {id: 'memory', label: 'Memory', description: 'Active working set, resident memory and page faults.'},
  {id: 'network', label: 'Network', description: 'Inbound and outbound traffic and interface errors.'},
  {id: 'storage', label: 'Storage & Volumes', description: 'Disk usage, persistent volumes and filesystem headroom.'},
  {id: 'other', label: 'Other Metrics', description: 'Additional measurements reported by collectors.'},
];

const METRIC_CATALOG = {
  'k8s.node.cpu.usage': {title: 'Server CPU usage', category: 'cpu', tier: 'primary', format: 'cpu', help: 'Active CPU cores across the server'},
  'k8s.node.cpu.utilization': {title: 'Server CPU utilization', category: 'cpu', tier: 'primary', format: 'cpu', help: 'CPU utilization ratio'},
  'k8s.node.cpu.time': {title: 'Server cumulative CPU time', category: 'cpu', tier: 'advanced', format: 'duration', help: 'Total CPU time since server boot'},
  'k8s.pod.cpu.usage': {title: 'Pod CPU usage', category: 'cpu', tier: 'advanced', format: 'cpu', help: 'Combined CPU across all containers in the pod'},
  'k8s.pod.cpu.time': {title: 'Pod cumulative CPU time', category: 'cpu', tier: 'advanced', format: 'duration', help: 'Total pod CPU time since start'},
  'container.cpu.usage': {title: 'CPU usage', category: 'cpu', tier: 'primary', format: 'cpu', help: 'Active CPU cores used by this container'},
  'container.cpu.utilization': {title: 'CPU utilization', category: 'cpu', tier: 'primary', format: 'percent', help: 'Percentage of available CPU used'},
  'container.cpu.time': {title: 'Cumulative CPU time', category: 'cpu', tier: 'advanced', format: 'duration', help: 'Total CPU seconds consumed since container start'},

  'k8s.node.memory.working_set': {title: 'Server active memory', category: 'memory', tier: 'primary', format: 'bytes', help: 'Memory actively in use on the server'},
  'k8s.node.memory.rss': {title: 'Server resident memory (RSS)', category: 'memory', tier: 'primary', format: 'bytes', help: 'Non-swapped physical memory used by processes'},
  'k8s.node.memory.usage': {title: 'Server memory usage', category: 'memory', tier: 'advanced', format: 'bytes', help: 'Total memory including caches'},
  'k8s.node.memory.available': {title: 'Server available memory', category: 'memory', tier: 'advanced', format: 'bytes', help: 'Memory available for new workloads'},
  'k8s.node.memory.page_faults': {title: 'Server page faults', category: 'memory', tier: 'advanced', format: 'count', help: 'Cumulative memory page faults'},
  'k8s.node.memory.major_page_faults': {title: 'Server major page faults', category: 'memory', tier: 'advanced', format: 'count', help: 'Page faults requiring disk reads'},

  'k8s.pod.memory.working_set': {title: 'Pod active memory', category: 'memory', tier: 'advanced', format: 'bytes', help: 'Combined working set memory for the pod'},
  'k8s.pod.memory.rss': {title: 'Pod resident memory (RSS)', category: 'memory', tier: 'advanced', format: 'bytes', help: 'Combined resident memory for the pod'},
  'k8s.pod.memory.usage': {title: 'Pod total memory', category: 'memory', tier: 'advanced', format: 'bytes', help: 'Total pod memory including page cache'},
  'k8s.pod.memory.available': {title: 'Pod available memory', category: 'memory', tier: 'advanced', format: 'bytes', help: 'Remaining memory headroom in the pod'},
  'k8s.pod.memory.page_faults': {title: 'Pod page faults', category: 'memory', tier: 'advanced', format: 'count', help: 'Cumulative pod page faults'},
  'k8s.pod.memory.major_page_faults': {title: 'Pod major page faults', category: 'memory', tier: 'advanced', format: 'count', help: 'Pod page faults requiring disk reads'},

  'container.memory.working_set': {title: 'Active memory', category: 'memory', tier: 'primary', format: 'bytes', help: 'Working set memory counted toward OOM limits'},
  'container.memory.rss': {title: 'Resident memory (RSS)', category: 'memory', tier: 'primary', format: 'bytes', help: 'Physical anonymous memory held by the process'},
  'container.memory.usage': {title: 'Total memory usage', category: 'memory', tier: 'primary', format: 'bytes', help: 'Total container memory including file cache'},
  'container.memory.available': {title: 'Available memory', category: 'memory', tier: 'advanced', format: 'bytes', help: 'Remaining memory before hitting the container limit'},
  'container.memory.page_faults': {title: 'Page faults', category: 'memory', tier: 'advanced', format: 'count', help: 'Cumulative memory page faults'},
  'container.memory.major_page_faults': {title: 'Major page faults', category: 'memory', tier: 'advanced', format: 'count', help: 'Page faults requiring disk reads'},

  'k8s.node.network.io': {title: 'Server network traffic', category: 'network', tier: 'primary', format: 'bytes', help: 'Cumulative bytes transferred on the server'},
  'k8s.node.network.errors': {title: 'Server network errors', category: 'network', tier: 'advanced', format: 'count', help: 'Packet transmit or receive errors'},
  'k8s.pod.network.io': {title: 'Network traffic', category: 'network', tier: 'primary', format: 'bytes', help: 'Cumulative bytes sent or received by the pod'},
  'k8s.pod.network.errors': {title: 'Network errors', category: 'network', tier: 'advanced', format: 'count', help: 'Packet transmit or receive errors on the pod'},

  'k8s.node.filesystem.usage': {title: 'Server disk used', category: 'storage', tier: 'primary', format: 'bytes', help: 'Disk space currently occupied on the server'},
  'k8s.node.filesystem.available': {title: 'Server disk free', category: 'storage', tier: 'primary', format: 'bytes', help: 'Free disk space remaining on the server'},
  'k8s.node.filesystem.capacity': {title: 'Server disk capacity', category: 'storage', tier: 'advanced', format: 'bytes', help: 'Total server filesystem capacity'},
  'k8s.pod.filesystem.usage': {title: 'Pod ephemeral storage used', category: 'storage', tier: 'advanced', format: 'bytes', help: 'Ephemeral disk space used by the pod'},
  'k8s.pod.filesystem.available': {title: 'Pod ephemeral storage free', category: 'storage', tier: 'advanced', format: 'bytes', help: 'Free ephemeral disk space'},
  'k8s.pod.filesystem.capacity': {title: 'Pod ephemeral storage capacity', category: 'storage', tier: 'advanced', format: 'bytes', help: 'Total ephemeral filesystem size'},
  'container.filesystem.usage': {title: 'Container disk used', category: 'storage', tier: 'primary', format: 'bytes', help: 'Writable layer disk usage'},
  'container.filesystem.available': {title: 'Container disk free', category: 'storage', tier: 'advanced', format: 'bytes', help: 'Available writable layer space'},
  'container.filesystem.capacity': {title: 'Container disk capacity', category: 'storage', tier: 'advanced', format: 'bytes', help: 'Total writable filesystem size'},

  'k8s.volume.available': {title: 'Volume free space', category: 'storage', tier: 'primary', format: 'bytes', help: 'Available storage remaining on mounted volume'},
  'k8s.volume.capacity': {title: 'Volume capacity', category: 'storage', tier: 'advanced', format: 'bytes', help: 'Total capacity of mounted volume'},
  'k8s.volume.inodes': {title: 'Volume total inodes', category: 'storage', tier: 'advanced', format: 'count', help: 'Maximum files allowed on volume'},
  'k8s.volume.inodes.free': {title: 'Volume free inodes', category: 'storage', tier: 'advanced', format: 'count', help: 'Remaining free file slots on volume'},
  'k8s.volume.inodes.used': {title: 'Volume used inodes', category: 'storage', tier: 'advanced', format: 'count', help: 'Used file slots on volume'},
};

export function describeMetric(name, unit = '', attrs = {}) {
  const flat = flattenAttributes(attrs);
  const known = METRIC_CATALOG[name];
  let meta;
  if (known) {
    meta = {...known};
  } else {
    const lower = String(name || '').toLowerCase();
    let category = 'other';
    if (lower.includes('cpu')) category = 'cpu';
    else if (lower.includes('mem') || lower.includes('rss') || lower.includes('oom')) category = 'memory';
    else if (lower.includes('net') || lower.includes('http') || lower.includes('tcp') || lower.includes('socket')) category = 'network';
    else if (lower.includes('disk') || lower.includes('volume') || lower.includes('filesystem') || lower.includes('storage') || lower.includes('blockio')) category = 'storage';
    const format = unit === 'By' || unit === 'bytes' ? 'bytes' : unit === '{cpu}' ? 'cpu' : unit === '%' ? 'percent' : unit === 's' ? 'seconds' : unit === '1' ? 'count' : 'raw';
    const pretty = String(name || 'Metric').replace(/^(k8s\.node|k8s\.pod|k8s|container)\./, '').replace(/[._]+/g, ' ');
    const title = pretty ? pretty[0].toUpperCase() + pretty.slice(1) : 'Metric';
    meta = {title, category, tier: 'primary', format, help: ''};
  }
  if (name?.endsWith('.network.io') && flat.direction) {
    meta.title = flat.direction === 'receive' ? 'Network received' : flat.direction === 'transmit' ? 'Network transmitted' : `${meta.title} (${flat.direction})`;
  }
  if (name?.endsWith('.network.errors') && flat.direction) {
    meta.title = flat.direction === 'receive' ? 'Network receive errors' : flat.direction === 'transmit' ? 'Network transmit errors' : `${meta.title} (${flat.direction})`;
  }
  if (flat['k8s.volume.name']) {
    meta.subtitle = `Volume: ${flat['k8s.volume.name']}`;
  } else if (flat.interface) {
    meta.subtitle = `Interface ${flat.interface}`;
  }
  return meta;
}

export function formatMetricValue(value, unit, format) {
  if (value == null || !Number.isFinite(Number(value))) return '—';
  const num = Number(value);
  if (format === 'bytes' || unit === 'By' || unit === 'bytes') return formatBytes(num);
  if (format === 'cpu' || unit === '{cpu}') return formatCpu(num);
  if (format === 'percent' || unit === '%') return `${num >= 10 ? Math.round(num) : num.toFixed(1)}%`;
  if (format === 'duration') return num >= 120 ? formatDuration(num) : `${Number.isInteger(num) ? num : num.toFixed(2)} s`;
  if (format === 'seconds' || unit === 's') return `${Number.isInteger(num) ? num : num.toFixed(2)} s`;
  if (format === 'count' || unit === '1') return formatCount(num);
  const formatted = Number.isInteger(num) ? num.toLocaleString() : num.toFixed(2);
  return unit ? `${formatted} ${unit}` : formatted;
}

function numericValue(record) {
  const raw = record.intValue !== undefined && record.intValue !== '' ? Number(record.intValue) : Number(record.value);
  return Number.isFinite(raw) ? raw : null;
}

// Compute per-second rate from consecutive points of a monotonic cumulative sum counter.
function computeRate(points) {
  if (points.length < 2) return null;
  const latest = points.at(-1);
  for (let i = points.length - 2; i >= 0; i--) {
    const prev = points[i];
    const dt = (latest.t - prev.t) / 1000;
    const dv = latest.v - prev.v;
    if (dt >= 0.5 && dv >= 0) return dv / dt;
  }
  return null;
}

// Group raw telemetry records into distinct clean time series, splitting colliding simultaneous
// multi-volume records (when older controllers omit k8s.volume.name) so charts never sawtooth.
export function groupMetricSeries(records, {omitApp = false} = {}) {
  const rawGroups = new Map();
  const instancesPerApp = new Map();

  for (const record of records || []) {
    const appKey = record.identity?.application || record.identity?.node || '';
    if (record.identity?.instance) {
      let set = instancesPerApp.get(appKey);
      if (!set) {
        set = new Set();
        instancesPerApp.set(appKey, set);
      }
      set.add(record.identity.instance);
    }
    const key = JSON.stringify([
      record.name,
      record.unit,
      record.kind,
      record.temporality,
      record.collector,
      record.identity,
      Object.entries(record.attributes || {}).sort(),
    ]);
    const list = rawGroups.get(key) || [];
    list.push(record);
    rawGroups.set(key, list);
  }

  const seriesList = [];
  for (const [baseKey, list] of rawGroups) {
    list.sort((a, b) => new Date(a.observedAt) - new Date(b.observedAt));

    // Bucket by timestamp (10ms precision) to detect simultaneous un-labelled volume collisions.
    const buckets = new Map();
    let maxBucket = 1;
    for (const record of list) {
      const t = new Date(record.observedAt).getTime();
      const bucketKey = Number.isFinite(t) ? Math.round(t / 10) : record.observedAt;
      const bucket = buckets.get(bucketKey) || [];
      bucket.push(record);
      buckets.set(bucketKey, bucket);
      if (bucket.length > maxBucket) maxBucket = bucket.length;
    }

    const last = list.at(-1);
    const appKey = last.identity?.application || last.identity?.node || '';
    const multipleInstances = (instancesPerApp.get(appKey)?.size || 0) > 1;
    const meta = describeMetric(last.name, last.unit, last.attributes);
    const flatAttrs = flattenAttributes(last.attributes);

    if (maxBucket > 1 && last.name?.startsWith('k8s.volume.')) {
      // Split simultaneous unlabeled volumes by descending value rank at each timestamp,
      // deduplicating identical small mounts (e.g. multiple 16 MiB tmpfs token mounts).
      const slots = Array.from({length: maxBucket}, () => []);
      for (const bucket of buckets.values()) {
        bucket.sort((a, b) => (numericValue(b) ?? 0) - (numericValue(a) ?? 0));
        bucket.forEach((rec, idx) => slots[idx].push(rec));
      }
      const seenSignature = new Set();
      let volIndex = 0;
      for (const slotRecords of slots) {
        if (!slotRecords.length) continue;
        slotRecords.sort((a, b) => new Date(a.observedAt) - new Date(b.observedAt));
        const latestVal = numericValue(slotRecords.at(-1));
        const sig = `${last.name}:${latestVal}`;
        if (seenSignature.has(sig) && latestVal != null && latestVal <= 32 * 1024 * 1024) continue;
        seenSignature.add(sig);
        volIndex++;
        const volLabel = latestVal != null && latestVal >= 1024 ** 3 ? `Disk volume #${volIndex}` : `Mount #${volIndex}`;
        seriesList.push(buildSeriesEntry(`${baseKey}#vol${volIndex}`, slotRecords, {...meta, subtitle: volLabel}, flatAttrs, {omitApp, multipleInstances}));
      }
    } else {
      seriesList.push(buildSeriesEntry(baseKey, list, meta, flatAttrs, {omitApp, multipleInstances}));
    }
  }

  return seriesList;
}

function buildSeriesEntry(key, records, meta, flatAttrs, {omitApp, multipleInstances}) {
  const last = records.at(-1);
  const points = records
    .map(record => ({t: new Date(record.observedAt).getTime(), v: numericValue(record)}))
    .filter(p => Number.isFinite(p.t) && p.v !== null);

  const isCumulative = last.kind === 'sum' && last.temporality === 2;
  const latestValue = numericValue(last);
  const rate = isCumulative ? computeRate(points) : null;

  let displayValue = formatMetricValue(latestValue, last.unit, meta.format);
  let rateText = '';
  if (rate != null) {
    if (meta.format === 'bytes' || last.unit === 'By') rateText = formatBytesRate(rate);
    else if (meta.category === 'cpu' && (meta.format === 'duration' || last.unit === 's')) rateText = formatCpu(rate);
    else rateText = `${formatCount(rate)}/s`;
  }

  // Promote network errors to primary only when errors > 0.
  let tier = meta.tier;
  if (last.name?.endsWith('.network.errors') && latestValue > 0) tier = 'primary';

  return {
    key,
    name: last.name,
    unit: last.unit || '',
    kind: last.kind || 'metric',
    temporality: last.temporality,
    isCumulative,
    identity: last.identity || {},
    identityLabel: formatIdentity(last.identity, {omitApp, showInstance: multipleInstances}),
    instanceFull: last.identity?.instance || '',
    attributes: last.attributes || {},
    flatAttrs,
    meta,
    category: meta.category,
    tier,
    records,
    points,
    latestValue,
    displayValue,
    rate,
    rateText,
    observedAt: last.observedAt,
    startTime: last.startTime,
  };
}

// Build a clean CSP-safe SVG chart with subtle guide lines, area tint and latest marker.
function metricChart(entry) {
  const points = entry.points;
  if (points.length < 2) {
    return element('p', 'chart-placeholder', 'Waiting for more samples');
  }
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 320 80');
  svg.classList.add('sparkline');
  svg.setAttribute('role', 'img');
  svg.setAttribute(
    'aria-label',
    `${entry.meta.title}: ${points.length} observations from ${formatMetricValue(points[0].v, entry.unit, entry.meta.format)} to ${formatMetricValue(points.at(-1).v, entry.unit, entry.meta.format)}`
  );

  const values = points.map(p => p.v);
  const min = Math.min(...values);
  const max = Math.max(...values);
  const begin = points[0].t;
  const end = points.at(-1).t;
  const spanT = end - begin || 1;
  const spanV = max - min;

  // Subtle reference guide lines.
  for (const y of [12, 40, 68]) {
    const guide = document.createElementNS(svg.namespaceURI, 'line');
    guide.setAttribute('x1', '6');
    guide.setAttribute('x2', '314');
    guide.setAttribute('y1', String(y));
    guide.setAttribute('y2', String(y));
    guide.classList.add('sparkline-guide');
    svg.append(guide);
  }

  const coords = points.map((p, index) => {
    const x = end === begin ? 6 + (index / Math.max(1, points.length - 1)) * 308 : 6 + ((p.t - begin) / spanT) * 308;
    const y = spanV === 0 ? 40 : 68 - ((p.v - min) / spanV) * 54;
    return [Math.round(x * 10) / 10, Math.round(y * 10) / 10];
  });

  const polylinePoints = coords.map(([x, y]) => `${x},${y}`).join(' ');
  const areaPoints = `6,68 ${polylinePoints} ${coords.at(-1)[0]},68`;

  const area = document.createElementNS(svg.namespaceURI, 'polygon');
  area.setAttribute('points', areaPoints);
  area.classList.add('sparkline-area');
  svg.append(area);

  const line = document.createElementNS(svg.namespaceURI, 'polyline');
  line.setAttribute('points', polylinePoints);
  line.setAttribute('fill', 'none');
  line.setAttribute('stroke', 'currentColor');
  line.setAttribute('stroke-width', '1.75');
  line.setAttribute('stroke-linejoin', 'round');
  line.setAttribute('stroke-linecap', 'round');
  svg.append(line);

  const [lastX, lastY] = coords.at(-1);
  const dot = document.createElementNS(svg.namespaceURI, 'circle');
  dot.setAttribute('cx', String(lastX));
  dot.setAttribute('cy', String(lastY));
  dot.setAttribute('r', '2.8');
  dot.classList.add('sparkline-dot');
  svg.append(dot);

  return svg;
}

function buildSeriesCard(entry) {
  const card = element('article', 'series-card');
  card.observationKey = entry.key;

  const head = element('div', 'series-card-head');
  const titleWrap = element('div', 'series-title-wrap');
  const title = element('h3', '', entry.meta.title);
  title.title = entry.name;
  titleWrap.append(title);
  const subtitleParts = [entry.identityLabel, entry.meta.subtitle].filter(Boolean);
  const idLine = element('p', 'series-identity', subtitleParts.join(' · '));
  if (entry.instanceFull) idLine.title = `Instance: ${entry.instanceFull} · Metric: ${entry.name}`;
  titleWrap.append(idLine);
  head.append(titleWrap);

  const valueRow = element('div', 'series-value-row');
  const val = element('strong', 'series-value', entry.displayValue);
  if (entry.latestValue != null) val.title = `${entry.latestValue} ${entry.unit}`.trim();
  valueRow.append(val);
  if (entry.rateText) {
    valueRow.append(element('span', 'series-rate-badge', entry.rateText));
  }

  card.append(head, valueRow, metricChart(entry));

  // Min / Max / Time window stats bar when we have multiple points.
  const stats = element('div', 'series-stats');
  if (entry.points.length >= 2) {
    const vals = entry.points.map(p => p.v);
    const min = Math.min(...vals);
    const max = Math.max(...vals);
    stats.append(
      element('span', '', `Min ${formatMetricValue(min, entry.unit, entry.meta.format)}`),
      element('span', '', `Max ${formatMetricValue(max, entry.unit, entry.meta.format)}`),
      element('span', '', `${formatTimeShort(entry.points[0].t)} – ${formatTimeShort(entry.points.at(-1).t)}`)
    );
  } else {
    stats.append(element('span', '', `Latest ${formatTimeShort(entry.observedAt)}`));
  }
  card.append(stats);

  const caption = element(
    'p',
    'series-caption',
    `${entry.records.length} sample${entry.records.length === 1 ? '' : 's'} · ${entry.kind}${entry.temporality ? (entry.temporality === 2 ? ' · cumulative' : ' · delta') : ''} · ${formatRelativeTime(entry.observedAt)}`
  );
  card.append(caption);

  // Clean inline attribute chips for useful dimensions (direction, interface, volume, etc.).
  const attrEntries = Object.entries(entry.flatAttrs || {});
  if (attrEntries.length) {
    const chips = element('div', 'series-attrs');
    for (const [k, v] of attrEntries.slice(0, 4)) {
      chips.append(element('span', 'attr-chip', `${k}: ${v}`));
    }
    card.append(chips);
  }

  // Keep raw metric details & OTLP labels expandable without cluttering the card.
  const detailPayload = {
    metric: entry.name,
    unit: entry.unit || undefined,
    identity: entry.identity,
    labels: entry.flatAttrs,
  };
  card.append(JsonDetails('Details & labels', detailPayload));
  return card;
}

export function updateSeriesCard(current, next) {
  for (const selector of ['h3', '.series-identity', '.series-value', '.series-caption']) {
    const target = current.querySelector(selector);
    const source = next.querySelector(selector);
    if (target && source) {
      text(target, source.textContent);
      if (source.title) target.title = source.title;
    }
  }
  const curRate = current.querySelector('.series-rate-badge');
  const nextRate = next.querySelector('.series-rate-badge');
  if (curRate && nextRate) text(curRate, nextRate.textContent);
  else if (!curRate && nextRate) current.querySelector('.series-value-row')?.append(nextRate.cloneNode(true));
  else if (curRate && !nextRate) curRate.remove();

  const curStats = current.querySelector('.series-stats');
  const nextStats = next.querySelector('.series-stats');
  if (curStats && nextStats) curStats.replaceWith(nextStats.cloneNode(true));

  const chart = current.querySelector('.sparkline,.chart-placeholder');
  const replacement = next.querySelector('.sparkline,.chart-placeholder');
  if (chart && replacement) {
    if (chart.tagName !== replacement.tagName) {
      chart.replaceWith(replacement);
    } else if (chart.classList.contains('sparkline')) {
      chart.setAttribute('aria-label', replacement.getAttribute('aria-label'));
      const curPoly = chart.querySelector('polyline');
      const nextPoly = replacement.querySelector('polyline');
      if (curPoly && nextPoly) curPoly.setAttribute('points', nextPoly.getAttribute('points'));
      const curArea = chart.querySelector('polygon');
      const nextArea = replacement.querySelector('polygon');
      if (curArea && nextArea) curArea.setAttribute('points', nextArea.getAttribute('points'));
      const curDot = chart.querySelector('circle');
      const nextDot = replacement.querySelector('circle');
      if (curDot && nextDot) {
        curDot.setAttribute('cx', nextDot.getAttribute('cx'));
        curDot.setAttribute('cy', nextDot.getAttribute('cy'));
      }
    }
  }
}

// Render categorized metric series grouped into CPU, Memory, Network, Storage and Other sections.
export function MetricSeries(records, {omitApp = false, category = 'all', scope = 'all', showAdvanced = false} = {}) {
  let series = groupMetricSeries(records, {omitApp});

  if (scope === 'node') {
    series = series.filter(s => !s.identity?.application);
  } else if (scope && scope !== 'all') {
    series = series.filter(s => s.identity?.application === scope);
  }

  if (category && category !== 'all') {
    series = series.filter(s => s.category === category);
  }

  // If container-level metrics exist for an app, keep pod-level duplicates in advanced tier.
  const hasContainerCpu = new Set(series.filter(s => s.name === 'container.cpu.usage').map(s => s.identity?.application));
  const hasContainerMem = new Set(series.filter(s => s.name === 'container.memory.working_set').map(s => s.identity?.application));
  const hasWorkingSet = new Set(series.filter(s => s.name?.endsWith('.memory.working_set')).map(s => `${s.identity?.application || ''}:${s.identity?.component || ''}`));

  for (const entry of series) {
    const compKey = `${entry.identity?.application || ''}:${entry.identity?.component || ''}`;
    if (entry.name === 'container.memory.usage' && hasWorkingSet.has(compKey)) entry.tier = 'advanced';
    if (entry.name === 'k8s.pod.cpu.usage' && hasContainerCpu.has(entry.identity?.application)) entry.tier = 'advanced';
    if (entry.name === 'k8s.pod.memory.working_set' && hasContainerMem.has(entry.identity?.application)) entry.tier = 'advanced';
  }

  const primary = series.filter(s => s.tier === 'primary');
  const advanced = series.filter(s => s.tier !== 'primary');
  const visiblePrimary = primary.length ? primary : series;
  const visibleAdvanced = primary.length ? advanced : [];

  const root = element('div', 'metric-categories');

  for (const cat of METRIC_CATEGORIES) {
    const items = visiblePrimary.filter(s => s.category === cat.id);
    const advItems = showAdvanced ? visibleAdvanced.filter(s => s.category === cat.id) : [];
    const combined = [...items, ...advItems];
    if (!combined.length) continue;

    const section = element('section', 'metric-category');
    section.dataset.category = cat.id;
    const header = element('div', 'metric-category-header');
    header.append(element('h3', 'metric-category-title', cat.label), element('span', 'count', combined.length));
    const grid = element('div', 'series-grid');
    for (const entry of combined) {
      grid.append(buildSeriesCard(entry));
    }
    section.append(header, grid);
    root.append(section);
  }

  if (!showAdvanced && visibleAdvanced.length) {
    const disclosure = element('details', 'metric-advanced-disclosure');
    disclosure.append(element('summary', '', `Low-level & diagnostic metrics (${visibleAdvanced.length})`));
    const grid = element('div', 'series-grid');
    for (const entry of visibleAdvanced) {
      grid.append(buildSeriesCard(entry));
    }
    disclosure.append(grid);
    root.append(disclosure);
  }

  return root;
}

// Compute latest values per metric name (optionally filtered by predicate) for KPI summaries.
function latestMetric(records, name, predicate = () => true) {
  let best = null;
  for (const record of records || []) {
    if (record.name !== name || !predicate(record)) continue;
    if (!best || new Date(record.observedAt) > new Date(best.observedAt)) best = record;
  }
  return best;
}

function metricSeriesPoints(records, name, predicate = () => true) {
  return (records || [])
    .filter(r => r.name === name && predicate(r))
    .sort((a, b) => new Date(a.observedAt) - new Date(b.observedAt))
    .map(r => ({t: new Date(r.observedAt).getTime(), v: numericValue(r)}))
    .filter(p => Number.isFinite(p.t) && p.v !== null);
}

// Extract structured server/node health metrics from telemetry records.
export function extractNodeSummary(records) {
  const isNode = r => !r.identity?.application && r.identity?.node;
  const nodeRec = (records || []).find(isNode);
  if (!nodeRec) return null;

  const cpu = latestMetric(records, 'k8s.node.cpu.usage', isNode);
  const memWorking = latestMetric(records, 'k8s.node.memory.working_set', isNode);
  const memAvail = latestMetric(records, 'k8s.node.memory.available', isNode);
  const memRss = latestMetric(records, 'k8s.node.memory.rss', isNode);
  const fsUsed = latestMetric(records, 'k8s.node.filesystem.usage', isNode);
  const fsAvail = latestMetric(records, 'k8s.node.filesystem.available', isNode);
  const fsCap = latestMetric(records, 'k8s.node.filesystem.capacity', isNode);

  const memUsedBytes = memWorking ? numericValue(memWorking) : null;
  const memAvailBytes = memAvail ? numericValue(memAvail) : null;
  const memTotalBytes = memUsedBytes != null && memAvailBytes != null ? memUsedBytes + memAvailBytes : null;
  const memRatio = memUsedBytes != null && memTotalBytes > 0 ? memUsedBytes / memTotalBytes : null;

  const diskUsedBytes = fsUsed ? numericValue(fsUsed) : null;
  const diskAvailBytes = fsAvail ? numericValue(fsAvail) : null;
  const diskCapBytes = fsCap ? numericValue(fsCap) : (diskUsedBytes != null && diskAvailBytes != null ? diskUsedBytes + diskAvailBytes : null);
  const diskRatio = diskUsedBytes != null && diskCapBytes > 0 ? diskUsedBytes / diskCapBytes : null;

  let uptimeSeconds = null;
  const startRaw = cpu?.startTime || memWorking?.startTime || fsCap?.startTime;
  if (startRaw) {
    const startMs = new Date(startRaw).getTime();
    if (Number.isFinite(startMs) && new Date(startMs).getUTCFullYear() > 2000) {
      uptimeSeconds = Math.max(0, (Date.now() - startMs) / 1000);
    }
  }

  return {
    node: nodeRec.identity.node,
    observedAt: cpu?.observedAt || memWorking?.observedAt || nodeRec.observedAt,
    cpuCores: cpu ? numericValue(cpu) : null,
    memUsedBytes,
    memAvailBytes,
    memTotalBytes,
    memRssBytes: memRss ? numericValue(memRss) : null,
    memRatio,
    diskUsedBytes,
    diskAvailBytes,
    diskCapBytes,
    diskRatio,
    uptimeSeconds,
  };
}

// Extract structured application resource & network summary from telemetry + deployment spec.
export function extractAppSummary(records, {appName, deployment, observed} = {}) {
  const appRecs = (records || []).filter(r => !appName || r.identity?.application === appName);
  const components = new Map();

  for (const r of appRecs) {
    const comp = r.identity?.component;
    if (!comp) continue;
    const entry = components.get(comp) || {name: comp, cpuCores: null, memBytes: null, memAvailBytes: null, memRssBytes: null, diskUsedBytes: null};
    const val = numericValue(r);
    if (val == null) continue;
    if (r.name === 'container.cpu.usage' && (!entry.cpuTime || new Date(r.observedAt) > entry.cpuTime)) {
      entry.cpuCores = val;
      entry.cpuTime = new Date(r.observedAt);
    }
    if (r.name === 'container.memory.working_set' && (!entry.memTime || new Date(r.observedAt) > entry.memTime)) {
      entry.memBytes = val;
      entry.memTime = new Date(r.observedAt);
    }
    if (r.name === 'container.memory.available' && (!entry.memAvailTime || new Date(r.observedAt) > entry.memAvailTime)) {
      entry.memAvailBytes = val;
      entry.memAvailTime = new Date(r.observedAt);
    }
    if (r.name === 'container.memory.rss' && (!entry.rssTime || new Date(r.observedAt) > entry.rssTime)) {
      entry.memRssBytes = val;
      entry.rssTime = new Date(r.observedAt);
    }
    if (r.name === 'container.filesystem.usage' && (!entry.fsTime || new Date(r.observedAt) > entry.fsTime)) {
      entry.diskUsedBytes = val;
      entry.fsTime = new Date(r.observedAt);
    }
    components.set(comp, entry);
  }

  const componentList = [...components.values()].sort((a, b) => (a.name === 'app' ? -1 : b.name === 'app' ? 1 : a.name.localeCompare(b.name)));

  // Attach configured resource limits from deployment spec, falling back to telemetry working_set + available.
  const spec = deployment?.spec || {};
  let totalCpuLimit = parseCpuCores(spec.resources?.cpu);
  let totalMemLimit = parseByteSize(spec.resources?.memory);
  for (const [name, sidecar] of Object.entries(spec.sidecars || {})) {
    const scCpu = parseCpuCores(sidecar.resources?.cpu);
    const scMem = parseByteSize(sidecar.resources?.memory);
    if (scCpu != null) totalCpuLimit = (totalCpuLimit || 0) + scCpu;
    if (scMem != null) totalMemLimit = (totalMemLimit || 0) + scMem;
    const comp = components.get(name);
    if (comp) {
      comp.cpuLimit = scCpu;
      comp.memLimit = scMem;
    }
  }
  const primaryComp = components.get('app');
  if (primaryComp) {
    primaryComp.cpuLimit = parseCpuCores(spec.resources?.cpu);
    primaryComp.memLimit = parseByteSize(spec.resources?.memory);
  }
  for (const comp of componentList) {
    if (comp.memLimit == null && comp.memBytes != null && comp.memAvailBytes != null && comp.memAvailBytes > 0) {
      comp.memLimit = comp.memBytes + comp.memAvailBytes;
    }
  }
  if (totalMemLimit == null) {
    const inferredMemLimits = componentList.map(c => c.memLimit).filter(v => v != null);
    if (inferredMemLimits.length) totalMemLimit = inferredMemLimits.reduce((a, b) => a + b, 0);
  }
  if (totalMemLimit == null) {
    const podMemAvail = latestMetric(appRecs, 'k8s.pod.memory.available');
    const podMemWork = latestMetric(appRecs, 'k8s.pod.memory.working_set');
    if (podMemAvail && podMemWork) {
      const sum = (numericValue(podMemAvail) || 0) + (numericValue(podMemWork) || 0);
      if (sum > 0) totalMemLimit = sum;
    }
  }
  if (totalCpuLimit == null && observed?.usage?.cpuCapacityCores > 0) {
    totalCpuLimit = observed.usage.cpuCapacityCores;
  }
  if (totalMemLimit == null && observed?.usage?.memoryLimitBytes > 0) {
    totalMemLimit = observed.usage.memoryLimitBytes;
  }

  const podCpu = latestMetric(appRecs, 'k8s.pod.cpu.usage');
  const podMem = latestMetric(appRecs, 'k8s.pod.memory.working_set');
  const sumCompCpu = componentList.some(c => c.cpuCores != null) ? componentList.reduce((sum, c) => sum + (c.cpuCores || 0), 0) : null;
  const sumCompMem = componentList.some(c => c.memBytes != null) ? componentList.reduce((sum, c) => sum + (c.memBytes || 0), 0) : null;

  const cpuCores = sumCompCpu ?? (podCpu ? numericValue(podCpu) : observed?.usage?.cpuCores ?? null);
  const memBytes = sumCompMem ?? (podMem ? numericValue(podMem) : observed?.usage?.memoryBytes ?? null);

  // Network receive / transmit totals and rates.
  const isRx = r => flattenAttributes(r.attributes).direction === 'receive';
  const isTx = r => flattenAttributes(r.attributes).direction === 'transmit';
  const rxPts = metricSeriesPoints(appRecs, 'k8s.pod.network.io', isRx);
  const txPts = metricSeriesPoints(appRecs, 'k8s.pod.network.io', isTx);
  const rxErr = latestMetric(appRecs, 'k8s.pod.network.errors', isRx);
  const txErr = latestMetric(appRecs, 'k8s.pod.network.errors', isTx);
  const netErrors = (rxErr ? numericValue(rxErr) || 0 : 0) + (txErr ? numericValue(txErr) || 0 : 0);

  // Storage: pick the primary (largest) volume capacity & available at latest timestamp, plus ephemeral disk usage.
  const podFsUsed = latestMetric(appRecs, 'k8s.pod.filesystem.usage');
  const volCaps = appRecs.filter(r => r.name === 'k8s.volume.capacity');
  const volAvails = appRecs.filter(r => r.name === 'k8s.volume.available');
  let volumeCapBytes = null;
  let volumeAvailBytes = null;
  if (volCaps.length) {
    const latestTs = volCaps.reduce((best, r) => (new Date(r.observedAt) > new Date(best) ? r.observedAt : best), volCaps[0].observedAt);
    const sameTsCaps = volCaps.filter(r => r.observedAt === latestTs).map(numericValue).filter(v => v != null);
    if (sameTsCaps.length) volumeCapBytes = Math.max(...sameTsCaps);
  }
  if (volAvails.length) {
    const latestTs = volAvails.reduce((best, r) => (new Date(r.observedAt) > new Date(best) ? r.observedAt : best), volAvails[0].observedAt);
    const sameTsAvails = volAvails.filter(r => r.observedAt === latestTs).map(numericValue).filter(v => v != null);
    if (sameTsAvails.length) volumeAvailBytes = Math.max(...sameTsAvails);
  }

  return {
    cpuCores,
    cpuLimit: totalCpuLimit,
    memBytes,
    memLimit: totalMemLimit,
    rxBytes: rxPts.at(-1)?.v ?? null,
    txBytes: txPts.at(-1)?.v ?? null,
    rxRate: computeRate(rxPts),
    txRate: computeRate(txPts),
    netErrors,
    ephemeralUsedBytes: podFsUsed ? numericValue(podFsUsed) : null,
    volumeCapBytes,
    volumeAvailBytes,
    components: componentList,
  };
}

function kpiCard({label, value, detail, ratio, tone = 'default', meta}) {
  const card = element('article', 'kpi-card');
  const head = element('div', 'kpi-card-head');
  head.append(element('span', 'kpi-label', label));
  if (meta) head.append(element('span', 'kpi-meta', meta));
  card.append(head, element('strong', 'kpi-value', value));
  if (ratio != null && Number.isFinite(ratio)) {
    const barTone = ratio >= 0.85 ? 'attention' : tone;
    card.append(UsageBar(ratio, {tone: barTone, label: `${label} ${formatPercent(ratio)}`}));
  }
  if (detail) card.append(element('p', 'kpi-detail', detail));
  return card;
}

// Render the top KPI summary strip for either Server Monitoring or App Metrics.
export function MetricSummary(records, {appName = null, deployment = null, observed = null, snapshot = null} = {}) {
  const wrapper = element('div', 'metric-summary-wrap');

  if (!appName) {
    const node = extractNodeSummary(records);
    const apps = snapshot?.applications || [];
    const runningApps = apps.filter(a => a.available && a.running).length;
    if (!node && !apps.length) return wrapper;

    const strip = element('div', 'kpi-strip');
    if (node) {
      strip.append(
        kpiCard({
          label: 'Server CPU',
          value: node.cpuCores != null ? formatCpu(node.cpuCores) : '—',
          meta: node.uptimeSeconds != null ? `Up ${formatDuration(node.uptimeSeconds)}` : node.node,
          detail: `Node · ${node.node}`,
        }),
        kpiCard({
          label: 'Server Memory',
          value: node.memUsedBytes != null ? formatBytes(node.memUsedBytes) : '—',
          meta: node.memRatio != null ? formatPercent(node.memRatio) : '',
          ratio: node.memRatio,
          detail:
            node.memTotalBytes != null
              ? `${formatBytes(node.memAvailBytes)} free of ${formatBytes(node.memTotalBytes)}${node.memRssBytes != null ? ` · RSS ${formatBytes(node.memRssBytes)}` : ''}`
              : 'Working set memory',
        }),
        kpiCard({
          label: 'Server Disk',
          value: node.diskUsedBytes != null ? formatBytes(node.diskUsedBytes) : '—',
          meta: node.diskRatio != null ? formatPercent(node.diskRatio) : '',
          ratio: node.diskRatio,
          detail:
            node.diskCapBytes != null
              ? `${formatBytes(node.diskAvailBytes)} free of ${formatBytes(node.diskCapBytes)}`
              : 'Filesystem usage',
        })
      );
    }
    const telemetry = snapshot?.telemetry;
    strip.append(
      kpiCard({
        label: 'Workloads & Telemetry',
        value: apps.length ? `${runningApps} / ${apps.length} running` : `${telemetry?.accepted ? formatCount(telemetry.accepted) : '0'} samples`,
        meta: telemetry?.fresh ? 'Live' : 'Idle',
        detail: telemetry
          ? `${formatCount(telemetry.accepted)} accepted · ${formatCount(telemetry.rejected)} rejected · ${snapshot?.runtime || 'runtime'}`
          : 'Waiting for controller snapshot',
      })
    );
    wrapper.append(strip);
    return wrapper;
  }

  // Application-scoped summary strip.
  const summary = extractAppSummary(records, {appName, deployment, observed});
  const strip = element('div', 'kpi-strip');

  const cpuRatio = summary.cpuCores != null && summary.cpuLimit > 0 ? summary.cpuCores / summary.cpuLimit : null;
  const memRatio = summary.memBytes != null && summary.memLimit > 0 ? summary.memBytes / summary.memLimit : null;

  strip.append(
    kpiCard({
      label: 'CPU usage',
      value: summary.cpuCores != null ? formatCpu(summary.cpuCores) : '—',
      meta: cpuRatio != null ? formatPercent(cpuRatio) : '',
      ratio: cpuRatio,
      detail: summary.cpuLimit ? `Limit ${formatCpu(summary.cpuLimit)}` : 'Active container CPU',
    }),
    kpiCard({
      label: 'Active memory',
      value: summary.memBytes != null ? formatBytes(summary.memBytes) : '—',
      meta: memRatio != null ? formatPercent(memRatio) : '',
      ratio: memRatio,
      detail: summary.memLimit ? `Limit ${formatBytes(summary.memLimit)}` : 'Working set memory',
    }),
    kpiCard({
      label: 'Network I/O',
      value:
        summary.rxBytes != null || summary.txBytes != null
          ? `↓ ${formatBytes(summary.rxBytes || 0)} · ↑ ${formatBytes(summary.txBytes || 0)}`
          : '—',
      meta: summary.netErrors > 0 ? `${summary.netErrors} err` : '0 errors',
      tone: summary.netErrors > 0 ? 'attention' : 'default',
      detail:
        summary.rxRate != null || summary.txRate != null
          ? `Live rate: ↓ ${formatBytesRate(summary.rxRate || 0)} · ↑ ${formatBytesRate(summary.txRate || 0)}`
          : 'Cumulative pod transfer',
    }),
    kpiCard({
      label: 'Storage',
      value:
        summary.ephemeralUsedBytes != null
          ? formatBytes(summary.ephemeralUsedBytes)
          : summary.volumeAvailBytes != null
            ? `${formatBytes(summary.volumeAvailBytes)} free`
            : '—',
      meta: summary.volumeCapBytes != null ? `${formatBytes(summary.volumeCapBytes)} disk` : '',
      ratio:
        summary.volumeCapBytes != null && summary.volumeAvailBytes != null && summary.volumeCapBytes > 0
          ? (summary.volumeCapBytes - summary.volumeAvailBytes) / summary.volumeCapBytes
          : null,
      detail:
        summary.volumeAvailBytes != null
          ? `${formatBytes(summary.volumeAvailBytes)} free on host volume`
          : 'Container filesystem usage',
    })
  );
  wrapper.append(strip);

  // Per-component breakdown when an app has multiple containers (e.g., app + storage sidecar).
  if (summary.components.length > 1) {
    const compStrip = element('div', 'component-breakdown');
    for (const comp of summary.components) {
      const item = element('div', 'component-pill');
      const head = element('div', 'component-pill-head');
      head.append(element('strong', '', comp.name), element('span', 'muted', comp.name === 'app' ? 'Primary' : 'Sidecar'));
      const stats = element('div', 'component-pill-stats');
      stats.append(
        element('span', '', `CPU: ${comp.cpuCores != null ? formatCpu(comp.cpuCores) : '—'}${comp.cpuLimit ? ` / ${formatCpu(comp.cpuLimit)}` : ''}`),
        element('span', '', `Memory: ${comp.memBytes != null ? formatBytes(comp.memBytes) : '—'}${comp.memLimit ? ` / ${formatBytes(comp.memLimit)}` : ''}`)
      );
      item.append(head, stats);
      compStrip.append(item);
    }
    wrapper.append(compStrip);
  }

  return wrapper;
}
