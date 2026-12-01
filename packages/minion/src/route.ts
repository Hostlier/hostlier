export interface ParsedHostlierRoute {
  hostname: string;
  basePath: string;
  origin: string;
  route: string;
}

const HOSTNAME_RE = /^[a-z0-9.-]+\.[a-z]{2,}$/i;

/**
 * Normalize an optional URL path prefix for Minion mounting.
 * Root ('', '/') maps to '' so root deployments retain identical URLs and env vars.
 */
export function normalizeBasePath(value?: string): string {
  if (value === undefined || value === '' || value === '/') return '';
  if (!value.startsWith('/') || value.length > 256 || /[\x00-\x20\x7f\\?#]/.test(value)) {
    throw new Error('Minion basePath must be a normalized URL path starting with /');
  }
  const trimmed = value.replace(/\/+$/, '');
  if (!trimmed) return '';
  const segments = trimmed.slice(1).split('/');
  if (segments.some(segment => !segment || segment === '.' || segment === '..')) {
    throw new Error('Minion basePath must not contain empty or dot path segments');
  }
  return trimmed;
}

/** Validate an HTTPS Hostlier route, permitting either a root hostname or a normalized path prefix. */
export function parseHostlierRoute(value: string): ParsedHostlierRoute {
  if (!value || value.trim() !== value || /[\x00-\x20\\?#]/.test(value)) {
    throw new Error('Use an HTTPS hostname with an optional path prefix');
  }
  const url = new URL(value.includes('://') ? value : 'https://' + value);
  if (
    url.protocol !== 'https:' ||
    url.port ||
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    !HOSTNAME_RE.test(url.hostname)
  ) {
    throw new Error('Use an HTTPS hostname with an optional path prefix');
  }
  const rawPath = url.pathname;
  // Reject explicit dot/double-slash segments in the raw input before URL normalization hides them.
  const withoutScheme = value.includes('://') ? value.slice(value.indexOf('://') + 3) : value;
  const slash = withoutScheme.indexOf('/');
  const rawSuffix = slash === -1 ? '/' : withoutScheme.slice(slash);
  if (rawSuffix !== '/' && (rawSuffix.includes('//') || /(?:^|\/)\.\.?(?:\/|$)/.test(rawSuffix))) {
    throw new Error('Use an HTTPS hostname with a normalized path prefix');
  }
  const basePath = normalizeBasePath(rawPath);
  const hostname = url.hostname.toLowerCase();
  return {
    hostname,
    basePath,
    origin: `https://${hostname}`,
    route: basePath ? `${hostname}${basePath}` : hostname,
  };
}
