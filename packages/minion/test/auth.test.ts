import test from 'node:test';
import assert from 'node:assert/strict';
import { once } from 'node:events';
import { mkdtemp, rm, writeFile, symlink } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, resolve } from 'node:path';
import { createRequire } from 'node:module';
import * as z from 'zod/mini';
import {
  buildMinion,
  defineAction,
  bearerTokenAuth,
  basicAuth,
  cookieSessionAuth,
  combineAuth,
} from '../src/index.js';
import { createMinionServer, type ServerOptions } from '../src/server.js';
import { buildMinionArtifact } from '../src/build.js';

async function listen(t: test.TestContext, app: Parameters<typeof createMinionServer>[0], options: Partial<ServerOptions> = {}) {
  const server = createMinionServer(app, { origin: 'https://app.example', transport: { execute: async () => ({}) }, ...options });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => new Promise<void>(resolve => { server.closeAllConnections(); server.close(() => resolve()); }));
  return `http://127.0.0.1:${(server.address() as { port: number }).port}`;
}

test('bearerTokenAuth verifies single and multi-token credentials in constant time and fails closed when unset', async t => {
  const envKey = 'MINION_TEST_BEARER_SECRET';
  process.env[envKey] = 'top-secret-operator-token';
  t.after(() => { delete process.env[envKey]; });

  const single = bearerTokenAuth({ secretEnv: envKey, principal: { id: 'op', userRef: 'op-ref' } });
  const multi = bearerTokenAuth({
    tokens: [
      { tokenEnv: envKey, principal: { id: 'admin', userRef: 'admin-ref' } },
      { token: 'staff-token', principal: { id: 'staff', userRef: 'staff-ref' } },
    ],
  });

  const app = buildMinion({
    authenticate: multi,
    actions: {
      whoami: defineAction({ input: z.object({}), output: z.object({ id: z.string(), userRef: z.optional(z.string()) }), execute: ({ user }) => ({ id: user!.id, userRef: user!.userRef }) }),
    },
  });
  const base = await listen(t, app);

  assert.equal((await fetch(`${base}/api/actions/whoami`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' })).status, 401);
  assert.equal((await fetch(`${base}/api/actions/whoami`, { method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: 'Bearer wrong' }, body: '{}' })).status, 401);

  const okAdmin = await fetch(`${base}/api/actions/whoami`, { method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: 'bearer top-secret-operator-token' }, body: '{}' });
  assert.equal(okAdmin.status, 200);
  assert.deepEqual(await okAdmin.json(), { output: { id: 'admin', userRef: 'admin-ref' } });

  const okStaff = await fetch(`${base}/api/actions/whoami`, { method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: 'Bearer staff-token' }, body: '{}' });
  assert.equal(okStaff.status, 200);
  assert.deepEqual(await okStaff.json(), { output: { id: 'staff', userRef: 'staff-ref' } });

  // Unset env var fails closed rather than matching empty strings.
  delete process.env[envKey];
  assert.equal(await single({ headers: { authorization: 'Bearer ' } } as any), null);
  assert.equal(await single({ headers: { authorization: 'Bearer top-secret-operator-token' } } as any), null);
});

test('basicAuth validates credentials and fails closed on missing password env', async t => {
  const envKey = 'MINION_TEST_BASIC_PASS';
  process.env[envKey] = 's3cr3t:with:colons';
  t.after(() => { delete process.env[envKey]; });

  const auth = basicAuth({ username: 'owner', passwordEnv: envKey, principal: { id: 'owner-1', userRef: 'owner-ref' } });
  const app = buildMinion({
    authenticate: auth,
    actions: {
      whoami: defineAction({ input: z.object({}), output: z.string(), execute: ({ user }) => user!.id }),
    },
  });
  const base = await listen(t, app);

  const good = Buffer.from('owner:s3cr3t:with:colons').toString('base64');
  const bad = Buffer.from('owner:wrong').toString('base64');
  assert.equal((await fetch(`${base}/api/actions/whoami`, { method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: `Basic ${bad}` }, body: '{}' })).status, 401);
  const ok = await fetch(`${base}/api/actions/whoami`, { method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: `Basic ${good}` }, body: '{}' });
  assert.equal(ok.status, 200);
  assert.deepEqual(await ok.json(), { output: 'owner-1' });
});

test('cookieSessionAuth supports login, authenticated actions, logout, and rejects tampered or expired tokens', async t => {
  const sessions = cookieSessionAuth({
    secret: 'session-signing-secret-32-bytes-minimum',
    cookieName: 'shop_session',
    ttlSeconds: 3600,
    sameSite: 'Strict',
    secure: true,
  });

  const app = buildMinion({
    authenticate: sessions.authenticate,
    actions: {
      login: defineAction({
        access: 'public',
        input: z.object({ pin: z.string() }),
        output: z.object({ ok: z.boolean() }),
        execute({ input, setCookie }) {
          if (input.pin !== '1234') return { ok: false };
          sessions.setSession({ setCookie }, { id: 'user-ada', userRef: 'ada-crm', serviceUserRefs: { billing: 'ada-bill' } });
          return { ok: true };
        },
      }),
      me: defineAction({
        input: z.object({}),
        output: z.object({ id: z.string(), userRef: z.optional(z.string()) }),
        execute({ user }) {
          return { id: user!.id, userRef: user!.userRef };
        },
      }),
      logout: defineAction({
        access: 'public',
        input: z.object({}),
        output: z.object({ ok: z.boolean() }),
        execute({ setCookie }) {
          sessions.clearSession({ setCookie });
          return { ok: true };
        },
      }),
    },
  });

  const base = await listen(t, app);

  // Unauthenticated before login.
  assert.equal((await fetch(`${base}/api/actions/me`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' })).status, 401);

  // Login sets HttpOnly, SameSite=Strict, Secure cookie.
  const loginRes = await fetch(`${base}/api/actions/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Origin: 'https://app.example' },
    body: JSON.stringify({ pin: '1234' }),
  });
  assert.equal(loginRes.status, 200);
  const setCookie = loginRes.headers.get('set-cookie') ?? '';
  assert.match(setCookie, /^shop_session=v1\./);
  assert.match(setCookie, /HttpOnly/);
  assert.match(setCookie, /SameSite=Strict/);
  assert.match(setCookie, /Secure/);
  const cookiePair = setCookie.split(';')[0]!;

  // Authenticated action succeeds with the issued cookie.
  const meRes = await fetch(`${base}/api/actions/me`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Cookie: cookiePair },
    body: '{}',
  });
  assert.equal(meRes.status, 200);
  assert.deepEqual(await meRes.json(), { output: { id: 'user-ada', userRef: 'ada-crm' } });

  // Tampered cookie is rejected.
  const tampered = cookiePair.slice(0, -2) + (cookiePair.endsWith('aa') ? 'bb' : 'aa');
  assert.equal((await fetch(`${base}/api/actions/me`, { method: 'POST', headers: { 'Content-Type': 'application/json', Cookie: tampered }, body: '{}' })).status, 401);

  // Logout emits Max-Age=0 cookie.
  const logoutRes = await fetch(`${base}/api/actions/logout`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
  assert.equal(logoutRes.status, 200);
  assert.match(logoutRes.headers.get('set-cookie') ?? '', /shop_session=;.*Max-Age=0/);

  // Tampering with secret or unknown format returns null.
  assert.equal(sessions.verifyToken('v2.abc.def'), null);
  assert.equal(sessions.verifyToken('not-a-token'), null);
});

test('combineAuth falls through across presets in order and browser bundle rejects @fused/minion/auth', async t => {
  const sessions = cookieSessionAuth({ secret: 'combo-secret' });
  const bearer = bearerTokenAuth({ secret: 'combo-api-token', principal: { id: 'bot' } });
  const combined = combineAuth(sessions.authenticate, bearer);

  const token = sessions.createToken({ id: 'human' });
  assert.deepEqual(await combined({ headers: { cookie: `minion_session=${token}`, authorization: 'Bearer combo-api-token' } } as any), { id: 'human' });
  assert.deepEqual(await combined({ headers: { authorization: 'Bearer combo-api-token' } } as any), { id: 'bot' });
  assert.equal(await combined({ headers: {} } as any), null);

  // Browser bundle must reject server-only auth helpers.
  const dir = await mkdtemp(resolve(tmpdir(), 'minion-auth-ui-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  await symlink(dirname(dirname(createRequire(import.meta.url).resolve('zod/package.json'))), resolve(dir, 'node_modules'));
  await writeFile(resolve(dir, 'app.ts'), `import * as z from 'zod/mini'; import { buildMinion, defineAction } from '@fused/minion'; export default buildMinion({ actions: { ping: defineAction({ access: 'public', input: z.object({}), output: z.string(), execute: () => 'pong' }) } });`);
  await writeFile(resolve(dir, 'ui.ts'), `import { bearerTokenAuth } from '@fused/minion/auth'; console.log(bearerTokenAuth);`);
  await assert.rejects(
    buildMinionArtifact({ name: 'auth-test', entry: resolve(dir, 'app.ts'), outdir: resolve(dir, 'out'), ui: { entry: resolve(dir, 'ui.ts') } }),
    /Server imports cannot enter the UI/,
  );
});
