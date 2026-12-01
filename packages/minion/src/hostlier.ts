import { engineAddress, engineHttpOrigin } from './grpc.js';
import { parseHostlierRoute } from './route.js';

export interface HostlierOptions {
  name: string;
  image?: string;
  route: string;
  /** Build and transfer the local artifact for this server CPU instead of pulling the named image. */
  architecture?: 'amd64' | 'arm64';
  fused?: { grpcUrl: string; engineUrl?: string; appId: string; tokenSecret: string };
  /** Environment variable to existing Hostlier secret name; values never belong here. */
  secrets?: Record<string, string>;
}

const RESERVED_ENV_KEYS = [
  'FUSED_APP_TOKEN',
  'FUSED_APP_ID',
  'FUSED_ENGINE_GRPC_URL',
  'FUSED_ENGINE_URL',
  'PORT',
  'MINION_ORIGIN',
  'MINION_BASE_PATH',
];

/** Export a normal Hostlier v2 deployment with explicit Engine identity and stored secret references. */
export function hostlierProject(options: HostlierOptions) {
  if (!/^[a-z][a-z0-9-]{0,62}$/.test(options.name)) throw new Error('Invalid Hostlier name');
  const source = buildSource(options);
  const parsedRoute = parseHostlierRoute(options.route);
  // Deterministic apps need no Engine identity or integration credential.
  let engineUrl: string | undefined;
  if (options.fused) {
    engineAddress(options.fused.grpcUrl);
    if (options.fused.engineUrl !== undefined) {
      engineUrl = engineHttpOrigin(options.fused.engineUrl);
    }
    if (!/^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/i.test(options.fused.appId)) throw new Error('An immutable Engine app UUID is required');
    if (!/^[A-Za-z_][A-Za-z0-9_.-]{0,127}$/.test(options.fused.tokenSecret)) throw new Error('Use a Hostlier secret name');
  }
  for (const [key, value] of Object.entries(options.secrets ?? {})) {
    if (!/^[A-Z_][A-Z0-9_]*$/.test(key) || !/^[A-Za-z_][A-Za-z0-9_.-]{0,127}$/.test(value) || RESERVED_ENV_KEYS.includes(key)) {
      throw new Error('Invalid or reserved secret binding');
    }
  }
  const env: { PORT: string; MINION_ORIGIN: string; MINION_BASE_PATH?: string } = {
    PORT: '8080',
    MINION_ORIGIN: parsedRoute.origin,
    ...(parsedRoute.basePath ? { MINION_BASE_PATH: parsedRoute.basePath } : {}),
  };
  const healthPath = parsedRoute.basePath ? `${parsedRoute.basePath}/healthz` : '/healthz';
  return {
    version: 2,
    name: options.name,
    source,
    endpoint: { exposure: 'public', port: 8080, route: parsedRoute.route },
    health: { path: healthPath, timeoutSeconds: 30 },
    shutdown: { graceSeconds: 35 },
    fused: options.fused
      ? {
          grpcUrl: options.fused.grpcUrl,
          ...(engineUrl !== undefined ? { engineUrl } : {}),
          appId: options.fused.appId,
          tokenSecret: options.fused.tokenSecret,
        }
      : undefined,
    env,
    secrets: { ...options.secrets },
  };
}

/** Local artifacts carry their own image bytes. A registry reference is needed only for a pull. */
function buildSource({ architecture, image }: HostlierOptions) {
  if (architecture !== undefined || image === undefined) {
    const target = architecture ?? 'amd64';
    if (target !== 'amd64' && target !== 'arm64') throw new Error('Use amd64 or arm64 for the target architecture');
    return { container: { context: '.', architecture: target } };
  }
  if (typeof image !== 'string' || !/^[a-zA-Z0-9][a-zA-Z0-9._/:@-]{0,511}$/.test(image) || !/(:[\w.-]+|@sha256:[a-f0-9]{64})$/.test(image) || image.endsWith(':latest')) throw new Error('Use an explicitly versioned image for a registry deployment');
  return { image };
}
