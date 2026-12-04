import test from 'node:test';
import assert from 'node:assert/strict';
import {parseHTML} from 'linkedom';

const flush = async () => { for (let i = 0; i < 4; i++) await new Promise(setImmediate); };

function setup(responses) {
  const {document, window} = parseHTML('<!doctype html><html><body></body></html>');
  globalThis.document = document;
  globalThis.window = window;
  const calls = [];
  const ctx = {
    current: () => true,
    connection: () => ({}),
    timers: new Set(),
    api: async (path, payload) => {
      calls.push({path, payload});
      const handler = responses[path];
      if (!handler) throw new Error('unexpected ' + path);
      return typeof handler === 'function' ? handler(payload) : handler;
    },
  };
  return {document, window, ctx, calls};
}

const invites = {invites: [{email: 'a@x.com', createdAt: 1, tokens: false}, {email: 'b@x.com', createdAt: 1, tokens: true}]};
const tokens = {tokens: [{id: 'tok_1', app: 'web', email: 'b@x.com', name: 'ci', expiresAt: 0, createdAt: 1, createdBy: 'self:b@x.com'}]};

test('app access panel lists invites, token permission and tokens without secrets', async () => {
  const e = setup({'/api/app-access/web/invites': invites, '/api/app-access/web/tokens': tokens});
  const {buildAppAccessPanel} = await import('../src/app-access.js');
  const node = buildAppAccessPanel(e.ctx, {apps: ['web']});
  e.document.body.append(node);
  await flush();
  const text = node.textContent;
  assert.match(text, /a@x\.com/);
  assert.match(text, /Allow tokens/);
  assert.match(text, /Withdraw token permission/);
  assert.match(text, /Never/);
  assert.match(text, /Invitee/);
  assert.doesNotMatch(text, /hla_/);
});

test('creating a token goes through approval and shows the secret once outside the reloaded list', async () => {
  let listed = 0;
  const e = setup({
    '/api/app-access/web/invites': invites,
    '/api/app-access/web/tokens': () => { listed++; return tokens; },
    '/api/app-access/web/tokens#post': null,
  });
  e.ctx.api = async (path, payload) => {
    e.calls.push({path, payload});
    if (path === '/api/app-access/web/invites') return invites;
    if (path === '/api/app-access/web/tokens' && payload === undefined) { listed++; return tokens; }
    if (path === '/api/app-access/web/tokens') return {id: 'appr-1', status: 'approved', code: '0123456789ABCDEF'};
    if (path === '/api/approvals/appr-1/execute') return {token: 'hla_secret', id: 'tok_2'};
    throw new Error('unexpected ' + path);
  };
  const {buildAppAccessPanel} = await import('../src/app-access.js');
  const node = buildAppAccessPanel(e.ctx, {apps: ['web']});
  e.document.body.append(node);
  await flush();
  const forms = node.querySelectorAll('form');
  const tokenForm = forms[forms.length - 1];
  for (const option of tokenForm.querySelectorAll('select[name=ttl] option')) option.selected = option.value === 'never';
  tokenForm.dispatchEvent(new e.window.Event('submit', {cancelable: true}));
  await flush();
  const proposal = e.calls.find(c => c.path === '/api/app-access/web/tokens' && c.payload);
  assert.deepEqual(proposal.payload, {email: 'a@x.com', name: '', ttl: 'never'});
  assert.ok(listed >= 2, 'list reloads after creation');
  assert.equal((node.textContent.match(/hla_secret/g) || []).length, 1);
});

test('permission toggle and revoke propose the expected endpoints', async () => {
  const e = setup({});
  const {renderAppAccess} = await import('../src/app-access.js');
  e.ctx.api = async (path, payload) => { if (path.startsWith('/api/approvals/')) return {status: 'rejected'}; e.calls.push({path, payload}); return {id: 'x', status: 'pending', code: '0123456789ABCDEF'}; };
  const root = e.document.createElement('div');
  root.append(...renderAppAccess(e.ctx, 'web', invites.invites, tokens.tokens));
  const buttons = [...root.querySelectorAll('button')];
  buttons.find(b => b.textContent === 'Allow tokens').dispatchEvent(new e.window.Event('click'));
  buttons.filter(b => b.textContent === 'Revoke').at(-1).dispatchEvent(new e.window.Event('click'));
  await flush();
  await new Promise(resolve => setTimeout(resolve, 1700));
  assert.deepEqual(e.calls.map(c => c.path), ['/api/app-access/web/invites/a%40x.com/tokens', '/api/app-access/web/tokens/tok_1/revoke']);
  assert.deepEqual(e.calls[0].payload, {allowed: true});
});
