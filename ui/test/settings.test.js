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

function setup(path, apiHandler) {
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
  globalThis.addEventListener = () => {};
  globalThis.setInterval = () => 0;
  window.scrollTo = () => {};
  Object.defineProperty(window.HTMLAnchorElement.prototype, 'pathname', {
    configurable: true,
    get() {
      return new URL(this.href, location).pathname;
    },
  });
  const calls = [];
  const api = async (endpoint, body) => {
    calls.push({endpoint, body});
    return apiHandler(endpoint, body);
  };
  const pages = new Pages(document.getElementById('page-content'), {api});
  pages.setConnection({name: 'prod', url: 'https://controller.example.com', profiles: [{name: 'prod', url: 'https://controller.example.com'}]});
  pages.update({hostname: 'box.example.com', runtime: 'k3s', observedAt: new Date().toISOString(), applications: [], telemetry: {fresh: true, accepted: 100, rejected: 0}}, {live: true, busy: false});
  return {document, window, pages, calls};
}

test('settings renders tabbed sections, compact diagnostics, domain chips, and adds a pre-approved domain', async () => {
  const domains = ['existing.example.com'];
  const {document, window, calls} = setup('/settings', (endpoint, body) => {
    if (endpoint === '/api/settings/domains' && body === undefined) return {domains: [...domains]};
    if (endpoint === '/api/settings/secrets') return {secrets: [{name: 'API_KEY', swarm: 'production', revision: '8f6ce3fb4043b349e90ab385b2c60faa42e0909cee97c2acdd60daa62e0b66fb'}]};
    if (endpoint === '/api/settings/doctor') return {ready: true, runtime: 'k3s'};
    if (endpoint === '/api/settings/domains' && body) return {id: 'apr-1', status: 'approved', code: 'ABCDEF0123456789'};
    if (endpoint === '/api/settings/domains/remove' && body) return {id: 'apr-rm', status: 'approved', code: 'ABCDEF0123456789'};
    if (endpoint === '/api/approvals/apr-1/execute') {
      domains.push('new.example.com');
      return {domains: [...domains]};
    }
    if (endpoint === '/api/approvals/apr-rm/execute') {
      const idx = domains.indexOf('new.example.com');
      if (idx >= 0) domains.splice(idx, 1);
      return {domains: [...domains]};
    }
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();

  // Settings uses clean tabs (General, Fused Engine, Secret references, CLI commands).
  assert.deepEqual(
    [...document.querySelectorAll('.tab-button')].map(btn => btn.dataset.tab),
    ['general', 'fused', 'secrets', 'cli']
  );
  // Compact diagnostics strip & domain chips are visible in General tab.
  assert.ok(document.querySelector('.diagnostic-compact-panel'));
  assert.ok(document.querySelector('.domain-add-form'));
  assert.equal(document.querySelectorAll('.domain-chip').length, 1);
  assert.match(document.querySelector('.domain-chip-name').textContent, /existing\.example\.com/);

  // Switch to Secret references tab and verify swarm badge & revision hash chip.
  const secretsTab = document.querySelector('.tab-button[data-tab="secrets"]');
  secretsTab.dispatchEvent(new window.Event('click', {bubbles: true}));
  assert.equal(document.querySelector('.tab-panel[data-tab="secrets"]').hidden, false);
  assert.equal(document.querySelector('.tab-panel[data-tab="general"]').hidden, true);
  assert.equal(document.querySelector('.tab-panel[data-tab="secrets"] .hash-chip').textContent, '8f6ce3fb');
  assert.match(document.querySelector('.tab-panel[data-tab="secrets"]').textContent, /production/);

  // Switch back to General tab and submit the Add domain form.
  document.querySelector('.tab-button[data-tab="general"]').dispatchEvent(new window.Event('click', {bubbles: true}));
  const input = document.querySelector('.domain-add-form input[name="domain"]');
  input.value = 'new.example.com';
  document.querySelector('.domain-add-form').dispatchEvent(new window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  await flush();

  assert.ok(calls.some(c => c.endpoint === '/api/settings/domains' && c.body?.domain === 'new.example.com'));
  assert.ok(calls.some(c => c.endpoint === '/api/approvals/apr-1/execute'));
  assert.equal(document.querySelectorAll('.domain-chip').length, 2);
  assert.match(document.getElementById('page-content').textContent, /new\.example\.com/);

  // Remove the newly added domain chip via approval proposal.
  const rmBtn = document.querySelector('.domain-chip-remove[aria-label="Remove new.example.com"]');
  assert.ok(rmBtn);
  rmBtn.dispatchEvent(new window.Event('click', {bubbles: true}));
  await flush();
  await flush();
  assert.ok(calls.some(c => c.endpoint === '/api/settings/domains/remove' && c.body?.domain === 'new.example.com'));
  assert.equal(document.querySelectorAll('.domain-chip').length, 1);
});

test('hosts page enrolls a fleet server and displays pending passkey approval details', async () => {
  const pin = 'sha256:' + 'a'.repeat(64);
  const {document, window, calls} = setup('/hosts', (endpoint, body) => {
    if (endpoint === '/api/hosts') return {hosts: {}};
    if (endpoint.startsWith('/api/observability?')) return {records: []};
    if (endpoint === '/api/hosts/enroll' && body) return {id: 'apr-host', status: 'pending', code: '1234567890ABCDEF'};
    if (endpoint === '/api/approvals/apr-host') return {id: 'apr-host', status: 'pending', code: '1234567890ABCDEF'};
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();

  const form = document.querySelector('.host-enroll-form');
  assert.ok(form);
  form.querySelector('input[name="name"]').value = 'worker-1';
  form.querySelector('input[name="url"]').value = 'https://worker-1.example.com:8443';
  form.querySelector('input[name="fingerprint"]').value = pin;
  form.dispatchEvent(new window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();

  assert.ok(calls.some(c => c.endpoint === '/api/hosts/enroll' && c.body?.name === 'worker-1' && c.body?.fingerprint === pin));
  const feedback = form.querySelector('.proposal-feedback');
  assert.equal(feedback.hidden, false);
  assert.match(feedback.textContent, /Approval required/);
  assert.match(feedback.textContent, /1234567890ABCDEF/);
  const reviewLink = feedback.querySelector('a[href="https://controller.example.com/approve?request=apr-host"]');
  assert.ok(reviewLink);
  // Click Dismiss to stop any pending timer cleanly.
  const dismiss = [...feedback.querySelectorAll('button')].find(b => b.textContent === 'Dismiss');
  dismiss.dispatchEvent(new window.Event('click', {bubbles: true}));
});

test('settings renders Fused Engine admin config and account connect forms', async () => {
  let engineUrl = 'https://eng.usefused.com';
  const {document, window, calls} = setup('/settings', (endpoint, body) => {
    if (endpoint === '/api/settings/domains') return {domains: []};
    if (endpoint === '/api/settings/secrets') return {secrets: []};
    if (endpoint === '/api/settings/doctor') return {ready: true};
    if (endpoint === '/api/fused') return {engineUrl, connections: {}};
    if (endpoint === '/api/fused/config' && body) {
      engineUrl = body.engineUrl;
      return {id: 'apr-fused-cfg', status: 'approved', code: 'ABCDEF0123456789'};
    }
    if (endpoint === '/api/approvals/apr-fused-cfg/execute') return {engineUrl};
    if (endpoint === '/api/fused/connect' && body) return {id: 'apr-fused-conn', status: 'approved', code: 'ABCDEF0123456789'};
    if (endpoint === '/api/approvals/apr-fused-conn/execute') return {name: 'default', authorizationUrl: 'https://fused.internal/oauth/authorize?state=abc'};
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();

  const cfgForm = document.querySelector('.fused-config-form');
  assert.ok(cfgForm);
  cfgForm.querySelector('input[name="engineUrl"]').value = 'https://fused.internal';
  cfgForm.dispatchEvent(new window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  assert.ok(calls.some(c => c.endpoint === '/api/fused/config' && c.body?.engineUrl === 'https://fused.internal'));

  const connForm = document.querySelector('.fused-connect-form');
  assert.ok(connForm);
  connForm.dispatchEvent(new window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  assert.ok(calls.some(c => c.endpoint === '/api/fused/connect' && c.body?.name === 'default'));
  assert.ok(document.querySelector('a[href="https://fused.internal/oauth/authorize?state=abc"]'));
});

test('access page generates a scoped API key and displays SDK JSON and CLI connect command', async () => {
  const {document, window, calls} = setup('/access', (endpoint, body) => {
    if (endpoint === '/api/access/clients') return {clients: []};
    if (endpoint === '/api/access/authorizations') return {authorizations: {}};
    if (endpoint === '/api/access/approval') return {enrolled: true, humanApprovalRequired: true, method: 'passkey'};
    if (endpoint === '/api/access/presets') return {presets: [{name: 'fused-deployer', title: 'Minion & Fused deployer', description: 'Deploy Fused apps'}]};
    if (endpoint === '/api/access/tokens' && body) return {id: 'apr-tok', status: 'approved', code: 'ABCDEF0123456789'};
    if (endpoint === '/api/approvals/apr-tok/execute') return {
      clientId: 'cli-123',
      name: 'minion-ci',
      controllerUrl: 'https://controller.example.com',
      credential: 'device-v1:tok:privkey',
    };
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();

  const form = document.querySelector('.token-create-form');
  assert.ok(form);
  form.querySelector('input[name="name"]').value = 'minion-ci';
  form.querySelector('input[name="apps"]').value = 'minion-stocks';
  form.dispatchEvent(new window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();

  assert.ok(calls.some(c => c.endpoint === '/api/access/tokens' && c.body?.name === 'minion-ci' && c.body?.preset === 'fused-deployer'));
  const box = document.querySelector('.issued-credential-box');
  assert.ok(box && !box.hidden);
  assert.match(box.textContent, /device-v1:tok:privkey/);
  assert.match(box.textContent, /--credential-stdin/);
});

test('access, workflows, and observability expose tabs for each card view and observability logs support search', async () => {
  // /access tabs
  const access = setup('/access', endpoint => {
    if (endpoint === '/api/access/clients') return {clients: [{id: 'c1', name: 'laptop', publicKey: 'pk', revoked: false}]};
    if (endpoint === '/api/access/authorizations') return {authorizations: {'g1': {id: 'g1', device: 'c1', scope: 'all', uses: 1}}};
    if (endpoint === '/api/access/approval') return {enrolled: true, humanApprovalRequired: true, method: 'passkey'};
    if (endpoint === '/api/access/presets') return {presets: []};
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();
  assert.deepEqual(
    [...access.document.querySelectorAll('.tab-button')].map(b => b.dataset.tab),
    ['clients', 'grants', 'generate', 'approval']
  );
  assert.equal(access.document.querySelector('.tab-panel[data-tab="clients"]').hidden, false);
  assert.equal(access.document.querySelector('.tab-panel[data-tab="grants"]').hidden, true);
  access.document.querySelector('.tab-button[data-tab="grants"]').dispatchEvent(new access.window.Event('click', {bubbles: true}));
  assert.equal(access.document.querySelector('.tab-panel[data-tab="grants"]').hidden, false);
  assert.equal(access.document.querySelector('.tab-panel[data-tab="clients"]').hidden, true);

  // /workflows tabs
  const wf = setup('/workflows', endpoint => {
    if (endpoint === '/api/workflows') return [{id: 'run1', kind: 'application', package: 'billing', status: 'running', steps: 1, attempt: 1, createdAt: Date.now(), updatedAt: Date.now()}];
    if (endpoint === '/api/packages') return [{name: 'billing', digest: 'a'.repeat(64), version: '1.0.0'}];
    if (endpoint === '/api/settings/secrets') return {secrets: []};
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();
  assert.deepEqual(
    [...wf.document.querySelectorAll('.tab-button')].map(b => b.dataset.tab),
    ['runs', 'packages', 'run', 'register']
  );
  wf.document.querySelector('.tab-button[data-tab="packages"]').dispatchEvent(new wf.window.Event('click', {bubbles: true}));
  assert.equal(wf.document.querySelector('.tab-panel[data-tab="packages"]').hidden, false);
  assert.equal(wf.document.querySelector('.tab-panel[data-tab="runs"]').hidden, true);

  // /observability tabs + searchable normal log stream
  const obs = setup('/observability', endpoint => {
    if (endpoint.includes('signal=metrics')) return {records: []};
    if (endpoint.includes('signal=logs')) {
      return {
        records: [
          {
            id: 10,
            observedAt: '2026-12-03T23:30:00.123Z',
            identity: {application: 'api', component: 'main', instance: 'pod-abcdef123456'},
            body: {stringValue: 'ERROR database timeout on query'},
            attributes: {'otel.severity_text': {stringValue: 'ERROR'}, 'http.route': {stringValue: '/v1/orders'}},
          },
        ],
      };
    }
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();
  assert.deepEqual(
    [...obs.document.querySelectorAll('.tab-button')].map(b => b.dataset.tab),
    ['metrics', 'logs', 'delivery']
  );
  obs.document.querySelector('.tab-button[data-tab="logs"]').dispatchEvent(new obs.window.Event('click', {bubbles: true}));
  assert.equal(obs.document.querySelector('.tab-panel[data-tab="logs"]').hidden, false);
  assert.equal(obs.document.querySelector('.log-level').textContent, 'ERROR');
  assert.equal(obs.document.querySelector('.log-body').textContent, 'ERROR database timeout on query');

  const logForm = obs.document.querySelector('.log-search-form');
  logForm.querySelector('input[name="q"]').value = 'timeout';
  const levelSel = logForm.querySelector('select[name="level"]');
  for (const opt of levelSel.children) opt.selected = false;
  [...levelSel.children].find(opt => opt.value === 'error').selected = true;
  logForm.dispatchEvent(new obs.window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  assert.ok(obs.calls.some(c => c.endpoint.includes('signal=logs') && c.endpoint.includes('q=timeout') && c.endpoint.includes('level=error')));
});

test('first-class swarms index, swarm workspace tabs, and secrets page organize resources under swarms', async () => {
  const swarmsList = [{id: 'default', name: 'default'}, {id: 'sw_prod', name: 'production'}];
  const appsList = [
    {name: 'api', status: 'running', swarmId: 'sw_prod', revision: 'rev-1', url: 'https://api.example.com', spec: {kind: 'service'}},
    {name: 'worker', status: 'running', swarmId: 'default', revision: 'rev-2', spec: {kind: 'service'}},
  ];
  const secretsList = [
    {name: 'STRIPE_KEY', swarm: 'production', revision: 'abcdef1234567890'},
    {name: 'GLOBAL_TOKEN', revision: '1122334455667788'},
  ];

  // /swarms index & create swarm
  const idx = setup('/swarms', (endpoint, body) => {
    if (endpoint === '/api/swarms' && body === undefined) return {swarms: swarmsList};
    if (endpoint === '/api/deployments') return {applications: appsList};
    if (endpoint === '/api/functions') return {functions: []};
    if (endpoint === '/api/resources') return {resources: [{name: 'pg-prod', type: 'postgres', status: 'running', swarmId: 'sw_prod', dependents: ['api']}]};
    if (endpoint === '/api/settings/secrets') return {secrets: secretsList};
    if (endpoint === '/api/swarms' && body) return {id: 'apr-sw', status: 'approved', code: 'SWARM1'};
    if (endpoint === '/api/approvals/apr-sw/execute') {
      swarmsList.push({id: 'sw_stg', name: 'staging'});
      return {id: 'sw_stg', name: 'staging'};
    }
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();
  assert.equal(idx.document.querySelectorAll('.swarm-card').length, 2);
  const createForm = idx.document.querySelector('.swarm-create-form');
  createForm.querySelector('input[name="name"]').value = 'staging';
  createForm.dispatchEvent(new idx.window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  await flush();
  assert.ok(idx.calls.some(c => c.endpoint === '/api/swarms' && c.body?.name === 'staging'));

  // /swarms/production workspace tabs AND dedicated Swarm sidebar context
  const detail = setup('/swarms/production', endpoint => {
    if (endpoint === '/api/swarms/production') return {id: 'sw_prod', name: 'production'};
    if (endpoint === '/api/swarms/production/apps') return {swarm: {id: 'sw_prod', name: 'production'}, applications: [appsList[0]]};
    if (endpoint === '/api/swarms') return {swarms: swarmsList};
    if (endpoint === '/api/deployments') return {applications: appsList};
    if (endpoint === '/api/workflows') return [];
    if (endpoint === '/api/functions') return {functions: []};
    if (endpoint === '/api/resources') return {resources: [{name: 'pg-prod', type: 'postgres', status: 'running', swarmId: 'sw_prod', dependents: ['api']}]};
    if (endpoint === '/api/settings/secrets') return {secrets: secretsList};
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();
  // Sidebar switches into Swarm workspace mode with all swarm-owned items underneath.
  assert.equal(detail.document.querySelector('.back-to-controller').getAttribute('href'), '/swarms');
  assert.deepEqual(
    [...detail.document.querySelectorAll('.nav-title')].map(n => n.textContent),
    ['Apps & tunnels', 'Workflows', 'Functions', 'Databases & caches', 'Secrets', 'Swarm settings']
  );
  assert.deepEqual(
    [...detail.document.querySelectorAll('.tab-button')].map(b => b.dataset.tab),
    ['apps', 'workflows', 'functions', 'resources', 'secrets', 'settings']
  );
  detail.document.querySelector('.tab-button[data-tab="secrets"]').dispatchEvent(new detail.window.Event('click', {bubbles: true}));
  const secPanel = detail.document.querySelector('.tab-panel[data-tab="secrets"]');
  assert.equal(secPanel.hidden, false);
  assert.equal(detail.document.querySelector('.nav-link[aria-current="page"]').dataset.key, 'secrets');
  assert.match(secPanel.textContent, /STRIPE_KEY/);
  assert.doesNotMatch(secPanel.textContent, /GLOBAL_TOKEN/);

  // /secrets standalone page with swarm filter
  const sec = setup('/secrets', endpoint => {
    if (endpoint === '/api/settings/secrets') return {secrets: secretsList};
    if (endpoint === '/api/swarms') return {swarms: swarmsList};
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();
  assert.match(sec.document.getElementById('page-content').textContent, /STRIPE_KEY/);
  assert.match(sec.document.getElementById('page-content').textContent, /GLOBAL_TOKEN/);
  const prodPill = [...sec.document.querySelectorAll('.pill-button')].find(b => b.textContent === 'production');
  prodPill.dispatchEvent(new sec.window.Event('click', {bubbles: true}));
  assert.match(sec.document.getElementById('page-content').textContent, /STRIPE_KEY/);
  assert.doesNotMatch(sec.document.getElementById('page-content').textContent, /GLOBAL_TOKEN/);
});

test('tables and card grids paginate large inventories cleanly', async () => {
  // Table pagination on /secrets with 15 secrets (page size 10 -> 2 pages).
  const manySecrets = Array.from({length: 15}, (_, i) => ({name: `SECRET_${String(i + 1).padStart(2, '0')}`, revision: 'a'.repeat(64)}));
  const sec = setup('/secrets', endpoint => {
    if (endpoint === '/api/settings/secrets') return {secrets: manySecrets};
    if (endpoint === '/api/swarms') return {swarms: [{id: 'default', name: 'default'}]};
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();
  assert.equal(sec.document.querySelectorAll('tbody tr').length, 10);
  assert.match(sec.document.querySelector('.pagination-summary').textContent, /Showing 1–10 of 15/);
  assert.match(sec.document.querySelector('.pagination-page').textContent, /Page 1 of 2/);
  sec.document.querySelector('.pagination-next').dispatchEvent(new sec.window.Event('click', {bubbles: true}));
  assert.equal(sec.document.querySelectorAll('tbody tr').length, 5);
  assert.match(sec.document.querySelector('.pagination-summary').textContent, /Showing 11–15 of 15/);
  sec.document.querySelector('.pagination-prev').dispatchEvent(new sec.window.Event('click', {bubbles: true}));
  assert.equal(sec.document.querySelectorAll('tbody tr').length, 10);

  // Search filters secret references live by name.
  const secretSearch = sec.document.querySelector('.secrets-search-form input[name="q"]');
  assert.ok(secretSearch);
  secretSearch.value = 'SECRET_14';
  secretSearch.dispatchEvent(new sec.window.Event('input', {bubbles: true}));
  assert.equal(sec.document.querySelectorAll('tbody tr').length, 1);
  assert.match(sec.document.querySelector('tbody').textContent, /SECRET_14/);

  // Overview card grid pagination with 15 apps (page size 12 -> 2 pages).
  const manyApps = Array.from({length: 15}, (_, i) => ({name: `app-${String(i + 1).padStart(2, '0')}`, status: 'running', spec: {kind: 'service', image: 'nginx:1'}}));
  const ov = setup('/overview', endpoint => {
    if (endpoint === '/api/deployments') return {applications: manyApps};
    if (endpoint === '/api/tunnels') return [];
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();
  assert.equal(ov.document.querySelectorAll('.application-card').length, 12);
  assert.match(ov.document.querySelector('.pagination-summary').textContent, /Showing 1–12 of 15/);
  ov.document.querySelector('.pagination-next').dispatchEvent(new ov.window.Event('click', {bubbles: true}));
  assert.equal(ov.document.querySelectorAll('.application-card').length, 3);
});
