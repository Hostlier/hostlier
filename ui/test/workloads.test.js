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
    if (path === '/api/settings/secrets') return {secrets: []};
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
  assert.deepEqual(
    [...detail.document.querySelectorAll('.tab-button')].map(b => b.dataset.tab),
    ['overview', 'logs', 'timeline', 'cli']
  );

  // Deployment workflow run loads operation execution logs under the Logs tab and shortens 64-char hash titles.
  const longRunId = '2250406e6405c4575335d0b7fbc0b9cc8cf2f9afe7391cd3600ff41053990c85';
  const deployRun = {id: longRunId, kind: 'deployment', package: 'threadify', application: 'threadify', operationId: '1921b364', status: 'succeeded', steps: 1, attempt: 1, createdAt: Date.now() - 19000, updatedAt: Date.now()};
  const deployDetail = setup('/workflows/' + longRunId, path => {
    if (path === '/api/workflows/' + longRunId) return deployRun;
    if (path === '/api/workflows/' + longRunId + '/history') return [];
    if (path === '/api/operations/1921b364/events') {
      return {entries: [
        {timestamp: '2026-12-03T16:42:20Z', level: 'info', message: 'Image pulled and verified'},
        {timestamp: '2026-12-03T16:42:38Z', level: 'info', message: 'Deployment became ready'},
      ]};
    }
    throw new Error('Unexpected ' + path);
  }, snap);
  await flush();
  await flush();
  assert.equal(deployDetail.document.getElementById('page-title').textContent, '2250406e6405');
  deployDetail.document.querySelector('.tab-button[data-tab="logs"]').dispatchEvent(new deployDetail.window.Event('click', {bubbles: true}));
  const logsTab = deployDetail.document.querySelector('.tab-panel[data-tab="logs"]');
  assert.equal(logsTab.hidden, false);
  assert.equal(logsTab.querySelectorAll('.log-record').length, 2);
  assert.match(logsTab.textContent, /Image pulled and verified/);
  const searchBox = logsTab.querySelector('.workflow-log-search input[name="q"]');
  searchBox.value = 'ready';
  searchBox.dispatchEvent(new deployDetail.window.Event('input', {bubbles: true}));
  assert.equal(logsTab.querySelectorAll('.log-record').length, 1);
  assert.match(logsTab.textContent, /Deployment became ready/);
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

test('workflows page registers kind: workflow, starts a run, and delivers external signals', async () => {
  const requests = [];
  const snap = {id: 'e:1', hostname: 'prod', runtime: 'k3s', generation: 4, observedAt: new Date().toISOString(), applications: []};
  const {document, window} = setup('/workflows', (path, body) => {
    requests.push({path, body});
    if (path === '/api/workflows') return [];
    if (path === '/api/packages') return [{name: 'order-flow', digest: 'sha256:' + 'a'.repeat(64), version: '1.0.0'}];
    if (path === '/api/settings/secrets') return {secrets: [{name: 'order-token', revision: 'rev1'}]};
    if (path === '/api/workflows/register' && body) return {id: 'apr-wf-reg', status: 'approved', code: 'AAAA'};
    if (path === '/api/workflows/run' && body) return {id: 'apr-wf-run', status: 'approved', code: 'BBBB'};
    if (path === '/api/approvals/apr-wf-reg/execute') return {operationId: 'op-1'};
    if (path === '/api/approvals/apr-wf-run/execute') return {id: 'run-99999999', status: 'queued'};
    throw new Error('Unexpected ' + path);
  }, snap);
  await flush();

  const regForm = document.querySelector('.workflow-register-form');
  assert.ok(regForm);
  regForm.querySelector('input[name="name"]').value = 'orders';
  regForm.querySelector('input[name="apiRoute"]').value = 'https://api.example.com/orders';
  regForm.querySelector('input[name="apiRoute"]').dispatchEvent(new window.Event('input', {bubbles: true}));
  regForm.dispatchEvent(new window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  await flush();
  assert.ok(requests.some(r => r.path === '/api/workflows/register' && r.body?.name === 'orders' && r.body?.package === 'order-flow'));

  const runForm = document.querySelector('.workflow-run-form');
  assert.ok(runForm);
  runForm.querySelector('textarea[name="input"]').value = '{"orderId":"o-1"}';
  runForm.dispatchEvent(new window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  await flush();
  assert.ok(requests.some(r => r.path === '/api/workflows/run' && r.body?.input?.orderId === 'o-1'));
  assert.match(document.getElementById('page-content').textContent, /run-9999/);

  // Waiting run detail exposes signal delivery form.
  const sigRequests = [];
  const waitingRun = {id: 'run-wait-1', kind: 'application', package: 'order-flow', status: 'waiting', waitingSignal: 'manager-approval', steps: 1, attempt: 1, createdAt: Date.now() - 5000, updatedAt: Date.now()};
  const detail = setup('/workflows/run-wait-1', (path, body) => {
    sigRequests.push({path, body});
    if (path === '/api/workflows/run-wait-1') return waitingRun;
    if (path === '/api/workflows/run-wait-1/history') return [];
    if (path === '/api/workflows/run-wait-1/signal' && body) return {id: 'apr-sig', status: 'approved', code: 'CCCC'};
    if (path === '/api/approvals/apr-sig/execute') return {...waitingRun, status: 'queued'};
    throw new Error('Unexpected ' + path);
  }, snap);
  await flush();

  const sigForm = detail.document.querySelector('.workflow-signal-form');
  assert.ok(sigForm);
  assert.equal(sigForm.querySelector('input[name="signal"]').value, 'manager-approval');
  sigForm.querySelector('textarea[name="payload"]').value = '{"approved":true}';
  sigForm.dispatchEvent(new detail.window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  await flush();
  assert.ok(sigRequests.some(r => r.path === '/api/workflows/run-wait-1/signal' && r.body?.signal === 'manager-approval' && r.body?.payload?.approved === true));
});

test('functions page registers kind: function and function detail invokes live', async () => {
  const fnRequests = [];
  const snap = {id: 'e:1', hostname: 'prod', runtime: 'docker', generation: 5, observedAt: new Date().toISOString(), applications: []};
  const {document, window} = setup('/functions', (path, body) => {
    fnRequests.push({path, body});
    if (path === '/api/functions') return {functions: [{name: 'resize', route: 'https://fn.example.com/resize', authMode: 'bearer', idleTimeout: '5m', sleeping: true, status: 'running'}]};
    if (path === '/api/settings/secrets') return {secrets: [{name: 'fn-key', revision: 'rev1'}]};
    if (path === '/api/functions/register' && body) return {id: 'apr-fn', status: 'approved', code: 'DDDD'};
    if (path === '/api/approvals/apr-fn/execute') return {operationId: 'op-fn'};
    throw new Error('Unexpected ' + path);
  }, snap);
  await flush();

  assert.match(document.getElementById('page-content').textContent, /resize/);
  const fnForm = document.querySelector('.function-register-form');
  assert.ok(fnForm);
  fnForm.querySelector('input[name="name"]').value = 'thumb';
  fnForm.querySelector('input[name="route"]').value = 'https://fn.example.com/thumb';
  fnForm.querySelector('input[name="image"]').value = 'ghcr.io/acme/thumb:1';
  fnForm.dispatchEvent(new window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  await flush();
  assert.ok(fnRequests.some(r => r.path === '/api/functions/register' && r.body?.name === 'thumb' && r.body?.image === 'ghcr.io/acme/thumb:1'));

  // Function detail page renders invoke form and displays live status/body.
  const fnApp = {name: 'resize', status: 'running', url: 'https://fn.example.com/resize', revision: 'rev-fn', runtimeStatus: {idleSleeping: true}, spec: {kind: 'function', name: 'resize', route: 'https://fn.example.com/resize', image: 'ghcr.io/acme/resize:1', port: 8080, idleTimeout: '5m', timeoutSeconds: 30, auth: {mode: 'bearer', secret: 'fn-key'}}};
  const detail = setup('/deployments/resize', (path, body) => {
    if (path === '/api/deployments/resize') return fnApp;
    if (path === '/api/functions/resize/invoke' && body) return {status: 200, durationMs: 14, headers: {'Content-Type': 'application/json'}, body: '{"resized":true}'};
    throw new Error('Unexpected ' + path);
  }, snap);
  await flush();

  const invokeForm = detail.document.querySelector('.function-invoke-form');
  assert.ok(invokeForm);
  invokeForm.dispatchEvent(new detail.window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  assert.match(detail.document.querySelector('.invoke-result-box').textContent, /HTTP 200/);
  assert.match(detail.document.querySelector('.invoke-result-box').textContent, /14 ms/);
  assert.match(detail.document.querySelector('.invoke-result-box').textContent, /"resized": true/);
});

test('deployment settings tab edits pod resources via passkey-approved proposal', async () => {
  const resRequests = [];
  const svcApp = {
    name: 'web-api',
    status: 'running',
    url: 'https://api.example.com',
    revision: 'rev-1',
    spec: {version: 1, name: 'web-api', route: 'https://api.example.com', image: 'ghcr.io/acme/api:1', port: 8080, resources: {cpu: '0.5', memory: '256Mi'}, requests: {cpu: '0.25', memory: '128Mi'}},
  };
  const snap = {id: 'e:1', hostname: 'prod', runtime: 'k3s', generation: 6, observedAt: new Date().toISOString(), applications: []};
  const {document, window} = setup('/deployments/web-api?view=settings', (path, body) => {
    resRequests.push({path, body});
    if (path === '/api/deployments/web-api') return svcApp;
    if (path === '/api/deployments/web-api/resources' && body) return {id: 'apr-res', status: 'approved', code: 'EEEE'};
    if (path === '/api/approvals/apr-res/execute') return {operationId: 'op-res'};
    throw new Error('Unexpected ' + path);
  }, snap);
  await flush();

  const resForm = document.querySelector('.pod-resources-form');
  assert.ok(resForm);
  resForm.querySelector('input[name="cpu"]').value = '1';
  resForm.querySelector('input[name="memory"]').value = '512Mi';
  resForm.querySelector('input[name="requestCpu"]').value = '0.5';
  resForm.querySelector('input[name="requestMemory"]').value = '256Mi';
  resForm.dispatchEvent(new window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  await flush();

  assert.ok(resRequests.some(r => r.path === '/api/deployments/web-api/resources' && r.body?.cpu === '1' && r.body?.memory === '512Mi' && r.body?.requestCpu === '0.5'));
  assert.ok(resRequests.some(r => r.path === '/api/approvals/apr-res/execute'));
  assert.match(document.getElementById('page-content').textContent, /Resource update accepted/);
});
