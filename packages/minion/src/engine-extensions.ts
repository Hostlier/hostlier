import * as grpc from '@grpc/grpc-js';
import { createHash, randomUUID } from 'node:crypto';
import { isIP } from 'node:net';
import { setTimeout as delay } from 'node:timers/promises';
import { EngineTransport, EngineError, engineAddress, engineDefinition, type EngineOptions, type ExecutionRequest } from '@fused/runtime';

const EngineService = (grpc.loadPackageDefinition(engineDefinition).engine as any).v1.EngineService;

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const UNIFIED_ALIAS_RE = /^[a-z][a-z0-9_]{0,63}$/;
const RECEIVER_NAME_RE = /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$/;

export interface MinionEngineOptions extends EngineOptions {
  /** Engine HTTP origin used for Fused-hosted Unified App executions (/v1/apps/{appId}/executions). */
  engineUrl?: string;
  /** Optional fetch implementation for testing or custom HTTP transport. */
  fetch?: typeof fetch;
}

export interface EngineStreamChunk {
  /** Raw bytes received in this frame. */
  data: Uint8Array;
  /** UTF-8 decoded frame text. */
  text: string;
  /** Parsed JSON object when the frame is valid JSON and media family is json/ndjson/sse. */
  json?: unknown;
  /** Engine media family header (e.g. 'json', 'sse', 'ndjson', 'text', 'binary', 'unknown'). */
  mediaFamily: string;
  /** Optional provider content type header. */
  contentType?: string;
  /** Provider HTTP status code when reported on this frame. */
  statusCode?: number;
}

export interface UnifiedAppExecutionRequest {
  /** Alias declared under unified_apps in the consumer Fused app config. */
  alias: string;
  /** Input object forwarded to the hosted Unified App. */
  input: unknown;
  /** Optional idempotency key forwarded as Idempotency-Key header. */
  idempotencyKey?: string;
  /** Optional abort signal for cooperative cancellation. */
  signal?: AbortSignal;
}

export interface UnifiedAppResult<T = unknown> {
  executionId?: string;
  status: string;
  output: T;
}

export interface WebhookDelivery<T = unknown> {
  id: string;
  event: string;
  body: T;
  headers: Record<string, string | string[]>;
  query: Record<string, string | string[]>;
  params: Record<string, string>;
  path: string;
}

export interface WebhookSubscribeOptions {
  receiverName: string;
  events: readonly string[];
  onEvent: (delivery: WebhookDelivery) => Promise<void> | void;
  onError?: (error: unknown, eventName?: string) => void;
  maxConcurrent?: number;
  handlerTimeoutMs?: number;
  reconnectBaseDelayMs?: number;
  reconnectMaxDelayMs?: number;
}

export interface WebhookSubscription {
  /** Resolves once the initial WebhookSubscribeAck is received from Engine. */
  ready: Promise<void>;
  /** Stops reconnecting, closes the gRPC stream, and waits for in-flight handlers to settle. */
  close(): Promise<void>;
}

/** Validate an Engine HTTP(S) origin with the same TLS/loopback policy used for gRPC. */
export function engineHttpOrigin(value: string): string {
  if (typeof value !== 'string' || value.trim() !== value || /[\x00-\x20\\?#]/.test(value)) {
    throw new Error('Invalid Engine HTTP origin');
  }
  const url = new URL(value);
  if (url.username || url.password || url.search || url.hash || !['', '/'].includes(url.pathname)) {
    throw new Error('Invalid Engine HTTP origin');
  }
  const host = url.hostname.replace(/^\[|\]$/g, '');
  const loopback = isIP(host) !== 0 && (host === '::1' || host.startsWith('127.'));
  if (url.protocol !== 'https:' && !(url.protocol === 'http:' && loopback)) {
    throw new Error('Engine HTTP requires TLS; plaintext is restricted to loopback');
  }
  return url.origin;
}

/** Serialize and validate ExecuteRequest payload fields identically to @fused/runtime. */
function buildExecuteWireRequest(request: ExecutionRequest): Record<string, unknown> {
  if (!request.endpoint || request.endpoint.length > 512) {
    throw new Error('Invalid operation');
  }
  const encoded = JSON.stringify(request.input);
  if (encoded === undefined || Buffer.byteLength(encoded) > 1024 * 1024) {
    throw new Error('Invalid or oversized operation input');
  }
  const params = Buffer.from(encoded);
  const credentials: Record<string, string> = {};
  for (const [key, wire] of Object.entries({
    endUserRef: 'fused_end_user_ref',
    authType: 'fused_auth_type',
    authName: 'fused_auth_name',
    resourceId: 'fused_resource_id',
  }) as ReadonlyArray<[keyof NonNullable<ExecutionRequest['selector']>, string]>) {
    const value = request.selector?.[key];
    if (value !== undefined) {
      if (!value || value.length > 512 || /[\x00-\x1f]/.test(value)) {
        throw new Error('Invalid Fused selector');
      }
      credentials[wire] = value;
    }
  }
  if (request.bucketId !== undefined && !UUID_RE.test(request.bucketId)) {
    throw new Error('Invalid Fused bucket identity');
  }
  const pages = request.pagination?.maxPages;
  if (pages !== undefined && (!Number.isSafeInteger(pages) || pages < 1 || pages > 0xffffffff)) {
    throw new Error('Invalid pagination bound');
  }
  const idempotency = request.idempotencyKey ?? randomUUID();
  if (!idempotency || idempotency.length > 256 || /[\x00-\x20]/.test(idempotency)) {
    throw new Error('Invalid idempotency key');
  }
  return {
    endpoint_name: request.endpoint,
    ...(request.bucketId === undefined ? {} : { bucket_id: request.bucketId }),
    params,
    credentials,
    idempotency_key: idempotency,
    request_body_hash: createHash('sha256').update(params).digest('hex'),
    ...(pages === undefined ? {} : { pagination: { max_pages: pages } }),
  };
}

/** Parse a WebhookEvent's JSON payload bytes into a safe structured delivery. */
function parseWebhookDelivery(rawEvent: { id?: string; event?: string; payload?: Buffer | Uint8Array }): WebhookDelivery {
  const id = typeof rawEvent.id === 'string' ? rawEvent.id : '';
  const event = typeof rawEvent.event === 'string' ? rawEvent.event : '';
  if (!id || !event) throw new Error('Malformed webhook event envelope');
  let parsed: Record<string, unknown> = {};
  if (rawEvent.payload && rawEvent.payload.length > 0) {
    const decoded = JSON.parse(Buffer.from(rawEvent.payload).toString('utf8'));
    if (decoded && typeof decoded === 'object' && !Array.isArray(decoded)) {
      parsed = decoded as Record<string, unknown>;
    } else {
      parsed = { body: decoded };
    }
  }
  return {
    id,
    event,
    body: parsed.body,
    headers: (parsed.headers && typeof parsed.headers === 'object' && !Array.isArray(parsed.headers) ? parsed.headers : {}) as Record<string, string | string[]>,
    query: (parsed.query && typeof parsed.query === 'object' && !Array.isArray(parsed.query) ? parsed.query : {}) as Record<string, string | string[]>,
    params: (parsed.params && typeof parsed.params === 'object' && !Array.isArray(parsed.params) ? parsed.params : {}) as Record<string, string>,
    path: typeof parsed.path === 'string' ? parsed.path : '',
  };
}

/** Read a bounded HTTP response body without trusting Content-Length. */
async function readBoundedResponse(response: Response, maxBytes: number): Promise<string> {
  if (!response.body) return '';
  const reader = response.body.getReader();
  const chunks: Uint8Array[] = [];
  let total = 0;
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      if (value) {
        total += value.byteLength;
        if (total > maxBytes) {
          await reader.cancel().catch(() => {});
          throw new EngineError('ENGINE_RESPONSE_TOO_LARGE');
        }
        chunks.push(value);
      }
    }
  } finally {
    reader.releaseLock();
  }
  return Buffer.concat(chunks.map(chunk => Buffer.from(chunk))).toString('utf8');
}

/**
 * Extended Minion transport that wraps EngineTransport while adding:
 * - Streaming provider responses over gRPC Execute (SSE/NDJSON/text/binary/JSON chunks)
 * - Durable webhook subscriptions over gRPC SubscribeWebhooks (ack/nack + reconnect)
 * - Fused-hosted Unified App execution over Engine's HTTP execution API
 */
export class MinionEngineTransport {
  private readonly base: EngineTransport;
  private readonly options: MinionEngineOptions;
  private readonly httpOrigin?: string;
  private readonly fetchImpl: typeof fetch;
  private streamClient?: any;
  private closed = false;
  private closing?: Promise<void>;

  constructor(options: MinionEngineOptions) {
    this.httpOrigin = options.engineUrl !== undefined ? engineHttpOrigin(options.engineUrl) : undefined;
    this.base = new EngineTransport(options);
    this.options = { ...options };
    this.fetchImpl = options.fetch ?? globalThis.fetch;
  }

  private metadata(): grpc.Metadata {
    const metadata = new grpc.Metadata();
    metadata.set('x-app-id', this.options.appId);
    metadata.set('x-api-key', this.options.token);
    return metadata;
  }

  private ensureStreamClient(): any {
    if (this.closed) throw new EngineError('ENGINE_CLOSED');
    if (!this.streamClient) {
      const address = engineAddress(this.options.grpcUrl);
      this.streamClient = new EngineService(
        address.target,
        address.secure ? grpc.credentials.createSsl() : grpc.credentials.createInsecure(),
        { 'grpc.enable_retries': 0, 'grpc.max_receive_message_length': this.options.maxResponseBytes ?? 4 * 1024 * 1024 },
      );
    }
    return this.streamClient;
  }

  connect(): Promise<void> { return this.base.connect(); }
  execute(request: ExecutionRequest): Promise<unknown> { return this.base.execute(request); }
  startConnectSession(options: Parameters<EngineTransport['startConnectSession']>[0]) { return this.base.startConnectSession(options); }
  getConnection(connectionId: string) { return this.base.getConnection(connectionId); }
  listConnectionResources(connectionId: string) { return this.base.listConnectionResources(connectionId); }

  /** Execute an integration endpoint and yield incremental response chunks without buffering the full stream. */
  async *executeStream(request: ExecutionRequest): AsyncIterable<EngineStreamChunk> {
    request.signal?.throwIfAborted();
    await this.connect();
    request.signal?.throwIfAborted();
    if (this.closed) throw new EngineError('ENGINE_CLOSED');
    const wire = buildExecuteWireRequest(request);
    const client = this.ensureStreamClient();
    const maxBytes = this.options.maxResponseBytes ?? 4 * 1024 * 1024;
    const call = client.Execute(wire, this.metadata(), { deadline: Date.now() + (this.options.timeoutMs ?? 60000) });

    let mediaFamily = 'unknown';
    let contentType: string | undefined;
    let status = 0;
    let totalBytes = 0;
    let ended = false;
    let failure: Error | undefined;
    const queue: EngineStreamChunk[] = [];
    let notify: (() => void) | undefined;

    const wake = () => {
      const fn = notify;
      notify = undefined;
      fn?.();
    };
    const fail = (error: Error) => {
      if (!failure) failure = error;
      ended = true;
      try { call.cancel(); } catch { /* Best-effort cancel. */ }
      wake();
    };
    const abort = () => fail(new EngineError('ENGINE_CANCELLED'));
    request.signal?.addEventListener('abort', abort, { once: true });
    if (request.signal?.aborted) abort();

    call.on('metadata', (md: grpc.Metadata) => {
      const family = md.get('fused-response-media-family')[0];
      if (family !== undefined) mediaFamily = String(family);
      const ct = md.get('fused-response-content-type')[0];
      if (ct !== undefined) contentType = String(ct);
      const st = md.get('fused-response-status')[0];
      if (st !== undefined) status = Number(st);
    });

    call.on('data', (frame: { result?: Buffer | Uint8Array; error?: string; status_code?: number }) => {
      if (ended) return;
      if (frame.error) {
        fail(new EngineError('ENGINE_EXECUTION_FAILED'));
        return;
      }
      if (frame.status_code) status = frame.status_code;
      if (frame.result && frame.result.length > 0) {
        totalBytes += frame.result.length;
        if (totalBytes > maxBytes) {
          fail(new EngineError('ENGINE_RESPONSE_TOO_LARGE'));
          return;
        }
        const data = new Uint8Array(frame.result);
        const text = Buffer.from(data).toString('utf8');
        let json: unknown;
        if (['json', 'ndjson', 'unknown'].includes(mediaFamily)) {
          try { json = JSON.parse(text); } catch { /* Partial or non-JSON frame; keep raw data/text. */ }
        }
        queue.push({
          data,
          text,
          ...(json !== undefined ? { json } : {}),
          mediaFamily,
          ...(contentType !== undefined ? { contentType } : {}),
          ...(frame.status_code ? { statusCode: frame.status_code } : {}),
        });
        wake();
      }
    });

    call.on('error', (error: grpc.ServiceError) => {
      if (!ended) {
        fail(new EngineError(error.code === grpc.status.RESOURCE_EXHAUSTED ? 'ENGINE_RESPONSE_TOO_LARGE' : 'ENGINE_RPC_FAILED', error.code));
      }
    });

    call.on('end', () => {
      if (!ended) {
        if (status !== 0 && (status < 200 || status >= 300)) {
          failure = new EngineError('ENGINE_EXECUTION_FAILED', status);
        }
        ended = true;
        wake();
      }
    });

    try {
      while (!ended || queue.length > 0) {
        if (queue.length > 0) {
          yield queue.shift()!;
          continue;
        }
        await new Promise<void>(resolve => { notify = resolve; });
      }
      if (failure) throw failure;
    } finally {
      request.signal?.removeEventListener('abort', abort);
      if (!ended) {
        ended = true;
        try { call.cancel(); } catch { /* Stop stream on early consumer break. */ }
      }
    }
  }

  /** Execute a Fused-hosted Unified App attached to this Engine SDK app over Engine's HTTP API. */
  async executeUnifiedApp<T = unknown>(request: UnifiedAppExecutionRequest): Promise<UnifiedAppResult<T>> {
    if (this.closed) throw new EngineError('ENGINE_CLOSED');
    if (!this.httpOrigin) {
      throw new Error('Configure engineUrl (FUSED_ENGINE_URL) to call Fused-hosted Unified Apps');
    }
    if (!UNIFIED_ALIAS_RE.test(request.alias)) {
      throw new Error('Invalid Unified App alias');
    }
    const encoded = JSON.stringify({ operation: `unified_app:${request.alias}`, input: request.input ?? {} });
    if (encoded === undefined || Buffer.byteLength(encoded) > 1024 * 1024) {
      throw new Error('Invalid or oversized Unified App input');
    }
    if (request.idempotencyKey !== undefined && (!request.idempotencyKey || request.idempotencyKey.length > 256 || /[\x00-\x20]/.test(request.idempotencyKey))) {
      throw new Error('Invalid idempotency key');
    }
    request.signal?.throwIfAborted();

    const timeoutMs = this.options.timeoutMs ?? 30000;
    const timeoutController = new AbortController();
    const timer = setTimeout(() => timeoutController.abort(), timeoutMs);
    const combinedSignal = request.signal
      ? AbortSignal.any([request.signal, timeoutController.signal])
      : timeoutController.signal;

    const headers: Record<string, string> = {
      Authorization: `Bearer ${this.options.token}`,
      'Content-Type': 'application/json',
    };
    if (request.idempotencyKey) {
      headers['Idempotency-Key'] = request.idempotencyKey;
    }

    let response: Response;
    try {
      response = await this.fetchImpl(`${this.httpOrigin}/v1/apps/${this.options.appId}/executions`, {
        method: 'POST',
        redirect: 'error',
        headers,
        body: encoded,
        signal: combinedSignal,
      });
    } catch (error) {
      if (request.signal?.aborted) throw new EngineError('ENGINE_CANCELLED');
      if (timeoutController.signal.aborted) throw new EngineError('ENGINE_TIMEOUT');
      throw new EngineError('ENGINE_RPC_FAILED');
    } finally {
      clearTimeout(timer);
    }

    const bodyText = await readBoundedResponse(response, this.options.maxResponseBytes ?? 4 * 1024 * 1024);
    if (!response.ok) {
      throw new EngineError('ENGINE_EXECUTION_FAILED', response.status);
    }
    let parsed: Record<string, unknown>;
    try {
      const value = bodyText ? JSON.parse(bodyText) : null;
      if (!value || typeof value !== 'object' || Array.isArray(value)) {
        throw new Error('Envelope required');
      }
      parsed = value as Record<string, unknown>;
    } catch {
      throw new EngineError('ENGINE_RESPONSE_INVALID');
    }

    const status = typeof parsed.status === 'string' ? parsed.status : 'completed';
    if (status === 'failed' || status === 'error' || status === 'rejected' || parsed.error) {
      throw new EngineError('ENGINE_EXECUTION_FAILED', response.status);
    }
    const executionId = typeof parsed.execution_id === 'string'
      ? parsed.execution_id
      : typeof parsed.executionId === 'string'
        ? parsed.executionId
        : undefined;
    return {
      ...(executionId !== undefined ? { executionId } : {}),
      status,
      output: (Object.hasOwn(parsed, 'output') ? parsed.output : parsed) as T,
    };
  }

  /**
   * Open a durable, receiver-scoped inbound webhook stream over Engine's SubscribeWebhooks gRPC RPC.
   * Sends explicit ack on handler completion and nack on failure/timeout, with automatic reconnect.
   */
  subscribeWebhooks(options: WebhookSubscribeOptions): WebhookSubscription {
    if (this.closed) throw new EngineError('ENGINE_CLOSED');
    if (!RECEIVER_NAME_RE.test(options.receiverName)) {
      throw new Error('Invalid webhook receiver name');
    }
    const events = [...new Set(options.events)];
    if (!events.length || events.length > 100 || events.some(e => !e || e.length > 256 || /[\x00-\x20]/.test(e))) {
      throw new Error('Subscribe to 1 to 100 valid webhook event names');
    }
    const maxConcurrent = options.maxConcurrent ?? 16;
    const handlerTimeoutMs = options.handlerTimeoutMs ?? 30000;
    const baseDelayMs = options.reconnectBaseDelayMs ?? 250;
    const maxDelayMs = options.reconnectMaxDelayMs ?? 15000;

    let stopped = false;
    let activeStream: grpc.ClientDuplexStream<any, any> | undefined;
    const inflight = new Set<Promise<void>>();
    let resolveReady!: () => void;
    let rejectReady!: (error: Error) => void;
    let readySettled = false;
    const ready = new Promise<void>((resolve, reject) => {
      resolveReady = resolve;
      rejectReady = reject;
    });

    const settleReady = (error?: Error) => {
      if (readySettled) return;
      readySettled = true;
      if (error) rejectReady(error);
      else resolveReady();
    };

    const run = async () => {
      let attempt = 0;
      while (!stopped && !this.closed) {
        try {
          const client = this.ensureStreamClient();
          const stream: grpc.ClientDuplexStream<any, any> = client.SubscribeWebhooks(this.metadata());
          activeStream = stream;
          let streamEnded = false;
          let activeCount = 0;
          const pendingDeliveries: Array<() => void> = [];

          const pump = () => {
            while (activeCount < maxConcurrent && pendingDeliveries.length > 0 && !stopped) {
              const next = pendingDeliveries.shift()!;
              next();
            }
          };

          await new Promise<void>(resolveStream => {
            const finishStream = () => {
              if (streamEnded) return;
              streamEnded = true;
              if (activeStream === stream) activeStream = undefined;
              resolveStream();
            };

            stream.on('data', (msg: { subscribed?: { receiver_name?: string }; event?: { id?: string; event?: string; payload?: Buffer } }) => {
              if (msg.subscribed) {
                attempt = 0;
                settleReady();
                return;
              }
              if (msg.event) {
                const rawEvent = msg.event;
                const dispatch = () => {
                  activeCount++;
                  const task = (async () => {
                    const eventId = typeof rawEvent.id === 'string' ? rawEvent.id : '';
                    const eventName = typeof rawEvent.event === 'string' ? rawEvent.event : undefined;
                    let delivery: WebhookDelivery;
                    try {
                      delivery = parseWebhookDelivery(rawEvent);
                    } catch (error) {
                      try { options.onError?.(error, eventName); } catch { /* Keep diagnostics private. */ }
                      if (!streamEnded && eventId) {
                        stream.write({ nack: { event_id: eventId, reason: 'INVALID_EVENT' } });
                      }
                      return;
                    }
                    let timer: NodeJS.Timeout | undefined;
                    try {
                      await Promise.race([
                        Promise.resolve(options.onEvent(delivery)),
                        new Promise<never>((_res, rej) => {
                          timer = setTimeout(() => rej(new Error('WEBHOOK_HANDLER_TIMEOUT')), handlerTimeoutMs);
                        }),
                      ]);
                      if (!streamEnded) {
                        stream.write({ ack: { event_id: delivery.id } });
                      }
                    } catch (error) {
                      try { options.onError?.(error, delivery.event); } catch { /* Keep diagnostics private. */ }
                      if (!streamEnded) {
                        const reason = error instanceof Error && error.message === 'WEBHOOK_HANDLER_TIMEOUT'
                          ? 'HANDLER_TIMEOUT'
                          : 'HANDLER_FAILED';
                        stream.write({ nack: { event_id: delivery.id, reason } });
                      }
                    } finally {
                      if (timer) clearTimeout(timer);
                    }
                  })().finally(() => {
                    activeCount--;
                    inflight.delete(task);
                    pump();
                  });
                  inflight.add(task);
                };
                pendingDeliveries.push(dispatch);
                pump();
              }
            });

            stream.on('error', (error: grpc.ServiceError) => {
              if (!stopped) {
                try { options.onError?.(new EngineError('ENGINE_RPC_FAILED', error.code)); } catch { /* Keep private. */ }
              }
              finishStream();
            });

            stream.on('end', finishStream);
            stream.on('close', finishStream);

            stream.write({ subscribe: { receiver_name: options.receiverName, events } });
          });
        } catch (error) {
          if (!stopped) {
            try { options.onError?.(error); } catch { /* Keep private. */ }
          }
        }
        if (stopped || this.closed) break;
        const waitMs = Math.min(maxDelayMs, baseDelayMs * Math.pow(2, Math.min(attempt, 10)));
        attempt++;
        await delay(waitMs).catch(() => {});
      }
      if (!readySettled) settleReady(new EngineError('ENGINE_CLOSED'));
    };

    const loop = run();

    return {
      ready,
      async close() {
        stopped = true;
        if (activeStream) {
          try { activeStream.cancel(); } catch { /* Ignore already-closed stream. */ }
          activeStream = undefined;
        }
        await loop.catch(() => {});
        await Promise.allSettled([...inflight]);
      },
    };
  }

  close(): Promise<void> {
    this.closing ??= (async () => {
      this.closed = true;
      try {
        await this.base.close();
      } finally {
        this.streamClient?.close();
        this.streamClient = undefined;
      }
    })();
    return this.closing;
  }
}
