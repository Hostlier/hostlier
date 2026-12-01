import { AsyncLocalStorage } from 'node:async_hooks';

import type { Selector, OperationOptions, ExecutionRequest, Transport as BaseTransport } from '@fused/runtime';
import type {
  EngineStreamChunk,
  UnifiedAppExecutionRequest,
  UnifiedAppResult,
  WebhookSubscribeOptions,
  WebhookSubscription,
} from './engine-extensions.js';

export type { Selector, OperationOptions, ExecutionRequest };
export type {
  EngineStreamChunk,
  UnifiedAppExecutionRequest,
  UnifiedAppResult,
  WebhookDelivery,
  WebhookSubscribeOptions,
  WebhookSubscription,
} from './engine-extensions.js';

export interface Transport extends BaseTransport {
  executeStream?(request: ExecutionRequest): AsyncIterable<EngineStreamChunk>;
  executeUnifiedApp?<T = unknown>(request: UnifiedAppExecutionRequest): Promise<UnifiedAppResult<T>>;
  subscribeWebhooks?(options: WebhookSubscribeOptions): WebhookSubscription;
}

export interface Principal { id: string; userRef?: string; serviceUserRefs?: Readonly<Record<string, string>> }
export interface ActionScope { transport: Transport; user: Principal | null; signal: AbortSignal }
export const scope = new AsyncLocalStorage<ActionScope>();

/** Require an admitted action so imports and browser code cannot execute integrations. */
export function currentScope(): ActionScope {
  const current = scope.getStore();
  if (!current) throw new Error('Fused calls require an active Minion action');
  return current;
}
