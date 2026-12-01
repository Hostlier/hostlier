import { isServiceIdentity } from './service-identity.js';
import { createServicesRegistry } from './services.js';
import type { IncomingMessage } from 'node:http';
import * as z from 'zod/mini';
import {
  currentScope,
  type EngineStreamChunk,
  type OperationOptions,
  type Principal,
  type UnifiedAppResult,
  type WebhookDelivery,
} from './context.js';
export type {
  Principal,
  OperationOptions,
  Selector,
  Transport,
  EngineStreamChunk,
  UnifiedAppExecutionRequest,
  UnifiedAppResult,
  WebhookDelivery,
  WebhookSubscribeOptions,
  WebhookSubscription,
} from './context.js';
export {
  bearerTokenAuth,
  basicAuth,
  cookieSessionAuth,
  combineAuth,
} from './auth.js';
export type {
  Authenticator,
  BearerTokenEntry,
  BearerTokenAuthOptions,
  BasicAuthUser,
  BasicAuthOptions,
  CookieSessionOptions,
  CookieSessionCookieOptions,
  CookieSessionManager,
  CookieSink,
} from './auth.js';

/** Minion's generated declaration file augments this interface with the pinned provider contracts. */
export interface ServiceContracts {}
const nativeServices = createServicesRegistry<ServiceContracts>();
/** Native provider methods are generated from this Minion's selected Fused operations. */
export const services = nativeServices.services;
/** @internal Generated startup installs the selected bindings before importing application code. */
export const registerServices = nativeServices.registerServices;

export interface ActionContext<I> {
  input: I;
  user: Principal | null;
  signal: AbortSignal;
  /** Attach a Set-Cookie header on HTTP POST action responses (unavailable during GET page loads). */
  setCookie?: (headerValue: string) => void;
}

export interface Action<I extends z.ZodMiniType = z.ZodMiniType, O extends z.ZodMiniType = z.ZodMiniType> {
  readonly stream?: false;
  input: I;
  output: O;
  access?: 'public' | 'authenticated';
  /** Safe to call when rendering a GET page (including browser prefetches). */
  readOnly?: boolean;
  authorize?: (user: Principal | null, input: z.output<I>) => boolean | Promise<boolean>;
  execute(context: ActionContext<z.output<I>>): z.input<O> | Promise<z.input<O>>;
}

export interface StreamAction<I extends z.ZodMiniType = z.ZodMiniType, C extends z.ZodMiniType = z.ZodMiniType> {
  readonly stream: true;
  input: I;
  chunk: C;
  access?: 'public' | 'authenticated';
  authorize?: (user: Principal | null, input: z.output<I>) => boolean | Promise<boolean>;
  execute(context: ActionContext<z.output<I>>): AsyncIterable<z.input<C>> | Promise<AsyncIterable<z.input<C>>>;
}

export type AnyAction = Action<any, any> | StreamAction<any, any>;
export type Actions = Record<string, AnyAction>;

export interface WebhookHandlerContext<B = unknown> {
  event: WebhookDelivery<B>;
  signal: AbortSignal;
}

export interface WebhookHandler<S extends z.ZodMiniType | undefined = z.ZodMiniType | undefined> {
  schema?: S;
  execute(context: WebhookHandlerContext<S extends z.ZodMiniType ? z.output<S> : unknown>): void | Promise<void>;
}

export interface WebhookConfig {
  /** Durable NATS consumer / queue-group receiver identity shared across replicas and restarts. */
  receiver: string;
  /** Event name -> durable handler map (e.g. 'stripe.invoice.paid'). */
  handlers: Record<string, WebhookHandler<any>>;
}

export interface Minion<A extends Actions = Actions> {
  actions: A;
  authenticate?: (request: IncomingMessage) => Principal | null | Promise<Principal | null>;
  webhooks?: WebhookConfig;
}

const RECEIVER_NAME_RE = /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$/;
const UNIFIED_ALIAS_RE = /^[a-z][a-z0-9_]{0,63}$/;

/** Preserve schema inference for each action independently of the surrounding action map. */
export function defineAction<I extends z.ZodMiniType, O extends z.ZodMiniType>(action: Action<I, O>): Action<I, O> {
  if (action.access !== undefined && !['public', 'authenticated'].includes(action.access)) throw new Error('Invalid action access');
  return Object.freeze({ ...action });
}

/** Declare a streaming action whose async iterable chunks are validated and sent as Server-Sent Events. */
export function defineStreamAction<I extends z.ZodMiniType, C extends z.ZodMiniType>(
  action: Omit<StreamAction<I, C>, 'stream'>,
): StreamAction<I, C> {
  if (action.access !== undefined && !['public', 'authenticated'].includes(action.access)) throw new Error('Invalid action access');
  return Object.freeze({ ...action, stream: true as const });
}

/** Declare a durable inbound webhook handler with optional Zod body validation. */
export function defineWebhook<S extends z.ZodMiniType | undefined = undefined>(handler: WebhookHandler<S>): WebhookHandler<S> {
  if (typeof handler?.execute !== 'function') throw new Error('Webhook handler requires an execute function');
  return Object.freeze({ ...handler });
}

/** Capture declarations without opening listeners, connecting to Engine, or running actions. */
export function buildMinion<A extends Actions>(app: Minion<A>): Minion<A> {
  const names = Object.keys(app.actions);
  if (!names.length || names.length > 100) throw new Error('Declare 1 to 100 actions');
  for (const name of names) {
    if (!/^[A-Za-z][A-Za-z0-9_]{0,63}$/.test(name) || ['constructor', 'then', 'prototype', '__proto__'].includes(name)) throw new Error('Invalid action name');
  }
  let webhooks: WebhookConfig | undefined;
  if (app.webhooks) {
    if (!RECEIVER_NAME_RE.test(app.webhooks.receiver)) throw new Error('Invalid webhook receiver name');
    const eventNames = Object.keys(app.webhooks.handlers ?? {});
    if (!eventNames.length || eventNames.length > 100) throw new Error('Declare 1 to 100 webhook handlers');
    for (const eventName of eventNames) {
      if (!eventName || eventName.length > 256 || /[\x00-\x20]/.test(eventName) || ['constructor', 'then', 'prototype', '__proto__'].includes(eventName)) {
        throw new Error('Invalid webhook event name');
      }
      if (typeof app.webhooks.handlers[eventName]?.execute !== 'function') {
        throw new Error('Webhook handler requires an execute function');
      }
    }
    webhooks = Object.freeze({
      receiver: app.webhooks.receiver,
      handlers: Object.freeze({ ...app.webhooks.handlers }),
    });
  }
  return Object.freeze({
    ...app,
    actions: Object.freeze({ ...app.actions }),
    ...(webhooks ? { webhooks } : {}),
  });
}

export interface Operation<I extends z.ZodMiniType = z.ZodMiniType, O extends z.ZodMiniType = z.ZodMiniType> {
  /** Exact endpoint_name from the published Engine SDK contract, not an inferred service prefix. */
  endpoint: string; input: I; output: O;
}
export type OperationMap = Record<string, Record<string, Operation<any, any>>>;
export interface ServiceDefinition<O extends Record<string, Operation<any, any>>> {
  service: string;
  version: string;
  operations: O;
}
type ServiceMap = Record<string, Record<string, Operation<any, any>> | ServiceDefinition<any>>;
type ServiceOperations<S> = S extends ServiceDefinition<infer O> ? O : S;
type DefinedServices<D extends ServiceMap> = Services<{ [S in keyof D]: ServiceOperations<D[S]> extends Record<string, Operation<any, any>> ? ServiceOperations<D[S]> : never }>;

/** Declare provider identity once; the compiler derives permission selections from its operations. */
export function defineService<O extends Record<string, Operation<any, any>>>(definition: ServiceDefinition<O>): ServiceDefinition<O> {
  if (!isServiceIdentity(definition.service) || !definition.version || /[\x00-\x20]/.test(definition.version)) throw new Error('An exact Fused service and version are required');
  return Object.freeze({ ...definition, operations: Object.freeze({ ...definition.operations }) });
}
export type Services<D extends OperationMap> = { readonly [S in keyof D]: { readonly [K in keyof D[S]]:
  (input: z.input<D[S][K]['input']>, options?: OperationOptions) => Promise<z.output<D[S][K]['output']>> } };

/** Retain input/output inference while binding an exact published operation identity. */
export function defineOperation<I extends z.ZodMiniType, O extends z.ZodMiniType>(operation: Operation<I, O>): Operation<I, O> {
  if (!operation.endpoint || operation.endpoint.length > 512 || /[\x00-\x20]/.test(operation.endpoint)) throw new Error('An exact Engine operation is required');
  return Object.freeze({ ...operation });
}

/** Build Unified App-style methods over the request-local authenticated transport. */
export function defineServices<D extends ServiceMap>(definitions: D): DefinedServices<D> {
  const services = Object.create(null);
  for (const [service, definition] of Object.entries(definitions)) {
    const operations: Record<string, Operation<any, any>> = typeof definition.service === 'string' ? (definition as ServiceDefinition<any>).operations : definition;
    const methods = Object.create(null);
    for (const [name, value] of Object.entries(operations)) {
      const operation = defineOperation(value);
      methods[name] = async (input: unknown, options: OperationOptions = {}) => {
        const current = currentScope();
        const ref = current.user?.serviceUserRefs?.[service] ?? current.user?.userRef;
        // An authenticated user's binding cannot be overridden by action arguments or another request.
        if (ref && options.selector?.endUserRef && options.selector.endUserRef !== ref) throw new Error('Connected-user reference conflicts with authenticated user');
        const selector = { ...options.selector, ...(ref ? { endUserRef: ref } : {}) };
        const result = await current.transport.execute({ ...options, selector, endpoint: operation.endpoint, input: await z.parseAsync(operation.input, input), signal: current.signal });
        return z.parseAsync(operation.output, result);
      };
    }
    services[service] = Object.freeze(methods);
  }
  return Object.freeze(services);
}

export interface StreamOperationOptions extends OperationOptions {
  /** Optional service alias key used to look up user.serviceUserRefs[service]. */
  service?: string;
}

/**
 * Stream raw/SSE/NDJSON/text/binary provider frames from Engine inside an active Minion action or webhook.
 * Inherits the active action's authenticated connected-user reference and cancellation signal.
 */
export function streamOperation(
  endpoint: string,
  input: unknown,
  options: StreamOperationOptions = {},
): AsyncIterable<EngineStreamChunk> {
  if (!endpoint || endpoint.length > 512 || /[\x00-\x20]/.test(endpoint) || endpoint === '*') {
    throw new Error('An exact Engine operation is required');
  }
  const current = currentScope();
  if (!current.transport.executeStream) {
    throw new Error('Configured Engine transport does not support streaming responses');
  }
  const ref = (options.service ? current.user?.serviceUserRefs?.[options.service] : undefined) ?? current.user?.userRef;
  if (ref && options.selector?.endUserRef && options.selector.endUserRef !== ref) {
    throw new Error('Connected-user reference conflicts with authenticated user');
  }
  const { service: _service, ...rest } = options;
  const selector = { ...rest.selector, ...(ref ? { endUserRef: ref } : {}) };
  return current.transport.executeStream({ ...rest, selector, endpoint, input, signal: current.signal });
}

export interface UnifiedAppCallOptions {
  idempotencyKey?: string;
}

export interface UnifiedAppDefinition<I extends z.ZodMiniType = z.ZodMiniType, O extends z.ZodMiniType = z.ZodMiniType> {
  /** Attachment alias declared under unified_apps in the consumer Engine app (sent as unified_app:<alias>). */
  alias: string;
  input: I;
  output: O;
}

export type UnifiedAppMap = Record<string, UnifiedAppDefinition<any, any>>;
export type UnifiedAppClients<M extends UnifiedAppMap> = {
  readonly [K in keyof M]: (
    input: z.input<M[K]['input']>,
    options?: UnifiedAppCallOptions,
  ) => Promise<UnifiedAppResult<z.output<M[K]['output']>>>;
};

/** Declare one Fused-hosted Unified App attachment with validated input and output schemas. */
export function defineUnifiedApp<I extends z.ZodMiniType, O extends z.ZodMiniType>(
  definition: UnifiedAppDefinition<I, O>,
): UnifiedAppDefinition<I, O> {
  if (!UNIFIED_ALIAS_RE.test(definition.alias)) {
    throw new Error('Invalid Unified App alias');
  }
  return Object.freeze({ ...definition });
}

/** Build typed callers for Fused-hosted Unified App attachments executed over Engine's HTTP execution API. */
export function defineUnifiedApps<M extends UnifiedAppMap>(definitions: M): UnifiedAppClients<M> {
  const clients: Record<string, unknown> = Object.create(null);
  const entries = Object.entries(definitions);
  if (entries.length > 16) throw new Error('At most 16 Unified App attachments are allowed');
  for (const [key, raw] of entries) {
    const def = defineUnifiedApp(raw);
    clients[key] = async (input: unknown, options: UnifiedAppCallOptions = {}) => {
      const current = currentScope();
      if (!current.transport.executeUnifiedApp) {
        throw new Error('Configured Engine transport does not support Fused-hosted Unified Apps');
      }
      const parsedInput = await z.parseAsync(def.input, input);
      const envelope = await current.transport.executeUnifiedApp({
        alias: def.alias,
        input: parsedInput,
        idempotencyKey: options.idempotencyKey,
        signal: current.signal,
      });
      const output = await z.parseAsync(def.output, envelope.output);
      return {
        ...(envelope.executionId !== undefined ? { executionId: envelope.executionId } : {}),
        status: envelope.status,
        output,
      };
    };
  }
  return Object.freeze(clients) as UnifiedAppClients<M>;
}

/** Call a Fused-hosted Unified App attachment directly by alias inside an active Minion action or webhook. */
export async function callUnifiedApp<T = unknown>(
  alias: string,
  input: unknown,
  options: UnifiedAppCallOptions = {},
): Promise<UnifiedAppResult<T>> {
  if (!UNIFIED_ALIAS_RE.test(alias)) throw new Error('Invalid Unified App alias');
  const current = currentScope();
  if (!current.transport.executeUnifiedApp) {
    throw new Error('Configured Engine transport does not support Fused-hosted Unified Apps');
  }
  return current.transport.executeUnifiedApp<T>({
    alias,
    input,
    idempotencyKey: options.idempotencyKey,
    signal: current.signal,
  });
}
