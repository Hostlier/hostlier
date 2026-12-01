import test from 'node:test';
import assert from 'node:assert/strict';
import { once } from 'node:events';
import { createServer as createHttpServer } from 'node:http';
import { createServer as createNetServer } from 'node:net';
import { mkdtemp, rm, writeFile, symlink } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, resolve } from 'node:path';
import { createRequire } from 'node:module';
import { spawn } from 'node:child_process';
import { setTimeout as delay } from 'node:timers/promises';
import * as grpc from '@grpc/grpc-js';
import * as z from 'zod/mini';
import {
  buildMinion,
  defineAction,
  defineStreamAction,
  defineWebhook,
  defineUnifiedApp,
  defineUnifiedApps,
  callUnifiedApp,
  streamOperation,
} from '../src/index.js';
import { createMinionServer, startMinionWebhooks } from '../src/server.js';
import { createStreamClient, createActionClient, ActionError } from '../src/client.js';
import { MinionEngineTransport, EngineError, engineDefinition, engineHttpOrigin } from '../src/grpc.js';
import { buildMinionArtifact } from '../src/build.js';

const appId = '11111111-2222-3333-4444-555555555555';

async function freePort(): Promise<number> {
  const server = createNetServer();
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const port = (server.address() as { port: number }).port;
  await new Promise<void>(resolve => server.close(() => resolve()));
  return port;
}

test('MinionEngineTransport.executeStream yields incremental SSE/text chunks, enforces bounds, and honours abort', async t => {
  const service = (grpc.loadPackageDefinition(engineDefinition).engine as any).v1.EngineService.service;
  const server = new grpc.Server();
  server.addService(service, {
    Connect(_call: any, done: any) { done(null, {}); },
    Disconnect(_call: any, done: any) { done(null, {}); },
    Execute(call: any) {
      const md = new grpc.Metadata();
      md.set('fused-response-media-family', 'sse');
      md.set('fused-response-content-type', 'text/event-stream');
      md.set('fused-response-status', '200');
      call.sendMetadata(md);
      if (call.request.endpoint_name === 'streamTokens') {
        call.write({ result: Buffer.from('hello ') });
        call.write({ result: Buffer.from('world'), status_code: 200 });
        call.end();
      } else if (call.request.endpoint_name === 'oversize') {
        call.write({ result: Buffer.from('x'.repeat(600)) });
        call.end();
      } else if (call.request.endpoint_name === 'slow') {
        // Hold open until cancelled.
      }
    },
  });
  const port = await new Promise<number>((resolve, reject) =>
    server.bindAsync('127.0.0.1:0', grpc.ServerCredentials.createInsecure(), (err, p) => err ? reject(err) : resolve(p)));
  const transport = new MinionEngineTransport({ grpcUrl: `http://127.0.0.1:${port}`, appId, token: 'tok', timeoutMs: 2000, maxResponseBytes: 512 });
  t.after(async () => { await transport.close().catch(() => {}); server.forceShutdown(); });

  const chunks: string[] = [];
  for await (const chunk of transport.executeStream({ endpoint: 'streamTokens', input: { prompt: 'hi' } })) {
    assert.equal(chunk.mediaFamily, 'sse');
    assert.equal(chunk.contentType, 'text/event-stream');
    chunks.push(chunk.text);
  }
  assert.deepEqual(chunks, ['hello ', 'world']);

  await assert.rejects(async () => {
    for await (const _ of transport.executeStream({ endpoint: 'oversize', input: {} })) { /* consume */ }
  }, err => err instanceof EngineError && err.code === 'ENGINE_RESPONSE_TOO_LARGE');

  const abort = new AbortController();
  setTimeout(() => abort.abort(), 15);
  await assert.rejects(async () => {
    for await (const _ of transport.executeStream({ endpoint: 'slow', input: {}, signal: abort.signal })) { /* consume */ }
  }, err => err instanceof EngineError && err.code === 'ENGINE_CANCELLED');
});

test('defineStreamAction + createStreamClient stream validated SSE chunks end-to-end and redact mid-stream errors', async t => {
  const app = buildMinion({
    authenticate: req => req.headers.authorization ? { id: 'ada', userRef: 'ada-ref' } : null,
    actions: {
      chat: defineStreamAction({
        input: z.object({ prompt: z.string() }),
        chunk: z.object({ token: z.string() }),
        async *execute({ input }) {
          for await (const frame of streamOperation('llmStream', { prompt: input.prompt })) {
            yield { token: frame.text };
          }
        },
      }),
      brokenStream: defineStreamAction({
        access: 'public',
        input: z.object({}),
        chunk: z.object({ n: z.number() }),
        async *execute() {
          yield { n: 1 };
          throw new Error('private-db-password');
        },
      }),
    },
  });

  const receivedSelectors: Array<string | undefined> = [];
  const server = createMinionServer(app, {
    origin: 'https://chat.example',
    basePath: '/chat',
    transport: {
      execute: async () => ({}),
      async *executeStream(req) {
        receivedSelectors.push(req.selector?.endUserRef);
        yield { data: new Uint8Array(Buffer.from('Hi ')), text: 'Hi ', mediaFamily: 'sse' };
        yield { data: new Uint8Array(Buffer.from((req.input as { prompt: string }).prompt)), text: (req.input as { prompt: string }).prompt, mediaFamily: 'sse', statusCode: 200 };
      },
    },
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => new Promise<void>(resolve => { server.closeAllConnections(); server.close(() => resolve()); }));
  const baseUrl = `http://127.0.0.1:${(server.address() as { port: number }).port}/chat`;

  // Unauthenticated streaming action rejected before SSE headers.
  const unauth = createStreamClient<typeof app>({ baseUrl });
  await assert.rejects(async () => {
    for await (const _ of unauth.chat({ prompt: 'Ada' })) { /* consume */ }
  }, err => err instanceof ActionError && err.status === 401 && err.code === 'AUTHENTICATION_REQUIRED');

  // Authenticated streaming action yields typed chunks and propagates userRef.
  const streams = createStreamClient<typeof app>({ baseUrl, headers: () => ({ Authorization: 'ok' }) });
  const received: Array<{ token: string }> = [];
  for await (const chunk of streams.chat({ prompt: 'Ada' })) {
    received.push(chunk);
  }
  assert.deepEqual(received, [{ token: 'Hi ' }, { token: 'Ada' }]);
  assert.deepEqual(receivedSelectors, ['ada-ref']);

  // Mid-stream failure yields earlier chunks then throws redacted ActionError.
  const partial: number[] = [];
  await assert.rejects(async () => {
    for await (const item of unauth.brokenStream({})) {
      partial.push(item.n);
    }
  }, err => err instanceof ActionError && err.code === 'ACTION_FAILED' && !err.message.includes('private-db-password'));
  assert.deepEqual(partial, [1]);
});

test('MinionEngineTransport.subscribeWebhooks + startMinionWebhooks acks, nacks, runs inside ActionScope, and reconnects', async t => {
  const service = (grpc.loadPackageDefinition(engineDefinition).engine as any).v1.EngineService.service;
  const acks: string[] = [];
  const nacks: Array<{ id: string; reason: string }> = [];
  let subscriptions = 0;
  let activeServerStream: any;
  let execCalls = 0;

  const server = new grpc.Server();
  server.addService(service, {
    Connect(_call: any, done: any) { done(null, {}); },
    Disconnect(_call: any, done: any) { done(null, {}); },
    Execute(call: any) {
      execCalls++;
      call.write({ result: Buffer.from('{"recorded":true}'), status_code: 200 });
      call.end();
    },
    SubscribeWebhooks(call: any) {
      assert.equal(call.metadata.get('x-app-id')[0], appId);
      assert.equal(call.metadata.get('x-api-key')[0], 'wh-token');
      activeServerStream = call;
      call.on('data', (msg: any) => {
        if (msg.subscribe) {
          subscriptions++;
          assert.equal(msg.subscribe.receiver_name, 'orders-receiver');
          call.write({ subscribed: { receiver_name: msg.subscribe.receiver_name } });
          if (subscriptions === 1) {
            call.write({
              event: {
                id: 'evt-ok',
                event: 'stripe.invoice.paid',
                payload: Buffer.from(JSON.stringify({ body: { invoiceId: 'inv_1' }, headers: {}, query: {}, params: {}, path: '/webhook/stripe' })),
              },
            });
            call.write({
              event: {
                id: 'evt-bad',
                event: 'stripe.invoice.paid',
                payload: Buffer.from(JSON.stringify({ body: { invoiceId: 123 } })),
              },
            });
          } else if (subscriptions === 2) {
            call.write({
              event: {
                id: 'evt-after-reconnect',
                event: 'stripe.invoice.paid',
                payload: Buffer.from(JSON.stringify({ body: { invoiceId: 'inv_2' } })),
              },
            });
          }
        } else if (msg.ack) {
          acks.push(msg.ack.event_id);
        } else if (msg.nack) {
          nacks.push({ id: msg.nack.event_id, reason: msg.nack.reason });
        }
      });
    },
  });

  const port = await new Promise<number>((resolve, reject) =>
    server.bindAsync('127.0.0.1:0', grpc.ServerCredentials.createInsecure(), (err, p) => err ? reject(err) : resolve(p)));
  const transport = new MinionEngineTransport({ grpcUrl: `http://127.0.0.1:${port}`, appId, token: 'wh-token', timeoutMs: 2000 });
  t.after(async () => { await transport.close().catch(() => {}); server.forceShutdown(); });

  const processed: string[] = [];
  const app = buildMinion({
    actions: { ping: defineAction({ access: 'public', input: z.object({}), output: z.string(), execute: () => 'ok' }) },
    webhooks: {
      receiver: 'orders-receiver',
      handlers: {
        'stripe.invoice.paid': defineWebhook({
          schema: z.object({ invoiceId: z.string() }),
          async execute({ event }) {
            processed.push(event.body.invoiceId);
            // Verify Engine calls work inside webhook handler ActionScope.
            const res = await transport.execute({ endpoint: 'recordInvoice', input: { id: event.body.invoiceId } });
            assert.deepEqual(res, { recorded: true });
          },
        }),
      },
    },
  });

  const sub = startMinionWebhooks(app, { transport, webhookTimeoutMs: 2000 })!;
  t.after(async () => { await sub.close(); });
  await sub.ready;

  // Wait for first ack + nack.
  for (let i = 0; i < 60 && (acks.length < 1 || nacks.length < 1); i++) await delay(20);
  assert.deepEqual(acks, ['evt-ok']);
  assert.deepEqual(nacks, [{ id: 'evt-bad', reason: 'HANDLER_FAILED' }]);
  assert.deepEqual(processed, ['inv_1']);
  assert.equal(execCalls, 1);

  // Drop the stream from the server side and confirm automatic reconnect + delivery.
  activeServerStream.end();
  for (let i = 0; i < 100 && !acks.includes('evt-after-reconnect'); i++) await delay(25);
  assert.equal(subscriptions >= 2, true);
  assert.ok(acks.includes('evt-after-reconnect'));
  assert.deepEqual(processed, ['inv_1', 'inv_2']);
  await sub.close();
});

test('MinionEngineTransport.executeUnifiedApp + defineUnifiedApps calls Engine HTTP execution API and validates envelopes', async t => {
  const requests: Array<{ url?: string; auth?: string; idem?: string; body: any }> = [];
  const httpServer = createHttpServer((req, res) => {
    const chunks: Buffer[] = [];
    req.on('data', chunk => chunks.push(chunk));
    req.on('end', () => {
      const body = JSON.parse(Buffer.concat(chunks).toString('utf8'));
      requests.push({
        url: req.url,
        auth: req.headers.authorization,
        idem: req.headers['idempotency-key'] as string | undefined,
        body,
      });
      if (body.operation === 'unified_app:customer_lookup') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ execution_id: 'exec-1', status: 'completed', output: { customerId: `c_${body.input.name}` } }));
      } else if (body.operation === 'unified_app:failing_app') {
        res.writeHead(200, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ execution_id: 'exec-2', status: 'failed', error: { code: 'boom', message: 'private secret' } }));
      } else {
        res.writeHead(403, { 'Content-Type': 'application/json' });
        res.end(JSON.stringify({ error: { code: 'forbidden' } }));
      }
    });
  });
  httpServer.listen(0, '127.0.0.1');
  await once(httpServer, 'listening');
  t.after(() => new Promise<void>(resolve => httpServer.close(() => resolve())));
  const engineUrl = `http://127.0.0.1:${(httpServer.address() as { port: number }).port}`;

  assert.throws(() => engineHttpOrigin('http://remote.example.com'));
  assert.equal(engineHttpOrigin('https://engine.example.com'), 'https://engine.example.com');

  const transport = new MinionEngineTransport({
    grpcUrl: 'http://127.0.0.1:50051',
    engineUrl,
    appId,
    token: 'unified-exec-token',
    timeoutMs: 2000,
  });
  t.after(async () => { await transport.close().catch(() => {}); });

  const hosted = defineUnifiedApps({
    lookup: defineUnifiedApp({
      alias: 'customer_lookup',
      input: z.object({ name: z.string() }),
      output: z.object({ customerId: z.string() }),
    }),
  });

  const app = buildMinion({
    actions: {
      findCustomer: defineAction({
        access: 'public',
        input: z.object({ name: z.string() }),
        output: z.object({ executionId: z.optional(z.string()), customerId: z.string() }),
        async execute({ input }) {
          const res = await hosted.lookup(input, { idempotencyKey: 'lookup-1' });
          return { executionId: res.executionId, customerId: res.output.customerId };
        },
      }),
      directFail: defineAction({
        access: 'public',
        input: z.object({}),
        output: z.object({}),
        async execute() {
          await callUnifiedApp('failing_app', {});
          return {};
        },
      }),
    },
  });

  const server = createMinionServer(app, { origin: 'https://portal.example', transport });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => new Promise<void>(resolve => { server.closeAllConnections(); server.close(() => resolve()); }));
  const baseUrl = `http://127.0.0.1:${(server.address() as { port: number }).port}`;

  const client = createActionClient<typeof app>({ baseUrl });
  const result = await client.findCustomer({ name: 'Ada' });
  assert.deepEqual(result, { executionId: 'exec-1', customerId: 'c_Ada' });
  assert.equal(requests[0]!.url, `/v1/apps/${appId}/executions`);
  assert.equal(requests[0]!.auth, 'Bearer unified-exec-token');
  assert.equal(requests[0]!.idem, 'lookup-1');
  assert.deepEqual(requests[0]!.body, { operation: 'unified_app:customer_lookup', input: { name: 'Ada' } });

  await assert.rejects(client.directFail({}), err => err instanceof ActionError && err.code === 'ACTION_FAILED');
});

test('built Minion artifact wires streaming actions, Unified Apps, and durable webhooks together', async t => {
  const dir = await mkdtemp(resolve(tmpdir(), 'minion-full-int-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  await symlink(dirname(dirname(createRequire(import.meta.url).resolve('zod/package.json'))), resolve(dir, 'node_modules'));
  const entry = resolve(dir, 'app.ts');
  await writeFile(entry, `
import * as z from 'zod/mini';
import { buildMinion, defineAction, defineStreamAction, defineWebhook, callUnifiedApp, streamOperation } from '@fused/minion';

const seenWebhooks: string[] = [];

export default buildMinion({
  actions: {
    callHosted: defineAction({
      access: 'public',
      input: z.object({ name: z.string() }),
      output: z.object({ customerId: z.string(), webhooks: z.array(z.string()) }),
      async execute({ input }) {
        const res = await callUnifiedApp<{ customerId: string }>('customer_lookup', input);
        return { customerId: res.output.customerId, webhooks: [...seenWebhooks] };
      },
    }),
    streamEcho: defineStreamAction({
      access: 'public',
      input: z.object({ text: z.string() }),
      chunk: z.object({ part: z.string() }),
      async *execute({ input }) {
        for await (const frame of streamOperation('echoStream', input)) {
          yield { part: frame.text };
        }
      },
    }),
  },
  webhooks: {
    receiver: 'smoke-receiver',
    handlers: {
      'crm.created': defineWebhook({
        schema: z.object({ id: z.string() }),
        execute({ event }) { seenWebhooks.push(event.body.id); },
      }),
    },
  },
});
`);

  const built = await buildMinionArtifact({
    name: 'full-int',
    entry,
    outdir: resolve(dir, 'out'),
    route: 'https://apps.example.com/full',
    fused: { grpcUrl: 'https://grpc.example.com', engineUrl: 'https://engine.example.com', appId, tokenSecret: 'full-token' },
  });

  // Start mock Engine gRPC (Connect, Disconnect, Execute stream, SubscribeWebhooks).
  const acks: string[] = [];
  const grpcServer = new grpc.Server();
  grpcServer.addService((grpc.loadPackageDefinition(engineDefinition).engine as any).v1.EngineService.service, {
    Connect(_call: any, done: any) { done(null, {}); },
    Disconnect(_call: any, done: any) { done(null, {}); },
    Execute(call: any) {
      const md = new grpc.Metadata();
      md.set('fused-response-media-family', 'sse');
      call.sendMetadata(md);
      call.write({ result: Buffer.from('one-') });
      call.write({ result: Buffer.from('two'), status_code: 200 });
      call.end();
    },
    SubscribeWebhooks(call: any) {
      call.on('data', (msg: any) => {
        if (msg.subscribe) {
          call.write({ subscribed: { receiver_name: msg.subscribe.receiver_name } });
          call.write({ event: { id: 'w1', event: 'crm.created', payload: Buffer.from(JSON.stringify({ body: { id: 'cust-99' } })) } });
        } else if (msg.ack) {
          acks.push(msg.ack.event_id);
        }
      });
    },
  });
  const grpcPort = await new Promise<number>((resolve, reject) =>
    grpcServer.bindAsync('127.0.0.1:0', grpc.ServerCredentials.createInsecure(), (err, p) => err ? reject(err) : resolve(p)));
  t.after(() => grpcServer.forceShutdown());

  // Start mock Engine HTTP Unified App server.
  const httpServer = createHttpServer((req, res) => {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ execution_id: 'ex-99', status: 'completed', output: { customerId: 'u_99' } }));
  });
  httpServer.listen(0, '127.0.0.1');
  await once(httpServer, 'listening');
  t.after(() => new Promise<void>(resolve => httpServer.close(() => resolve())));
  const httpPort = (httpServer.address() as { port: number }).port;

  const port = await freePort();
  const child = spawn(process.execPath, [resolve(built.directory, 'server.mjs')], {
    env: {
      ...process.env,
      PORT: String(port),
      MINION_ORIGIN: `http://127.0.0.1:${port}`,
      MINION_BASE_PATH: '/full',
      FUSED_ENGINE_GRPC_URL: `http://127.0.0.1:${grpcPort}`,
      FUSED_ENGINE_URL: `http://127.0.0.1:${httpPort}`,
      FUSED_APP_ID: appId,
      FUSED_APP_TOKEN: 'smoke-token',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stderr = '';
  child.stderr.on('data', d => { stderr += d; });
  t.after(async () => { if (child.exitCode === null) { child.kill('SIGKILL'); await once(child, 'exit').catch(() => {}); } });

  const origin = `http://127.0.0.1:${port}`;
  let ready = false;
  for (let i = 0; i < 100; i++) {
    try { ready = (await fetch(`${origin}/full/healthz`)).ok; } catch {}
    if (ready || child.exitCode !== null) break;
    await delay(25);
  }
  assert.ok(ready, stderr);
  for (let i = 0; i < 80 && !acks.includes('w1'); i++) await delay(25);
  assert.deepEqual(acks, ['w1']);

  const res = await fetch(`${origin}/full/api/actions/callHosted`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ name: 'Ada' }),
  });
  assert.deepEqual(await res.json(), { output: { customerId: 'u_99', webhooks: ['cust-99'] } });

  const sse = await fetch(`${origin}/full/api/actions/streamEcho`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
    body: JSON.stringify({ text: 'hi' }),
  });
  assert.equal(sse.status, 200);
  const sseBody = await sse.text();
  assert.match(sseBody, /event: chunk\ndata: \{"part":"one-"\}/);
  assert.match(sseBody, /event: chunk\ndata: \{"part":"two"\}/);
  assert.match(sseBody, /event: done/);

  child.kill('SIGTERM');
  const [code] = await once(child, 'exit');
  assert.equal(code, 0, stderr);
});
