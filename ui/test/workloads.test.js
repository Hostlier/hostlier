import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {parseHTML} from 'linkedom';
import {Pages} from '../src/views.js';

const html = readFileSync(new URL('../src/index.html', import.meta.url), 'utf8');
const flush = async () => {
  await new Promise(setImmediate);
  await new Promise(setImmediate);
};

function setup(path, apiHandler, initialSnapshot) {
  const {document, window} = parseHTML(html);
  globalThis.document = document;
  globalThis.window = window;
  globalThis.location = new URL(path, 'http://127.0.0.1:4177');
  globalThis.history = {
    pushState: (_, __, value) => {
      globalThis.location = new URL(value, location);
    },
    replaceState: (_, __, value) => {
      globalThis.location = new URL(value, location);
    },
  };
  const intervals = [];
  globalThis.addEventListener = () => {};
  globalThis.setInterval = fn => {
    intervals.push(fn);
    return intervals.length;
  };
  window.scrollTo = () => {};
  Object.defineProperty(window.HTMLAnchorElement.prototype, 'pathname', {
    configurable: true,
    get() {
      return new URL(this.href, location).pathname;
    },
  });
  const calls = [];
  const api = async (endpoint, body) => {
    calls.push(endpoint);
    return apiHandler(endpoint, body);
  };
  const pages = new Pages(document.getElementById('page-content'), {api});
  pages.update(initialSnapshot, {live: true, busy: false});
  return {document, window, pages, calls, intervals};
}

test('memory controller overview and detail display exports and grants', async () => {
  const memApp = {
    name: 'notes-vault',
    status: 'running',
    revision: '8f6ce3fb4043b349e90ab385b2c60faa42e0909cee97c2acdd60daa62e0b66fb',
    memorySources: {docs: {file: false}},
    spec: {kind: 'memory', name: 'notes-vault', exports: {docs: {path: '/srv/docs', protocols: ['webdav', 's3'], readOnly: true}}},
  };
  const snap = {id: 'e:1', hostname: 'nas.local', runtime: 'memory', generation: 1, observedAt: new Date().toISOString(), applications: []};
  const {document} = setup('/overview', path => {
    if (path === '/api/deployments') return {applications: [memApp]};
    if (path === '/api/tunnels') return [];
    throw new Error('Unexpected ' + path);
  }, snap);
  await flush();

  assert.equal(document.querySelector('.workload-type').textContent, 'Memory');
  assert.match(document.getElementById('page-content').textContent, /Memory exports/);
  assert.match(document.getElementById('page-content').textContent, /WEBDAV · S3/);

  const detail = setup('/deployments/notes-vault', path => {
    if (path === '/api/deployments/notes-vault') return memApp;
    if (path === '/api/memory/notes-vault/grants') return {grants: [{id: 'abcdef0123456789abcdef01', export: 'docs', readOnly: true, expiresAt: Date.now() + 3600000, revoked: false, revision: memApp.revision}]};
    throw new Error('Unexpected ' + path);
  }, snap);
  await flush();

  const text = detail.document.getElementById('page-content').textContent;
  assert.match(text, /\/srv\/docs/);
  assert.match(text, /\/memory\/webdav\/notes-vault\/docs\//);
  assert.match(text, /abcdef01/);
  assert.match(text, /active/);
});

test('standalone cron deployment displays schedule KPIs, runs, and inline logs', async () => {
  const cronApp = {
    name: 'sync-api',
    status: 'scheduled',
    revision: 'rev-cron-1',
    spec: {kind: 'cron', name: 'sync-api', schedule: '0 * * * *', timeZone: 'Europe/London', http: {method: 'POST', url: 'https://api.example.com/sync'}},
  };
  const snap = {id: 'e:1', hostname: 'prod', runtime: 'k3s', generation: 2, observedAt: new Date().toISOString(), applications: []};
  const {document, window} = setup('/deployments/sync-api', path => {
    if (path === '/api/deployments/sync-api') return cronApp;
    if (path === '/api/deployments/sync-api/cron') return {name: 'sync-api', status: 'scheduled', schedule: '0 * * * *', timeZone: 'Europe/London', nextRunAt: Date.now() + 900000};
    if (path === '/api/deployments/sync-api/cron/runs') return {runs: [{id: 'run-abcdef1234567890abcdef12', status: 'succeeded', trigger: 'scheduled', createdAt: '2026-11-30T23:00:00Z', finishedAt: '2026-11-30T23:00:04Z'}]};
    if (path === '/api/deployments/sync-api/cron/runs/run-abcdef1234567890abcdef12/logs') return {text: 'HTTP 200 OK'};
    throw new Error('Unexpected ' + path);
  }, snap);
  await flush();

  const text = document.getElementById('page-content').textContent;
  assert.match(text, /HTTP cron/);
  assert.match(text, /POST https:\/\/api\.example\.com\/sync/);
  assert.match(text, /Europe\/London/);
  assert.match(text, /succeeded/);

  const logsBtn = [...document.querySelectorAll('button')].find(b => b.textContent === 'Logs');
  assert.ok(logsBtn);
  logsBtn.dispatchEvent(new window.Event('click', {bubbles: true}));
  await flush();
  assert.match(document.querySelector('.cron-log-drawer').textContent, /HTTP 200 OK/);
});

test('workflows page displays runs, sleeping timer countdowns, packages, and run timeline', async () => {
  const runs = [
    {id: 'wf1234567890abcdef123456', kind: 'application', package: 'billing-sync', digest: 'a'.repeat(64), status: 'waiting', steps: 2, attempt: 1, wakeAt: Date.now() + 600000, createdAt: Date.now() - 120000, updatedAt: Date.now() - 5000},
    {id: 'wf9999999999abcdef123456', kind: 'cron-http', application: 'sync-api', status: 'succeeded', steps: 1, attempt: 1, createdAt: Date.now() - 300000, updatedAt: Date.now() - 295000},
  ];
  const snap = {id: 'e:1', hostname: 'prod', runtime: 'k3s', generation: 3, observedAt: new Date().toISOString(), applications: []};
  const {document} = setup('/workflows', path => {
    if (path === '/api/workflows') return runs;
    if (path === '/api/packages') return [{name: 'billing-sync', digest: 'a'.repeat(64), version: '1.2.0'}];
    throw new Error('Unexpected ' + path);
  }, snap);
  await flush();

  const text = document.getElementById('page-content').textContent;
  assert.match(text, /billing-sync/);
  assert.match(text, /Wakes in/);
  assert.match(text, /HTTP Cron/);
  assert.match(text, /Installed packages/);

  const detail = setup('/workflows/wf1234567890abcdef123456', path => {
    if (path === '/api/workflows/wf1234567890abcdef123456') return runs[0];
    if (path === '/api/workflows/wf1234567890abcdef123456/history') return [{sequence: 1, time: Date.now() - 60000, kind: 'activity-completed', step: 'fetch-invoices', attempt: 1, data: {count: 14}}];
    throw new Error('Unexpected ' + path);
  }, snap);
  await flush();

  assert.match(detail.document.getElementById('page-content').textContent, /activity-completed/);
  assert.match(detail.document.getElementById('page-content').textContent, /fetch-invoices/);
});

test('SSE snapshot generation and telemetry events drive reactive refreshes without polling', async () => {
  const snap1 = {id: 'e:1', hostname: 'prod', runtime: 'k3s', generation: 10, observedAt: new Date().toISOString(), applications: [], telemetry: {accepted: 50, rejected: 0, fresh: true, lastReceivedAt: '2026-11-30T23:50:00Z'}};
  const {pages, calls, intervals} = setup('/observability', path => {
    if (path.startsWith('/api/observability?')) return {records: []};
    throw new Error('Unexpected ' + path);
  }, snap1);
  await flush();

  const afterInitial = calls.length;
  // Fallback interval does nothing while SSE stream is live.
  intervals[0]();
  await flush();
  assert.equal(calls.length, afterInitial);

  // Incoming SSE snapshot with unchanged telemetry does not re-fetch.
  pages.update({...snap1, id: 'e:2'}, {live: true, busy: false});
  await flush();
  assert.equal(calls.length, afterInitial);

  // Incoming SSE snapshot with new telemetry batch triggers an immediate reactive refresh.
  pages.update({...snap1, id: 'e:3', telemetry: {...snap1.telemetry, accepted: 92, lastReceivedAt: '2026-11-30T23:50:10Z'}}, {live: true, busy: false});
  await flush();
  assert.ok(calls.length > afterInitial);
});
