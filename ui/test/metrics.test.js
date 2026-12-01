import test from 'node:test';
import assert from 'node:assert/strict';
import {parseHTML} from 'linkedom';
import {
  formatBytes,
  formatCpu,
  formatIdentity,
  formatImage,
  shortHash,
  looksLikeHash,
  flattenAttributes,
} from '../src/format.js';
import {
  MetricSeries,
  MetricSummary,
  extractNodeSummary,
  extractAppSummary,
  groupMetricSeries,
} from '../src/metrics.js';

function setupDom() {
  const {document, window} = parseHTML('<!doctype html><html><body></body></html>');
  globalThis.document = document;
  globalThis.window = window;
}

test('formatters clean up raw hashes, image digests, bytes, CPU and OTLP attributes', () => {
  assert.equal(looksLikeHash('c57bc388-a13d-44e5-a571-1211482a79cf'), true);
  assert.equal(looksLikeHash('8f6ce3fb4043b349e90ab385b2c60faa42e0909cee97c2acdd60daa62e0b66fb'), true);
  assert.equal(looksLikeHash('rev-26'), false);
  assert.equal(shortHash('c57bc388-a13d-44e5-a571-1211482a79cf'), 'c57bc388');
  assert.equal(shortHash('sha256:8d53a573f506f10c10d783b1e91f4b8d6c78931b89078c843c148d2c430c3e47'), '8d53a573');

  assert.equal(formatImage('hostlier.local/artifacts@sha256:8d53a573f506f10c10d783b1e91f4b8d6c78931b89078c843c148d2c430c3e47').label, 'Local build · 8d53a573');
  assert.equal(formatImage('ghcr.io/writingmargin/margin@sha256:da9068262dc5f8abc948e04601d35fbf488b72dba02c0d6c9aaeecfc7fcd861f', {compact: true}).label, 'margin · da906826');
  assert.equal(formatImage('example/faq:v27').label, 'example/faq:v27');

  assert.equal(formatBytes(16777216), '16.0 MiB');
  assert.equal(formatBytes(21184512), '20.2 MiB');
  assert.equal(formatBytes(436404961280), '406 GiB');
  assert.equal(formatCpu(0.0042), '4.2 mCPU');
  assert.equal(formatCpu(1.6168), '1.62 cores');

  assert.equal(
    formatIdentity({application: 'margin-central', component: 'app', instance: 'c57bc388-a13d-44e5-a571-1211482a79cf'}),
    'margin-central / app'
  );
  assert.equal(
    formatIdentity({application: 'margin-central', component: 'app', instance: 'c57bc388-a13d-44e5-a571-1211482a79cf'}, {omitApp: true}),
    'app'
  );
  assert.deepEqual(
    flattenAttributes({direction: {stringValue: 'receive'}, interface: {stringValue: 'eth0'}}),
    {direction: 'receive', interface: 'eth0'}
  );
});

test('metric series categorize metrics, hide raw UUIDs, and split colliding multi-volume records', () => {
  setupDom();
  const id = {application: 'margin-central', component: 'app', instance: 'c57bc388-a13d-44e5-a571-1211482a79cf'};
  const podId = {application: 'margin-central', instance: 'c57bc388-a13d-44e5-a571-1211482a79cf'};
  const records = [
    {name: 'container.cpu.usage', unit: '{cpu}', kind: 'gauge', observedAt: '2026-11-30T23:53:26Z', identity: id, value: 0.012},
    {name: 'container.cpu.usage', unit: '{cpu}', kind: 'gauge', observedAt: '2026-11-30T23:53:36Z', identity: id, value: 0.015},
    {name: 'container.memory.working_set', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:53:26Z', identity: id, intValue: '21184512', value: 21184512},
    {name: 'container.memory.working_set', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:53:36Z', identity: id, intValue: '22020096', value: 22020096},
    {name: 'container.memory.page_faults', unit: '1', kind: 'gauge', observedAt: '2026-11-30T23:53:36Z', identity: id, intValue: '999999', value: 999999},
    {name: 'k8s.pod.network.io', unit: 'By', kind: 'sum', temporality: 2, observedAt: '2026-11-30T23:53:26Z', identity: podId, intValue: '10240', value: 10240, attributes: {direction: {stringValue: 'receive'}, interface: {stringValue: 'eth0'}}},
    {name: 'k8s.pod.network.io', unit: 'By', kind: 'sum', temporality: 2, observedAt: '2026-11-30T23:53:36Z', identity: podId, intValue: '20480', value: 20480, attributes: {direction: {stringValue: 'receive'}, interface: {stringValue: 'eth0'}}},
    // Three simultaneous unlabeled volumes at each timestamp (two 16 MiB mounts + one 406 GiB disk).
    {name: 'k8s.volume.available', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:53:26Z', identity: podId, intValue: '180658839552', value: 180658839552},
    {name: 'k8s.volume.available', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:53:26Z', identity: podId, intValue: '16773120', value: 16773120},
    {name: 'k8s.volume.available', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:53:26Z', identity: podId, intValue: '16773120', value: 16773120},
    {name: 'k8s.volume.available', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:53:36Z', identity: podId, intValue: '180658696192', value: 180658696192},
    {name: 'k8s.volume.available', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:53:36Z', identity: podId, intValue: '16773120', value: 16773120},
    {name: 'k8s.volume.available', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:53:36Z', identity: podId, intValue: '16773120', value: 16773120},
  ];

  // Verify simultaneous multi-volume records split into separate smooth series (2 unique volumes, 2 samples each).
  const grouped = groupMetricSeries(records, {omitApp: true});
  const volSeries = grouped.filter(s => s.name === 'k8s.volume.available');
  assert.equal(volSeries.length, 2);
  assert.equal(volSeries[0].points.length, 2);
  assert.equal(volSeries[1].points.length, 2);

  const node = MetricSeries(records, {omitApp: true});
  const categories = [...node.querySelectorAll('.metric-category')].map(s => s.dataset.category);
  assert.deepEqual(categories, ['cpu', 'memory', 'network', 'storage']);

  // Primary cards show human-readable values and network rate, never raw UUIDs or raw By counts.
  const primaryText = [...node.querySelectorAll('.metric-category .series-card')].map(c => c.textContent).join('\n');
  assert.match(primaryText, /15\.0 mCPU/);
  assert.match(primaryText, /21\.0 MiB/);
  assert.match(primaryText, /1\.00 KiB\/s/);
  assert.match(primaryText, /168 GiB/);
  assert.doesNotMatch(primaryText, /22020096 By/);

  // Low-level metrics like page_faults live in the collapsible advanced disclosure.
  const advanced = node.querySelector('.metric-advanced-disclosure');
  assert.ok(advanced);
  assert.match(advanced.textContent, /Page faults/);
});

test('MetricSummary computes server and multi-component app KPIs with usage bars', () => {
  setupDom();
  const nodeId = {node: 'prod-box'};
  const nodeRecords = [
    {name: 'k8s.node.cpu.usage', unit: '{cpu}', kind: 'gauge', observedAt: '2026-11-30T23:56:46Z', startTime: '2026-11-20T00:00:00Z', identity: nodeId, value: 1.62},
    {name: 'k8s.node.memory.working_set', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:56:46Z', identity: nodeId, intValue: '57171173376', value: 57171173376},
    {name: 'k8s.node.memory.available', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:56:46Z', identity: nodeId, intValue: '62056153088', value: 62056153088},
    {name: 'k8s.node.filesystem.usage', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:56:46Z', identity: nodeId, intValue: '233502834688', value: 233502834688},
    {name: 'k8s.node.filesystem.available', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:56:46Z', identity: nodeId, intValue: '180658696192', value: 180658696192},
    {name: 'k8s.node.filesystem.capacity', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:56:46Z', identity: nodeId, intValue: '436404961280', value: 436404961280},
  ];
  const nodeSummary = extractNodeSummary(nodeRecords);
  assert.equal(nodeSummary.node, 'prod-box');
  assert.ok(nodeSummary.memRatio > 0.45 && nodeSummary.memRatio < 0.5);
  assert.ok(nodeSummary.diskRatio > 0.5 && nodeSummary.diskRatio < 0.56);

  const summaryNode = MetricSummary(nodeRecords, {snapshot: {runtime: 'k3s', applications: [{name: 'a', available: true, running: true}], telemetry: {fresh: true, accepted: 500, rejected: 0}}});
  assert.equal(summaryNode.querySelectorAll('.kpi-card').length, 4);
  assert.equal(summaryNode.querySelectorAll('.usage-bar').length, 2);
  assert.match(summaryNode.textContent, /1\.62 cores/);
  assert.match(summaryNode.textContent, /53\.2 GiB/);
  assert.match(summaryNode.textContent, /217 GiB/);

  const appRecords = [
    {name: 'container.cpu.usage', unit: '{cpu}', kind: 'gauge', observedAt: '2026-11-30T23:56:46Z', identity: {application: 'demo', component: 'app'}, value: 0.05},
    {name: 'container.memory.working_set', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:56:46Z', identity: {application: 'demo', component: 'app'}, intValue: '104857600', value: 104857600},
    {name: 'container.memory.available', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:56:46Z', identity: {application: 'demo', component: 'app'}, intValue: '968884224', value: 968884224},
    {name: 'container.cpu.usage', unit: '{cpu}', kind: 'gauge', observedAt: '2026-11-30T23:56:46Z', identity: {application: 'demo', component: 'storage'}, value: 0.01},
    {name: 'container.memory.working_set', unit: 'By', kind: 'gauge', observedAt: '2026-11-30T23:56:46Z', identity: {application: 'demo', component: 'storage'}, intValue: '33554432', value: 33554432},
  ];
  const appSummary = extractAppSummary(appRecords, {appName: 'demo'});
  assert.equal(appSummary.components.length, 2);
  assert.ok(appSummary.memLimit > 1000000000);
  const appNode = MetricSummary(appRecords, {appName: 'demo'});
  assert.equal(appNode.querySelectorAll('.component-pill').length, 2);
  assert.match(appNode.textContent, /storage/);
});
