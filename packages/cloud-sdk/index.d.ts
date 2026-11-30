export interface HostlierResult { stdout: string; stderr: string }
export interface HostlierInvocation { cwd?: string; signal?: AbortSignal; env?: Record<string, string | undefined>; input?: string | Uint8Array }
export type HostlierRunner = (args: string[], options: HostlierInvocation) => Promise<HostlierResult>;
export interface Compute { cpu: string; memory: string }
export interface ApplicationStatus {
  name: string;
  url?: string;
  status?: string;
  spec: Record<string, unknown>;
  runtimeStatus?: { running?: boolean; readyReplicas?: number };
  cronReconcilePending?: boolean;
  ready: boolean;
}
export interface CloudOptions {
  bundlePath: string;
  stateDirectory: string;
  /** Owner-only JSON exported from an enrolled Hostlier service profile. */
  credentialFile: string;
  /** Only for localhost integration tests. Remote controllers require HTTPS. */
  allowInsecureLocalhost?: boolean;
  server?: string;
  /** Default target host for ${{ hostlier.host }} (defaults to "local"). */
  host?: string;
  /** Default domain for ${{ hostlier.domain }}; omitted values query the controller lazily. */
  domain?: string;
  /** Default swarm name for ${{ hostlier.swarm }}. */
  swarm?: string;
  /** Default target architecture for ${{ hostlier.architecture }}. */
  architecture?: string;
  /** Default deploy-time values for ${{ var.NAME }} expressions; per-instance vars override these. */
  vars?: Record<string, unknown>;
  /** Test transport injection; normal SDK use calls the controller API directly. */
  run?: HostlierRunner;
}
export interface CreateInstance {
  name: string;
  route?: string;
  routes?: Record<string, string>;
  env?: Record<string, string>;
  secrets?: Record<string, string>;
  sidecarSecrets?: Record<string, Record<string, string>>;
  /** Deploy-time values for ${{ var.NAME }} expressions in the bundled .hostlier (strings, numbers, booleans, arrays, or objects). */
  vars?: Record<string, unknown>;
  /** Overrides ${{ hostlier.domain }} for this instance. */
  domain?: string;
  /** Overrides ${{ hostlier.swarm }} for this instance. */
  swarm?: string;
  /** Overrides ${{ hostlier.architecture }} for this instance. */
  architecture?: string;
  /** Overrides only workflow.steps[id=database].config.database for PostgreSQL new-database mode. */
  databaseName?: string;
  /** Sets or overrides the workflow target of a standalone kind: cron bundle. */
  cronWorkflow?: CronWorkflow;
  /** Sets or overrides workflow targets for named jobs under a service's cron map. */
  cronWorkflows?: Record<string, CronWorkflow>;
  /** Sets or overrides the HTTP target of a standalone kind: cron bundle. */
  cronHttp?: CronHTTP;
  /** Sets or overrides HTTP targets for named jobs under a service's cron map. */
  cronHttps?: Record<string, CronHTTP>;
  compute?: Compute;
  replicas?: number;
  signal?: AbortSignal;
}
export interface HostlierCloud {
  readonly bundleDigest: string;
  setSecret(name: string, value: string | Uint8Array, options?: { signal?: AbortSignal }): Promise<void>;
  setInstanceSecret(app: string, name: string, value: string | Uint8Array, options?: { signal?: AbortSignal }): Promise<void>;
  deleteSecret(name: string, options?: { signal?: AbortSignal }): Promise<void>;
  statusSnapshot(name: string, options?: { signal?: AbortSignal }): Promise<ApplicationStatus>;
  recoverPending(name: string, expectedImageDigest: string, options?: { signal?: AbortSignal }): Promise<ApplicationStatus>;
  purge(name: string, options?: { signal?: AbortSignal }): Promise<HostlierResult>;
  recoverPendingPurge(name: string, options?: { signal?: AbortSignal }): Promise<HostlierResult | void>;
  confirmPurge(name: string, operationId: string, options?: { signal?: AbortSignal }): Promise<void>;
  create(input: CreateInstance): Promise<HostlierResult>;
  /** Creates once, then observes only if the requested complete project still matches. */
  ensure(input: CreateInstance): Promise<ApplicationStatus>;
  setEnvironment(name: string, changes: Record<string, string>, options?: { signal?: AbortSignal }): Promise<HostlierResult>;
  setCompute(name: string, compute: Compute, options?: { signal?: AbortSignal }): Promise<HostlierResult>;
  expandSidecarVolume(name: string, sidecar: string, volume: string, size: string, options?: { signal?: AbortSignal }): Promise<HostlierResult>;
  status(name: string, options?: { signal?: AbortSignal }): Promise<HostlierResult>;
  cronStatus(name: string, options?: { signal?: AbortSignal }): Promise<CronStatus>;
  cronHistory(name: string, options?: { signal?: AbortSignal }): Promise<CronRun[]>;
  cronLogs(name: string, runId: string, options?: { tail?: number; signal?: AbortSignal }): Promise<string>;
  pauseCron(name: string, options?: { signal?: AbortSignal }): Promise<CronOperation>;
  resumeCron(name: string, options?: { signal?: AbortSignal }): Promise<CronOperation>;
  runCronNow(name: string, options?: { signal?: AbortSignal }): Promise<CronOperation & { runId: string }>;
  deleteCron(name: string, options?: { signal?: AbortSignal }): Promise<CronOperation>;
}
export declare function createHostlierCloud(options: CloudOptions): Promise<HostlierCloud>;

export interface CronHTTP {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE' | 'HEAD';
  url: string;
  headers?: Record<string, string>;
  body?: string;
  timeoutSeconds?: number;
}
export interface CronWorkflow {
  package: string;
  digest?: string;
  input?: unknown;
  timeoutSeconds?: number;
}
export interface CronStatus {
  name: string;
  status: 'scheduled' | 'paused';
  schedule: string;
  timeZone: string;
  revision: string;
  workflow?: { package: string; digest: string };
  http?: { method: string; url: string };
}
export interface CronRun {
  id: string;
  status: 'pending' | 'running' | 'succeeded' | 'failed';
  trigger: 'manual' | 'scheduled';
  createdAt: string;
  scheduledAt?: string;
  finishedAt?: string;
}
export interface CronOperation { operationId: string; runId?: string }

export interface MemoryOptions {
  grantFile: string;
  /** HTTPS origin. Supply it when the grant file was created on the controller over a local socket. */
  controllerUrl?: string;
  /** Defaults to WebDAV. Choose s3 for an S3-only export. */
  protocol?: 'webdav' | 's3';
  /** Only for localhost integration tests. */
  allowInsecureLocalhost?: boolean;
}
export interface HostlierMemory {
  openFile(path: string, options?: { signal?: AbortSignal }): Promise<ReadableStream<Uint8Array>>;
  readFile(path: string, options?: { signal?: AbortSignal }): Promise<import('node:buffer').Buffer>;
}
export declare function openHostlierMemory(options: MemoryOptions): Promise<HostlierMemory>;

export interface MemoryExport {
  path: string;
  protocols: ('webdav' | 's3')[];
  readOnly?: boolean;
}
export interface MemoryProject {
  version: 3;
  kind: 'memory';
  name: string;
  exports: Record<string, MemoryExport>;
}
export declare function validateMemoryProject(project: unknown): MemoryProject;
export declare function readMemoryProject(path: string): Promise<MemoryProject>;

export interface MemoryControllerOptions {
  credentialFile?: string;
  socketPath?: string;
  /** Public HTTPS origin when connecting through the local socket. */
  controllerUrl?: string;
  /** Only for local tests. */
  allowInsecureLocalhost?: boolean;
  signal?: AbortSignal;
}
export interface MemoryPlan {
  id: string;
  fingerprint: string;
  expiresAt: number;
  spec: MemoryProject;
  changes: Record<string, unknown>;
}
export interface MemoryDeployment {
  name: string;
  status: string;
  revision: string;
  spec: MemoryProject;
}
export interface MemoryOperation {
  id: string;
  name: string;
  kind: string;
  status: string;
  action?: string;
  error?: { code: string; message: string };
}
export interface MemoryGrant {
  id: string;
  export: string;
  revision: string;
  readOnly: boolean;
  revoked: boolean;
  expiresAt: number;
}
export interface MemoryGrantOptions {
  output: string;
  /** Defaults to true. */
  readOnly?: boolean;
  /** Defaults to 86400 seconds. */
  durationSeconds?: number;
  signal?: AbortSignal;
}
export interface MemoryGrantReceipt {
  id: string;
  readOnly: boolean;
  expiresAt: number;
  credentialsFile: string;
}
export interface HostlierMemoryController {
  close(): void;
  plan(project: MemoryProject | string, options?: { signal?: AbortSignal }): Promise<MemoryPlan>;
  apply(plan: MemoryPlan, options?: { signal?: AbortSignal }): Promise<MemoryOperation>;
  deploy(project: MemoryProject | string, options?: { signal?: AbortSignal }): Promise<MemoryOperation>;
  list(options?: { signal?: AbortSignal }): Promise<MemoryDeployment[]>;
  status(name: string, options?: { signal?: AbortSignal }): Promise<MemoryDeployment>;
  operation(id: string, options?: { signal?: AbortSignal }): Promise<MemoryOperation>;
  start(name: string, options?: { signal?: AbortSignal }): Promise<MemoryOperation>;
  stop(name: string, options?: { signal?: AbortSignal }): Promise<MemoryOperation>;
  restart(name: string, options?: { signal?: AbortSignal }): Promise<MemoryOperation>;
  delete(name: string, options?: { signal?: AbortSignal }): Promise<MemoryOperation>;
  grants(name: string, options?: { signal?: AbortSignal }): Promise<MemoryGrant[]>;
  grant(name: string, exportName: string, options: MemoryGrantOptions): Promise<MemoryGrantReceipt>;
  revoke(name: string, grantId: string, options?: { signal?: AbortSignal }): Promise<void>;
  mount(name: string, exportName: string, directory: string, options?: { signal?: AbortSignal }): Promise<{ mountpoint: string; url: string }>;
}
export declare function openHostlierMemoryController(options: MemoryControllerOptions): Promise<HostlierMemoryController>;

export interface MemoryStartOptions {
  memoryRoot: string;
  stateDirectory: string;
  hostname: string;
  configPath?: string;
  socketPath?: string;
  controllerBinary?: string;
  port?: number;
  startupTimeoutMs?: number;
  signal?: AbortSignal;
}
export interface MemoryProcess {
  socketPath: string;
  port: number;
  stop(): Promise<void>;
  wait(): Promise<void>;
}
export declare function startHostlierMemory(options: MemoryStartOptions): Promise<MemoryProcess>;
