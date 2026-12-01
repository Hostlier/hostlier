import type * as z from 'zod/mini';
import type { Action, Actions, Minion, StreamAction } from './index.js';

type UnaryActionOf<T> = Exclude<T, StreamAction<any, any>>;
type StreamActionOf<T> = Extract<T, StreamAction<any, any>>;

type UnaryActionKeys<A extends Actions> = {
  [K in keyof A]: [UnaryActionOf<A[K]>] extends [never] ? never : K;
}[keyof A];

type StreamActionKeys<A extends Actions> = {
  [K in keyof A]: [StreamActionOf<A[K]>] extends [never] ? never : K;
}[keyof A];

export type ActionClient<A extends Actions> = {
  [K in UnaryActionKeys<A>]: UnaryActionOf<A[K]> extends Action<infer I, infer O>
    ? (input: z.input<I>, options?: { signal?: AbortSignal }) => Promise<z.output<O>>
    : never;
};

export type StreamActionClient<A extends Actions> = {
  [K in StreamActionKeys<A>]: StreamActionOf<A[K]> extends StreamAction<infer I, infer C>
    ? (input: z.input<I>, options?: { signal?: AbortSignal }) => AsyncIterable<z.output<C>>
    : never;
};

/** Infer both page props from a server loader imported as a type only. */
export type PageProps<L extends (actions: any) => unknown> = { data: Awaited<ReturnType<L>>; actions: Parameters<L>[0] };

export class ActionError extends Error {
  /** Expose a bounded action code while keeping backend and provider diagnostics private. */
  constructor(public readonly code: string, public readonly status: number) { super(code); this.name = 'ActionError'; }
}

export interface ActionClientOptions {
  baseUrl?: string;
  fetch?: typeof fetch;
  headers?: () => HeadersInit | Promise<HeadersInit>;
}

/** Resolve explicit baseUrl or inherit the browser shell's mounted base path for path-based deployments. */
function resolveBaseUrl(explicit?: string): string {
  if (explicit !== undefined) return explicit.replace(/\/$/, '');
  const meta = (globalThis as { document?: { querySelector?: (selector: string) => { getAttribute?: (name: string) => string | null } | null } })
    .document?.querySelector?.('meta[name="minion-base-path"]')?.getAttribute?.('content');
  if (meta && meta.startsWith('/')) return meta.replace(/\/$/, '');
  return '';
}

/** Browser-only typed action calls; the app import must be type-only so no server code is bundled. */
export function createActionClient<A extends Minion<any>>(options: ActionClientOptions = {}): ActionClient<A['actions']> {
  const send = options.fetch ?? globalThis.fetch;
  const base = resolveBaseUrl(options.baseUrl);
  return bindActions(async (name, input, call) => {
    const headers = new Headers(await options.headers?.());
    headers.set('Content-Type', 'application/json');
    const response = await send(`${base}/api/actions/${encodeURIComponent(name)}`, { method: 'POST', credentials: 'same-origin', headers, body: JSON.stringify(input), signal: call.signal });
    const result = await response.json() as { output?: unknown; error?: { code?: string } };
    if (!response.ok) throw new ActionError(result.error?.code ?? 'ACTION_FAILED', response.status);
    return result.output;
  }) as ActionClient<A['actions']>;
}

/** Browser-only typed streaming action client consuming Server-Sent Events incrementally. */
export function createStreamClient<A extends Minion<any>>(options: ActionClientOptions = {}): StreamActionClient<A['actions']> {
  const send = options.fetch ?? globalThis.fetch;
  const base = resolveBaseUrl(options.baseUrl);
  return new Proxy(Object.create(null), {
    get(_target, name) {
      if (typeof name !== 'string' || name === 'then') return undefined;
      return (input: unknown, call: { signal?: AbortSignal } = {}) => streamAction(send, base, options.headers, name, input, call.signal);
    },
  }) as StreamActionClient<A['actions']>;
}

async function* streamAction(
  send: typeof fetch,
  base: string,
  headersProvider: ActionClientOptions['headers'],
  name: string,
  input: unknown,
  signal?: AbortSignal,
): AsyncIterable<unknown> {
  const headers = new Headers(await headersProvider?.());
  headers.set('Content-Type', 'application/json');
  headers.set('Accept', 'text/event-stream');
  const response = await send(`${base}/api/actions/${encodeURIComponent(name)}`, {
    method: 'POST',
    credentials: 'same-origin',
    headers,
    body: JSON.stringify(input),
    signal,
  });
  if (!response.ok) {
    let code = 'ACTION_FAILED';
    try {
      const result = await response.json() as { error?: { code?: string } };
      if (result.error?.code) code = result.error.code;
    } catch { /* Preserve generic error code on non-JSON failure. */ }
    throw new ActionError(code, response.status);
  }
  if (!response.body) return;
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (value) buffer += decoder.decode(value, { stream: !done });
      else if (done) buffer += decoder.decode();
      let sepIndex: number;
      while ((sepIndex = buffer.indexOf('\n\n')) !== -1) {
        const block = buffer.slice(0, sepIndex).replace(/\r/g, '');
        buffer = buffer.slice(sepIndex + 2);
        let eventName = 'chunk';
        const dataLines: string[] = [];
        for (const line of block.split('\n')) {
          if (line.startsWith('event:')) eventName = line.slice(6).trim();
          else if (line.startsWith('data:')) dataLines.push(line.slice(5).trimStart());
        }
        if (!dataLines.length && eventName !== 'done') continue;
        const dataText = dataLines.join('\n');
        if (eventName === 'done') return;
        if (eventName === 'error') {
          let code = 'ACTION_FAILED';
          try {
            const parsed = JSON.parse(dataText) as { code?: string };
            if (parsed.code) code = parsed.code;
          } catch { /* Keep redacted code. */ }
          throw new ActionError(code, 500);
        }
        if (eventName === 'chunk') {
          yield JSON.parse(dataText);
        }
      }
      if (done) break;
    }
  } finally {
    await reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

/** Bind the same typed method names to either the browser or request-local transport. */
export function bindActions<A extends Actions>(invoke: (name: string, input: unknown, call: { signal?: AbortSignal }) => Promise<unknown>): ActionClient<A> {
  return new Proxy(Object.create(null), {
    get(_target, name) {
      if (typeof name !== 'string' || name === 'then') return undefined;
      return (input: unknown, call: { signal?: AbortSignal } = {}) => invoke(name, input, call);
    },
  }) as ActionClient<A>;
}
