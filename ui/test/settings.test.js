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

test('settings renders balanced 6-card grid, open domains/diagnostics panels, and adds a pre-approved domain', async () => {
  const domains = ['existing.example.com'];
  const {document, window, calls} = setup('/settings', (endpoint, body) => {
    if (endpoint === '/api/settings/domains' && body === undefined) return {domains: [...domains]};
    if (endpoint === '/api/settings/secrets') return {secrets: [{name: 'API_KEY', revision: '8f6ce3fb4043b349e90ab385b2c60faa42e0909cee97c2acdd60daa62e0b66fb'}]};
    if (endpoint === '/api/settings/doctor') return {ready: true, runtime: 'k3s'};
    if (endpoint === '/api/settings/domains' && body) return {id: 'apr-1', status: 'approved', code: 'ABCDEF0123456789'};
    if (endpoint === '/api/approvals/apr-1/execute') {
      domains.push('new.example.com');
      return {domains: [...domains]};
    }
    throw new Error('Unexpected ' + endpoint);
  });
  await flush();

  assert.equal(document.querySelectorAll('.settings-destination').length, 6);
  // Domains and Diagnostics panels are directly visible (not hidden in closed accordions).
  assert.ok(document.querySelector('.domain-add-form'));
  assert.match(document.getElementById('page-content').textContent, /existing\.example\.com/);
  // Secret revision is shortened to an 8-char hash chip.
  assert.equal(document.querySelector('.hash-chip').textContent, '8f6ce3fb');

  // Submit the Add domain form and verify proposal + execute + refresh.
  const input = document.querySelector('.domain-add-form input[name="domain"]');
  input.value = 'new.example.com';
  document.querySelector('.domain-add-form').dispatchEvent(new window.Event('submit', {bubbles: true, cancelable: true}));
  await flush();
  await flush();

  assert.ok(calls.some(c => c.endpoint === '/api/settings/domains' && c.body?.domain === 'new.example.com'));
  assert.ok(calls.some(c => c.endpoint === '/api/approvals/apr-1/execute'));
  assert.match(document.getElementById('page-content').textContent, /new\.example\.com/);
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
  const reviewLink = feedback.querySelector('a[href="https://controller.example.com/v1/human/review/apr-host"]');
  assert.ok(reviewLink);
  // Click Dismiss to stop any pending timer cleanly.
  const dismiss = [...feedback.querySelectorAll('button')].find(b => b.textContent === 'Dismiss');
  dismiss.dispatchEvent(new window.Event('click', {bubbles: true}));
});
