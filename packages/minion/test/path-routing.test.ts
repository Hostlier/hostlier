import test from 'node:test';
import assert from 'node:assert/strict';
import { once } from 'node:events';
import { mkdtemp, readFile, rm, writeFile, symlink } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, resolve } from 'node:path';
import { createRequire } from 'node:module';
import { spawn } from 'node:child_process';
import { createServer } from 'node:net';
import { setTimeout as delay } from 'node:timers/promises';
import * as z from 'zod/mini';
import { buildMinion, defineAction } from '../src/index.js';
import { createMinionServer } from '../src/server.js';
import { createActionClient } from '../src/client.js';
import { buildMinionArtifact, hostlierProject } from '../src/build.js';
import { normalizeBasePath, parseHostlierRoute } from '../src/route.js';

async function freePort(): Promise<number> {
  const server = createServer();
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const port = (server.address() as { port: number }).port;
  await new Promise<void>(resolve => server.close(() => resolve()));
  return port;
}

test('parseHostlierRoute and hostlierProject accept root and path-based HTTPS routes while rejecting malformed paths', () => {
  assert.deepEqual(parseHostlierRoute('apps.example.com'), {
    hostname: 'apps.example.com',
    basePath: '',
    origin: 'https://apps.example.com',
    route: 'apps.example.com',
  });
  assert.deepEqual(parseHostlierRoute('https://apps.example.com/crm/'), {
    hostname: 'apps.example.com',
    basePath: '/crm',
    origin: 'https://apps.example.com',
    route: 'apps.example.com/crm',
  });
  assert.deepEqual(parseHostlierRoute('apps.example.com/tools/crm'), {
    hostname: 'apps.example.com',
    basePath: '/tools/crm',
    origin: 'https://apps.example.com',
    route: 'apps.example.com/tools/crm',
  });

  // Root deployment output stays backward-compatible (no MINION_BASE_PATH, /healthz).
  const rootProject = hostlierProject({ name: 'root-app', route: 'apps.example.com' });
  assert.equal(rootProject.endpoint.route, 'apps.example.com');
  assert.equal(rootProject.health.path, '/healthz');
  assert.deepEqual(rootProject.env, { PORT: '8080', MINION_ORIGIN: 'https://apps.example.com' });

  // Path-based deployment preserves full route, sets MINION_BASE_PATH, and scopes health path.
  const pathProject = hostlierProject({ name: 'crm-app', route: 'https://apps.example.com/crm/' });
  assert.equal(pathProject.endpoint.route, 'apps.example.com/crm');
  assert.equal(pathProject.health.path, '/crm/healthz');
  assert.deepEqual(pathProject.env, { PORT: '8080', MINION_ORIGIN: 'https://apps.example.com', MINION_BASE_PATH: '/crm' });

  for (const invalid of [
    'http://apps.example.com/crm',
    'https://apps.example.com:8443/crm',
    'https://apps.example.com/crm?a=1',
    'https://apps.example.com/crm#frag',
    'https://apps.example.com/crm/../other',
    'https://apps.example.com//crm',
  ]) {
    assert.throws(() => parseHostlierRoute(invalid), `expected rejection for ${invalid}`);
  }
  assert.throws(() => normalizeBasePath('crm'));
  assert.throws(() => hostlierProject({ name: 'crm-app', route: 'apps.example.com/crm', secrets: { MINION_BASE_PATH: 'bad' } }));
});

test('createMinionServer serves health, metadata, and actions under a mounted basePath on exact segment boundaries', async t => {
  const app = buildMinion({
    actions: {
      greet: defineAction({ access: 'public', input: z.object({ name: z.string() }), output: z.string(), execute: ({ input }) => `Hello, ${input.name}` }),
    },
  });
  const server = createMinionServer(app, {
    origin: 'https://apps.example.com',
    basePath: '/crm',
    name: 'crm',
    transport: { execute: async () => ({}) },
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => new Promise<void>(resolve => { server.closeAllConnections(); server.close(() => resolve()); }));
  const origin = `http://127.0.0.1:${(server.address() as { port: number }).port}`;

  // Loopback /healthz and prefixed /crm/healthz both succeed.
  assert.equal((await fetch(`${origin}/healthz`)).status, 200);
  assert.equal((await fetch(`${origin}/crm/healthz`)).status, 200);

  // Unprefixed and partial-segment paths return 404.
  assert.equal((await fetch(`${origin}/`)).status, 404);
  assert.equal((await fetch(`${origin}/crm-other/api/actions/greet`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{"name":"Ada"}' })).status, 404);
  assert.equal((await fetch(`${origin}/api/actions/greet`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{"name":"Ada"}' })).status, 404);

  // Prefixed metadata and action dispatch succeed.
  const meta = await (await fetch(`${origin}/crm`)).json();
  assert.deepEqual(meta, { name: 'crm', actions: [{ name: 'greet', method: 'POST', path: '/crm/api/actions/greet' }] });
  const client = createActionClient<typeof app>({ baseUrl: `${origin}/crm` });
  assert.equal(await client.greet({ name: 'Ada' }), 'Hello, Ada');
});

test('buildMinionArtifact emits path-prefixed UI assets, meta base path, and runnable server', async t => {
  const dir = await mkdtemp(resolve(tmpdir(), 'minion-path-build-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  await symlink(dirname(dirname(createRequire(import.meta.url).resolve('zod/package.json'))), resolve(dir, 'node_modules'));
  const entry = resolve(dir, 'app.ts');
  const ui = resolve(dir, 'ui.ts');
  await writeFile(entry, `import * as z from 'zod/mini'; import { buildMinion, defineAction } from '@fused/minion'; export default buildMinion({ actions: { ping: defineAction({ access: 'public', input: z.object({ v: z.string() }), output: z.string(), execute: ({ input }) => 'ok:' + input.v }) } });`);
  await writeFile(ui, `import { createActionClient } from '@fused/minion/client'; window.__client = createActionClient();`);

  const built = await buildMinionArtifact({
    name: 'crm',
    entry,
    outdir: resolve(dir, 'out'),
    route: 'https://apps.example.com/crm',
    ui: { entry: ui, title: 'CRM' },
  });
  const html = await readFile(resolve(built.directory, 'public/index.html'), 'utf8');
  assert.match(html, /<meta name="minion-base-path" content="\/crm">/);
  assert.match(html, /src="\/crm\/ui\.js"/);
  const hostlier = JSON.parse(await readFile(resolve(built.directory, '.hostlier'), 'utf8'));
  assert.equal(hostlier.endpoint.route, 'apps.example.com/crm');
  assert.equal(hostlier.env.MINION_BASE_PATH, '/crm');
  assert.equal(hostlier.health.path, '/crm/healthz');

  const port = await freePort();
  const child = spawn(process.execPath, [resolve(built.directory, 'server.mjs')], {
    env: { ...process.env, PORT: String(port), MINION_ORIGIN: `http://127.0.0.1:${port}`, MINION_BASE_PATH: '/crm' },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stderr = '';
  child.stderr.on('data', chunk => { stderr += chunk; });
  t.after(async () => { if (child.exitCode === null) { child.kill('SIGKILL'); await once(child, 'exit').catch(() => {}); } });

  const origin = `http://127.0.0.1:${port}`;
  let ready = false;
  for (let i = 0; i < 80; i++) {
    try { ready = (await fetch(`${origin}/crm/healthz`)).ok; } catch {}
    if (ready || child.exitCode !== null) break;
    await delay(25);
  }
  assert.ok(ready, stderr);
  assert.equal((await fetch(`${origin}/healthz`)).status, 200);
  assert.match(await (await fetch(`${origin}/crm/`)).text(), /\/crm\/ui\.js/);
  assert.equal((await fetch(`${origin}/crm/ui.js`)).status, 200);
  const actionRes = await fetch(`${origin}/crm/api/actions/ping`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ v: 'path-ok' }),
  });
  assert.deepEqual(await actionRes.json(), { output: 'ok:path-ok' });

  child.kill('SIGTERM');
  const [code] = await once(child, 'exit');
  assert.equal(code, 0, stderr);
});
