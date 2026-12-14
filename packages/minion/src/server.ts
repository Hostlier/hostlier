import { createServer, type IncomingMessage, type ServerResponse, type Server } from 'node:http';
import { readFile, realpath } from 'node:fs/promises';
import { resolve, sep, extname } from 'node:path';
import * as z from 'zod/mini';
import { bindActions, ActionError, type ActionClient } from './client.js';
import type { Actions, AnyAction, Minion, StreamAction, WebhookConfig } from './index.js';
import { scope, type Transport, type Principal, type WebhookSubscription } from './context.js';
import { normalizeBasePath } from './route.js';

const pageCsp = "default-src 'self'; script-src 'self'; style-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";
class DispatchError extends ActionError {}

export interface ServerOptions {
  transport: Transport;
  /** Public browser origin is explicit; forwarded Host headers are never trusted. */
  origin: string;
  /** Optional normalized URL path prefix (e.g. '/crm'); defaults to root (''). */
  basePath?: string;
  name?: string;
  description?: string;
  uiDirectory?: string;
  renderPage?: (actions: ActionClient<Actions>) => Promise<string>;
  maxBodyBytes?: number;
  maxConcurrentActions?: number;
  actionTimeoutMs?: number;
  /** Overall deadline for streaming actions in milliseconds (defaults to max(actionTimeoutMs, 300000)). */
  streamTimeoutMs?: number;
  /** Total byte limit across all chunks of one streaming action (default 16 MiB). */
  maxStreamBytes?: number;
  onError?: (error: unknown, action: string) => void;
}

export interface WebhookRuntimeOptions {
  transport: Transport;
  maxConcurrentWebhooks?: number;
  webhookTimeoutMs?: number;
  onError?: (error: unknown, eventName?: string) => void;
}

/** Escape attribute text when injecting mounted basePath metadata into an HTML shell. */
function escapeAttr(value: string): string {
  return value.replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]!);
}

/** Inject mounted basePath metadata and prefix root UI assets when serving under a path prefix. */
function applyBasePathHtml(html: string, basePath: string): string {
  if (!basePath) return html;
  let result = html;
  if (!result.includes('name="minion-base-path"')) {
    const meta = `<meta name="minion-base-path" content="${escapeAttr(basePath)}">`;
    result = result.includes('</head>') ? result.replace('</head>', () => `${meta}</head>`) : `${meta}${result}`;
  }
  result = result
    .replace('href="/ui.css"', () => `href="${escapeAttr(basePath)}/ui.css"`)
    .replace('src="/ui.js"', () => `src="${escapeAttr(basePath)}/ui.js"`);
  return result;
}

/** Validate Set-Cookie header values to prevent header injection. */
function validateCookieHeader(value: string): string {
  if (typeof value !== 'string' || !value || value.length > 4096 || /[\r\n\0]/.test(value)) {
    throw new Error('Invalid Set-Cookie header');
  }
  return value;
}

/** Return only intentionally public JSON; provider errors never cross the action boundary. */
function json(response: ServerResponse, status: number, body: unknown, cookies?: string[]): void {
  if (response.destroyed || response.writableEnded) return;
  const headers: Record<string, string | string[]> = {
    'Content-Type': 'application/json; charset=utf-8',
    'Cache-Control': 'no-store',
    'X-Content-Type-Options': 'nosniff',
    'Referrer-Policy': 'no-referrer',
  };
  if (cookies && cookies.length > 0) headers['Set-Cookie'] = cookies;
  response.writeHead(status, headers);
  response.end(JSON.stringify(body));
}

/** Bound memory independently of Content-Length and stop reading an oversized body. */
async function readBody(request: IncomingMessage, maximum: number): Promise<unknown> {
  const chunks: Buffer[] = [];
  let size = 0;
  for await (const chunk of request.iterator({ destroyOnReturn: false })) {
    size += chunk.length;
    if (size > maximum) throw new Error('BODY_TOO_LARGE');
    chunks.push(Buffer.from(chunk));
  }
  return JSON.parse(Buffer.concat(chunks).toString('utf8'));
}

/** Copy authentication results so application-owned mutable objects cannot change an active request. */
function principal(user: Principal | null): Principal | null {
  if (!user) return null;
  if (typeof user.id !== 'string' || !user.id || user.id.length > 512) throw new Error('Invalid authenticated principal');
  const refs = [user.userRef, ...Object.values(user.serviceUserRefs ?? {})];
  if (refs.some(ref => ref !== undefined && (typeof ref !== 'string' || !ref || ref.length > 255))) throw new Error('Invalid connected-user reference');
  return Object.freeze({ id: user.id, userRef: user.userRef, serviceUserRefs: user.serviceUserRefs ? Object.freeze({ ...user.serviceUserRefs }) : undefined });
}

/** Restrict browser submissions to the configured origin while permitting authenticated non-browser clients. */
function sameOrigin(request: IncomingMessage, origin: string): boolean {
  return (!request.headers.origin || request.headers.origin === origin) && request.headers['sec-fetch-site'] !== 'cross-site';
}

/** Strip a mounted basePath only on an exact segment boundary. */
function stripBasePath(requestPath: string, basePath: string): string | null {
  if (!basePath) return requestPath;
  if (requestPath === basePath) return '/';
  if (requestPath.startsWith(basePath + '/')) return requestPath.slice(basePath.length);
  return null;
}

/** Serve only files inside the explicit public directory; symlinks cannot escape it. */
async function serveUI(path: string, directory: string, basePath: string, request: IncomingMessage, response: ServerResponse): Promise<void> {
  try {
    const decoded = decodeURIComponent(path);
    if (decoded.includes('\0') || decoded.includes('\\')) throw new Error('Invalid path');
    const root = await realpath(directory);
    const file = await realpath(resolve(root, '.' + (decoded === '/' ? '/index.html' : decoded)));
    if (!file.startsWith(root + sep)) throw new Error('Outside UI');
    const mime: Record<string, string> = { '.html': 'text/html; charset=utf-8', '.js': 'text/javascript; charset=utf-8', '.css': 'text/css; charset=utf-8', '.svg': 'image/svg+xml', '.png': 'image/png', '.ico': 'image/x-icon', '.woff2': 'font/woff2' };
    const ext = extname(file);
    if (!Object.hasOwn(mime, ext)) throw new Error('Unsupported public asset');
    let data: Buffer | string = await readFile(file);
    if (ext === '.html' && basePath) {
      data = applyBasePathHtml(data.toString('utf8'), basePath);
    }
    response.writeHead(200, { 'Content-Type': mime[ext]!, 'X-Content-Type-Options': 'nosniff', 'X-Frame-Options': 'DENY', 'Referrer-Policy': 'no-referrer', 'Content-Security-Policy': pageCsp, 'Cache-Control': 'no-cache' });
    response.end(request.method === 'HEAD' ? undefined : data);
  } catch { json(response, 404, { error: { code: 'NOT_FOUND' } }); }
}

function isStreamAction(action: AnyAction): action is StreamAction<any, any> {
  return action.stream === true;
}

/** Start durable inbound webhook delivery for a Minion app with declared webhook handlers. */
export function startMinionWebhooks(app: Minion, options: WebhookRuntimeOptions): WebhookSubscription | null {
  if (!app.webhooks) return null;
  const config: WebhookConfig = app.webhooks;
  if (!options.transport.subscribeWebhooks) {
    throw new Error('Configured Engine transport does not support durable webhook subscriptions');
  }
  const eventNames = Object.keys(config.handlers);
  const timeoutMs = options.webhookTimeoutMs ?? 30000;
  return options.transport.subscribeWebhooks({
    receiverName: config.receiver,
    events: eventNames,
    maxConcurrent: options.maxConcurrentWebhooks,
    handlerTimeoutMs: timeoutMs,
    onError: options.onError,
    async onEvent(delivery) {
      if (!Object.hasOwn(config.handlers, delivery.event)) {
        throw new Error('Unknown webhook event');
      }
      const handler = config.handlers[delivery.event]!;
      const body = handler.schema ? await z.parseAsync(handler.schema, delivery.body) : delivery.body;
      const abort = new AbortController();
      const timer = setTimeout(() => abort.abort(), timeoutMs);
      try {
        await scope.run(
          { transport: options.transport, user: null, signal: abort.signal },
          () => handler.execute({ event: { ...delivery, body }, signal: abort.signal }),
        );
      } finally {
        clearTimeout(timer);
      }
    },
  });
}

/** Create a listener without starting it; integration calls always execute under AsyncLocalStorage. */
export function createMinionServer(app: Minion, options: ServerOptions): Server {
  const origin = new URL(options.origin);
  if (!['http:', 'https:'].includes(origin.protocol) || origin.origin !== options.origin) throw new Error('Supply an exact public origin');
  const basePath = normalizeBasePath(options.basePath);
  const maximum = options.maxBodyBytes ?? 1024 * 1024;
  const concurrency = options.maxConcurrentActions ?? 64;
  const timeout = options.actionTimeoutMs ?? 30000;
  const streamTimeout = options.streamTimeoutMs ?? Math.max(timeout, 300000);
  const maxStreamBytes = options.maxStreamBytes ?? 16 * 1024 * 1024;
  if (
    !Number.isSafeInteger(maximum) || maximum < 1 || maximum > 16 * 1024 * 1024 ||
    !Number.isSafeInteger(concurrency) || concurrency < 1 || concurrency > 10000 ||
    !Number.isSafeInteger(timeout) || timeout < 1 || timeout > 600000 ||
    !Number.isSafeInteger(streamTimeout) || streamTimeout < 1 || streamTimeout > 3600000 ||
    !Number.isSafeInteger(maxStreamBytes) || maxStreamBytes < 1 || maxStreamBytes > 128 * 1024 * 1024
  ) {
    throw new Error('Invalid server limits');
  }
  const metadata = {
    name: options.name ?? 'minion',
    ...(typeof options.description === 'string' && { description: options.description }),
    actions: Object.entries(app.actions)
      .filter(([, action]) => action.access === 'public' && !action.authorize)
      .map(([name, action]) => ({
        name,
        method: 'POST',
        path: `${basePath}/api/actions/${name}`,
        ...(isStreamAction(action) ? { streaming: true } : {}),
      })),
  };
  let active = 0, executing = 0;

  async function invoke(
    name: string,
    input: () => Promise<unknown>,
    user: Principal | null,
    signal: AbortSignal,
    page: boolean,
    setCookie?: (headerValue: string) => void,
  ) {
    if (!Object.hasOwn(app.actions, name)) throw new DispatchError('NOT_FOUND', 404);
    const action = app.actions[name]!;
    if (action.access !== 'public' && !user) throw new DispatchError('AUTHENTICATION_REQUIRED', 401);
    if (page && (isStreamAction(action) || action.readOnly !== true)) throw new DispatchError('READ_ONLY_REQUIRED', 405);
    if (isStreamAction(action)) throw new DispatchError('STREAMING_REQUIRED', 400);
    if (executing >= concurrency) throw new DispatchError('BUSY', 503);
    executing++;
    try {
      signal.throwIfAborted();
      const parsed = await z.safeParseAsync(action.input, await input());
      if (!parsed.success) throw new DispatchError('INVALID_INPUT', 400);
      if (action.authorize && !await action.authorize(user, parsed.data)) throw new DispatchError('ACTION_DENIED', 403);
      signal.throwIfAborted();
      const result = await scope.run(
        { transport: options.transport, user, signal },
        () => action.execute({ input: parsed.data, user, signal, ...(setCookie ? { setCookie } : {}) }),
      );
      const body = JSON.stringify({ output: await z.parseAsync(action.output, result) });
      if (Buffer.byteLength(body) > maximum) throw new Error('Action output exceeds limit');
      return JSON.parse(body).output;
    } catch (error) {
      if (error instanceof DispatchError) throw error;
      try { options.onError?.(error, name); } catch { /* Keep diagnostics private. */ }
      throw new DispatchError('ACTION_FAILED', 500);
    } finally { executing--; }
  }

  async function invokeStream(
    name: string,
    action: StreamAction<any, any>,
    input: () => Promise<unknown>,
    user: Principal | null,
    signal: AbortSignal,
    response: ServerResponse,
    cookies: string[],
    setCookie: (headerValue: string) => void,
  ): Promise<void> {
    if (action.access !== 'public' && !user) throw new DispatchError('AUTHENTICATION_REQUIRED', 401);
    if (executing >= concurrency) throw new DispatchError('BUSY', 503);
    executing++;
    let headersWritten = false;
    try {
      signal.throwIfAborted();
      const parsed = await z.safeParseAsync(action.input, await input());
      if (!parsed.success) throw new DispatchError('INVALID_INPUT', 400);
      if (action.authorize && !await action.authorize(user, parsed.data)) throw new DispatchError('ACTION_DENIED', 403);
      signal.throwIfAborted();

      const iterable = await scope.run(
        { transport: options.transport, user, signal },
        () => action.execute({ input: parsed.data, user, signal, setCookie }),
      );
      if (signal.aborted || response.destroyed || response.writableEnded) {
        try { await iterable[Symbol.asyncIterator]().return?.(); } catch { /* Ignore cleanup failure on aborted stream. */ }
        return;
      }

      const sseHeaders: Record<string, string | string[]> = {
        'Content-Type': 'text/event-stream; charset=utf-8',
        'Cache-Control': 'no-cache, no-store',
        'X-Content-Type-Options': 'nosniff',
        'X-Accel-Buffering': 'no',
      };
      if (cookies.length > 0) sseHeaders['Set-Cookie'] = cookies;
      response.writeHead(200, sseHeaders);
      response.flushHeaders();
      headersWritten = true;

      let totalBytes = 0;
      await scope.run({ transport: options.transport, user, signal }, async () => {
        for await (const rawChunk of iterable) {
          if (signal.aborted || response.destroyed || response.writableEnded) return;
          const validated = await z.parseAsync(action.chunk, rawChunk);
          const payload = JSON.stringify(validated);
          if (payload === undefined) throw new Error('Invalid stream chunk');
          const chunkBytes = Buffer.byteLength(payload, 'utf8');
          if (chunkBytes > maximum) throw new Error('Stream chunk exceeds limit');
          totalBytes += chunkBytes;
          if (totalBytes > maxStreamBytes) throw new Error('Stream output exceeds limit');
          response.write(`event: chunk\ndata: ${payload}\n\n`);
        }
      });
      if (!signal.aborted && !response.destroyed && !response.writableEnded) {
        response.write('event: done\ndata: {}\n\n');
        response.end();
      }
    } catch (error) {
      if (!headersWritten) {
        if (error instanceof DispatchError) throw error;
        try { options.onError?.(error, name); } catch { /* Keep diagnostics private. */ }
        throw new DispatchError('ACTION_FAILED', 500);
      }
      try { options.onError?.(error, name); } catch { /* Keep diagnostics private. */ }
      if (!response.destroyed && !response.writableEnded) {
        response.write('event: error\ndata: {"code":"ACTION_FAILED"}\n\n');
        response.end();
      }
    } finally {
      executing--;
    }
  }

  const server = createServer({ requestTimeout: Math.max(timeout, streamTimeout), headersTimeout: Math.min(timeout, 10000), maxHeaderSize: 16384 }, (request, response) => {
    void handle(request, response).catch(() => json(response, 500, { error: { code: 'INTERNAL_ERROR' } }));
  });

  /** Route health, static assets, and actions without allowing arbitrary operation dispatch. */
  async function handle(request: IncomingMessage, response: ServerResponse): Promise<void> {
    const rawPath = (request.url ?? '/').split('?')[0]!;
    // Container/loopback health probes always hit /healthz even when publicly mounted under a basePath.
    if (rawPath === '/healthz' && (request.method === 'GET' || request.method === 'HEAD')) { json(response, 200, { status: 'ready' }); return; }
    const path = stripBasePath(rawPath, basePath);
    if (path === null) { json(response, 404, { error: { code: 'NOT_FOUND' } }); return; }
    if (path === '/healthz' && (request.method === 'GET' || request.method === 'HEAD')) { json(response, 200, { status: 'ready' }); return; }
    if (path === '/' && !options.uiDirectory && !options.renderPage) {
      if (request.method !== 'GET' && request.method !== 'HEAD') {
        response.setHeader('Allow', 'GET, HEAD');
        json(response, 405, { error: { code: 'METHOD_NOT_ALLOWED' } });
      } else {
        json(response, 200, metadata);
      }
      return;
    }
    const page = options.renderPage && (path === '/' || path === '/index.html') && ['GET', 'HEAD'].includes(request.method ?? '');
    if (!page && !path.startsWith('/api/actions/')) {
      if (options.uiDirectory && ['GET', 'HEAD'].includes(request.method ?? '')) await serveUI(path, options.uiDirectory, basePath, request, response);
      else json(response, 404, { error: { code: 'NOT_FOUND' } });
      return;
    }
    const name = page ? 'page' : path.slice('/api/actions/'.length);
    const targetAction = !page && Object.hasOwn(app.actions, name) ? app.actions[name]! : undefined;
    const streaming = !!targetAction && isStreamAction(targetAction);
    if (!page) {
      if (!targetAction) { json(response, 404, { error: { code: 'NOT_FOUND' } }); return; }
      if (request.method !== 'POST') { response.setHeader('Allow', 'POST'); json(response, 405, { error: { code: 'METHOD_NOT_ALLOWED' } }); return; }
      if (!sameOrigin(request, origin.origin)) { json(response, 403, { error: { code: 'ORIGIN_DENIED' } }); return; }
      if (request.headers['content-type']?.split(';')[0]?.trim() !== 'application/json') { json(response, 415, { error: { code: 'JSON_REQUIRED' } }); return; }
    }
    if (active >= concurrency) { json(response, 503, { error: { code: 'BUSY' } }); return; }
    active++;
    const abort = new AbortController();
    const requestDeadline = streaming ? streamTimeout : timeout;
    const timer = setTimeout(() => {
      abort.abort();
      if (!response.headersSent) json(response, 504, { error: { code: 'ACTION_TIMEOUT' } });
      else if (!response.destroyed && !response.writableEnded) {
        response.write('event: error\ndata: {"code":"ACTION_TIMEOUT"}\n\n');
        response.end();
      }
    }, requestDeadline);
    const disconnect = () => { if (!response.writableEnded) abort.abort(); };
    response.on('close', disconnect);
    try {
      const user = principal(await app.authenticate?.(request) ?? null);
      if (abort.signal.aborted) return;
      if (page) {
        const actions = bindActions((key, input, call) => invoke(key, async () => {
          const body = JSON.stringify(input);
          if (body === undefined) throw new DispatchError('INVALID_INPUT', 400);
          if (Buffer.byteLength(body) > maximum) throw new DispatchError('INVALID_INPUT', 413);
          return JSON.parse(body);
        }, user, call.signal ? AbortSignal.any([abort.signal, call.signal]) : abort.signal, true));
        const rendered = request.method === 'HEAD' ? undefined : await options.renderPage!(actions);
        const html = rendered !== undefined ? applyBasePathHtml(rendered, basePath) : undefined;
        if (abort.signal.aborted) return;
        response.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Cache-Control': 'private, no-store', 'Content-Security-Policy': pageCsp, 'X-Content-Type-Options': 'nosniff', 'X-Frame-Options': 'DENY', 'Referrer-Policy': 'no-referrer' });
        response.end(html);
      } else {
        const cookies: string[] = [];
        const setCookie = (headerValue: string) => {
          if (cookies.length >= 16) throw new Error('Too many Set-Cookie headers');
          cookies.push(validateCookieHeader(headerValue));
        };
        const parseInput = async () => {
          try { return await readBody(request, maximum); }
          catch (error) { throw new DispatchError('INVALID_INPUT', error instanceof Error && error.message === 'BODY_TOO_LARGE' ? 413 : 400); }
        };
        if (streaming && targetAction && isStreamAction(targetAction)) {
          await invokeStream(name, targetAction, parseInput, user, abort.signal, response, cookies, setCookie);
        } else {
          const output = await invoke(name, parseInput, user, abort.signal, false, setCookie);
          if (!abort.signal.aborted) json(response, 200, { output }, cookies);
        }
      }
    } catch (error) {
      if (error instanceof DispatchError) { json(response, error.status, { error: { code: error.code } }); return; }
      // Diagnostics are opt-in server-side callbacks; callback failures cannot expose original errors.
      try { options.onError?.(error, name); } catch { /* Preserve the public error contract. */ }
      json(response, 500, { error: { code: 'ACTION_FAILED' } });
    } finally { abort.abort(); clearTimeout(timer); response.off('close', disconnect); active--; }
  }
  return server;
}
